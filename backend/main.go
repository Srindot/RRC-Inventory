package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// --- HELPER FUNCTIONS ---

// maxPhotoBytes is the largest item photo accepted.
const maxPhotoBytes = 10 * 1024 * 1024

// allowedImageTypes maps the content types we accept, as sniffed from the
// file itself, to the extension the photo is stored under. Only raster formats
// that browsers render as plain images are allowed: an SVG is a document that
// can carry script, so it would be stored XSS on our own origin.
var allowedImageTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
	"image/bmp":  ".bmp",
}

// validateImageFile checks that the upload really is a supported image and
// returns the extension it should be stored with. The extension the client
// sent is ignored - only the file's content counts.
func validateImageFile(file *multipart.FileHeader) (string, error) {
	if file.Size > maxPhotoBytes {
		return "", fmt.Errorf("file size too large. Maximum allowed size is 10MB")
	}

	f, err := file.Open()
	if err != nil {
		return "", fmt.Errorf("could not read the uploaded file")
	}
	defer f.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", fmt.Errorf("could not read the uploaded file")
	}

	ext, ok := allowedImageTypes[http.DetectContentType(head[:n])]
	if !ok {
		return "", fmt.Errorf("unsupported file format. Allowed formats: JPG, PNG, WEBP, GIF, BMP")
	}
	return ext, nil
}

// --- REQUEST LIMITS ---

// Body size limits. The photo limit leaves room for the form fields and the
// multipart framing around a 10 MB image.
const (
	defaultBodyLimit = 12 * 1024 * 1024
	printerBodyLimit = maxUploadBytes + 1024*1024
)

// limitBody caps the request body at limit bytes. It has to run before
// anything parses the body, so an oversized upload is cut off as it arrives
// instead of being spooled to disk first.
func limitBody(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "Upload is too large"})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

// bodyTooLarge reports whether err came from hitting the limitBody cap.
func bodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

// photoHeaders stops an uploaded file from ever being treated as anything but
// an image, even if something slipped past validateImageFile.
func photoHeaders(c *gin.Context) {
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
	c.Next()
}

// --- PUBLIC VALIDATION ---

// normalizePhone reduces a phone number to its digits, dropping a country
// code or trunk prefix so "+91 98765 43210" and "9876543210" compare equal.
func normalizePhone(phone string) string {
	var digits strings.Builder
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) > 10 {
		d = d[len(d)-10:]
	}
	return d
}

// phonesMatch compares two phone numbers by their digits. A number with no
// digits never matches anything, so an empty stored phone is not a free pass.
func phonesMatch(a, b string) bool {
	na, nb := normalizePhone(a), normalizePhone(b)
	return na != "" && subtle.ConstantTimeCompare([]byte(na), []byte(nb)) == 1
}

// errReturn* are the reasons a self-service return can be refused.
var (
	errReturnNotActive     = errors.New("only items that are currently borrowed can be returned here")
	errReturnAlreadyDone   = errors.New("item has already been returned")
	errReturnPhoneMismatch = errors.New("that phone number does not match the one this item was borrowed with")
)

// checkReturn decides whether the person returning a loan may do so: the loan
// must be active and they must know the phone number it was borrowed with.
// Missing items go through an admin, not the public page.
func checkReturn(loan Loan, phone string) error {
	switch loan.Status {
	case "active":
	case "returned":
		return errReturnAlreadyDone
	default:
		return errReturnNotActive
	}
	if !phonesMatch(loan.BorrowerPhone, phone) {
		return errReturnPhoneMismatch
	}
	return nil
}

// PublicLoan is what the public dashboard sees of a loan. It deliberately
// leaves out the borrower's phone number and purpose: the list is open to
// anyone, and the phone is what proves who may return the item.
type PublicLoan struct {
	ID                 uint       `json:"ID"`
	ItemID             *uint      `json:"item_id"`
	UserID             *uint      `json:"user_id"`
	Overdue            bool       `json:"overdue,omitempty"`
	DaysOverdue        int        `json:"days_overdue,omitempty"`
	Extensions         int        `json:"extensions,omitempty"` // "still using it" answers so far
	CreatedAt          time.Time  `json:"CreatedAt"`
	BorrowerName       string     `json:"borrower_name"`
	ItemName           string     `json:"item_name"`
	LabLocation        string     `json:"lab_location"`
	QuantityBorrowed   int        `json:"quantity_borrowed"`
	ExpectedReturnDate string     `json:"expected_return_date"`
	PhotoFilename      string     `json:"photo_filename"`
	Status             string     `json:"status"`
	ReturnedAt         *time.Time `json:"returned_at"`
}

func toPublicLoans(loans []Loan) []PublicLoan {
	out := make([]PublicLoan, 0, len(loans))
	for _, l := range loans {
		out = append(out, PublicLoan{
			ID:                 l.ID,
			ItemID:             l.ItemID,
			UserID:             l.UserID,
			CreatedAt:          l.CreatedAt,
			BorrowerName:       l.BorrowerName,
			ItemName:           l.ItemName,
			LabLocation:        l.LabLocation,
			QuantityBorrowed:   l.QuantityBorrowed,
			ExpectedReturnDate: l.ExpectedReturnDate,
			PhotoFilename:      l.PhotoFilename,
			Status:             l.Status,
			ReturnedAt:         l.ReturnedAt,
			Extensions:         l.Extensions,
		})
	}
	return out
}

// extendReturnDate pushes a loan's due date out. Return dates are whole days
// (an item is due at the end of its date), so an extension in hours rounds up
// to the next whole day rather than silently disappearing.
func extendReturnDate(current string, days, hours int) (string, error) {
	if days < 0 || hours < 0 || days*24+hours <= 0 {
		return "", errors.New("Extension must be a positive number of days or hours")
	}
	due, ok := parseReturnDate(current)
	if !ok {
		return "", errors.New("Invalid current return date format")
	}
	totalHours := days*24 + hours
	addDays := (totalHours + 23) / 24
	return due.AddDate(0, 0, addDays).Format("2006-01-02"), nil
}

// --- LOGIN RATE LIMITING ---

const (
	loginMaxFailures = 10
	loginWindow      = 15 * time.Minute
)

type loginAttempts struct {
	failures int
	first    time.Time
}

// loginLimiter counts failed logins per client IP in a fixed window.
type loginLimiter struct {
	mu        sync.Mutex
	attempts  map[string]*loginAttempts
	lastSweep time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{attempts: make(map[string]*loginAttempts)}
}

// blocked reports whether ip has used up its failed attempts for now.
func (l *loginLimiter) blocked(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.attempts[ip]
	if !ok {
		return false
	}
	if now.Sub(a.first) > loginWindow {
		delete(l.attempts, ip)
		return false
	}
	return a.failures >= loginMaxFailures
}

// fail records a failed login from ip.
func (l *loginLimiter) fail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	a, ok := l.attempts[ip]
	if !ok || now.Sub(a.first) > loginWindow {
		l.attempts[ip] = &loginAttempts{failures: 1, first: now}
		return
	}
	a.failures++
}

