package main

// Training records and the gates they open.
//
// A Training is something people are trained on ("Robot safety"), valid for
// some months or for good. A TrainingRecord says a person completed it on a
// date; it expires with the training's validity and can be revoked. Three
// things can require a training, checked on the server:
//
//   - booking a lab resource (Resource.RequiredTrainingID, bookings.go)
//   - sending a 3D print to a printer (the "print_training_id" setting;
//     starting a print on the printer's own screen is not gated, and printer
//     admins, who start prints from the site, bypass it)
//   - borrowing an item (Item.RequiresTrainingID, inventory.go)
//
// Staff who run the area (its manage permission) and training managers are
// not gated; everyone else is. Borrowers without an account can't borrow a
// training-gated item, and anonymous print senders can't send while printing
// needs a training: there is nobody to check.

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// --- MODELS ---

// Training is a course or induction people complete.
type Training struct {
	gorm.Model
	Name        string `json:"name"`
	Description string `json:"description"`
	// ValidityMonths is how long a completion counts; 0 means it never expires.
	ValidityMonths int    `json:"validity_months" gorm:"not null;default:0"`
	Link           string `json:"link"` // a document or page with the material
}

// TrainingRecord is one person completing a training.
type TrainingRecord struct {
	gorm.Model
	UserID       uint       `json:"user_id" gorm:"index;not null"`
	TrainingID   uint       `json:"training_id" gorm:"index;not null"`
	CompletedOn  time.Time  `json:"completed_on"`
	ExpiresAt    *time.Time `json:"expires_at"` // nil: never
	RecordedByID *uint      `json:"recorded_by_id"`
	RecordedBy   string     `json:"recorded_by"`
	Notes        string     `json:"notes"`
	RevokedAt    *time.Time `json:"revoked_at"`
	RevokedBy    string     `json:"revoked_by"`
	RevokeReason string     `json:"revoke_reason"`
	// ExpiryReminderSent: the "expires in 14 days" notice went out.
	ExpiryReminderSent bool `json:"-" gorm:"not null;default:false"`
}

// TrainingSetting is a small key/value store for training settings that
// are not on another model, such as the training printing needs.
type TrainingSetting struct {
	Key       string `gorm:"primaryKey"`
	Value     string
	UpdatedAt time.Time
}

const settingPrintTraining = "print_training_id"

const (
	trainingExpiringWindow = 30 * 24 * time.Hour // shown as "Expiring soon"
	trainingReminderBefore = 14 * 24 * time.Hour // the user is told this long before
	maxTrainingNotes       = 1000
)

// Statuses, as lib/ui/status.js shows them.
const (
	TrainingCurrent  = "current"
	TrainingExpiring = "expiring"
	TrainingExpired  = "expired"
	TrainingNotDone  = "not_done"
)

// --- RULES ---

// addMonths is t moved by n months, kept in the month it lands in: 31 Aug
// plus 6 months is 28 Feb (or 29), not 3 Mar as time.AddDate would give.
func addMonths(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	h, mi, sec := t.Clock()
	last := time.Date(y, m+time.Month(n)+1, 0, 0, 0, 0, 0, t.Location()).Day()
	return time.Date(y, m+time.Month(n), min(d, last), h, mi, sec, t.Nanosecond(), t.Location())
}

// trainingExpiry is the last day a completion on completed counts. The
// record is valid through the whole of that day (see trainingEnds), so
// "valid until 8 Dec" means 8 Dec is still fine.
func trainingExpiry(t Training, completed time.Time) *time.Time {
	if t.ValidityMonths <= 0 {
		return nil
	}
	e := addMonths(completed, t.ValidityMonths)
	return &e
}

// trainingEnds is the moment a record with this expiry date stops counting:
// midnight at the end of the expiry day, in the lab's timezone.
func trainingEnds(expires time.Time) time.Time {
	return dayStart(expires).AddDate(0, 0, 1)
}

// recordValid: not revoked and not expired at now.
func recordValid(r TrainingRecord, now time.Time) bool {
	return r.RevokedAt == nil && (r.ExpiresAt == nil || now.Before(trainingEnds(*r.ExpiresAt)))
}

