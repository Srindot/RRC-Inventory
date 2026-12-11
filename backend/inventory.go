package main

// Hardware inventory that keeps itself up to date. The catalogue grows as
// people borrow ("add it as a new item"), availability comes from open loans
// rather than counts someone has to maintain, gear can be handed straight
// from one person to the next, and overdue loans ask their borrower what
// happened. Maintainers only tidy up: merge duplicates, mark a few valuable
// items as tracked, and answer a monthly "is it still there?" for those.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"mime/multipart"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	LoanPending   = "pending" // waiting for approval (items that need it)
	LoanActive    = "active"
	LoanReturned  = "returned"
	LoanMissing   = "not_found"
	LoanDenied    = "denied"    // a request an approver declined; never left the lab
	LoanWithdrawn = "withdrawn" // a request its borrower took back; never left the lab
)

const (
	HandoverPending   = "pending"
	HandoverConfirmed = "confirmed"
	HandoverDeclined  = "declined"
)

// handoverStaleAfter is how long a hand-over waits on the holder before
// inventory managers are shown it too.
const handoverStaleAfter = 3 * 24 * time.Hour

// LoanHandover is someone asking to take over (part of) a loan made with an
// account. The holder confirms it, so knowing their phone number is not
// enough to move their gear onto your account.
type LoanHandover struct {
	ID        uint       `json:"id"`
	LoanID    uint       `json:"loan_id" gorm:"index"`
	ToUserID  uint       `json:"to_user_id" gorm:"index"`
	ToName    string     `json:"to_name"`
	Quantity  int        `json:"quantity"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at"`
}

// ItemAlias keeps a merged item's name pointing at the item it was merged
// into, so typing the old name finds it instead of starting a new duplicate.
type ItemAlias struct {
	ID      uint   `json:"id"`
	NameKey string `json:"name_key" gorm:"uniqueIndex"`
	ItemID  uint   `json:"item_id" gorm:"index"`
}

const (
	overdueBlockDays = 7                   // a loan this many days overdue pauses borrowing and booking
	verifyEvery      = 30 * 24 * time.Hour // how often a tracked item's custodian is asked about it
	handoverDays     = 7                   // a handed-over loan is due this long after the hand-over, at least
	maxSelfExtends   = 3                   // "still using it" answers per loan; after that an inventory manager extends it
	overdueRepeat    = 7 * 24 * time.Hour  // an overdue loan's reminder is repeated this often
	itemLockKey      = 7_311_002           // with hashtext(name_key): serialises borrows of one item
)

// httpError carries a status and message out of a transaction.
type httpError struct {
	code  int
	msg   string
	extra gin.H
}

func (e httpError) Error() string { return e.msg }

// itemKey is how item names are compared: case, spaces and punctuation are
// ignored, so "RealSense D435i" and "realsense-d435i" are the same item.
func itemKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// borrowRequest is the validated text part of a borrow form. Who is
// borrowing comes from the account, not the form.
type borrowRequest struct {
	ItemID             uint
	ItemName           string
	LabLocation        string
	Quantity           int
	ExpectedReturnDate string
	Purpose            string
	Accept             bool // took responsibility for a tracked item
	ConfirmOver        bool // borrowing more than the lab is known to have
}

func parseBorrowForm(values map[string][]string) (borrowRequest, error) {
	get := func(key string) string {
		if v := values[key]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}

	req := borrowRequest{
		ItemName:           get("item_name"),
		LabLocation:        get("lab_location"),
		ExpectedReturnDate: get("expected_return_date"),
		Purpose:            get("purpose"),
		Accept:             get("accept") == "true",
		ConfirmOver:        get("confirm_over") == "true",
	}
	if id := get("item_id"); id != "" {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil || n == 0 {
			return req, errors.New("That item isn't in the catalogue. Pick it from the list.")
		}
		req.ItemID = uint(n)
	} else if itemKey(req.ItemName) == "" || req.LabLocation == "" {
		return req, errors.New("Pick an item, or name a new one and say which lab it lives in.")
	}
	if len(req.ItemName) > 100 {
		return req, errors.New("Item name is too long.")
	}
	if req.ExpectedReturnDate == "" {
		return req, errors.New("Return date is required.")
	}
	due, ok := parseReturnDate(req.ExpectedReturnDate)
	if !ok {
		return req, errors.New("Give the return date as a date, e.g. 2026-03-18.")
	}
	// A far-off date would opt the loan out of reminders and the overdue pause.
	if due.After(time.Now().AddDate(1, 0, 0)) {
		return req, errors.New("Return date can be at most a year away.")
	}

	qty, err := strconv.Atoi(get("quantity_borrowed"))
	if err != nil || qty < 1 {
		return req, errors.New("Quantity must be a whole number of at least 1.")
	}
	req.Quantity = qty

	if req.Purpose == "" {
		req.Purpose = "Not specified"
	}
	return req, nil
}

// userBlock returns why userID may not borrow or book right now, or "".
// Both rules lift on their own once the cause is dealt with.
func userBlock(db *gorm.DB, userID uint, now time.Time) string {
	var loans []Loan
	db.Where("user_id = ? AND status = ?", userID, LoanActive).Find(&loans)
	for _, l := range loans {
		if overdue, days := loanOverdue(l, now); overdue && days >= overdueBlockDays {
			return fmt.Sprintf("%s is %d days overdue. Answer the overdue notice on your account page (still using / returned / lost) to carry on.", l.ItemName, days)
		}
	}
	return bookingBlock(db, userID, now)
}

// anonBorrowLimits caps borrows without an account per client IP, so the open
// form cannot be used to flood the loan list.
var anonBorrowLimits = newLoginLimiter()

// Print files sent per network (no account) or per account, so nobody can
// flood the printers' cards (see main.go). Printer admins are exempt.
var uploadLimits = newLoginLimiter()

// A printer's card holding this many files takes no more from anyone but
// printer admins, until somebody clears it.
const maxFilesOnPrinter = 500

