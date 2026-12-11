package main

// Who's In: people with sign_presence sign in to a lab when they arrive and
// out when they leave, so anyone can see who is around and staff know who is
// in the building after hours.
//
//   - One open session per person (a partial unique index enforces it);
//     signing in to another lab signs them out of the first.
//   - A background loop signs out anyone who forgot, after
//     PRESENCE_MAX_HOURS (default 14) or at PRESENCE_SIGN_OUT_AT ("23:59",
//     off by default; not for sessions started after hours, which only get
//     the maximum stay), and marks the session as automatic.
//   - Signing in during PRESENCE_AFTER_HOURS (default 22:00-07:00) is
//     flagged and needs a buddy's name or an "I'm working alone".
//   - Who is in, and how many, is shown only to logged-in people; logged-out
//     visitors get the lab names and a "log in to see who's in". Buddies,
//     emergency contacts and history are for staff.
//   - One person signs in at most maxSignInsPerHour times an hour.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// --- LABS ---

// defaultLabs are the labs people work in, used until the inventory's
// locations name them (top-level Locations of kind lab). They match the lab
// names on loans and items.
var defaultLabs = []string{"Main Lab", "Mech Lab", "MoCap Lab", "Control Lab"}

// knownLabs is the one list of lab names: defaultLabs, then any other
// top-level lab locations by name. Adding a location never takes a lab
// away (names compare without regard to case).
func knownLabs(db *gorm.DB) []string {
	var names []string
	db.Model(&Location{}).Where("kind = ? AND parent_id IS NULL", LocationLab).Order("name").Pluck("name", &names)
	out := append([]string{}, defaultLabs...)
	seen := map[string]bool{}
	for _, l := range out {
		seen[strings.ToLower(l)] = true
	}
	for _, n := range names {
		if !seen[strings.ToLower(n)] {
			seen[strings.ToLower(n)] = true
			out = append(out, n)
		}
	}
	return out
}

func isKnownLab(db *gorm.DB, name string) bool {
	for _, l := range knownLabs(db) {
		if l == name {
			return true
		}
	}
	return false
}

// --- MODELS ---

type PresenceSession struct {
	ID           uint       `json:"id"`
	UserID       uint       `json:"user_id" gorm:"index;not null"`
	UserName     string     `json:"user_name"`
	Lab          string     `json:"lab" gorm:"index"`
	SignedInAt   time.Time  `json:"signed_in_at" gorm:"index"`
	SignedOutAt  *time.Time `json:"signed_out_at" gorm:"index"`
	Auto         bool       `json:"auto"`          // signed out by the system
	SignedOutBy  string     `json:"signed_out_by"` // a staff member who signed them out, if not themselves
	AfterHours   bool       `json:"after_hours" gorm:"index"`
	BuddyName    string     `json:"buddy_name"`
	WorkingAlone bool       `json:"working_alone"`
}

// EmergencyContact is someone to call, listed on the Who's In page.
type EmergencyContact struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Phone     string `json:"phone"`
	SortOrder int    `json:"sort_order"`
}

// UserEmergencyContact is a person's own contact in case something happens
// to them in the lab. Only staff see it.
type UserEmergencyContact struct {
	UserID    uint      `json:"user_id" gorm:"primaryKey;autoIncrement:false"`
	Name      string    `json:"name"`
	Relation  string    `json:"relation"`
	Phone     string    `json:"phone"`
	UpdatedAt time.Time `json:"updated_at"`
}

func setupPresence(db *gorm.DB) error {
	if err := db.AutoMigrate(&PresenceSession{}, &EmergencyContact{}, &UserEmergencyContact{}); err != nil {
		return err
	}
	return db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_presence_one_open ON presence_sessions (user_id) WHERE signed_out_at IS NULL").Error
}

// setupLabPeople creates the tables for purchase requests, announcements
// and Who's In.
func setupLabPeople(db *gorm.DB) error {
	for _, f := range []func(*gorm.DB) error{setupPurchases, setupAnnouncements, setupPresence} {
		if err := f(db); err != nil {
			return err
		}
	}
	return nil
}