// trainingStatus is a person's standing on a training from their best record
// (nil when they have none).
func trainingStatus(r *TrainingRecord, now time.Time) string {
	switch {
	case r == nil || r.RevokedAt != nil:
		return TrainingNotDone
	case r.ExpiresAt == nil:
		return TrainingCurrent
	case !now.Before(trainingEnds(*r.ExpiresAt)):
		return TrainingExpired
	case trainingEnds(*r.ExpiresAt).Sub(now) <= trainingExpiringWindow:
		return TrainingExpiring
	}
	return TrainingCurrent
}

// betterRecord reports whether a beats b as someone's standing on a
// training: not revoked first, then the later expiry (never beats any date),
// then the later completion.
func betterRecord(a, b TrainingRecord) bool {
	if (a.RevokedAt == nil) != (b.RevokedAt == nil) {
		return a.RevokedAt == nil
	}
	if (a.ExpiresAt == nil) != (b.ExpiresAt == nil) {
		return a.ExpiresAt == nil
	}
	if a.ExpiresAt != nil && !a.ExpiresAt.Equal(*b.ExpiresAt) {
		return a.ExpiresAt.After(*b.ExpiresAt)
	}
	return a.CompletedOn.After(b.CompletedOn)
}

type userTraining struct{ UserID, TrainingID uint }

// bestRecords picks each person's best record per training.
func bestRecords(records []TrainingRecord) map[userTraining]TrainingRecord {
	out := map[userTraining]TrainingRecord{}
	for _, r := range records {
		k := userTraining{r.UserID, r.TrainingID}
		if cur, ok := out[k]; !ok || betterRecord(r, cur) {
			out[k] = r
		}
	}
	return out
}

// TrainingRequiredError is returned when someone lacks a training. Its
// message names the training; For words it for the action being refused.
type TrainingRequiredError struct {
	Training  string
	ExpiredOn *time.Time // the last valid day, set when they had it and it lapsed
}

func (e *TrainingRequiredError) Error() string { return e.For("do this") }

// For is the message for an action, e.g. For("book this"):
// "You need the 'Robot safety' training to book this. Ask a staff member."
func (e *TrainingRequiredError) For(action string) string {
	if e.ExpiredOn != nil {
		return fmt.Sprintf("Your '%s' training expired at the end of %s. You need it to %s, so ask a staff member to renew it.",
			e.Training, e.ExpiredOn.Local().Format("2 Jan 2006"), action)
	}
	return fmt.Sprintf("You need the '%s' training to %s. Ask a staff member.", e.Training, action)
}

// trainingMessage is err's message for action: the training wording for a
// missing training, a generic one for anything else.
func trainingMessage(err error, action string) string {
	var tr *TrainingRequiredError
	if errors.As(err, &tr) {
		return tr.For(action)
	}
	return "Could not check your training records. Please try again."
}

// checkTrainingFor returns nil when userID holds trainingID (completed, not
// revoked, not expired), a *TrainingRequiredError when they don't, or a
// database error. A training that has since been deleted requires nothing.
// Callers decide who bypasses it (see trainingGate).
func checkTrainingFor(db *gorm.DB, userID, trainingID uint) error {
	var t Training
	if err := db.First(&t, "id = ?", trainingID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	now := time.Now()
	var records []TrainingRecord
	if err := db.Where("user_id = ? AND training_id = ? AND revoked_at IS NULL", userID, trainingID).Find(&records).Error; err != nil {
		return err
	}
	var lastExpiry *time.Time
	for _, r := range records {
		if recordValid(r, now) {
			return nil
		}
		if r.ExpiresAt != nil && (lastExpiry == nil || r.ExpiresAt.After(*lastExpiry)) {
			e := *r.ExpiresAt
			lastExpiry = &e
		}
	}
	return &TrainingRequiredError{Training: t.Name, ExpiredOn: lastExpiry}
}

// trainingGate applies a training requirement to a logged-in user. Holders
// of manage_training or any of bypass (the area's manage permission) pass.
func trainingGate(db *gorm.DB, me authUser, trainingID *uint, bypass ...string) error {
	if trainingID == nil || *trainingID == 0 {
		return nil
	}
	if me.can(PermManageTraining) {
		return nil
	}
	for _, p := range bypass {
		if me.can(p) {
			return nil
		}
	}
	return checkTrainingFor(db, me.ID, *trainingID)
}

// anonymousTrainingError is the refusal for someone without an account,
// whose training can't be looked up: "" only when the training has been
// deleted (it then requires nothing); a database error is returned.
func anonymousTrainingError(db *gorm.DB, trainingID uint, action string) (string, error) {
	var t Training
	if err := db.First(&t, "id = ?", trainingID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil
		}
		return "", err
	}
	return fmt.Sprintf("You need the '%s' training to %s. Log in so we can check your training record.", t.Name, action), nil
}