// anonymousBorrower reads and checks the name and phone a borrow without an
// account is made with. The phone is what they return the item with.
func anonymousBorrower(values map[string][]string) (name, phone string, err error) {
	get := func(k string) string {
		if v := values[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	name = strings.TrimSpace(get("borrower_name"))
	if name == "" || len(name) > 100 {
		return "", "", errors.New("Enter your name.")
	}
	if phone = normalizePhone(get("borrower_phone")); len(phone) != 10 {
		return "", "", errors.New("Enter a 10-digit phone number.")
	}
	return name, phone, nil
}

// phoneBlock is userBlock for borrowers without an account: a loan made with
// this phone number that is long overdue pauses borrowing until it is back.
func phoneBlock(db *gorm.DB, phone string, now time.Time) string {
	var loans []Loan
	db.Where("user_id IS NULL AND status = ?", LoanActive).Find(&loans)
	for _, l := range loans {
		if !phonesMatch(l.BorrowerPhone, phone) {
			continue
		}
		if overdue, days := loanOverdue(l, now); overdue && days >= overdueBlockDays {
			return fmt.Sprintf("%s borrowed with this phone number is %d days overdue. Please return it first.", l.ItemName, days)
		}
	}
	return ""
}

// setupInventory fills in the comparison key for items created before it
// existed.
func setupInventory(db *gorm.DB) error {
	if err := db.AutoMigrate(&ItemAlias{}, &LoanHandover{}); err != nil {
		return err
	}
	var items []Item
	if err := db.Where("name_key = '' OR name_key IS NULL").Find(&items).Error; err != nil {
		return err
	}
	for _, it := range items {
		if err := db.Model(&it).Update("name_key", itemKey(it.Name)).Error; err != nil {
			return err
		}
	}

	// Link loans from before the catalogue to an item, creating it from the
	// loan's name, so the catalogue starts with everything people have
	// actually borrowed and availability counts the old loans too.
	var loans []Loan
	if err := db.Where("item_id IS NULL").Order("created_at").Find(&loans).Error; err != nil {
		return err
	}
	ids := map[string]uint{}
	for _, l := range loans {
		key := itemKey(l.ItemName)
		if key == "" {
			continue
		}
		id, ok := ids[key]
		if !ok {
			var item Item
			err := db.Where("name_key = ?", key).First(&item).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				item = Item{Name: strings.TrimSpace(l.ItemName), NameKey: key, HomeLab: l.LabLocation}
				err = db.Transaction(func(tx *gorm.DB) error {
					if err := tx.Create(&item).Error; err != nil {
						return err
					}
					return logItemEvent(tx, item.ID, systemActor, EventCreated, "Added to the catalogue from an old loan", 0)
				})
			}
			if err != nil {
				return err
			}
			id, ids[key] = item.ID, item.ID
		}
		if err := db.Model(&Loan{}).Where("id = ?", l.ID).Update("item_id", id).Error; err != nil {
			return err
		}
	}
	if len(loans) > 0 {
		log.Printf("Linked %d old loans to %d catalogue items", len(loans), len(ids))
	}
	return nil
}

// savePhoto stores an optional borrow photo and returns its file name.
func savePhoto(c *gin.Context, files []*multipart.FileHeader) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	ext, err := validateImageFile(files[0])
	if err != nil {
		return "", fmt.Errorf("Invalid image file: %w", err)
	}
	// The random suffix keeps two uploads in the same second apart.
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", errors.New("Could not store the photo. Please try again.")
	}
	name := fmt.Sprintf("%d-%s%s", time.Now().Unix(), hex.EncodeToString(suffix), ext)
	if err := c.SaveUploadedFile(files[0], "./uploads/"+name); err != nil {
		log.Printf("borrow: saving photo: %v", err)
		return "", errors.New("Could not save the photo. Please try again.")
	}
	return name, nil
}

// errHandoverPhone means the caller did not give the current holder's phone.
var errHandoverPhone = errors.New("handover phone mismatch")

// loanUserError is a refusal meant to be read by the person who asked, so it
// goes back in the response as written. Anything else is logged instead,
// because a database or lock error says nothing useful to them.
type loanUserError string

func (e loanUserError) Error() string { return string(e) }

// checkHandover decides how me may take previous over. Staff who manage the
// inventory move it straight away. A loan from before accounts moves with its
// phone number, the same proof a return asks for. A loan made with an account
// moves only once its holder confirms (direct is false): a phone number is
// not a secret among lab-mates, so it can't prove a hand-over.
func checkHandover(me authUser, phone string, previous Loan) (direct bool, err error) {
	if previous.UserID != nil && *previous.UserID == me.ID {
		return false, loanUserError("This is already yours.")
	}
	if me.can(PermManageInventory) {
		return true, nil
	}
	if previous.UserID == nil {
		if !phonesMatch(phone, previous.BorrowerPhone) {
			return false, errHandoverPhone
		}
		return true, nil
	}
	return false, nil
}

// handoverQuantity is how many of previous are being handed over: all of
// them unless asked otherwise.
func handoverQuantity(asked int, previous Loan) (int, error) {
	if asked == 0 {
		return previous.QuantityBorrowed, nil
	}
	if asked < 1 || asked > previous.QuantityBorrowed {
		return 0, loanUserError(fmt.Sprintf("%s has %d - take between 1 and %d", previous.BorrowerName, previous.QuantityBorrowed, previous.QuantityBorrowed))
	}
	return asked, nil
}

// transferLoan moves qty of previous onto the receiver's account: the
// previous loan keeps the rest (or closes if none are left) and a new loan
// opens for the receiver, due no sooner than handoverDays from now.
func transferLoan(tx *gorm.DB, previous *Loan, to User, qty int) (Loan, error) {
	now := time.Now()
	due := now.AddDate(0, 0, handoverDays).Format("2006-01-02")
	if d, ok := parseReturnDate(previous.ExpectedReturnDate); ok && d.After(now.AddDate(0, 0, handoverDays)) {
		due = previous.ExpectedReturnDate
	}
	if qty >= previous.QuantityBorrowed {
		qty = previous.QuantityBorrowed
		previous.Purpose = strings.TrimSpace(previous.Purpose + " · handed to " + to.Name)
		if err := markReturned(tx, previous); err != nil {
			return Loan{}, err
		}
	} else {
		previous.QuantityBorrowed -= qty
		previous.Purpose = strings.TrimSpace(fmt.Sprintf("%s · %d handed to %s", previous.Purpose, qty, to.Name))
		if err := tx.Model(previous).Updates(map[string]interface{}{"quantity_borrowed": previous.QuantityBorrowed, "purpose": previous.Purpose}).Error; err != nil {
			return Loan{}, err
		}
	}
	uid := to.ID
	mine := Loan{
		ItemID: previous.ItemID, UserID: &uid, BorrowerName: to.Name, BorrowerPhone: to.Phone,
		ItemName: previous.ItemName, LabLocation: previous.LabLocation, QuantityBorrowed: qty,
		ExpectedReturnDate: due, Purpose: "Handed over from " + previous.BorrowerName,
		Status: LoanActive, ApprovalStatus: "approved", AcceptedAt: &now,
	}
	return mine, tx.Create(&mine).Error
}

// countOf is "the Drill" or "2 × Battery".
func countOf(qty int, name string) string {
	if qty == 1 {
		return "the " + name
	}
	return fmt.Sprintf("%d × %s", qty, name)
}

func registerInventoryRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, requireLogin gin.HandlerFunc) {
	api = api.Group("", limitBody(defaultBodyLimit))

	// The catalogue, with who has what right now. Public, like the loans
	// list, in the same shape as /api/catalogue/items: the purchase details,
	// serial numbers and notes only for those who may see them.
	api.GET("/items", func(c *gin.Context) {
		var items []Item
		if err := db.Order("name").Find(&items).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the items. Please try again."})
			return
		}
		c.JSON(200, catalogueViews(db, items, requestViewer(db, sessions, c)))
	})

	user := api.Group("", requireLogin)

	// Borrow, with or without an account (the lab's choice). With one, who is
	// borrowing comes from the account; without one, a name and a 10-digit
	// phone are given, the item is returned with that phone, an overdue loan
	// on that phone pauses further borrowing, and borrows are rate limited
	// per network. Items that need approval need an account.
	api.POST("/borrow", func(c *gin.Context) {
		me, loggedIn := requestUser(db, sessions, c)
		if loggedIn && !me.can(PermBorrowItems) {
			c.JSON(403, gin.H{"error": "Your account is not allowed to borrow equipment."})
			return
		}
		if !loggedIn {
			ip, now := c.ClientIP(), time.Now()
			if anonBorrowLimits.blocked(ip, now) {
				c.JSON(429, gin.H{"error": "Too many borrows from this network. Try again in a few minutes."})
				return
			}
			anonBorrowLimits.fail(ip, now)
		}
		form, err := c.MultipartForm()
		if err != nil {
			if bodyTooLarge(err) {
				c.JSON(413, gin.H{"error": "Upload is too large. Photos can be up to 10MB."})
				return
			}
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		req, err := parseBorrowForm(form.Value)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		borrowerName, borrowerPhone := me.Name, me.Phone
		actor := actorFor(me)
		if loggedIn {
			if reason := userBlock(db, me.ID, time.Now()); reason != "" {
				c.JSON(403, gin.H{"error": reason})
				return
			}
		} else {
			borrowerName, borrowerPhone, err = anonymousBorrower(form.Value)
			if err != nil {
				c.JSON(400, gin.H{"error": err.Error()})
				return
			}
			actor = actorNamed(borrowerName)
			if reason := phoneBlock(db, borrowerPhone, time.Now()); reason != "" {
				c.JSON(403, gin.H{"error": reason})
				return
			}
		}

		// Borrows of one item take turns (locked on its name), so two people
		// can't both take the last one or both add the same new item.
		key := itemKey(req.ItemName)
		if req.ItemID == 0 {
			// A name merged into another item finds that item.
			var alias ItemAlias
			if db.Where("name_key = ?", key).First(&alias).Error == nil {
				req.ItemID = alias.ItemID
			}
		}
		if req.ItemID != 0 {
			var known Item
			if err := db.First(&known, req.ItemID).Error; err != nil {
				c.JSON(404, gin.H{"error": "That item no longer exists."})
				return
			}
			key = known.NameKey
		}
		photo, err := savePhoto(c, form.File["item_photo"])
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}

		var item Item
		var loan Loan
		newItem := false
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(?::int, hashtext(?))", itemLockKey, key).Error; err != nil {
				return err
			}
			// Find the item, or add it to the catalogue: the catalogue is
			// built by the people using it.
			if req.ItemID != 0 {
				if err := tx.First(&item, req.ItemID).Error; err != nil {
					return httpError{404, "That item no longer exists.", nil}
				}
			} else if err := tx.Where("name_key = ?", key).First(&item).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				// Something new to the catalogue could be a gated item
				// under another name ("Hot air station (blue)"), so a
				// staff member looks at it before it goes out: the loan
				// starts as a request, and needs an account to follow up.
				if !loggedIn {
					return httpError{403, req.ItemName + " isn't in the catalogue yet. Log in to ask for it, or pick an item from the list.", nil}
				}
				item = Item{Name: req.ItemName, NameKey: key, HomeLab: req.LabLocation}
				if err := tx.Create(&item).Error; err != nil {
					return err
				}
				if err := logItemEvent(tx, item.ID, actor, EventCreated, "Added to the catalogue while borrowing it", 0); err != nil {
					return err
				}
				newItem = !me.can(PermManageInventory)
			}
			verdict, err := borrowCheck(tx, item, me, loggedIn)
			if err != nil {
				return err
			}
			if verdict.Block != "" {
				return httpError{verdict.Code, verdict.Block, nil}
			}
			if item.Tracked && !req.Accept {
				return httpError{400, item.Name + " is a tracked item: tick that you take responsibility for it.", nil}
			}
			if item.TotalQuantity > 0 && !req.ConfirmOver {
				var out int64
				tx.Model(&Loan{}).Where("item_id = ? AND status IN ?", item.ID, []string{LoanActive, LoanPending}).
					Select("COALESCE(SUM(quantity_borrowed), 0)").Scan(&out)
				if free := int64(item.TotalQuantity) - out; int64(req.Quantity) > free {
					return httpError{409, fmt.Sprintf("The lab should only have %d of %s free. Borrow anyway?", max(free, 0), item.Name), gin.H{"confirm_over": true}}
				}
			}
			lab := item.HomeLab
			if lab == "" {
				lab = req.LabLocation
			}
			status := LoanActive
			if newItem {
				status = LoanPending
			} else if item.NeedsApproval && !me.can(PermAutoApprove) {
				// A request needs someone to follow up on it, which needs
				// an account to notify.
				if !loggedIn {
					return httpError{403, item.Name + " needs approval from a staff member. Log in to request it.", nil}
				}
				status = LoanPending
			}
			iid := item.ID
			var uid *uint
			if loggedIn {
				uid = &me.ID
			}
			loan = Loan{
				ItemID: &iid, UserID: uid, BorrowerName: borrowerName, BorrowerPhone: borrowerPhone,
				ItemName: item.Name, LabLocation: lab, QuantityBorrowed: req.Quantity,
				ExpectedReturnDate: req.ExpectedReturnDate, Purpose: req.Purpose, PhotoFilename: photo,
				Status: status, ApprovalStatus: "approved",
			}
			if req.Accept {
				now := time.Now()
				loan.AcceptedAt = &now
			}
			if err := tx.Create(&loan).Error; err != nil {
				return err
			}
			if status == LoanPending {
				detail := fmt.Sprintf("%s asked to borrow %d, until %s", borrowerName, loan.QuantityBorrowed, loan.ExpectedReturnDate)
				if newItem {
					detail += " (new to the catalogue: check it isn't a duplicate)"
				}
				return logLoanEvent(tx, loan, actor, EventRequested, detail, 0)
			}
			return logLoanEvent(tx, loan, actor, EventBorrowed, fmt.Sprintf("%s borrowed %d, due %s", borrowerName, loan.QuantityBorrowed, loan.ExpectedReturnDate), -loan.QuantityBorrowed)
		})
		if err != nil {
			if photo != "" {
				os.Remove("./uploads/" + photo)
			}
			var he httpError
			if errors.As(err, &he) {
				body := gin.H{"error": he.msg}
				for k, v := range he.extra {
					body[k] = v
				}
				c.JSON(he.code, body)
				return
			}
			log.Printf("borrow: %v", err)
			c.JSON(500, gin.H{"error": "Could not borrow it. Please try again."})
			return
		}
		status := loan.Status
		if status == LoanPending {
			if newItem {
				notify(db, usersWithPerm(db, PermApproveLoans), fmt.Sprintf("%s asked to borrow %s, which is new to the catalogue", borrowerName, item.Name), "/items")
				c.JSON(200, gin.H{"message": item.Name + " is new to the catalogue, so a staff member checks it first. You'll get a notification once they approve it.", "loan_id": loan.ID, "pending": true})
				return
			}
			notify(db, usersWithPerm(db, PermApproveLoans), fmt.Sprintf("%s asked to borrow %s", borrowerName, item.Name), "/items")
			c.JSON(200, gin.H{"message": item.Name + " needs approval - you'll get a notification once a staff member approves it.", "loan_id": loan.ID, "pending": true})
			return
		}
		c.JSON(200, gin.H{"message": "Borrowed! Please return it by the expected date.", "loan_id": loan.ID})
	})

	// Return. Loans made with an account are returned by that account (or an
	// inventory manager); loans from before accounts still use the phone
	// number they were made with.
	api.POST("/return/:id", func(c *gin.Context) {
		var req struct {
			Phone string `json:"phone"`
		}
		c.ShouldBindJSON(&req)
		me, loggedIn := requestUser(db, sessions, c)
		withdrawn := false

		err := db.Transaction(func(tx *gorm.DB) error {
			var loan Loan
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loan, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if loan.UserID != nil {
				if !loggedIn {
					return errReturnLogin
				}
				if *loan.UserID != me.ID && !me.can(PermManageInventory) {
					return errReturnNotYours
				}
				if loan.Status == LoanPending {
					// A request taken back never left the lab: it is
					// withdrawn, not returned, so history stays truthful.
					withdrawn = true
					if err := tx.Model(&loan).Update("status", LoanWithdrawn).Error; err != nil {
						return err
					}
					return logLoanEvent(tx, loan, actorFor(me), EventWithdrawn, me.Name+" withdrew the request", 0)
				}
				if loan.Status != LoanActive {
					return checkReturn(loan, "")
				}
			} else if err := checkReturn(loan, req.Phone); err != nil {
				return err
			}
			if err := markReturned(tx, &loan); err != nil {
				return err
			}
			actor, detail := actorNamed(loan.BorrowerName), loan.BorrowerName+" returned it"
			if loggedIn {
				actor = actorFor(me)
				if !ownedBy(loan.UserID, me.ID) {
					detail = fmt.Sprintf("%s returned it for %s", me.Name, loan.BorrowerName)
				}
			}
			return logLoanEvent(tx, loan, actor, EventReturned, detail, loan.QuantityBorrowed)
		})
		switch {
		case err == nil && withdrawn:
			c.JSON(200, gin.H{"message": "Request withdrawn"})
		case err == nil:
			c.JSON(200, gin.H{"message": "Item marked as returned. Thank you!"})
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(404, gin.H{"error": "Loan not found."})
		case errors.Is(err, errReturnLogin):
			c.JSON(401, gin.H{"error": err.Error()})
		case errors.Is(err, errReturnPhoneMismatch), errors.Is(err, errReturnNotYours):
			c.JSON(403, gin.H{"error": err.Error()})
		case errors.Is(err, errReturnAlreadyDone), errors.Is(err, errReturnNotActive):
			c.JSON(409, gin.H{"error": err.Error()})
		default:
			log.Printf("return %s: %v", c.Param("id"), err)
			c.JSON(500, gin.H{"error": "Could not return it. Please try again."})
		}
	})

	user.GET("/loans/mine", func(c *gin.Context) {
		var loans []Loan
		db.Where("user_id = ? AND (status IN ? OR (status = ? AND returned_at > ?))", currentUser(c).ID,
			[]string{LoanActive, LoanPending, LoanMissing}, LoanReturned, time.Now().AddDate(0, 0, -30)).
			Order("CASE WHEN status = 'returned' THEN 1 ELSE 0 END, expected_return_date").Find(&loans)
		views := toPublicLoans(loans)
		now := time.Now()
		for i := range views {
			views[i].Overdue, views[i].DaysOverdue = loanOverdue(loans[i], now)
		}
		c.JSON(200, views)
	})

	// "I have this now": the gear went from one person to the next without
	// going back to the shelf. Some or all of it moves to the caller.
	//
	// For a loan made with an account the holder has to confirm, so nobody
	// can close a lab-mate's loan and claim the item just by knowing their
	// phone number. Loans from before accounts still move with the phone
	// number they were made with; inventory managers move loans directly.
	user.POST("/loans/:id/handover", requirePerm(PermBorrowItems), func(c *gin.Context) {
		var req struct {
			Accept   bool   `json:"accept"`
			Phone    string `json:"phone"`
			Quantity int    `json:"quantity"` // 0 means all of it
		}
		c.ShouldBindJSON(&req)
		me := currentUser(c)
		if reason := userBlock(db, me.ID, time.Now()); reason != "" {
			c.JSON(403, gin.H{"error": reason})
			return
		}
		var previous, mine Loan
		var direct, alreadyAsked bool
		var qty int
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&previous, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if previous.Status != LoanActive {
				return errReturnNotActive
			}
			var err error
			if direct, err = checkHandover(me, req.Phone, previous); err != nil {
				return err
			}
			if qty, err = handoverQuantity(req.Quantity, previous); err != nil {
				return err
			}
			if previous.ItemID != nil {
				var item Item
				if tx.First(&item, *previous.ItemID).Error == nil {
					// The caller is who would hold it: the same rules as
					// borrowing it (training, status).
					verdict, err := borrowCheck(tx, item, me, true)
					if err != nil {
						return err
					}
					if verdict.Block != "" {
						return loanUserError(verdict.Block)
					}
					if item.NeedsApproval && !me.can(PermAutoApprove) {
						return loanUserError(item.Name + " needs approval. Borrow it instead so a staff member can approve it.")
					}
					if item.Tracked && !req.Accept {
						return loanUserError(item.Name + " is a tracked item: confirm you take responsibility for it.")
					}
				}
			}
			if direct {
				from := previous.BorrowerName
				if mine, err = transferLoan(tx, &previous, me.User, qty); err != nil {
					return err
				}
				return logLoanEvent(tx, mine, actorFor(me), EventHandedOver, fmt.Sprintf("%d handed from %s to %s", qty, from, me.Name), 0)
			}
			// Ask the holder. One open request per person per loan; asking
			// again replaces it without notifying the holder a second time.
			res := tx.Where("loan_id = ? AND to_user_id = ? AND status = ?", previous.ID, me.ID, HandoverPending).Delete(&LoanHandover{})
			if res.Error != nil {
				return res.Error
			}
			alreadyAsked = res.RowsAffected > 0
			return tx.Create(&LoanHandover{LoanID: previous.ID, ToUserID: me.ID, ToName: me.Name, Quantity: qty, Status: HandoverPending}).Error
		})
		if !handoverError(c, err) {
			return
		}
		if !direct && alreadyAsked {
			c.JSON(202, gin.H{"message": fmt.Sprintf("Still waiting for %s to confirm.", previous.BorrowerName), "pending": true})
			return
		}
		if !direct {
			notify(db, []uint{*previous.UserID}, fmt.Sprintf("%s says you handed them %s - confirm it or say it wasn't you", me.Name, countOf(qty, previous.ItemName)), "/account")
			c.JSON(202, gin.H{"message": fmt.Sprintf("Asked %s to confirm. It moves to your account once they do.", previous.BorrowerName), "pending": true})
			return
		}
		if previous.UserID != nil {
			notify(db, []uint{*previous.UserID}, fmt.Sprintf("%s now has %s you borrowed - it's off your account", me.Name, countOf(qty, previous.ItemName)), "/account")
		}
		c.JSON(200, gin.H{"message": "It's on your account now, due " + mine.ExpectedReturnDate})
	})

	// Hand-over requests waiting for the caller to confirm.
	// Inventory managers also get requests the holder has left unanswered for
	// handoverStaleAfter, or cannot answer because their account is no longer
	// active, so a request never waits on someone who has left.
	user.GET("/handovers/mine", func(c *gin.Context) {
		type view struct {
			LoanHandover
			ItemName   string `json:"item_name"`
			Held       int    `json:"held"`        // how many the holder has on that loan
			HolderName string `json:"holder_name"` // set when answering for someone else
		}
		me := currentUser(c)
		out := []view{}
		q := db.Model(&LoanHandover{}).
			Select("loan_handovers.*, loans.item_name, loans.quantity_borrowed AS held, "+
				"CASE WHEN loans.user_id = ? THEN '' ELSE loans.borrower_name END AS holder_name", me.ID).
			Joins("JOIN loans ON loans.id = loan_handovers.loan_id AND loans.deleted_at IS NULL").
			Where("loan_handovers.status = ? AND loans.status = ?", HandoverPending, LoanActive)
		if me.can(PermManageInventory) {
			q = q.Where("loans.user_id = ? OR loan_handovers.created_at < ? OR NOT EXISTS ("+
				"SELECT 1 FROM users WHERE users.id = loans.user_id AND users.status = ? AND users.deleted_at IS NULL)",
				me.ID, time.Now().Add(-handoverStaleAfter), UserActive)
		} else {
			q = q.Where("loans.user_id = ?", me.ID)
		}
		q.Order("loan_handovers.created_at").Scan(&out)
		c.JSON(200, out)
	})

	// The holder (or an inventory manager) answers a hand-over request.
	decideHandover := func(c *gin.Context, confirm bool) {
		me := currentUser(c)
		var request LoanHandover
		var loan, mine Loan
		var receiver User
		err := db.Transaction(func(tx *gorm.DB) error {
			// Lock the loan before the request, the same order as asking
			// for a hand-over, so the two cannot deadlock.
			if err := tx.First(&request, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loan, request.LoanID).Error; err != nil {
				return err
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&request, request.ID).Error; err != nil {
				return err
			}
			if request.Status != HandoverPending {
				return loanUserError("That request was already answered.")
			}
			if !ownedBy(loan.UserID, me.ID) && !me.can(PermManageInventory) {
				return errReturnNotYours
			}
			now := time.Now()
			if !confirm {
				return tx.Model(&request).Updates(map[string]interface{}{"status": HandoverDeclined, "decided_at": now}).Error
			}
			if loan.Status != LoanActive {
				return errReturnNotActive
			}
			if request.Quantity > loan.QuantityBorrowed {
				return loanUserError(fmt.Sprintf("%s asked for %d but only %d are on this loan now", request.ToName, request.Quantity, loan.QuantityBorrowed))
			}
			if err := tx.First(&receiver, request.ToUserID).Error; err != nil || receiver.Status != UserActive {
				return loanUserError(request.ToName + "'s account is no longer active")
			}
			to := loadAuthUser(tx, receiver)
			if !to.can(PermBorrowItems) {
				return loanUserError(request.ToName + " can't borrow items any more.")
			}
			if reason := userBlock(tx, receiver.ID, now); reason != "" {
				return loanUserError(request.ToName + " can't take on loans right now (an overdue loan or missed bookings).")
			}
			// The receiver must be allowed to hold it: training, status.
			if loan.ItemID != nil {
				var item Item
				if tx.First(&item, *loan.ItemID).Error == nil {
					verdict, err := borrowCheck(tx, item, to, true)
					if err != nil {
						return err
					}
					if verdict.Block != "" {
						return loanUserError(fmt.Sprintf("%s can't take it over: %s", request.ToName, verdict.Block))
					}
				}
			}
			from := loan.BorrowerName
			var err error
			if mine, err = transferLoan(tx, &loan, receiver, request.Quantity); err != nil {
				return err
			}
			if err := logLoanEvent(tx, mine, actorFor(me), EventHandedOver, fmt.Sprintf("%d handed from %s to %s", request.Quantity, from, receiver.Name), 0); err != nil {
				return err
			}
			return tx.Model(&request).Updates(map[string]interface{}{"status": HandoverConfirmed, "decided_at": now}).Error
		})
		if !handoverError(c, err) {
			return
		}
		if !confirm {
			notify(db, []uint{request.ToUserID}, fmt.Sprintf("%s says they didn't hand you %s - it stays on their account", loan.BorrowerName, countOf(request.Quantity, loan.ItemName)), "/items")
			c.JSON(200, gin.H{"message": "Got it - it stays on your account"})
			return
		}
		notify(db, []uint{receiver.ID}, fmt.Sprintf("%s confirmed: %s is on your account now, due %s", me.Name, countOf(request.Quantity, loan.ItemName), mine.ExpectedReturnDate), "/account")
		c.JSON(200, gin.H{"message": fmt.Sprintf("Done - %s is on %s's account now", countOf(request.Quantity, loan.ItemName), receiver.Name)})
	}
	user.POST("/handovers/:id/confirm", func(c *gin.Context) { decideHandover(c, true) })
	user.POST("/handovers/:id/decline", func(c *gin.Context) { decideHandover(c, false) })

	// The borrower's answer to an overdue notice.
	user.POST("/loans/:id/overdue-answer", func(c *gin.Context) {
		var req struct {
			Answer string `json:"answer"` // extend, returned, lost
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		me := currentUser(c)
		var loan Loan
		if err := db.Where("user_id = ?", me.ID).First(&loan, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Loan not found."})
			return
		}
		if loan.Status != LoanActive {
			c.JSON(409, gin.H{"error": "That loan is no longer open."})
			return
		}
		var err error
		msg := ""
		switch req.Answer {
		case "extend":
			if overdue, _ := loanOverdue(loan, time.Now()); !overdue {
				c.JSON(400, gin.H{"error": "Only an overdue loan can be extended here."})
				return
			}
			// "Still using it" can't go on forever: after maxSelfExtends an
			// inventory manager has to extend it (or chase it).
			if loan.Extensions >= maxSelfExtends {
				c.JSON(403, gin.H{"error": fmt.Sprintf("You've already extended this %d times. Ask a staff member to extend it, or return it.", maxSelfExtends)})
				return
			}
			// From today, not from the old date, so an old loan does not stay overdue.
			due := time.Now().AddDate(0, 0, 7).Format("2006-01-02")
			upd := db.Model(&Loan{}).Where("id = ? AND extensions = ?", loan.ID, loan.Extensions).Updates(map[string]interface{}{
				"expected_return_date": due, "due_reminder_sent": false, "overdue_reminder_sent": false,
				"overdue_reminder_at": nil, "extensions": loan.Extensions + 1,
			})
			err = upd.Error
			if err == nil && upd.RowsAffected == 0 {
				c.JSON(409, gin.H{"error": "That loan just changed. Reload the page and try again."})
				return
			}
			msg = "Extended to " + due
			if err == nil {
				logOrWarn(logLoanEvent(db, loan, actorFor(me), EventExtended, me.Name+" is still using it: due "+due, 0))
			}
			if loan.Extensions+1 == maxSelfExtends {
				msg += ". That was the last extension you can give yourself - after this, ask a staff member."
				notify(db, usersWithPerm(db, PermManageInventory), fmt.Sprintf("%s has extended %s %d times - any further extension is up to you", me.Name, loan.ItemName, maxSelfExtends), "/admin?tab=history")
			}
		case "returned":
			err = db.Transaction(func(tx *gorm.DB) error {
				// Re-read under lock so a concurrent hand-over is not overwritten.
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loan, loan.ID).Error; err != nil {
					return err
				}
				if loan.Status != LoanActive {
					return errReturnNotActive
				}
				if err := markReturned(tx, &loan); err != nil {
					return err
				}
				return logLoanEvent(tx, loan, actorFor(me), EventReturned, me.Name+" returned it (answering an overdue notice)", loan.QuantityBorrowed)
			})
			msg = "Marked as returned"
		case "lost":
			upd := db.Model(&Loan{}).Where("id = ? AND status = ?", loan.ID, LoanActive).
				Updates(map[string]interface{}{"status": LoanMissing, "approved_by": me.Name + " (reported lost)"})
			err = upd.Error
			if err == nil && upd.RowsAffected == 0 {
				c.JSON(409, gin.H{"error": "That loan is no longer open."})
				return
			}
			msg = "Thanks for saying - it's marked missing"
			if err == nil {
				logOrWarn(logLoanEvent(db, loan, actorFor(me), EventMissing, me.Name+" reported it lost", 0))
			}
			notify(db, usersWithPerm(db, PermManageInventory), fmt.Sprintf("%s reported %s as lost", me.Name, loan.ItemName), "/admin?tab=missing")
		default:
			c.JSON(400, gin.H{"error": "Answer extend, returned or lost."})
			return
		}
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": msg})
	})

	// Anyone can flag a problem with an item (or clear it once fixed).
	user.POST("/items/:id/issue", func(c *gin.Context) {
		var req struct {
			Issue string `json:"issue"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Issue) > 300 {
			c.JSON(400, gin.H{"error": "Describe the problem in under 300 characters."})
			return
		}
		issue := strings.TrimSpace(req.Issue)
		me := currentUser(c)
		by := ""
		if issue != "" {
			by = me.Name
		}
		var item Item
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.First(&item, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if err := tx.Model(&item).Updates(map[string]interface{}{"issue": issue, "issue_reported_by": by}).Error; err != nil {
				return err
			}
			if issue == "" {
				return logItemEvent(tx, item.ID, actorFor(me), EventIssueCleared, me.Name+" cleared the reported problem", 0)
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventIssueReported, issue, 0)
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		}
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	// The custodian's answer to "is this tracked item where the system says?"
	user.POST("/items/:id/verify", func(c *gin.Context) {
		var req struct {
			Answer string `json:"answer"` // yes, no
		}
		c.ShouldBindJSON(&req)
		me := currentUser(c)
		var item Item
		if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		}
		if (item.CustodianID == nil || *item.CustodianID != me.ID) && !me.can(PermManageInventory) {
			c.JSON(403, gin.H{"error": "Only the item's custodian can confirm it."})
			return
		}
		now := time.Now()
		switch req.Answer {
		case "yes":
			db.Model(&item).Updates(map[string]interface{}{"last_verified_at": now, "missing_reported_at": nil})
			logOrWarn(logItemEvent(db, item.ID, actorFor(me), EventVerified, me.Name+" confirmed it is where the system says", 0))
		case "no":
			if missingReportedThisCycle(item, now) {
				c.JSON(200, gin.H{"message": "Already reported - the inventory managers know"})
				return
			}
			db.Model(&item).Update("missing_reported_at", now)
			logOrWarn(logItemEvent(db, item.ID, actorFor(me), EventMissing, me.Name+" could not find it where the system says", 0))
			notify(db, usersWithPerm(db, PermManageInventory), fmt.Sprintf("%s could not find %s where the system says it is", me.Name, item.Name), "/admin?tab=items")
		default:
			c.JSON(400, gin.H{"error": "Answer yes or no."})
			return
		}
		c.JSON(200, gin.H{"message": "Thanks"})
	})

	// Tracked items the caller looks after. Only tracked items get the
	// monthly check, so only they are listed.
	user.GET("/items/custodian", func(c *gin.Context) {
		var items []Item
		db.Where("custodian_id = ? AND tracked = ?", currentUser(c).ID, true).Order("name").Find(&items)
		c.JSON(200, items)
	})

	// --- LOAN APPROVALS (items that need them) ---

	approver := user.Group("", requirePerm(PermApproveLoans))

	approver.GET("/loans/pending", func(c *gin.Context) {
		var loans []Loan
		db.Where("status = ?", LoanPending).Order("created_at").Find(&loans)
		c.JSON(200, toPublicLoans(loans))
	})

	decideLoan := func(c *gin.Context, decision string) {
		var loan Loan
		if err := db.First(&loan, "id = ?", c.Param("id")).Error; err != nil || loan.Status != LoanPending {
			c.JSON(404, gin.H{"error": "No such request."})
			return
		}
		me := currentUser(c)
		if decision == "approve" && ownedBy(loan.UserID, me.ID) {
			c.JSON(403, gin.H{"error": "Someone else has to approve your own request."})
			return
		}
		now := time.Now()
		updates := map[string]interface{}{"status": LoanActive, "approved_by": me.Name, "approved_at": now}
		text := fmt.Sprintf("%s approved your request for %s - go ahead", me.Name, loan.ItemName)
		if decision == "reject" {
			updates = map[string]interface{}{"status": LoanDenied, "approval_status": "denied", "approved_by": me.Name, "denied_at": now}
			text = fmt.Sprintf("%s declined your request for %s", me.Name, loan.ItemName)
		}
		// Still pending? The borrower may have withdrawn it, or another
		// approver got there first.
		errHandled := errors.New("already handled")
		err := db.Transaction(func(tx *gorm.DB) error {
			if decision == "approve" {
				if block, err := approvalBlock(tx, loan); err != nil {
					return err
				} else if block != "" {
					return loanUserError(block)
				}
			}
			upd := tx.Model(&Loan{}).Where("id = ? AND status = ?", loan.ID, LoanPending).Updates(updates)
			if upd.Error != nil {
				return upd.Error
			}
			if upd.RowsAffected == 0 {
				return errHandled
			}
			if decision == "reject" {
				return logLoanEvent(tx, loan, actorFor(me), EventDeclined, fmt.Sprintf("%s declined %s's request", me.Name, loan.BorrowerName), 0)
			}
			return logLoanEvent(tx, loan, actorFor(me), EventApproved, fmt.Sprintf("%s approved %s's request: %d out, due %s", me.Name, loan.BorrowerName, loan.QuantityBorrowed, loan.ExpectedReturnDate), -loan.QuantityBorrowed)
		})
		if errors.Is(err, errHandled) {
			c.JSON(409, gin.H{"error": "That request was already handled or withdrawn."})
			return
		}
		var refused loanUserError
		if errors.As(err, &refused) {
			c.JSON(409, gin.H{"error": string(refused)})
			return
		}
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		if loan.UserID != nil {
			notify(db, []uint{*loan.UserID}, text, "/account")
		}
		c.JSON(200, gin.H{"message": "Done"})
	}
	approver.POST("/loans/:id/approve", func(c *gin.Context) { decideLoan(c, "approve") })
	approver.POST("/loans/:id/reject", func(c *gin.Context) { decideLoan(c, "reject") })

	// --- CATALOGUE UPKEEP (manage_inventory) ---

	manage := api.Group("/admin/items", requireLogin, requirePerm(PermManageInventory))

	manage.PUT("/:id", func(c *gin.Context) {
		var req struct {
			Name          string `json:"name"`
			HomeLab       string `json:"home_lab"`
			TotalQuantity int    `json:"total_quantity"`
			Tracked       bool   `json:"tracked"`
			CustodianID   *uint  `json:"custodian_id"`
			LabOnly       bool   `json:"lab_only"`
			NeedsApproval bool   `json:"needs_approval"`
			Notes         string `json:"notes"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if itemKey(req.Name) == "" || len(req.Name) > 100 || req.TotalQuantity < 0 || len(req.Notes) > 500 {
			c.JSON(400, gin.H{"error": "Give a name, and a quantity of zero (unknown) or more."})
			return
		}
		var item Item
		if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		}
		var clash int64
		if itemKey(req.Name) != item.NameKey { // items already sharing a name can still be edited
			db.Model(&Item{}).Where("name_key = ? AND id <> ?", itemKey(req.Name), item.ID).Count(&clash)
		}
		if clash > 0 {
			c.JSON(409, gin.H{"error": "Another item already has that name. Merge them instead."})
			return
		}
		var alias ItemAlias
		if db.Where("name_key = ?", itemKey(req.Name)).First(&alias).Error == nil {
			if alias.ItemID != item.ID {
				c.JSON(409, gin.H{"error": "That is the old name of an item another one was merged into. Pick another name."})
				return
			}
			// Taking back its own old name: the alias is no longer needed.
			db.Delete(&alias)
		}
		before, edited := item, item // Updates below writes into item
		edited.Name, edited.HomeLab, edited.TotalQuantity = req.Name, strings.TrimSpace(req.HomeLab), req.TotalQuantity
		edited.Tracked, edited.CustodianID, edited.LabOnly = req.Tracked, req.CustodianID, req.LabOnly
		edited.NeedsApproval, edited.Notes = req.NeedsApproval, strings.TrimSpace(req.Notes)
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			err := tx.Model(&item).Updates(map[string]interface{}{
				"name": edited.Name, "name_key": itemKey(edited.Name), "home_lab": edited.HomeLab,
				"total_quantity": edited.TotalQuantity, "tracked": edited.Tracked, "custodian_id": edited.CustodianID,
				"lab_only": edited.LabOnly, "needs_approval": edited.NeedsApproval, "notes": edited.Notes,
			}).Error
			if err != nil {
				return err
			}
			// Loans keep the item's name for history and search.
			if err := tx.Model(&Loan{}).Where("item_id = ?", item.ID).Update("item_name", req.Name).Error; err != nil {
				return err
			}
			if changes := itemChanges(before, edited); changes != "" {
				return logItemEvent(tx, item.ID, actorFor(me), EventEdited, changes, 0)
			}
			return nil
		})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	// Fold a duplicate into another item: its loans move over and it goes.
	manage.POST("/:id/merge", func(c *gin.Context) {
		var req struct {
			IntoID uint `json:"into_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.IntoID == 0 {
			c.JSON(400, gin.H{"error": "Pick an item to merge into."})
			return
		}
		fromID, ok := paramID(c, "id")
		if !ok {
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		}
		if fromID == req.IntoID {
			c.JSON(400, gin.H{"error": "Pick a different item to merge into."})
			return
		}
		me := currentUser(c)
		var from, into Item
		stockAlert := false
		err := db.Transaction(func(tx *gorm.DB) error {
			// Lock both rows (lowest ID first, so two merges can't
			// deadlock): stock changes and borrows wait for the merge.
			var both []Item
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", []uint{fromID, req.IntoID}).Order("id").Find(&both).Error; err != nil {
				return err
			}
			for _, it := range both {
				if it.ID == fromID {
					from = it
				} else {
					into = it
				}
			}
			if from.ID == 0 || into.ID == 0 {
				return gorm.ErrRecordNotFound
			}
			if from.Kind != into.Kind {
				return httpError{400, fmt.Sprintf("%s is %s and %s is %s. Only items of the same kind can be merged.",
					from.Name, kindWords(from.Kind), into.Name, kindWords(into.Kind)), nil}
			}
			// The duplicate's history becomes part of the item it joins.
			if err := tx.Model(&ItemEvent{}).Where("item_id = ?", from.ID).Update("item_id", into.ID).Error; err != nil {
				return err
			}
			if err := logItemEvent(tx, into.ID, actorFor(me), EventMerged, fmt.Sprintf("%s merged %s (%s) into this item", me.Name, from.Name, tagOf(from)), 0); err != nil {
				return err
			}
			// Stock (logged on both items, after the history moved so
			// from's own line stays with it), open stock-take lines and
			// low-stock alerts: stock.go.
			var err error
			if stockAlert, err = mergeConsumableStock(tx, from, into, actorFor(me)); err != nil {
				return err
			}
			if err := carryTrainingRequirement(tx, from, into, actorFor(me)); err != nil {
				return err
			}
			if err := tx.Model(&Loan{}).Where("item_id = ?", from.ID).
				Updates(map[string]interface{}{"item_id": into.ID, "item_name": into.Name}).Error; err != nil {
				return err
			}
			if err := moveMergedRecords(tx, from, into); err != nil {
				return err
			}
			// The merged name, and any names merged into it before, now lead
			// to into - so typing them again doesn't recreate the duplicate.
			if err := tx.Model(&ItemAlias{}).Where("item_id = ?", from.ID).Update("item_id", into.ID).Error; err != nil {
				return err
			}
			if from.NameKey != "" && from.NameKey != into.NameKey {
				if err := tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "name_key"}},
					DoUpdates: clause.Assignments(map[string]interface{}{"item_id": into.ID}),
				}).Create(&ItemAlias{NameKey: from.NameKey, ItemID: into.ID}).Error; err != nil {
					return err
				}
			}
			if updates := mergedSettings(from, into); len(updates) > 0 {
				if err := tx.Model(&Item{}).Where("id = ?", into.ID).Updates(updates).Error; err != nil {
					return err
				}
			}
			return tx.Delete(&Item{}, "id = ?", from.ID).Error
		})
		var he httpError
		switch {
		case errors.As(err, &he):
			c.JSON(he.code, gin.H{"error": he.msg})
			return
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		case err != nil:
			log.Printf("merge %d into %d: %v", fromID, req.IntoID, err)
			c.JSON(500, gin.H{"error": "Could not merge them. Please try again."})
			return
		}
		if stockAlert {
			var merged Item
			if db.First(&merged, "id = ?", into.ID).Error == nil {
				sendStockAlert(db, merged)
			}
		}
		c.JSON(200, gin.H{"message": fmt.Sprintf("Merged %s into %s", from.Name, into.Name)})
	})

	manage.DELETE("/:id", func(c *gin.Context) {
		var open int64
		db.Model(&Loan{}).Where("item_id = ? AND status IN ?", c.Param("id"), []string{LoanActive, LoanPending}).Count(&open)
		if open > 0 {
			c.JSON(409, gin.H{"error": "Someone still has this item. It can be deleted once it's back."})
			return
		}
		var item Item
		if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Item not found."})
			return
		}
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := logItemEvent(tx, item.ID, actorFor(me), EventDeleted, me.Name+" deleted it from the catalogue", 0); err != nil {
				return err
			}
			if err := tx.Where("item_id = ?", item.ID).Delete(&MaintenanceSchedule{}).Error; err != nil {
				return err
			}
			return tx.Delete(&item).Error
		})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not delete it. Please try again."})
			return
		}
		db.Where("item_id = ?", c.Param("id")).Delete(&ItemAlias{})
		c.JSON(200, gin.H{"message": "Deleted"})
	})
}

var (
	errReturnLogin    = errors.New("Log in to return this: it was borrowed with an account.")
	errReturnNotYours = errors.New("Only the person who borrowed this can return it.")
)

// handoverError writes the response for a failed hand-over step and reports
// whether the caller may carry on (err was nil).
func handoverError(c *gin.Context, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(404, gin.H{"error": "Not found. It may have been deleted."})
	case errors.Is(err, errReturnNotActive):
		c.JSON(409, gin.H{"error": "That loan is no longer open."})
	case errors.Is(err, errHandoverPhone):
		c.JSON(403, gin.H{"error": "That phone number does not match the person who has it."})
	case errors.Is(err, errReturnNotYours):
		c.JSON(403, gin.H{"error": "Only the person who has it can answer this."})
	default:
		var userErr loanUserError
		if errors.As(err, &userErr) {
			c.JSON(400, gin.H{"error": string(userErr)})
			return false
		}
		log.Printf("hand-over %s: %v", c.Param("id"), err)
		c.JSON(500, gin.H{"error": "Could not hand the loan over. Please try again."})
	}
	return false
}

// approvalBlock is why a pending loan can't be approved now: the item's
// rules (borrowCheck) checked against the borrower as they are today. ""
// when it can.
func approvalBlock(tx *gorm.DB, loan Loan) (string, error) {
	if loan.ItemID == nil {
		return "", nil
	}
	var item Item
	if err := tx.First(&item, "id = ?", *loan.ItemID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "That item is no longer in the catalogue. Decline the request instead.", nil
		}
		return "", err
	}
	var borrower authUser
	loggedIn := false
	if loan.UserID != nil {
		var u User
		if tx.First(&u, "id = ?", *loan.UserID).Error != nil || u.Status != UserActive {
			return loan.BorrowerName + "'s account is no longer active. Decline the request instead.", nil
		}
		borrower, loggedIn = loadAuthUser(tx, u), true
	}
	verdict, err := borrowCheck(tx, item, borrower, loggedIn)
	if err != nil || verdict.Block == "" {
		return "", err
	}
	return fmt.Sprintf("Can't approve %s's request: %s", loan.BorrowerName, verdict.Block), nil
}

// mergedSettings is what into takes over from a duplicate merged into it:
// rules it lacks, a custodian if it has none, and the counted quantity.
func mergedSettings(from, into Item) map[string]interface{} {
	u := map[string]interface{}{}
	if from.Tracked && !into.Tracked {
		u["tracked"] = true
	}
	if from.CustodianID != nil && into.CustodianID == nil {
		u["custodian_id"] = *from.CustodianID
	}
	if from.NeedsApproval && !into.NeedsApproval {
		u["needs_approval"] = true
	}
	if from.LabOnly && !into.LabOnly {
		u["lab_only"] = true
	}
	if from.TotalQuantity > 0 {
		u["total_quantity"] = into.TotalQuantity + from.TotalQuantity
	}
	if into.HomeLab == "" && from.HomeLab != "" {
		u["home_lab"] = from.HomeLab
	}
	if into.Notes == "" && from.Notes != "" {
		u["notes"] = from.Notes
	}
	// The training rule and stock are carried by carryTrainingRequirement
	// and mergeConsumableStock, which log them. The worse condition wins, so a broken duplicate doesn't make the
	// survivor look fine. Retired isn't carried: the survivor is in use.
	if conditionRank(from.Status) > conditionRank(into.Status) && from.Status != ItemRetired {
		u["status"] = from.Status
	}
	if into.Issue == "" && from.Issue != "" {
		u["issue"], u["issue_reported_by"] = from.Issue, from.IssueReportedBy
	}
	if into.PhotoFilename == "" && from.PhotoFilename != "" {
		u["photo_filename"] = from.PhotoFilename
	}
	if into.LocationID == nil && from.LocationID != nil {
		u["location_id"] = *from.LocationID
	}
	return u
}

// conditionRank orders item statuses from best to worst.
func conditionRank(status string) int {
	switch status {
	case ItemNeedsRepair:
		return 1
	case ItemOutOfService:
		return 2
	case ItemRetired:
		return 3
	}
	return 0
}

// kindWords is "equipment" or "a consumable", for messages.
func kindWords(kind string) string {
	if kind == ItemKindConsumable {
		return "a consumable"
	}
	return "equipment"
}

// moveMergedRecords moves what hangs off a merged item onto the item it
// joins: its asset tag (and old tags) as aliases, so its printed label still
// opens something; its documents; its label record if into has none; and its
// maintenance records and schedules (moveMaintenanceToItem, maintenance.go).
func moveMergedRecords(tx *gorm.DB, from, into Item) error {
	if err := tx.Model(&TagAlias{}).Where("item_id = ?", from.ID).Update("item_id", into.ID).Error; err != nil {
		return err
	}
	if from.AssetTag != nil && *from.AssetTag != "" {
		if err := addTagAlias(tx, *from.AssetTag, into.ID); err != nil {
			return err
		}
	}
	if err := tx.Model(&ItemDocument{}).Where("item_id = ?", from.ID).Update("item_id", into.ID).Error; err != nil {
		return err
	}
	var intoPrinted int64
	if err := tx.Model(&LabelPrint{}).Where("item_id = ?", into.ID).Count(&intoPrinted).Error; err != nil {
		return err
	}
	if intoPrinted == 0 {
		if err := tx.Model(&LabelPrint{}).Where("item_id = ?", from.ID).Update("item_id", into.ID).Error; err != nil {
			return err
		}
	} else if err := tx.Where("item_id = ?", from.ID).Delete(&LabelPrint{}).Error; err != nil {
		return err
	}
	return moveMaintenanceToItem(tx, from.ID, into.ID)
}

// missingReportedThisCycle: the custodian already said "can't find it" since
// the item was last confirmed, within the last month.
func missingReportedThisCycle(item Item, now time.Time) bool {
	r := item.MissingReportedAt
	return r != nil && now.Sub(*r) < verifyEvery && (item.LastVerifiedAt == nil || r.After(*item.LastVerifiedAt))
}

func markReturned(tx *gorm.DB, loan *Loan) error {
	now := time.Now()
	loan.Status = LoanReturned
	loan.ReturnRequested = true
	loan.ReturnApprovalStatus = "approved"
	loan.ReturnRequestedAt = &now
	loan.ReturnedAt = &now
	return tx.Save(loan).Error
}

// runReminders sends the in-app reminders once an hour: loans due tomorrow,
// overdue loans (repeated weekly until answered), and tracked items whose
// custodian has not confirmed them for a month. Once a day it also clears
// out old read notifications.
func runReminders(db *gorm.DB) {
	var lastPrune time.Time
	for {
		now := time.Now()
		sendReminders(db, now)
		if now.Sub(lastPrune) >= 24*time.Hour {
			pruneNotifications(db, now)
			lastPrune = now
		}
		time.Sleep(time.Hour)
	}
}

func sendReminders(db *gorm.DB, now time.Time) {
	var loans []Loan
	db.Where("user_id IS NOT NULL AND status = ?", LoanActive).Find(&loans)
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
	for _, l := range loans {
		if overdue, days := loanOverdue(l, now); overdue {
			switch {
			case !l.OverdueReminderSent:
				notify(db, []uint{*l.UserID}, fmt.Sprintf("%s is overdue. Tell us what happened: still using it, returned, or lost?", l.ItemName), "/account")
			case l.OverdueReminderAt == nil:
				// Reminded before reminders were repeated: start the clock.
			case now.Sub(*l.OverdueReminderAt) >= overdueRepeat:
				notify(db, []uint{*l.UserID}, fmt.Sprintf("%s is still overdue (%d days). Please return it or say what happened.", l.ItemName, days), "/account")
			default:
				continue
			}
			db.Model(&l).Updates(map[string]interface{}{"overdue_reminder_sent": true, "due_reminder_sent": true, "overdue_reminder_at": now})
		} else if !l.DueReminderSent && strings.HasPrefix(l.ExpectedReturnDate, tomorrow) {
			notify(db, []uint{*l.UserID}, fmt.Sprintf("%s is due back tomorrow", l.ItemName), "/account")
			db.Model(&l).Update("due_reminder_sent", true)
		}
	}

	var items []Item
	db.Where("tracked = ? AND custodian_id IS NOT NULL AND (last_verified_at IS NULL OR last_verified_at < ?) AND (verify_asked_at IS NULL OR verify_asked_at < ?)",
		true, now.Add(-verifyEvery), now.Add(-verifyEvery)).Find(&items)
	for _, it := range items {
		notify(db, []uint{*it.CustodianID}, fmt.Sprintf("Monthly check: is %s where the system says it is?", it.Name), "/account")
		db.Model(&it).Update("verify_asked_at", now)
	}
}

// requestUser is the logged-in user if the request carries a valid session,
// for routes that also work without one.
func requestUser(db *gorm.DB, sessions *sessionStore, c *gin.Context) (authUser, bool) {
	u, ok, _ := requestUserErr(db, sessions, c)
	return u, ok
}

// requestUserErr is requestUser that also reports a database failure, so
// authMiddleware can answer "try again" instead of logging the person out.
func requestUserErr(db *gorm.DB, sessions *sessionStore, c *gin.Context) (authUser, bool, error) {
	id, ok, err := sessions.lookupErr(bearerToken(c))
	if err != nil || !ok {
		return authUser{}, false, err
	}
	var u User
	if err := db.First(&u, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return authUser{}, false, nil
		}
		return authUser{}, false, err
	}
	if u.Status != UserActive {
		return authUser{}, false, nil
	}
	return loadAuthUser(db, u), true, nil
}

// tagOf is the item's asset tag, or "no tag".
func tagOf(item Item) string {
	if item.AssetTag == nil || *item.AssetTag == "" {
		return "no tag"
	}
	return *item.AssetTag
}

// itemChanges describes what an edit changed, for the item's history:
// "name: Drill → Cordless drill; total quantity: 1 → 2". Empty if nothing did.
func itemChanges(before, after Item) string {
	var parts []string
	add := func(field string, a, b interface{}) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			parts = append(parts, fmt.Sprintf("%s: %v → %v", field, a, b))
		}
	}
	shown := func(s string) string {
		if s == "" {
			return "(none)"
		}
		return s
	}
	custodian := func(id *uint) string {
		if id == nil {
			return "(none)"
		}
		return fmt.Sprintf("account %d", *id)
	}
	add("name", before.Name, after.Name)
	add("home lab", shown(before.HomeLab), shown(after.HomeLab))
	add("total quantity", before.TotalQuantity, after.TotalQuantity)
	add("tracked", before.Tracked, after.Tracked)
	add("custodian", custodian(before.CustodianID), custodian(after.CustodianID))
	add("lab only", before.LabOnly, after.LabOnly)
	add("needs approval", before.NeedsApproval, after.NeedsApproval)
	if before.Notes != after.Notes {
		parts = append(parts, "notes changed")
	}
	return strings.Join(parts, "; ")
}