// reserve counts an attempt from ip before it is checked, and reports
// whether the attempt may go ahead. Checking and counting under one lock
// means parallel requests cannot all slip in under the limit while their
// password checks run; a successful login clears the count with succeed.
func (l *loginLimiter) reserve(ip string, now time.Time) bool {
	if l.blocked(ip, now) {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	a, ok := l.attempts[ip]
	if !ok || now.Sub(a.first) > loginWindow {
		l.attempts[ip] = &loginAttempts{failures: 1, first: now}
		return true
	}
	if a.failures >= loginMaxFailures {
		return false // another request took the last slot after blocked() ran
	}
	a.failures++
	return true
}

// sweep drops windows that have expired, at most once per window. The
// caller holds l.mu.
func (l *loginLimiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) <= loginWindow {
		return
	}
	for k, a := range l.attempts {
		if now.Sub(a.first) > loginWindow {
			delete(l.attempts, k)
		}
	}
	l.lastSweep = now
}

// refund gives back one attempt reserved for key, for an attempt that turned
// out not to be a guess (the password was right). Unlike succeed it does not
// wipe the count, so logging in to your own account between wrong guesses at
// someone else's buys back only that one attempt.
func (l *loginLimiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a, ok := l.attempts[key]; ok && a.failures > 0 {
		a.failures--
	}
}

// succeed clears the failure count for ip.
func (l *loginLimiter) succeed(ip string) {
	l.mu.Lock()
	delete(l.attempts, ip)
	l.mu.Unlock()
}

// dummyPasswordHash is compared against when a login names an unknown user, so
// that a wrong username takes as long to reject as a wrong password.
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.DefaultCost)

// --- PASSWORD HASHING ---

// hashPassword returns a bcrypt hash of the given plaintext password.
func hashPassword(plain string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(h), err
}

// legacySHA256 reproduces the old (insecure) password hashing so existing
// accounts can still log in once and be transparently upgraded to bcrypt.
func legacySHA256(plain string) string {
	hasher := sha256.New()
	hasher.Write([]byte(plain))
	return hex.EncodeToString(hasher.Sum(nil))
}

// verifyPassword checks a plaintext password against a stored hash.
// The second return value is true when the stored hash is a legacy SHA-256
// hash and should be re-hashed with bcrypt.
// wrappedLegacyPrefix marks an old unsalted SHA-256 hash that has been put
// through bcrypt at rest, so the unsalted value is no longer stored. It is
// replaced with a plain bcrypt hash on the next login.
const wrappedLegacyPrefix = "sha256+bcrypt:"

func verifyPassword(stored, plain string) (ok bool, needsUpgrade bool) {
	if strings.HasPrefix(stored, wrappedLegacyPrefix) {
		inner := []byte(strings.TrimPrefix(stored, wrappedLegacyPrefix))
		match := bcrypt.CompareHashAndPassword(inner, []byte(legacySHA256(plain))) == nil
		return match, match
	}
	if strings.HasPrefix(stored, "$2") {
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(plain)) == nil, false
	}
	match := subtle.ConstantTimeCompare([]byte(stored), []byte(legacySHA256(plain))) == 1
	return match, match
}

// bearerToken extracts the token from an "Authorization: Bearer <token>" header.
func bearerToken(c *gin.Context) string {
	header := c.GetHeader("Authorization")
	if len(header) > 7 && strings.EqualFold(header[:7], "Bearer ") {
		return strings.TrimSpace(header[7:])
	}
	return ""
}

// errStaleLoan means a loan changed between reading it and acting on it.
var errStaleLoan = errors.New("loan changed")

// --- DATABASE MODELS ---

type Item struct {
	gorm.Model
	Name            string     `json:"name"`
	NameKey         string     `json:"-" gorm:"index"` // itemKey(Name), for matching names
	HomeLab         string     `json:"home_lab"`
	TotalQuantity   int        `json:"total_quantity"`   // 0 when nobody has counted
	QuantityOnHand  int        `json:"quantity_on_hand"` // unused; availability comes from open loans
	Notes           string     `json:"notes"`            // e.g. "comes with a USB-C cable and a tripod plate"
	Issue           string     `json:"issue"`            // a problem someone reported, until cleared
	IssueReportedBy string     `json:"issue_reported_by"`
	LabOnly         bool       `json:"lab_only"`       // a warning, not enforced
	NeedsApproval   bool       `json:"needs_approval"` // loans start pending
	Tracked         bool       `json:"tracked"`        // valuable: custodian confirms it monthly
	CustodianID     *uint      `json:"custodian_id"`
	LastVerifiedAt  *time.Time `json:"last_verified_at"`
	VerifyAskedAt   *time.Time `json:"-"`
	// When the custodian last answered "can't find it", so a repeat answer
	// in the same monthly check does not notify everyone again.
	MissingReportedAt *time.Time `json:"missing_reported_at"`

	// --- Catalogue fields (catalogue_models.go has the constants and helpers) ---

	// AssetTag is the label on the item, "RRC-0142". Every item gets one
	// (Item.BeforeCreate, backfillAssetTags); NULL only for a moment on rows
	// from before tags existed, so the unique index never trips over blanks.
	AssetTag     *string `json:"asset_tag" gorm:"uniqueIndex"`
	Kind         string  `json:"kind" gorm:"not null;default:'equipment'"` // ItemKindEquipment, ItemKindConsumable
	Category     string  `json:"category" gorm:"index"`
	LocationID   *uint   `json:"location_id" gorm:"index"`                 // where it lives (Location); HomeLab stays for old rows
	Status       string  `json:"status" gorm:"not null;default:'working'"` // ItemWorking, ItemNeedsRepair, ItemOutOfService, ItemRetired
	SerialNumber string  `json:"serial_number"`
	Manufacturer string  `json:"manufacturer"`
	ModelNumber  string  `json:"model_number"`
	// PurchaseCostPaise is the price in paise (1 rupee = 100 paise), an
	// integer so sums never pick up float rounding. 0 means unknown.
	PurchaseCostPaise int64      `json:"purchase_cost_paise" gorm:"not null;default:0"`
	PurchaseDate      *time.Time `json:"purchase_date" gorm:"type:date"`
	FundingSource     string     `json:"funding_source"` // grant or budget it was bought from
	PhotoFilename     string     `json:"photo_filename"` // in ./uploads, like loan photos
	// Consumables only: stock is counted in Unit ("pcs", "m", "g"), whole
	// numbers, so pick a unit small enough (g rather than kg).
	Unit         string `json:"unit"`
	StockLevel   int    `json:"stock_level" gorm:"not null;default:0"`
	ReorderLevel int    `json:"reorder_level" gorm:"not null;default:0"` // at or below this it is low on stock; 0 = no alert
	// RequiresTrainingID is the training someone must hold (and not have let
	// expire) to borrow or use this item. nil = no training needed.
	RequiresTrainingID *uint `json:"requires_training_id" gorm:"index"`
}

// Admin is the pre-accounts admin table, read only by setupAccounts to carry
// old admins over as Server Admin users.
type Admin struct {
	gorm.Model
	Username     string `json:"username" gorm:"unique"`
	Password     string `json:"-"` // Don't include in JSON responses
	Name         string `json:"name"`
	IsSuperAdmin bool   `json:"is_super_admin" gorm:"default:false"`
}