// borrowTrainingCheck is the borrow handler's gate: "" to go ahead, or the
// reason to refuse. Inventory managers and training managers bypass it.
func borrowTrainingCheck(db *gorm.DB, me authUser, loggedIn bool, item Item) (string, error) {
	if item.RequiresTrainingID == nil {
		return "", nil
	}
	if !loggedIn {
		return anonymousTrainingError(db, *item.RequiresTrainingID, "borrow "+item.Name)
	}
	err := trainingGate(db, me, item.RequiresTrainingID, PermManageInventory)
	var tr *TrainingRequiredError
	if errors.As(err, &tr) {
		return tr.For("borrow " + item.Name), nil
	}
	return "", err
}

// printTrainingID is the training sending a 3D print needs, or nil for none.
func printTrainingID(db *gorm.DB) (*uint, error) {
	var s TrainingSetting
	err := db.Where("key = ?", settingPrintTraining).Limit(1).Find(&s).Error
	if err != nil {
		return nil, err
	}
	n, perr := strconv.ParseUint(s.Value, 10, 32)
	if s.Key == "" || perr != nil || n == 0 {
		return nil, nil
	}
	id := uint(n)
	return &id, nil
}

// printTrainingCheck gates sending 3D prints: "" to go ahead, or the reason
// to refuse (and its HTTP status). Printer managers and training managers
// bypass it, so in practice it applies only to sending: starting a print
// from the site already needs manage_printers.
func printTrainingCheck(db *gorm.DB, me authUser, loggedIn bool, action string) (int, string) {
	id, err := printTrainingID(db)
	if err != nil {
		log.Printf("print training setting: %v", err)
		return 500, "Could not check your training records. Please try again."
	}
	if id == nil {
		return 0, ""
	}
	if !loggedIn {
		msg, err := anonymousTrainingError(db, *id, action)
		if err != nil {
			log.Printf("print training check: %v", err)
			return 500, "Could not check your training records. Please try again."
		}
		if msg != "" {
			return 403, msg
		}
		return 0, ""
	}
	if err := trainingGate(db, me, id, PermManagePrinters); err != nil {
		var tr *TrainingRequiredError
		if errors.As(err, &tr) {
			return 403, tr.For(action)
		}
		log.Printf("print training check: %v", err)
		return 500, "Could not check your training records. Please try again."
	}
	return 0, ""
}

// --- REMINDERS ---

// sendTrainingReminders tells people once, 14 days ahead, that a training
// is about to expire, unless they have already renewed it. Bookings they
// hold after that day for something that needs the training are counted in
// the notice, and listed for the booking managers.
func sendTrainingReminders(db *gorm.DB, now time.Time) {
	var due []TrainingRecord
	db.Where("revoked_at IS NULL AND expiry_reminder_sent = ? AND expires_at IS NOT NULL AND expires_at >= ? AND expires_at <= ?",
		false, dayStart(now), now.Add(trainingReminderBefore)).Find(&due)
	for _, r := range due {
		var renewed int64
		db.Model(&TrainingRecord{}).Where("user_id = ? AND training_id = ? AND id <> ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)",
			r.UserID, r.TrainingID, r.ID, *r.ExpiresAt).Count(&renewed)
		var t Training
		if renewed == 0 && db.First(&t, "id = ?", r.TrainingID).Error == nil {
			text := fmt.Sprintf("Your '%s' training expires on %s. Ask a staff member to renew it.",
				t.Name, r.ExpiresAt.Local().Format("2 Jan 2006"))
			if after := gatedBookings(db, r.UserID, t.ID, trainingEnds(*r.ExpiresAt)); len(after) > 0 {
				text += fmt.Sprintf(" You have %s after that day that need it.", plural(int64(len(after)), "booking"))
				var u User
				db.Unscoped().First(&u, "id = ?", r.UserID)
				tellBookingManagers(db, fmt.Sprintf("%s's '%s' training expires on %s", u.Name, t.Name, r.ExpiresAt.Local().Format("2 Jan 2006")), after)
			}
			notify(db, []uint{r.UserID}, text, "/training")
		}
		db.Model(&TrainingRecord{}).Where("id = ?", r.ID).Update("expiry_reminder_sent", true)
	}
}