// registerLabPeopleRoutes adds the purchase request, announcement and
// Who's In routes.
func registerLabPeopleRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, requireLogin gin.HandlerFunc) {
	registerPurchaseRoutes(api, db, requireLogin)
	registerAnnouncementRoutes(api, db, requireLogin)
	registerPresenceRoutes(api, db, sessions, requireLogin)
}

// runLabPeopleLoop sends announcements that have just started, drains the
// email outbox and signs out people who forgot, once a minute. The mailer is
// read from the environment once, at start.
func runLabPeopleLoop(db *gorm.DB) {
	cfg := presenceConfigFromEnv()
	mail := siteMailer()
	for {
		now := time.Now()
		deliverAnnouncements(db, mail, now)
		autoSignOut(db, cfg, now)
		kickOutbox(db, mail) // in the background; a long batch never holds up sign-outs
		time.Sleep(time.Minute)
	}
}

// --- SETTINGS ---

type presenceConfig struct {
	maxStay    time.Duration
	signOutAt  int // minutes after midnight; -1 = off
	afterStart int // minutes after midnight
	afterEnd   int
}

// parseClock reads "HH:MM" as minutes after midnight.
func parseClock(s string) (int, bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func presenceConfigFromEnv() presenceConfig {
	cfg := presenceConfig{maxStay: 14 * time.Hour, signOutAt: -1, afterStart: 22 * 60, afterEnd: 7 * 60}
	if v := os.Getenv("PRESENCE_MAX_HOURS"); v != "" {
		if h, err := strconv.ParseFloat(v, 64); err == nil && h > 0 && h <= 72 {
			cfg.maxStay = time.Duration(h * float64(time.Hour))
		} else {
			log.Printf("PRESENCE_MAX_HOURS %q is not a number of hours (up to 72); using 14", v)
		}
	}
	if v := os.Getenv("PRESENCE_SIGN_OUT_AT"); v != "" {
		if m, ok := parseClock(v); ok {
			cfg.signOutAt = m
		} else {
			log.Printf("PRESENCE_SIGN_OUT_AT %q is not a time like 23:59; ignoring it", v)
		}
	}
	if v := os.Getenv("PRESENCE_AFTER_HOURS"); v != "" {
		from, to, found := strings.Cut(v, "-")
		a, ok1 := parseClock(from)
		b, ok2 := parseClock(to)
		if found && ok1 && ok2 {
			cfg.afterStart, cfg.afterEnd = a, b
		} else {
			log.Printf("PRESENCE_AFTER_HOURS %q is not like 22:00-07:00; using 22:00-07:00", v)
		}
	}
	return cfg
}

// afterHours says whether t falls in the after-hours window, which may run
// past midnight.
func (cfg presenceConfig) afterHours(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	if cfg.afterStart == cfg.afterEnd {
		return false
	}
	if cfg.afterStart < cfg.afterEnd {
		return m >= cfg.afterStart && m < cfg.afterEnd
	}
	return m >= cfg.afterStart || m < cfg.afterEnd
}

// signOutDeadline is when a session that began at in is ended
// automatically: after the maximum stay, or at the fixed sign-out time if
// that comes first. A session started after hours only gets the maximum
// stay, so someone who signs in at 22:30 isn't signed out at 23:59.
func (cfg presenceConfig) signOutDeadline(in time.Time) time.Time {
	d := in.Add(cfg.maxStay)
	if cfg.signOutAt >= 0 && !cfg.afterHours(in) {
		day := time.Date(in.Year(), in.Month(), in.Day(), 0, 0, 0, 0, in.Location())
		cut := day.Add(time.Duration(cfg.signOutAt) * time.Minute)
		if !cut.After(in) {
			cut = cut.AddDate(0, 0, 1)
		}
		if cut.Before(d) {
			d = cut
		}
	}
	return d
}

// autoSignOut ends every open session past its deadline, as of the
// deadline, and tells the person.
func autoSignOut(db *gorm.DB, cfg presenceConfig, now time.Time) int {
	var open []PresenceSession
	db.Where("signed_out_at IS NULL").Find(&open)
	n := 0
	for _, s := range open {
		end := cfg.signOutDeadline(s.SignedInAt)
		if now.Before(end) {
			continue
		}
		res := db.Model(&PresenceSession{}).Where("id = ? AND signed_out_at IS NULL", s.ID).
			Updates(map[string]interface{}{"signed_out_at": end, "auto": true})
		if res.Error != nil || res.RowsAffected == 0 {
			continue
		}
		n++
		notify(db, []uint{s.UserID}, fmt.Sprintf("You were signed out of %s automatically at %s. Remember to sign out when you leave.",
			s.Lab, end.Format("15:04 on 2 Jan")), "/presence")
	}
	return n
}

// --- SIGNING IN AND OUT ---

var (
	errNeedBuddy   = errors.New("It's after hours. Name who is with you, or confirm you are working alone.")
	errUnknownLab  = errors.New("Pick a lab from the list.")
	errNotSignedIn = errors.New("You are not signed in to a lab.")
	errSignInLimit = fmt.Errorf("You have signed in %d times in the last hour. Wait a little and try again.", maxSignInsPerHour)
)

const maxSignInsPerHour = 30

type signInInput struct {
	Lab   string `json:"lab"`
	Buddy string `json:"buddy_name"`
	Alone bool   `json:"working_alone"`
}

// signIn opens a session for u in lab, closing any open one elsewhere.
// Already in that lab, it returns the open session unchanged.
func signIn(db *gorm.DB, cfg presenceConfig, u User, in signInInput, now time.Time) (PresenceSession, bool, error) {
	in.Lab, in.Buddy = strings.TrimSpace(in.Lab), strings.TrimSpace(in.Buddy)
	if !isKnownLab(db, in.Lab) {
		return PresenceSession{}, false, errUnknownLab
	}
	if tooLong(in.Buddy, 100) {
		return PresenceSession{}, false, errors.New("The buddy's name is too long.")
	}
	var open PresenceSession
	if db.Where("user_id = ? AND signed_out_at IS NULL", u.ID).First(&open).Error == nil && open.Lab == in.Lab {
		return open, false, nil
	}
	var recent int64
	db.Model(&PresenceSession{}).Where("user_id = ? AND signed_in_at > ?", u.ID, now.Add(-time.Hour)).Count(&recent)
	if recent >= maxSignInsPerHour {
		return PresenceSession{}, false, errSignInLimit
	}
	s := PresenceSession{UserID: u.ID, UserName: u.Name, Lab: in.Lab, SignedInAt: now}
	if cfg.afterHours(now) {
		if in.Buddy == "" && !in.Alone {
			return PresenceSession{}, false, errNeedBuddy
		}
		s.AfterHours, s.BuddyName = true, in.Buddy
		s.WorkingAlone = in.Buddy == ""
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&PresenceSession{}).Where("user_id = ? AND signed_out_at IS NULL", u.ID).
			Update("signed_out_at", now).Error; err != nil {
			return err
		}
		return tx.Create(&s).Error
	})
	if err != nil {
		return PresenceSession{}, false, err
	}
	return s, true, nil
}