type Loan struct {
	gorm.Model
	ItemID               *uint      `json:"item_id" gorm:"index"` // nil for loans made before the catalogue
	UserID               *uint      `json:"user_id" gorm:"index"` // nil for loans made before accounts
	AcceptedAt           *time.Time `json:"accepted_at"`          // took responsibility for a tracked item
	DueReminderSent      bool       `json:"-"`
	OverdueReminderSent  bool       `json:"-"`
	OverdueReminderAt    *time.Time `json:"-"`                                    // last overdue reminder; repeated weekly while overdue
	Extensions           int        `json:"extensions" gorm:"not null;default:0"` // times the borrower answered "still using it"
	BorrowerName         string     `json:"borrower_name"`
	BorrowerPhone        string     `json:"borrower_phone"`
	ItemName             string     `json:"item_name"`
	LabLocation          string     `json:"lab_location"`
	QuantityBorrowed     int        `json:"quantity_borrowed"`
	ExpectedReturnDate   string     `json:"expected_return_date"`
	Purpose              string     `json:"purpose"`
	PhotoFilename        string     `json:"photo_filename"`
	Status               string     `json:"status" gorm:"default:'active'"`            // pending, active, returned, not_found, denied, withdrawn
	ApprovalStatus       string     `json:"approval_status" gorm:"default:'approved'"` // kept for historical records; borrowing no longer needs approval
	ApprovedBy           string     `json:"approved_by"`                               // admin who last acted on the loan (marked missing/found)
	ApprovedAt           *time.Time `json:"approved_at"`
	DeniedAt             *time.Time `json:"denied_at"` // legacy, kept so old records stay readable
	ReturnRequested      bool       `json:"return_requested" gorm:"default:false"`
	ReturnApprovalStatus string     `json:"return_approval_status" gorm:"default:'not_requested'"` // not_requested, approved, not_found
	ReturnRequestedAt    *time.Time `json:"return_requested_at"`
	ReturnedAt           *time.Time `json:"returned_at"`
}

// Booking is a reservation of the Motion Capture Lab. No approval needed -
// a slot is either free or taken.
type Booking struct {
	gorm.Model
	ResourceID       uint       `json:"resource_id" gorm:"index"`
	UserID           *uint      `json:"user_id" gorm:"index"` // nil for bookings made before accounts
	ThreadID         *uint      `json:"thread_id" gorm:"index"`
	ThreadName       string     `json:"thread_name"` // kept as booked, for history
	BookedBy         string     `json:"booked_by"`
	Phone            string     `json:"phone"`
	Purpose          string     `json:"purpose"`
	StartTime        time.Time  `json:"start_time"`
	EndTime          time.Time  `json:"end_time"`
	Status           string     `json:"status" gorm:"default:'approved'"` // pending, approved, rejected
	ReviewedBy       string     `json:"reviewed_by"`
	ReviewedAt       *time.Time `json:"reviewed_at"`
	NoShow           bool       `json:"no_show"`
	NoShowReportedBy string     `json:"no_show_reported_by"`
	// The approved booking this request was declined in favour of, so its
	// owner can be told if that booking is cancelled and the slot frees up.
	DeclinedFor *uint `json:"-" gorm:"index"`
	// Walk-in use and queue (robot_queue.go); empty on other robots.
	QueueWaitingAt  *time.Time `json:"-"` // the owner arrived while the robot was in use
	QueueCalledAt   *time.Time `json:"-"` // the robot became free for the owner, who was waiting
	QueueRemindedAt *time.Time `json:"-"`
	QueueNoticeAt   *time.Time `json:"-"`                         // told at the start time
	ReleasedAt      *time.Time `json:"released_at,omitempty"`     // nobody started it in time
	SessionID       *uint      `json:"-" gorm:"index"`            // the robot session that used it
	BookedEndTime   *time.Time `json:"booked_end_time,omitempty"` // the end it was booked with, when it was released or stopped early
}

// parseReturnDate reads the expected return date. It is stored as a plain
// date ("2026-08-20"), though older rows may carry a full timestamp.
//
// Plain dates are interpreted in the server's local timezone, so "due on the
// 20th" means the end of the 20th here in the lab - not in UTC. Set TZ in the
// environment (docker-compose defaults it to Asia/Kolkata); otherwise the
// browser and the backend disagree about the date for a few hours each night.
func parseReturnDate(value string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// loanOverdue reports whether a loan is late, and by how many days. An item is
// due at the END of its return date, so something due today is not yet late.
// A returned item is judged on when it actually came back.
func loanOverdue(loan Loan, now time.Time) (bool, int) {
	due, ok := parseReturnDate(loan.ExpectedReturnDate)
	if !ok {
		return false, 0
	}
	deadline := due.AddDate(0, 0, 1)

	compareAt := now
	if loan.Status == "returned" {
		if loan.ReturnedAt == nil {
			return false, 0
		}
		compareAt = *loan.ReturnedAt
	}

	if !compareAt.After(deadline) {
		return false, 0
	}
	return true, int(compareAt.Sub(deadline).Hours() / 24)
}

// Helper function to format time pointers for CSV
func formatTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format("2006-01-02 15:04:05")
}

// --- MAIN APPLICATION ---

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL environment variable not set")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	// Stay well under Postgres's 100 connections, so a burst of requests
	// waits for a free connection instead of being refused (and backups or
	// psql can still get in).
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(50)
		sqlDB.SetMaxIdleConns(10)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	}

	// Maintenance commands run against the database and exit without
	// starting the server, e.g. `main reset-admin <login>`.
	if len(os.Args) > 1 {
		os.Exit(runCommand(db, os.Args[1:]))
	}

	log.Println("Running database migrations...")
	// A build of this code that added loans.extensions without a default
	// left it NULL on old rows; fill those before the column becomes NOT NULL.
	if db.Migrator().HasColumn(&Loan{}, "extensions") {
		if err := db.Exec("UPDATE loans SET extensions = 0 WHERE extensions IS NULL").Error; err != nil {
			log.Fatalf("Failed to fill loan extensions: %v", err)
		}
	}
	if err := db.AutoMigrate(&Item{}, &Loan{}, &Admin{}, &Booking{}, &PrinterCredential{}, &PrintJob{}, &PrintUpload{},
		&User{}, &Group{}, &GroupPermission{}, &UserPermission{}, &Session{},
		&Resource{}, &Notification{}, &Thread{}, &ThreadMember{}, &ThreadResource{}, &PermRollout{}, &PaperJob{},
		&Location{}, &ItemEvent{}, &RobotSession{}, &RobotQueueEntry{}); err != nil {
		log.Fatalf("database migration failed: %v", err)
	}

	// Approvals were removed. Bring records created under the old flow into the
	// new states so nothing is stranded in a status the app no longer uses.
	if res := db.Model(&Loan{}).
		Where("status IN ?", []string{"approved", "borrowed"}).
		Updates(map[string]interface{}{"status": "active", "approval_status": "approved"}); res.RowsAffected > 0 {
		log.Printf("Migrated %d loans from the old approval flow to 'active'", res.RowsAffected)
	}
	// Returns that were awaiting approval are treated as returned.
	if res := db.Model(&Loan{}).
		Where("return_requested = ? AND return_approval_status = ?", true, "pending").
		Updates(map[string]interface{}{
			"status":                 "returned",
			"return_approval_status": "approved",
			"returned_at":            time.Now(),
		}); res.RowsAffected > 0 {
		log.Printf("Migrated %d pending return requests to 'returned'", res.RowsAffected)
	}
	log.Println("Migrations complete.")

	// Create uploads directory if it doesn't exist
	if err := os.MkdirAll("./uploads", 0755); err != nil {
		log.Printf("Warning: Could not create uploads directory: %v", err)
	}

	if err := setupAccounts(db); err != nil {
		log.Fatalf("failed to set up accounts: %v", err)
	}
	if err := setupResources(db); err != nil {
		log.Fatalf("failed to set up bookable resources: %v", err)
	}
	if err := setupInventory(db); err != nil {
		log.Fatalf("failed to set up inventory: %v", err)
	}
	if err := setupCatalogue(db); err != nil {
		log.Fatalf("failed to set up the catalogue: %v", err)
	}
	if err := setupStock(db); err != nil {
		log.Fatalf("failed to set up consumables and stock-takes: %v", err)
	}
	if err := setupLabPeople(db); err != nil {
		log.Fatalf("failed to set up purchases, announcements and presence: %v", err)
	}
	if err := backfillAssetTags(db); err != nil {
		log.Fatalf("failed to give items asset tags: %v", err)
	}
	go runReminders(db)
	go runLabPeopleLoop(db)
	go runRobotQueueLoop(db) // robot_queue.go

	// Connect to the lab's 3D printers, if any are configured
	printers := loadPrinterManager(db)
	startMaintenanceAndTraining(db, printers) // maintenance.go, training.go
	sessions := newSessionStore(db)
	router := newRouter(db, printers, sessions, newLoginLimiter())

	// The paper printer, if PAPER_PRINTER is set (paper.go)
	registerPaperRoutes(router.Group("/api"), db, sessions, loadPaperPrinter(db))

	// --- START SERVER ---
	// Only the header read is timed: a whole-request or write timeout would
	// cut off large printer uploads and long-running camera streams.
	server := &http.Server{
		Addr:              ":8080",
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Println("Starting server on port 8080...")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server stopped: %v", err)
	}
}