// --- ROUTES ---

// parseDayOrToday reads a "2006-01-02" date in the lab's timezone; "" is today.
func parseDayOrToday(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		y, m, d := time.Now().Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.Local), nil
	}
	return time.ParseInLocation("2006-01-02", s, time.Local)
}

// optionalTraining reads a training id from a request: nil or 0 clears it.
// It must name a training that exists.
func optionalTraining(db *gorm.DB, id *uint) (*uint, *Training, error) {
	if id == nil || *id == 0 {
		return nil, nil, nil
	}
	var t Training
	if err := db.First(&t, "id = ?", *id).Error; err != nil {
		return nil, nil, errors.New("That training doesn't exist")
	}
	v := t.ID
	return &v, &t, nil
}

type trainingRequest struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	ValidityMonths int    `json:"validity_months"`
	Link           string `json:"link"`
}

func (r *trainingRequest) validate() error {
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	r.Link = strings.TrimSpace(r.Link)
	switch {
	case r.Name == "" || len(r.Name) > 100:
		return errors.New("Give the training a name of up to 100 characters")
	case len(r.Description) > 2000:
		return errors.New("Keep the description under 2000 characters")
	case r.ValidityMonths < 0 || r.ValidityMonths > 120:
		return errors.New("Validity is 0 (never expires) to 120 months")
	case len(r.Link) > 500:
		return errors.New("The link is too long")
	case r.Link != "" && !strings.HasPrefix(r.Link, "https://") && !strings.HasPrefix(r.Link, "http://") && !strings.HasPrefix(r.Link, "/"):
		return errors.New("The link must start with https:// (or be a page on this site, starting with /)")
	case strings.HasPrefix(r.Link, "//"):
		return errors.New("The link must start with https:// (or be a page on this site, starting with /)")
	}
	return nil
}

// recordView is a record with the names the pages show.
type recordView struct {
	TrainingRecord
	UserName     string `json:"user_name"`
	UserEmail    string `json:"user_email"`
	TrainingName string `json:"training_name"`
	Status       string `json:"status"`
}

func registerTrainingRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	api = api.Group("", limitBody(defaultBodyLimit), requireLogin)
	manage := api.Group("", requirePerm(PermManageTraining))

	// Every training, for pickers.
	api.GET("/trainings", func(c *gin.Context) {
		var list []Training
		if err := db.Order("name").Find(&list).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the trainings. Please try again."})
			return
		}
		c.JSON(200, list)
	})

	// The caller's standing on every training, and what each one unlocks.
	api.GET("/training/mine", func(c *gin.Context) {
		me := currentUser(c)
		now := time.Now()
		var list []Training
		var records []TrainingRecord
		if db.Order("name").Find(&list).Error != nil ||
			db.Where("user_id = ?", me.ID).Order("completed_on DESC").Find(&records).Error != nil {
			c.JSON(500, gin.H{"error": "Could not load your training. Please try again."})
			return
		}
		unlocks := trainingUnlocks(db)
		best := bestRecords(records)
		out := make([]gin.H, 0, len(list))
		for _, t := range list {
			var rec *TrainingRecord
			if r, ok := best[userTraining{me.ID, t.ID}]; ok {
				rec = &r
			}
			out = append(out, gin.H{"training": t, "record": rec, "status": trainingStatus(rec, now),
				"unlocks": append([]string{}, unlocks[t.ID]...)})
		}
		// Revoked records stay readable in the history.
		c.JSON(200, gin.H{"trainings": out, "history": records})
	})

	manage.POST("/trainings", func(c *gin.Context) {
		var req trainingRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if err := req.validate(); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		var taken int64
		db.Model(&Training{}).Where("LOWER(name) = LOWER(?)", req.Name).Count(&taken)
		if taken > 0 {
			c.JSON(409, gin.H{"error": "There is already a training with that name."})
			return
		}
		t := Training{Name: req.Name, Description: req.Description, ValidityMonths: req.ValidityMonths, Link: req.Link}
		if err := db.Create(&t).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Training added", "training": t})
	})

	// Editing the validity changes the expiry of records added from now on;
	// existing records keep the date they were given.
	manage.PUT("/trainings/:id", func(c *gin.Context) {
		var t Training
		if err := db.First(&t, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Training not found"})
			return
		}
		var req trainingRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if err := req.validate(); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		var taken int64
		db.Model(&Training{}).Where("LOWER(name) = LOWER(?) AND id <> ?", req.Name, t.ID).Count(&taken)
		if taken > 0 {
			c.JSON(409, gin.H{"error": "There is already a training with that name."})
			return
		}
		t.Name, t.Description, t.ValidityMonths, t.Link = req.Name, req.Description, req.ValidityMonths, req.Link
		if err := db.Save(&t).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved", "training": t})
	})

	// Deleting a training lifts every requirement for it; its records stay.
	manage.DELETE("/trainings/:id", func(c *gin.Context) {
		me := currentUser(c)
		var t Training
		if err := db.First(&t, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Training not found"})
			return
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			var items []Item
			if err := tx.Where("requires_training_id = ?", t.ID).Find(&items).Error; err != nil {
				return err
			}
			for _, it := range items {
				if err := tx.Model(&Item{}).Where("id = ?", it.ID).Update("requires_training_id", nil).Error; err != nil {
					return err
				}
				if err := logItemEvent(tx, it.ID, actorFor(me), EventEdited, fmt.Sprintf("No longer needs the '%s' training (the training was deleted)", t.Name), 0); err != nil {
					return err
				}
			}
			if err := tx.Model(&Resource{}).Where("required_training_id = ?", t.ID).Update("required_training_id", nil).Error; err != nil {
				return err
			}
			if err := tx.Where("key = ? AND value = ?", settingPrintTraining, strconv.Itoa(int(t.ID))).Delete(&TrainingSetting{}).Error; err != nil {
				return err
			}
			return tx.Delete(&t).Error
		})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not delete. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Training deleted"})
	})

	// Active accounts, to record completions for.
	manage.GET("/training/users", func(c *gin.Context) {
		var people []struct {
			ID    uint   `json:"id"`
			Name  string `json:"name"`
			Email string `json:"email"`
			Group string `json:"group"`
		}
		db.Table("users").Select("users.id, users.name, users.email, groups.name AS \"group\"").
			Joins("LEFT JOIN groups ON groups.id = users.group_id").
			Where("users.status = ? AND users.deleted_at IS NULL", UserActive).Order("users.name").Scan(&people)
		c.JSON(200, people)
	})

	// Records, newest first, with each person's standing. ?training=<id>
	// narrows to one training; ?all=1 includes superseded and revoked ones.
	manage.GET("/training/records", func(c *gin.Context) {
		views, err := trainingRecordViews(db, c.Query("training"), c.Query("all") == "1")
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the records. Please try again."})
			return
		}
		c.JSON(200, views)
	})

	// Record that several people completed a training on one date.
	manage.POST("/training/records", func(c *gin.Context) {
		var req struct {
			TrainingID  uint   `json:"training_id"`
			UserIDs     []uint `json:"user_ids"`
			CompletedOn string `json:"completed_on"`
			Notes       string `json:"notes"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if len(req.UserIDs) == 0 || len(req.UserIDs) > 500 {
			c.JSON(400, gin.H{"error": "Pick who completed the training."})
			return
		}
		var t Training
		if err := db.First(&t, "id = ?", req.TrainingID).Error; err != nil {
			c.JSON(404, gin.H{"error": "Training not found"})
			return
		}
		completed, err := parseDayOrToday(req.CompletedOn)
		if err != nil || completed.After(time.Now()) {
			c.JSON(400, gin.H{"error": "Give the date it was completed, today or earlier."})
			return
		}
		notes := strings.TrimSpace(req.Notes)
		if len(notes) > maxTrainingNotes {
			c.JSON(400, gin.H{"error": "Keep the notes under 1000 characters."})
			return
		}
		var users []User
		db.Where("id IN ? AND status = ?", req.UserIDs, UserActive).Find(&users)
		if len(users) != len(uniqueUints(req.UserIDs)) {
			c.JSON(400, gin.H{"error": "Some of those people don't have an active account."})
			return
		}
		me := currentUser(c)
		by := me.ID
		expires := trainingExpiry(t, completed)
		err = db.Transaction(func(tx *gorm.DB) error {
			for _, u := range users {
				r := TrainingRecord{UserID: u.ID, TrainingID: t.ID, CompletedOn: completed, ExpiresAt: expires,
					RecordedByID: &by, RecordedBy: me.Name, Notes: notes}
				if err := tx.Create(&r).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		ids := make([]uint, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.ID)
		}
		until := ""
		if expires != nil {
			until = " It's valid until " + expires.Local().Format("2 Jan 2006") + "."
		}
		notify(db, ids, fmt.Sprintf("Your '%s' training has been recorded.%s", t.Name, until), "/training")
		c.JSON(200, gin.H{"message": fmt.Sprintf("Recorded for %s", plural(int64(len(users)), "person")), "count": len(users)})
	})

	// Revoking takes the training away from the person: every record they
	// hold for it is revoked, not just this one, so another record can't keep
	// them trained. Their upcoming bookings that need it are listed for the
	// booking managers and in the reply.
	manage.POST("/training/records/:id/revoke", func(c *gin.Context) {
		var req struct {
			Reason string `json:"reason"`
		}
		c.ShouldBindJSON(&req)
		reason := strings.TrimSpace(req.Reason)
		if len(reason) > 300 {
			c.JSON(400, gin.H{"error": "Keep the reason under 300 characters."})
			return
		}
		var r TrainingRecord
		if err := db.First(&r, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Record not found"})
			return
		}
		if r.RevokedAt != nil {
			c.JSON(400, gin.H{"error": "That record is already revoked."})
			return
		}
		now := time.Now()
		me := currentUser(c)
		res := db.Model(&TrainingRecord{}).Where("user_id = ? AND training_id = ? AND revoked_at IS NULL", r.UserID, r.TrainingID).
			Updates(map[string]interface{}{"revoked_at": now, "revoked_by": me.Name, "revoke_reason": reason})
		if res.Error != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		var t Training
		affected := []gin.H{}
		if db.Unscoped().First(&t, "id = ?", r.TrainingID).Error == nil {
			text := fmt.Sprintf("Your '%s' training was revoked by %s.", t.Name, me.Name)
			if reason != "" {
				text += " Reason: " + reason
			}
			bookings := gatedBookings(db, r.UserID, t.ID, now)
			if len(bookings) > 0 {
				text += fmt.Sprintf(" You have %s that need it. A staff member will be in touch.", plural(int64(len(bookings)), "upcoming booking"))
				var u User
				db.Unscoped().First(&u, "id = ?", r.UserID)
				tellBookingManagers(db, fmt.Sprintf("%s's '%s' training was revoked", u.Name, t.Name), bookings)
			}
			notify(db, []uint{r.UserID}, text, "/training")
			for _, b := range bookings {
				affected = append(affected, gin.H{"id": b.ID, "resource_id": b.ResourceID, "start_time": b.StartTime, "status": b.Status})
			}
		}
		msg := "Training revoked"
		if len(affected) > 0 {
			msg = fmt.Sprintf("Training revoked. They have %s that need it; the booking managers have been told.", plural(int64(len(affected)), "upcoming booking"))
		}
		c.JSON(200, gin.H{"message": msg, "revoked": res.RowsAffected, "affected_bookings": affected})
	})

	manage.GET("/training/export.csv", func(c *gin.Context) {
		views, err := trainingRecordViews(db, c.Query("training"), true)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the records. Please try again."})
			return
		}
		c.Header("Content-Type", "text/csv")
		c.Header("Content-Disposition", "attachment; filename=training_records.csv")
		w := newSafeCSVWriter(c.Writer)
		defer w.Flush()
		w.Write([]string{"Person", "Email", "Training", "Completed", "Expires", "Status", "Recorded by", "Notes", "Revoked", "Revoked by", "Revoke reason"})
		day := func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.Local().Format("2006-01-02")
		}
		for _, v := range views {
			completed := v.CompletedOn
			status := v.Status
			if v.RevokedAt != nil {
				status = "revoked"
			}
			w.Write([]string{v.UserName, v.UserEmail, v.TrainingName, day(&completed), day(v.ExpiresAt), status,
				v.RecordedBy, v.Notes, day(v.RevokedAt), v.RevokedBy, v.RevokeReason})
		}
	})

	// What needs which training: the lab resources, printing, and items.
	manage.GET("/training/requirements", func(c *gin.Context) {
		var resources []Resource
		db.Order("lab, name").Find(&resources)
		res := make([]gin.H, 0, len(resources))
		for _, r := range resources {
			res = append(res, gin.H{"id": r.ID, "name": r.Name, "lab": r.Lab, "active": r.Active, "required_training_id": r.RequiredTrainingID})
		}
		var items []struct {
			ID                 uint    `json:"id"`
			Name               string  `json:"name"`
			AssetTag           *string `json:"asset_tag"`
			RequiresTrainingID *uint   `json:"requires_training_id"`
		}
		db.Model(&Item{}).Where("requires_training_id IS NOT NULL").Order("name").Scan(&items)
		printing, err := printTrainingID(db)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the settings. Please try again."})
			return
		}
		c.JSON(200, gin.H{"resources": res, "items": items, "print_training_id": printing})
	})

	manage.PUT("/training/requirements/resources/:id", func(c *gin.Context) {
		var req struct {
			TrainingID *uint `json:"training_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		var r Resource
		if err := db.First(&r, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "No such lab or robot"})
			return
		}
		id, _, err := optionalTraining(db, req.TrainingID)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		if err := db.Model(&Resource{}).Where("id = ?", r.ID).Update("required_training_id", id).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	manage.PUT("/training/requirements/printing", func(c *gin.Context) {
		var req struct {
			TrainingID *uint `json:"training_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		id, _, err := optionalTraining(db, req.TrainingID)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		if id == nil {
			err = db.Where("key = ?", settingPrintTraining).Delete(&TrainingSetting{}).Error
		} else {
			err = db.Clauses(clause.OnConflict{UpdateAll: true}).
				Create(&TrainingSetting{Key: settingPrintTraining, Value: strconv.Itoa(int(*id))}).Error
		}
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	// The training an item needs to be borrowed. Training managers and
	// inventory managers may set it; the change goes in the item's history.
	api.PUT("/training/requirements/items/:id", requireAnyPerm(PermManageTraining, PermManageInventory), func(c *gin.Context) {
		var req struct {
			TrainingID *uint `json:"training_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		id, t, err := optionalTraining(db, req.TrainingID)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		me := currentUser(c)
		var item Item
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.First(&item, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if sameUintPtr(item.RequiresTrainingID, id) {
				return nil
			}
			if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("requires_training_id", id).Error; err != nil {
				return err
			}
			detail := "No longer needs a training to borrow"
			if t != nil {
				detail = fmt.Sprintf("Needs the '%s' training to borrow", t.Name)
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventEdited, detail, 0)
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Item not found"})
			return
		}
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved", "requires_training_id": id})
	})
}

// trainingRecordViews lists records with names and status. Without all, only
// each person's best record per training is kept (their standing).
func trainingRecordViews(db *gorm.DB, trainingFilter string, all bool) ([]recordView, error) {
	q := db.Order("completed_on DESC, id DESC")
	if trainingFilter != "" {
		id, err := strconv.ParseUint(trainingFilter, 10, 32)
		if err != nil {
			return []recordView{}, nil
		}
		q = q.Where("training_id = ?", id)
	}
	var records []TrainingRecord
	if err := q.Find(&records).Error; err != nil {
		return nil, err
	}
	if !all {
		best := bestRecords(records)
		kept := records[:0]
		for _, r := range records {
			if b := best[userTraining{r.UserID, r.TrainingID}]; b.ID == r.ID && r.RevokedAt == nil {
				kept = append(kept, r)
			}
		}
		records = kept
	}
	var users []User
	var trainings []Training
	if err := db.Unscoped().Find(&users).Error; err != nil {
		return nil, err
	}
	if err := db.Unscoped().Find(&trainings).Error; err != nil {
		return nil, err
	}
	userByID := map[uint]User{}
	for _, u := range users {
		userByID[u.ID] = u
	}
	tByID := map[uint]Training{}
	for _, t := range trainings {
		tByID[t.ID] = t
	}
	now := time.Now()
	out := make([]recordView, 0, len(records))
	for _, r := range records {
		rec := r
		out = append(out, recordView{TrainingRecord: r, UserName: userByID[r.UserID].Name, UserEmail: userByID[r.UserID].Email,
			TrainingName: tByID[r.TrainingID].Name, Status: trainingStatus(&rec, now)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TrainingName != out[j].TrainingName {
			return out[i].TrainingName < out[j].TrainingName
		}
		return strings.ToLower(out[i].UserName) < strings.ToLower(out[j].UserName)
	})
	return out, nil
}

// trainingUnlocks names what each training is needed for.
func trainingUnlocks(db *gorm.DB) map[uint][]string {
	out := map[uint][]string{}
	var resources []Resource
	db.Where("required_training_id IS NOT NULL AND active = ?", true).Order("name").Find(&resources)
	for _, r := range resources {
		what := "Booking " + r.Name
		if r.Lab == LabMocap {
			what = "Booking the MoCap Lab"
		}
		out[*r.RequiredTrainingID] = append(out[*r.RequiredTrainingID], what)
	}
	if id, err := printTrainingID(db); err == nil && id != nil {
		out[*id] = append(out[*id], "Sending 3D prints")
	}
	var items []Item
	db.Where("requires_training_id IS NOT NULL").Order("name").Find(&items)
	for _, it := range items {
		out[*it.RequiresTrainingID] = append(out[*it.RequiresTrainingID], "Borrowing "+it.Name)
	}
	return out
}

// carryTrainingRequirement keeps a training requirement when from is merged
// into into: if into needs no training and from did, into now needs from's
// (logged on into). Run it in the merge's transaction.
func carryTrainingRequirement(tx *gorm.DB, from, into Item, actor eventActor) error {
	if from.RequiresTrainingID == nil || into.RequiresTrainingID != nil || from.ID == into.ID {
		return nil
	}
	var t Training
	if err := tx.First(&t, "id = ?", *from.RequiresTrainingID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if err := tx.Model(&Item{}).Where("id = ?", into.ID).Update("requires_training_id", t.ID).Error; err != nil {
		return err
	}
	return logItemEvent(tx, into.ID, actor, EventEdited, fmt.Sprintf("Needs the '%s' training to borrow (from %s, merged into it)", t.Name, from.Name), 0)
}

// gatedBookings are userID's bookings starting after from, approved or still
// waiting, of resources that need trainingID.
func gatedBookings(db *gorm.DB, userID, trainingID uint, from time.Time) []Booking {
	var out []Booking
	db.Joins("JOIN resources ON resources.id = bookings.resource_id AND resources.deleted_at IS NULL").
		Where("bookings.user_id = ? AND resources.required_training_id = ? AND bookings.start_time > ? AND bookings.status IN ?",
			userID, trainingID, from, []string{BookingApproved, BookingPending}).
		Order("bookings.start_time").Find(&out)
	return out
}

// tellBookingManagers lists bookings that need a staff member's attention
// after what happened ("Asha's 'Robot safety' training was revoked").
func tellBookingManagers(db *gorm.DB, what string, bookings []Booking) {
	if len(bookings) == 0 {
		return
	}
	names := map[uint]string{}
	parts := make([]string, 0, len(bookings))
	for _, b := range bookings {
		if _, ok := names[b.ResourceID]; !ok {
			var res Resource
			db.Unscoped().First(&res, "id = ?", b.ResourceID)
			names[b.ResourceID] = res.Name
		}
		parts = append(parts, fmt.Sprintf("%s on %s", names[b.ResourceID], b.StartTime.Local().Format("Mon 2 Jan 15:04")))
	}
	notify(db, usersWithPerm(db, PermManageBookings),
		fmt.Sprintf("%s. These bookings need it: %s.", what, strings.Join(parts, "; ")), "/admin")
}

func uniqueUints(ids []uint) []uint {
	seen := map[uint]bool{}
	out := []uint{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func sameUintPtr(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