func signOut(db *gorm.DB, userID uint, by string, now time.Time) (PresenceSession, error) {
	var s PresenceSession
	if err := db.Where("user_id = ? AND signed_out_at IS NULL", userID).First(&s).Error; err != nil {
		return s, errNotSignedIn
	}
	res := db.Model(&PresenceSession{}).Where("id = ? AND signed_out_at IS NULL", s.ID).
		Updates(map[string]interface{}{"signed_out_at": now, "signed_out_by": by})
	if res.Error != nil {
		return s, res.Error
	}
	if res.RowsAffected == 0 {
		return s, errNotSignedIn
	}
	s.SignedOutAt = &now
	return s, nil
}

// presenceStaffPerms see names with buddies and emergency contacts, the
// after-hours list and the history, and edit the emergency contact list.
var presenceStaffPerms = []string{PermManageUsers, PermManageInventory, PermViewReports}

func isPresenceStaff(u authUser) bool {
	for _, p := range presenceStaffPerms {
		if u.can(p) {
			return true
		}
	}
	return false
}

// usersWithAnyPerm is usersWithPerm for several permissions, without repeats.
func usersWithAnyPerm(db *gorm.DB, perms []string) []uint {
	seen := map[uint]bool{}
	var out []uint
	for _, p := range perms {
		for _, id := range usersWithPerm(db, p) {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// --- ROUTES ---

type presencePerson struct {
	SessionID        uint                  `json:"session_id"`
	UserID           uint                  `json:"user_id"`
	Name             string                `json:"name"`
	Since            time.Time             `json:"since"`
	AfterHours       bool                  `json:"after_hours,omitempty"`
	BuddyName        string                `json:"buddy_name,omitempty"`
	WorkingAlone     bool                  `json:"working_alone,omitempty"`
	EmergencyContact *UserEmergencyContact `json:"emergency_contact,omitempty"`
}

type presenceLab struct {
	Name   string           `json:"name"`
	Count  int              `json:"count"`
	People []presencePerson `json:"people,omitempty"`
}

func registerPresenceRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, requireLogin gin.HandlerFunc) {
	cfg := presenceConfigFromEnv()
	g := api.Group("/presence", limitBody(defaultBodyLimit))
	staff := requireAnyPerm(presenceStaffPerms...)

	// Who is in each lab now. Logged-out visitors (a phone at the door) get
	// only the lab names, so a door code can be checked, and no counts: how
	// many are in a lab at night is not for the internet. Logged-in people
	// get names; staff also get buddies and emergency contacts.
	g.GET("", func(c *gin.Context) {
		me, loggedIn := authUser{}, false
		if sessions != nil {
			me, loggedIn = requestUser(db, sessions, c)
		}
		c.Header("Cache-Control", "no-store")
		if !loggedIn {
			c.JSON(200, gin.H{"labs": []presenceLab{}, "lab_names": knownLabs(db), "logged_in": false})
			return
		}
		isStaff := loggedIn && isPresenceStaff(me)
		var open []PresenceSession
		db.Where("signed_out_at IS NULL").Order("signed_in_at").Find(&open)
		contacts := map[uint]*UserEmergencyContact{}
		if isStaff && len(open) > 0 {
			ids := make([]uint, 0, len(open))
			for _, s := range open {
				ids = append(ids, s.UserID)
			}
			var ecs []UserEmergencyContact
			db.Where("user_id IN ?", ids).Find(&ecs)
			for i := range ecs {
				contacts[ecs[i].UserID] = &ecs[i]
			}
		}
		labs := []presenceLab{}
		index := map[string]int{}
		for _, name := range knownLabs(db) {
			index[name] = len(labs)
			labs = append(labs, presenceLab{Name: name})
		}
		var mine *PresenceSession
		for i, s := range open {
			if loggedIn && s.UserID == me.ID {
				mine = &open[i]
			}
			at, ok := index[s.Lab]
			if !ok { // a lab that has since been renamed
				index[s.Lab] = len(labs)
				at = len(labs)
				labs = append(labs, presenceLab{Name: s.Lab})
			}
			labs[at].Count++
			if loggedIn {
				p := presencePerson{SessionID: s.ID, UserID: s.UserID, Name: s.UserName, Since: s.SignedInAt}
				if isStaff {
					p.AfterHours, p.BuddyName, p.WorkingAlone = s.AfterHours, s.BuddyName, s.WorkingAlone
					p.EmergencyContact = contacts[s.UserID]
				}
				labs[at].People = append(labs[at].People, p)
			}
		}
		out := gin.H{"labs": labs, "lab_names": knownLabs(db), "logged_in": loggedIn, "after_hours_now": cfg.afterHours(time.Now()),
			"after_hours": fmt.Sprintf("%02d:%02d-%02d:%02d", cfg.afterStart/60, cfg.afterStart%60, cfg.afterEnd/60, cfg.afterEnd%60)}
		if loggedIn {
			var ecs []EmergencyContact
			db.Order("sort_order, id").Find(&ecs)
			out["emergency_contacts"] = append([]EmergencyContact{}, ecs...)
			out["me"] = mine
			out["staff"] = isStaff
			out["can_sign"] = me.can(PermSignPresence)
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, out)
	})

	user := g.Group("", requireLogin)

	user.POST("/sign-in", requirePerm(PermSignPresence), func(c *gin.Context) {
		var in signInInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
			return
		}
		me := currentUser(c)
		s, changed, err := signIn(db, cfg, me.User, in, time.Now())
		switch {
		case errors.Is(err, errNeedBuddy):
			c.JSON(400, gin.H{"error": err.Error(), "need_buddy": true})
		case errors.Is(err, errSignInLimit):
			c.JSON(429, gin.H{"error": err.Error()})
		case err != nil && strings.Contains(err.Error(), "idx_presence_one_open"):
			c.JSON(409, gin.H{"error": "You signed in somewhere else at the same moment. Please try again."})
		case err != nil && strings.HasSuffix(err.Error(), "."):
			c.JSON(400, gin.H{"error": err.Error()})
		case err != nil:
			c.JSON(500, gin.H{"error": "Could not sign you in. Please try again."})
		case !changed:
			c.JSON(200, gin.H{"message": "You're already signed in to " + s.Lab, "session": s})
		default:
			c.JSON(200, gin.H{"message": "Signed in to " + s.Lab, "session": s})
		}
	})

	user.POST("/sign-out", func(c *gin.Context) {
		me := currentUser(c)
		s, err := signOut(db, me.ID, "", time.Now())
		if errors.Is(err, errNotSignedIn) {
			c.JSON(409, gin.H{"error": err.Error()})
			return
		} else if err != nil {
			c.JSON(500, gin.H{"error": "Could not sign you out. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Signed out of " + s.Lab})
	})

	// Your own emergency contact. Only staff see it, on the Who's In page.
	user.GET("/me/emergency-contact", func(c *gin.Context) {
		var ec UserEmergencyContact
		if db.First(&ec, "user_id = ?", currentUser(c).ID).Error != nil {
			c.JSON(200, gin.H{"name": "", "relation": "", "phone": ""})
			return
		}
		c.JSON(200, ec)
	})
	user.PUT("/me/emergency-contact", func(c *gin.Context) {
		var in struct {
			Name     string `json:"name"`
			Relation string `json:"relation"`
			Phone    string `json:"phone"`
		}
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
			return
		}
		in.Name, in.Relation, in.Phone = strings.TrimSpace(in.Name), strings.TrimSpace(in.Relation), strings.TrimSpace(in.Phone)
		me := currentUser(c)
		if in.Name == "" && in.Phone == "" {
			db.Where("user_id = ?", me.ID).Delete(&UserEmergencyContact{})
			c.JSON(200, gin.H{"message": "Emergency contact removed"})
			return
		}
		if in.Name == "" || in.Phone == "" || tooLong(in.Name, 100) || tooLong(in.Relation, 50) || !phoneLike(in.Phone) {
			c.JSON(400, gin.H{"error": "Give a name and a phone number (digits, spaces, + and - only)."})
			return
		}
		ec := UserEmergencyContact{UserID: me.ID, Name: in.Name, Relation: in.Relation, Phone: in.Phone}
		if err := db.Save(&ec).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Emergency contact saved"})
	})

	// --- Staff ---

	st := user.Group("", staff)

	// Sign someone out who left without doing it.
	st.POST("/sessions/:id/sign-out", func(c *gin.Context) {
		id, ok := pathUint(c, "id")
		var s PresenceSession
		if !ok || db.First(&s, "id = ? AND signed_out_at IS NULL", id).Error != nil {
			c.JSON(404, gin.H{"error": "That person is no longer signed in."})
			return
		}
		if _, err := signOut(db, s.UserID, currentUser(c).Name, time.Now()); err != nil {
			c.JSON(409, gin.H{"error": "That person is no longer signed in."})
			return
		}
		notify(db, []uint{s.UserID}, fmt.Sprintf("%s signed you out of %s.", currentUser(c).Name, s.Lab), "/presence")
		c.JSON(200, gin.H{"message": "Signed " + s.UserName + " out"})
	})

	// history lists sessions overlapping [from, to), optionally in one lab.
	history := func(c *gin.Context) ([]PresenceSession, bool) {
		var from, to time.Time
		if at := c.Query("at"); at != "" {
			t, err := time.ParseInLocation("2006-01-02T15:04", at, time.Local)
			if err != nil {
				c.JSON(400, gin.H{"error": "The time must look like 2026-12-31T18:30."})
				return nil, false
			}
			from, to = t, t.Add(time.Minute)
		} else {
			f, err1 := parseDay(c.Query("from"))
			t, err2 := parseDay(c.Query("to"))
			if err1 != nil || err2 != nil {
				c.JSON(400, gin.H{"error": "Dates must look like 2026-12-31."})
				return nil, false
			}
			if f.IsZero() {
				f = time.Now().AddDate(0, 0, -7)
				f = time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, time.Local)
			}
			if t.IsZero() {
				t = time.Now()
			} else {
				t = t.AddDate(0, 0, 1)
			}
			from, to = f, t
		}
		q := db.Where("signed_in_at < ? AND (signed_out_at IS NULL OR signed_out_at > ?)", to, from)
		if lab := c.Query("lab"); lab != "" {
			q = q.Where("lab = ?", lab)
		}
		if c.Query("after_hours") == "1" {
			q = q.Where("after_hours = ?", true)
		}
		var out []PresenceSession
		if err := q.Order("signed_in_at DESC").Limit(5000).Find(&out).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the history."})
			return nil, false
		}
		return append([]PresenceSession{}, out...), true
	}

	st.GET("/history", func(c *gin.Context) {
		if out, ok := history(c); ok {
			c.JSON(200, out)
		}
	})

	st.GET("/history.csv", func(c *gin.Context) {
		out, ok := history(c)
		if !ok {
			return
		}
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", `attachment; filename="who-was-in.csv"`)
		w := newSafeCSVWriter(c.Writer)
		w.Write([]string{"Name", "Lab", "Signed in", "Signed out", "How signed out", "After hours", "Buddy", "Working alone"})
		yes := func(b bool) string {
			if b {
				return "yes"
			}
			return ""
		}
		for _, s := range out {
			outAt, how := "", ""
			if s.SignedOutAt != nil {
				outAt = s.SignedOutAt.Format("2006-01-02 15:04")
				switch {
				case s.Auto:
					how = "automatic"
				case s.SignedOutBy != "":
					how = "by " + s.SignedOutBy
				default:
					how = "themselves"
				}
			}
			w.Write([]string{s.UserName, s.Lab, s.SignedInAt.Format("2006-01-02 15:04"), outAt, how, yes(s.AfterHours), s.BuddyName, yes(s.WorkingAlone)})
		}
		w.Flush()
	})

	// The lab-wide emergency contact list.
	st.POST("/contacts", func(c *gin.Context) {
		var ec EmergencyContact
		if !bindContact(c, &ec) {
			return
		}
		if err := db.Create(&ec).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Contact added", "id": ec.ID})
	})
	st.PUT("/contacts/:id", func(c *gin.Context) {
		id, ok := pathUint(c, "id")
		var ec EmergencyContact
		if !ok || db.First(&ec, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Contact not found."})
			return
		}
		if !bindContact(c, &ec) {
			return
		}
		ec.ID = id
		if err := db.Save(&ec).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})
	st.DELETE("/contacts/:id", func(c *gin.Context) {
		id, ok := pathUint(c, "id")
		if !ok || db.Where("id = ?", id).Delete(&EmergencyContact{}).RowsAffected == 0 {
			c.JSON(404, gin.H{"error": "Contact not found."})
			return
		}
		c.JSON(200, gin.H{"message": "Contact removed"})
	})
}

func phoneLike(s string) bool {
	if s == "" || len(s) > 30 {
		return false
	}
	digits := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == ' ' || r == '+' || r == '-' || r == '(' || r == ')':
		default:
			return false
		}
	}
	return digits >= 3
}

func bindContact(c *gin.Context, ec *EmergencyContact) bool {
	var in struct {
		Name      string `json:"name"`
		Role      string `json:"role"`
		Phone     string `json:"phone"`
		SortOrder int    `json:"sort_order"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
		return false
	}
	in.Name, in.Role, in.Phone = strings.TrimSpace(in.Name), strings.TrimSpace(in.Role), strings.TrimSpace(in.Phone)
	if in.Name == "" || tooLong(in.Name, 100) || tooLong(in.Role, 100) || !phoneLike(in.Phone) {
		c.JSON(400, gin.H{"error": "Give a name and a phone number (digits, spaces, + and - only)."})
		return false
	}
	ec.Name, ec.Role, ec.Phone, ec.SortOrder = in.Name, in.Role, in.Phone, in.SortOrder
	return true
}