// quietRequest keeps routine polling out of the access log: every open
// printer page asks for status every 5 s and a camera frame per printer every
// 2 s, which rotated the whole log away within hours and took the record of
// everything else with it. Errors are still logged.
func quietRequest(c *gin.Context) bool {
	if c.Request.Method != http.MethodGet || c.Writer.Status() >= 400 {
		return false
	}
	path := c.Request.URL.Path
	if path == "/api/paper" || path == "/api/paper/jobs" {
		return true
	}
	// The Mech Lab page asks for a robot's status every 30 s (robot_queue.go).
	if strings.HasPrefix(path, "/api/resources/") && strings.HasSuffix(path, "/status") {
		return true
	}
	return path == "/api/printers" || (strings.HasPrefix(path, "/api/printers/") && strings.HasSuffix(path, "/snapshot"))
}

// newRouter builds every API route. Kept out of main so a test can build it
// without a database: gin panics on conflicting paths at registration.
func newRouter(db *gorm.DB, printers *PrinterManager, sessions *sessionStore, loginLimits *loginLimiter) *gin.Engine {
	requireLogin := authMiddleware(db, sessions)

	// Release mode unless GIN_MODE says otherwise: debug mode prints every
	// route at start and warns on every request.
	if os.Getenv(gin.EnvGinMode) == "" {
		gin.SetMode(gin.ReleaseMode)
	}
	router := gin.New()
	router.Use(gin.LoggerWithConfig(gin.LoggerConfig{Skip: quietRequest}), gin.Recovery())

	// CORS. The site calls the API from its own origin, which needs no CORS
	// header at all. ALLOWED_ORIGINS (comma separated) lists any other
	// origins allowed to call it from a browser; left empty, none are, so a
	// page on another site cannot drive the API with a visitor's browser.
	allowedOrigins := map[string]bool{}
	for _, o := range strings.Split(os.Getenv("ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			allowedOrigins[o] = true
		}
	}
	if len(allowedOrigins) == 0 {
		log.Println("ALLOWED_ORIGINS is not set: only the site itself (same origin) can call the API from a browser")
	}

	router.Use(func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if allowedOrigins[origin] {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
		}
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	})

	// --- API ROUTES ---
	api := router.Group("/api")
	{
		// Serve uploaded photos, locked down so a file can only ever be an image
		photos := api.Group("/photos", photoHeaders)
		photos.Static("/", "./uploads")

		// Get a list of all active loans (for the dashboard). This is public, so
		// it returns PublicLoan - no phone numbers.
		api.GET("/loans/active", func(c *gin.Context) {
			var loans []Loan
			// Include:
			// 1. Items currently borrowed (status = 'active')
			// 2. Items marked as missing by an admin (status = 'not_found')
			// 3. Recently returned items (status = 'returned' AND returned_at within last 24 hours)
			if err := db.Where(`
				status = ? OR
				status = ? OR
				(status = ? AND returned_at > ?)
			`, "active", "not_found", "returned", time.Now().Add(-24*time.Hour)).
				Order(`
					CASE
						WHEN status = 'not_found' THEN 0
						WHEN status = 'returned' THEN 1
						ELSE 2
					END, created_at DESC
				`).
				Find(&loans).Error; err != nil {
				c.JSON(500, gin.H{"error": "Failed to retrieve active loans"})
				return
			}
			c.JSON(200, toPublicLoans(loans))
		})

		// --- 3D PRINTERS (read-only status and camera) ---

		// Live status of every configured printer
		// Who sent the job and who last pressed a button are names, so only
		// signed-in viewers see them; the rest of the status stays public.
		api.GET("/printers", func(c *gin.Context) {
			statuses := printers.Statuses()
			if _, ok := requestUser(db, sessions, c); !ok {
				for i := range statuses {
					statuses[i].SentBy = nil
					statuses[i].LastActionBy = nil
				}
			}
			c.JSON(200, statuses)
		})

		// Latest camera frame as a single JPEG. Open to everyone on the lab
		// network (the lab's choice), like the status and file list. The ETag is the frame's version, so a browser asking
		// again before a new frame has arrived gets a 304 instead of 90 KB.
		api.GET("/printers/:id/snapshot", func(c *gin.Context) {
			frame, version, ok := printers.Frame(c.Param("id"))
			if !ok {
				c.JSON(404, gin.H{"error": "No camera image available"})
				return
			}
			etag := fmt.Sprintf(`"%s-%d"`, c.Param("id"), version)
			c.Header("Cache-Control", "no-cache, private")
			c.Header("ETag", etag)
			if c.GetHeader("If-None-Match") == etag {
				c.Status(http.StatusNotModified)
				return
			}
			c.Data(200, "image/jpeg", frame)
		})

		// Send a sliced file to a printer. Anyone with upload_prints can do
		// this, because avoiding a wifi switch is the whole point - but it only
		// *uploads*. Starting the print still needs somebody at the machine
		// who can see the plate is clear.
		// No account is needed: anyone on the lab network may send a file
		// (anonymous senders are rate limited per network). Logged-in users
		// still need upload_prints, and the print controls need an account.
		api.POST("/printers/:id/files", limitBody(printerBodyLimit), func(c *gin.Context) {
			me, loggedIn := requestUser(db, sessions, c)
			if loggedIn && !me.can(PermUploadPrints) {
				c.JSON(403, gin.H{"error": "Your account is not allowed to send print files"})
				return
			}
			if code, msg := printTrainingCheck(db, me, loggedIn, "send 3D prints"); msg != "" {
				c.JSON(code, gin.H{"error": msg})
				return
			}
			admin := loggedIn && me.can(PermManagePrinters)
			if !admin {
				key, now := "ip:"+c.ClientIP(), time.Now()
				if loggedIn {
					key = fmt.Sprintf("user:%d", me.ID)
				}
				if uploadLimits.blocked(key, now) {
					c.JSON(429, gin.H{"error": "You have sent a lot of files in a short time. Wait a few minutes and try again."})
					return
				}
				if files, err := printers.ListFiles(c.Param("id")); err == nil && len(files) >= maxFilesOnPrinter {
					c.JSON(409, gin.H{"error": fmt.Sprintf("This printer already holds %d files. Ask a staff member to clear old ones, or use another printer.", len(files))})
					return
				}
				uploadLimits.fail(key, now)
			}
			if !printers.BeginSend(c.Param("id")) {
				c.JSON(409, gin.H{"error": "This printer is receiving another file right now. Try again in a minute."})
				return
			}
			defer printers.EndSend(c.Param("id"))

			// The page sends the name ahead of the file, so a bad or taken
			// name is refused before 200 MB has been read. Replacing skips
			// the taken-name check (it is checked below).
			target := ""
			if name := c.Query("name"); name != "" {
				safe, err := printers.CheckUpload(c.Param("id"), name)
				replacing := errors.Is(err, ErrFileExists) && c.Query("overwrite") == "true"
				switch {
				case err == nil:
					target = safe
				case errors.Is(err, ErrFileExists) && !replacing:
					c.JSON(409, gin.H{"error": err.Error(), "exists": true})
					return
				case !replacing:
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
			}

			file, err := c.FormFile("file")
			if err != nil {
				if bodyTooLarge(err) {
					c.JSON(413, gin.H{"error": fmt.Sprintf(
						"That file is too large. The limit is %d MB.", maxUploadBytes/(1024*1024))})
					return
				}
				c.JSON(400, gin.H{"error": "Choose a sliced file to send"})
				return
			}

			if file.Size > maxUploadBytes {
				c.JSON(400, gin.H{"error": fmt.Sprintf(
					"That file is %d MB. The limit is %d MB.",
					file.Size/(1024*1024), maxUploadBytes/(1024*1024))})
				return
			}

			opened, err := file.Open()
			if err != nil {
				c.JSON(400, gin.H{"error": "Could not read the uploaded file"})
				return
			}
			defer opened.Close()

			if target == "" {
				target = file.Filename
			}

			// Replacing a file of the same name needs an account: your own
			// file (sent from the website), or any file for printer admins.
			overwrite := false
			if c.PostForm("overwrite") == "true" || c.Query("overwrite") == "true" {
				if !loggedIn {
					c.JSON(403, gin.H{"error": "Log in to replace a file that is already on the printer"})
					return
				}
				if !admin {
					safe, err := sanitizeUploadName(target)
					if err != nil {
						c.JSON(400, gin.H{"error": err.Error()})
						return
					}
					var mine int64
					db.Model(&PrintUpload{}).Where("printer_id = ? AND name_key = ? AND user_id = ?",
						c.Param("id"), printNameKey(safe), me.ID).Count(&mine)
					if mine == 0 {
						c.JSON(403, gin.H{"error": "You can only replace files you sent yourself. Rename yours instead."})
						return
					}
				}
				overwrite = true
			}

			name, err := printers.SendFile(c.Param("id"), target, opened, file.Size, overwrite)
			if err != nil {
				if errors.Is(err, ErrFileExists) {
					// The page offers to replace it (or to rename)
					c.JSON(409, gin.H{"error": err.Error(), "exists": true})
					return
				}
				c.JSON(400, gin.H{"error": err.Error()})
				return
			}

			// So the sender hears how the print goes (see print_notify.go)
			if loggedIn {
				recordPrintUpload(db, c.Param("id"), name, me.ID)
				printers.Audit(c.Param("id"), me.ID, me.Name, "upload",
					fmt.Sprintf("%s (%d KB)", name, file.Size/1024))
			} else {
				printers.Audit(c.Param("id"), 0, "no account ("+c.ClientIP()+")", "upload",
					fmt.Sprintf("%s (%d KB)", name, file.Size/1024))
			}

			message := fmt.Sprintf("%s sent. Start it from the printer's screen.", name)
			if loggedIn {
				message += " You'll get a notification when it finishes."
			}
			c.JSON(200, gin.H{
				"message":   message,
				"file_name": name,
			})
		})

		// How far a file being sent has got on its way onto the printer
		api.GET("/printers/:id/send-progress", func(c *gin.Context) {
			progress, ok := printers.SendProgress(c.Param("id"))
			if !ok {
				c.JSON(404, gin.H{"error": "unknown printer"})
				return
			}
			c.Header("Cache-Control", "no-store")
			c.JSON(200, progress)
		})

		// What is already on the printer, so people can confirm their file
		// arrived and find it on the screen. Open to everyone, like sending.
		api.GET("/printers/:id/files", func(c *gin.Context) {
			files, err := printers.ListFiles(c.Param("id"))
			if err != nil {
				c.JSON(400, gin.H{"error": err.Error()})
				return
			}
			c.JSON(200, files)
		})

		// --- ADMIN ROUTES ---
		registerAccountRoutes(api, db, sessions, loginLimits, requireLogin)
		registerBookingRoutes(api, db, requireLogin)
		registerRobotQueueRoutes(api, db, requireLogin) // walk-in use and queue (robot_queue.go)
		registerInventoryRoutes(api, db, sessions, requireLogin)
		registerThreadRoutes(api, db, requireLogin)
		registerDashboardRoutes(api, db, requireLogin)
		registerReportRoutes(api, db, requireLogin)
		registerCatalogueRoutes(api, db, sessions, requireLogin)
		registerStockRoutes(api, db, requireLogin) // consumables and stock-takes (stock.go, stocktake.go)
		registerMaintenanceRoutes(api, db, requireLogin, printers)
		registerTrainingRoutes(api, db, requireLogin)
		registerLabPeopleRoutes(api, db, sessions, requireLogin)

		admin := api.Group("/admin")
		{
			// Every route below needs a logged-in user; each one also checks
			// the permission for its area.
			admin.Use(requireLogin)
			manageInventory := requirePerm(PermManageInventory)
			managePrinters := requirePerm(PermManagePrinters)
			manageBookings := requirePerm(PermManageBookings)

			// Get loans by lab with status filtering and smart ordering
			admin.GET("/loans/by-lab/:lab", manageInventory, func(c *gin.Context) {
				lab := c.Param("lab")
				statusFilter := c.DefaultQuery("status", "all")

				var loans []Loan
				query := db.Where("lab_location = ?", lab)

				// Apply status filter
				if statusFilter == "borrowed" {
					query = query.Where("status = ?", "active")
				} else if statusFilter == "returned" {
					// Show returned items from the last 2 weeks only
					twoWeeksAgo := time.Now().AddDate(0, 0, -14)
					query = query.Where("status = ? AND updated_at > ?", "returned", twoWeeksAgo)
				} else if statusFilter == "not_found" {
					query = query.Where("status = ?", "not_found")
				} else {
					// For "all" status, exclude returned items older than 2 weeks
					twoWeeksAgo := time.Now().AddDate(0, 0, -14)
					// Declined and withdrawn requests never left the lab; they
					// show, labelled, for the same two weeks as returns.
					query = query.Where(`
						(status NOT IN ('returned', 'denied', 'withdrawn')) OR
						(status IN ('returned', 'denied', 'withdrawn') AND updated_at > ?)
					`, twoWeeksAgo)
				}

				// Smart ordering:
				// 1. Overdue items first (red background)
				// 2. Active loans by return date
				// 3. Rejected items at bottom
				//
				// "Today" is worked out here, in the app's timezone, rather than
				// with CURRENT_DATE, which follows the database's timezone.
				today := time.Now().In(time.Local).Format("2006-01-02")
				orderClause := clause.OrderBy{Expression: clause.Expr{SQL: `
					CASE
						WHEN status = 'not_found' THEN 3
						WHEN status = 'active' AND expected_return_date::date < ?::date THEN 1
						ELSE 2
					END ASC,
					expected_return_date ASC
				`, Vars: []interface{}{today}}}

				if err := query.Order(orderClause).Find(&loans).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve loans"})
					return
				}
				c.JSON(200, loans)
			})

			// Extend loan return date
			admin.POST("/loans/:id/extend", manageInventory, func(c *gin.Context) {
				loanID := c.Param("id")

				// The acting admin comes from the session; the page still sends
				// admin_name, which is ignored.
				type ExtendRequest struct {
					ExtendDays  int `json:"extend_days"`
					ExtendHours int `json:"extend_hours"`
				}

				var req ExtendRequest
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(400, gin.H{"error": "Invalid extend data"})
					return
				}

				// Locked, so a return or hand-over committing meanwhile is
				// not overwritten with this stale copy of the loan.
				var badDate error
				err := db.Transaction(func(tx *gorm.DB) error {
					var loan Loan
					if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loan, "id = ?", loanID).Error; err != nil {
						return err
					}
					newDate, err := extendReturnDate(loan.ExpectedReturnDate, req.ExtendDays, req.ExtendHours)
					if err != nil {
						badDate = err
						return err
					}
					// A new date gets its own reminders.
					if err := tx.Model(&loan).Updates(map[string]interface{}{
						"expected_return_date": newDate, "due_reminder_sent": false, "overdue_reminder_sent": false,
					}).Error; err != nil {
						return err
					}
					me := currentUser(c)
					return logLoanEvent(tx, loan, actorFor(me), EventExtended, fmt.Sprintf("%s extended %s's loan to %s", me.Name, loan.BorrowerName, newDate), 0)
				})
				if badDate != nil {
					c.JSON(400, gin.H{"error": badDate.Error()})
					return
				}
				if errors.Is(err, gorm.ErrRecordNotFound) {
					c.JSON(404, gin.H{"error": "Loan not found"})
					return
				}
				if err != nil {
					c.JSON(500, gin.H{"error": "Failed to extend loan"})
					return
				}

				c.JSON(200, gin.H{"message": "Loan extended successfully"})
			})

			// Mark an item as missing - the admin cannot find it in the lab
			admin.POST("/loans/:id/mark-missing", manageInventory, func(c *gin.Context) {
				loanID := c.Param("id")

				var loan Loan
				if err := db.First(&loan, "id = ?", loanID).Error; err != nil {
					c.JSON(404, gin.H{"error": "Loan not found"})
					return
				}

				if loan.Status == "not_found" {
					c.JSON(400, gin.H{"error": "Item is already marked as missing"})
					return
				}
				if loan.Status != "active" {
					c.JSON(400, gin.H{"error": "Only borrowed items can be marked as missing"})
					return
				}

				now := time.Now()
				// Only if it is still active: a return committed since the
				// read above wins.
				res := db.Model(&Loan{}).Where("id = ? AND status = ?", loan.ID, "active").Updates(map[string]interface{}{
					"status": "not_found", "return_approval_status": "not_found",
					"approved_by": currentUser(c).Name, "approved_at": now,
				})
				if res.Error != nil {
					c.JSON(500, gin.H{"error": "Failed to mark item as missing"})
					return
				}
				if res.RowsAffected == 0 {
					c.JSON(409, gin.H{"error": "That loan just changed - reload and try again"})
					return
				}
				me := currentUser(c)
				logOrWarn(logLoanEvent(db, loan, actorFor(me), EventMissing, fmt.Sprintf("%s marked it missing (was with %s)", me.Name, loan.BorrowerName), 0))

				c.JSON(200, gin.H{"message": "Item marked as missing"})
			})

			// Mark item as found (restore from not_found status)
			admin.POST("/loans/:id/mark-found", manageInventory, func(c *gin.Context) {
				loanID := c.Param("id")

				var loan Loan
				if err := db.First(&loan, "id = ?", loanID).Error; err != nil {
					c.JSON(404, gin.H{"error": "Loan not found"})
					return
				}

				// Check if the item is currently marked as not found
				if loan.Status != "not_found" {
					c.JSON(400, gin.H{"error": fmt.Sprintf("Item is not marked as missing. Current status: %s", loan.Status)})
					return
				}

				// Found means it is back in the lab: the loan closes as
				// returned. Reviving it as an active loan would leave the
				// borrower with an overdue loan for an item they no longer
				// have, and pause their borrowing.
				me := currentUser(c)
				err := db.Transaction(func(tx *gorm.DB) error {
					if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loan, loan.ID).Error; err != nil {
						return err
					}
					if loan.Status != "not_found" {
						return errStaleLoan
					}
					loan.Purpose = strings.TrimSpace(loan.Purpose + " · found by " + me.Name)
					if err := markReturned(tx, &loan); err != nil {
						return err
					}
					return logLoanEvent(tx, loan, actorFor(me), EventFound, me.Name+" found it; back in the lab", loan.QuantityBorrowed)
				})
				if errors.Is(err, errStaleLoan) {
					c.JSON(409, gin.H{"error": "That loan just changed - reload and try again"})
					return
				}
				if err != nil {
					c.JSON(500, gin.H{"error": "Failed to mark item as found"})
					return
				}
				now := time.Now()
				db.Model(&loan).Updates(map[string]interface{}{"return_approval_status": "found", "approved_by": me.Name, "approved_at": now})
				if loan.UserID != nil {
					notify(db, []uint{*loan.UserID}, fmt.Sprintf("%s found the %s that was missing - the loan is closed", me.Name, loan.ItemName), "/account")
				}

				c.JSON(200, gin.H{"message": "Marked as found - it's back in the lab and the loan is closed"})
			})

			// Get missing items
			admin.GET("/loans/lost-missing", manageInventory, func(c *gin.Context) {
				var loans []Loan
				if err := db.Where("status = ?", "not_found").Order("updated_at DESC").Find(&loans).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve missing items"})
					return
				}
				c.JSON(200, loans)
			})

			// Stop the current print job. Admins only - a stray click here
			// destroys someone's work, so it is deliberately not public.
			admin.POST("/printers/:id/stop", managePrinters, func(c *gin.Context) {
				me := currentUser(c)
				if err := printers.Stop(c.Param("id"), me.Name); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				printers.Audit(c.Param("id"), me.ID, me.Name, "stop", "")
				c.JSON(200, gin.H{"message": "Stop command sent to the printer"})
			})

			// Start a print from a file already on the printer.
			//
			// This is the one command that makes a machine move on its own, so
			// it needs Control printers, the printer must not be busy, and the
			// request must say the plate is clear (plate_clear) - the start
			// dialog shows the camera for that.
			admin.POST("/printers/:id/print", managePrinters, func(c *gin.Context) {
				var req StartRequest
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(400, gin.H{"error": "Invalid print request"})
					return
				}

				me := currentUser(c)
				if code, msg := printTrainingCheck(db, me, true, "start 3D prints"); msg != "" {
					c.JSON(code, gin.H{"error": msg})
					return
				}
				if err := printers.StartPrint(c.Param("id"), req, me.Name); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				printers.Audit(c.Param("id"), me.ID, me.Name, "start",
					fmt.Sprintf("%s, plate %d, %s, plate confirmed clear", req.FileName, req.Plate, req.BedType))
				c.JSON(200, gin.H{"message": "Print started"})
			})

			// Which filaments each plate of a sliced file uses, so the start
			// dialog can map them to AMS slots. Reads the file off the printer
			// (once; later asks are answered from memory).
			admin.GET("/printers/:id/files/:name/plates", managePrinters, func(c *gin.Context) {
				plates, err := printers.Plates(c.Request.Context(), c.Param("id"), c.Param("name"))
				if err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				c.JSON(200, plates)
			})

			// Tidy up old plates - deleting other people's files is an
			// admin job, uploading is not.
			admin.DELETE("/printers/:id/files/:name", managePrinters, func(c *gin.Context) {
				if err := printers.DeleteFile(c.Param("id"), c.Param("name")); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				me := currentUser(c)
				printers.Audit(c.Param("id"), me.ID, me.Name, "delete-file", c.Param("name"))
				c.JSON(200, gin.H{"message": "File deleted from the printer"})
			})

			// Clear the whole card, for when a term's worth of plates has
			// filled it up. Refuses while a job is running.
			admin.DELETE("/printers/:id/files", managePrinters, func(c *gin.Context) {
				me := currentUser(c)
				deleted, err := printers.DeleteAllFiles(c.Param("id"), me.Name)
				if deleted > 0 {
					printers.Audit(c.Param("id"), me.ID, me.Name, "clear-files",
						fmt.Sprintf("%d file(s) deleted", deleted))
				}
				if err != nil {
					c.JSON(400, gin.H{"error": err.Error(), "deleted": deleted})
					return
				}
				c.JSON(200, gin.H{
					"message": fmt.Sprintf("Cleared %d file(s) from the printer", deleted),
					"deleted": deleted,
				})
			})

			// Pause the current job - reversible, unlike stop
			admin.POST("/printers/:id/pause", managePrinters, func(c *gin.Context) {
				me := currentUser(c)
				if err := printers.Pause(c.Param("id"), me.Name); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				printers.Audit(c.Param("id"), me.ID, me.Name, "pause", "")
				c.JSON(200, gin.H{"message": "Pause command sent to the printer"})
			})

			// Resume a paused job
			admin.POST("/printers/:id/resume", managePrinters, func(c *gin.Context) {
				me := currentUser(c)
				if err := printers.Resume(c.Param("id"), me.Name); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				printers.Audit(c.Param("id"), me.ID, me.Name, "resume", "")
				c.JSON(200, gin.H{"message": "Resume command sent to the printer"})
			})

			// Chamber light. Harmless in itself, but it commands hardware, so
			// it sits behind the same admin gate as the rest.
			admin.POST("/printers/:id/light", managePrinters, func(c *gin.Context) {
				type LightRequest struct {
					On *bool `json:"on" binding:"required"`
				}

				var req LightRequest
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(400, gin.H{"error": "Specify whether the light should be on"})
					return
				}

				if err := printers.SetLight(c.Param("id"), *req.On); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}

				state := "off"
				if *req.On {
					state = "on"
				}
				me := currentUser(c)
				printers.Audit(c.Param("id"), me.ID, me.Name, "light", "turned "+state)
				c.JSON(200, gin.H{"message": "Chamber light turned " + state})
			})

			// The automatic print log
			admin.GET("/print-jobs", managePrinters, func(c *gin.Context) {
				var jobs []PrintJob
				query := db.Order("started_at DESC").Limit(200)
				if id := c.Query("printer_id"); id != "" {
					query = query.Where("printer_id = ?", id)
				}
				if err := query.Find(&jobs).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve print jobs"})
					return
				}
				c.JSON(200, jobs)
			})

			// Who did what to the printers from the site, newest first
			admin.GET("/printer-actions", managePrinters, func(c *gin.Context) {
				limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
				if limit < 1 || limit > 500 {
					limit = 50
				}
				var actions []PrinterAction
				if err := db.Order("created_at DESC").Limit(limit).Find(&actions).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve printer actions"})
					return
				}
				c.JSON(200, actions)
			})

			// Print log as CSV
			admin.GET("/export-print-jobs-csv", managePrinters, func(c *gin.Context) {
				var jobs []PrintJob
				if err := db.Order("started_at DESC").Find(&jobs).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve print jobs"})
					return
				}

				c.Header("Content-Type", "text/csv")
				c.Header("Content-Disposition", "attachment; filename=print_jobs.csv")

				writer := newSafeCSVWriter(c.Writer)
				defer writer.Flush()
				writer.Write([]string{"ID", "Printer", "File", "Sent By", "Started", "Ended",
					"Minutes", "Result", "Stopped By", "Last Percent"})

				for _, job := range jobs {
					minutes := ""
					ended := ""
					if job.EndedAt != nil {
						ended = job.EndedAt.Local().Format("2006-01-02 15:04:05")
						minutes = strconv.Itoa(int(job.EndedAt.Sub(job.StartedAt).Minutes()))
					}
					writer.Write([]string{
						strconv.Itoa(int(job.ID)),
						job.PrinterName,
						job.FileName,
						job.SentBy,
						job.StartedAt.Local().Format("2006-01-02 15:04:05"),
						ended,
						minutes,
						job.Result,
						job.StoppedBy,
						strconv.Itoa(job.LastPercent),
					})
				}
			})

			// Update a printer's access code. Printers regenerate their code
			// when LAN mode is toggled, and this avoids editing .env and
			// restarting the site to recover.
			admin.PUT("/printers/:id/access-code", managePrinters, func(c *gin.Context) {
				type AccessCodeRequest struct {
					AccessCode string `json:"access_code" binding:"required"`
				}

				var req AccessCodeRequest
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(400, gin.H{"error": "An access code is required"})
					return
				}

				if err := printers.UpdateAccessCode(c.Param("id"), req.AccessCode); err != nil {
					c.JSON(400, gin.H{"error": err.Error()})
					return
				}
				me := currentUser(c)
				// Never the code itself
				printers.Audit(c.Param("id"), me.ID, me.Name, "access-code", "access code changed")

				c.JSON(200, gin.H{
					"message": "Access code updated. Reconnecting to the printer...",
				})
			})

			// Bookings with contact details, for the admin calendar. Same range
			// rules as the public list.
			admin.GET("/bookings", manageBookings, func(c *gin.Context) {
				from, to := parseRange(c)
				var bookings []Booking
				if err := bookingQuery(db, c).Where("start_time < ? AND end_time > ?", to, from).Where(liveBookingSQL, time.Now()).
					Order("start_time ASC").Find(&bookings).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve bookings"})
					return
				}
				c.JSON(200, bookings)
			})

			// Delete any Motion Capture Lab booking
			admin.DELETE("/bookings/:id", manageBookings, func(c *gin.Context) {
				var booking Booking
				if err := db.First(&booking, "id = ?", c.Param("id")).Error; err != nil {
					c.JSON(404, gin.H{"error": "Booking not found"})
					return
				}

				if err := db.Delete(&booking).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to delete booking"})
					return
				}
				announceSlotFree(db, booking)

				c.JSON(200, gin.H{"message": "Booking deleted"})
			})

			// Get archived (old returned) items - older than 2 weeks
			admin.GET("/loans/archived", manageInventory, func(c *gin.Context) {
				twoWeeksAgo := time.Now().AddDate(0, 0, -14)
				var loans []Loan
				if err := db.Where("status = ? AND updated_at <= ?", "returned", twoWeeksAgo).Order("updated_at DESC").Find(&loans).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve archived items"})
					return
				}
				c.JSON(200, loans)
			})

			// Get complete item history - all items chronologically
			admin.GET("/loans/history", manageInventory, func(c *gin.Context) {
				var loans []Loan
				// Get all loans ordered by latest activity (updated_at DESC, then created_at DESC)
				if err := db.Order("CASE WHEN updated_at > created_at THEN updated_at ELSE created_at END DESC").Find(&loans).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve item history"})
					return
				}
				c.JSON(200, loans)
			})

			// Export all data as CSV
			admin.GET("/export-csv", manageInventory, func(c *gin.Context) {
				var loans []Loan
				if err := db.Find(&loans).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve data for export"})
					return
				}

				// Set CSV headers
				c.Header("Content-Type", "text/csv")
				c.Header("Content-Disposition", "attachment; filename=robotics_research_centre_loans.csv")

				writer := newSafeCSVWriter(c.Writer)
				defer writer.Flush()

				// Write CSV header
				header := []string{
					"ID", "Created At", "Updated At", "Borrower Name", "Borrower Phone",
					"Item Name", "Lab Location", "Quantity Borrowed", "Expected Return Date",
					"Purpose", "Photo Filename", "Status", "Approval Status",
					"Approved By", "Approved At", "Denied At", "Return Requested",
					"Return Approval Status", "Return Requested At", "Days Since Borrowed",
					"Is Overdue", "Days Overdue",
				}
				writer.Write(header)

				// Write data rows
				for _, loan := range loans {
					// Calculate additional fields
					daysSinceBorrowed := int(time.Since(loan.CreatedAt).Hours() / 24)

					isOverdue, daysOverdue := loanOverdue(loan, time.Now())

					record := []string{
						strconv.Itoa(int(loan.ID)),
						loan.CreatedAt.Format("2006-01-02 15:04:05"),
						loan.UpdatedAt.Format("2006-01-02 15:04:05"),
						loan.BorrowerName,
						loan.BorrowerPhone,
						loan.ItemName,
						loan.LabLocation,
						strconv.Itoa(loan.QuantityBorrowed),
						loan.ExpectedReturnDate,
						loan.Purpose,
						loan.PhotoFilename,
						loan.Status,
						loan.ApprovalStatus,
						loan.ApprovedBy,
						formatTimePtr(loan.ApprovedAt),
						formatTimePtr(loan.DeniedAt),
						strconv.FormatBool(loan.ReturnRequested),
						loan.ReturnApprovalStatus,
						formatTimePtr(loan.ReturnRequestedAt),
						strconv.Itoa(daysSinceBorrowed),
						strconv.FormatBool(isOverdue),
						strconv.Itoa(daysOverdue),
					}
					writer.Write(record)
				}
			})

			// Export Motion Capture Lab bookings as CSV
			admin.GET("/export-bookings-csv", manageBookings, func(c *gin.Context) {
				var bookings []Booking
				if err := bookingQuery(db, c).Order("start_time ASC").Find(&bookings).Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to retrieve bookings for export"})
					return
				}
				var resources []Resource
				db.Unscoped().Find(&resources)
				resourceName := map[uint]string{}
				for _, r := range resources {
					resourceName[r.ID] = r.Name
				}

				c.Header("Content-Type", "text/csv")
				c.Header("Content-Disposition", "attachment; filename=bookings.csv")

				writer := newSafeCSVWriter(c.Writer)
				defer writer.Flush()

				writer.Write([]string{"ID", "Resource", "Thread", "Status", "No-show", "Booked By", "Phone", "Purpose", "Start Time", "End Time", "Hours", "Created At"})

				for _, b := range bookings {
					writer.Write([]string{
						strconv.Itoa(int(b.ID)),
						resourceName[b.ResourceID],
						b.ThreadName,
						b.Status,
						strconv.FormatBool(b.NoShow),
						b.BookedBy,
						b.Phone,
						b.Purpose,
						b.StartTime.Local().Format("2006-01-02 15:04:05"),
						b.EndTime.Local().Format("2006-01-02 15:04:05"),
						fmt.Sprintf("%.1f", b.EndTime.Sub(b.StartTime).Hours()),
						b.CreatedAt.Format("2006-01-02 15:04:05"),
					})
				}
			})

			// Delete all loan records (server admins only)
			admin.DELETE("/delete-all-items", requirePerm(PermManageUsers), func(c *gin.Context) {
				type DeleteAllRequest struct {
					ConfirmDelete bool `json:"confirm_delete" binding:"required"`
				}

				var req DeleteAllRequest
				if err := c.ShouldBindJSON(&req); err != nil {
					c.JSON(400, gin.H{"error": "Invalid delete request data"})
					return
				}

				if !req.ConfirmDelete {
					c.JSON(400, gin.H{"error": "Delete confirmation is required"})
					return
				}

				// Count total loans before deletion
				var loanCount int64
				db.Model(&Loan{}).Count(&loanCount)

				// Delete all loan records (this is what contains the "items" data)
				if err := db.Exec("DELETE FROM loans").Error; err != nil {
					c.JSON(500, gin.H{"error": "Failed to delete loan records"})
					return
				}

				// Also delete any orphaned photos
				photoDir := "./uploads"
				if files, err := os.ReadDir(photoDir); err == nil {
					for _, file := range files {
						if !file.IsDir() {
							os.Remove(filepath.Join(photoDir, file.Name()))
						}
					}
				}

				c.JSON(200, gin.H{
					"message":       "All loan records deleted successfully",
					"deleted_count": loanCount,
				})
			})
		}
	}

	return router
}
