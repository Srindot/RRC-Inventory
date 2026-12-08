package main

// Announcements: staff with post_announcements put a notice in front of
// everyone. While it runs (StartsAt to EndsAt) it is a banner at the top of
// every page; each person can dismiss it, except an urgent one, which stays
// until it ends. When it starts, everyone with an active account gets a
// notification, and an email if SMTP is configured (the mailer below;
// announcements are the only thing the site emails).
//
// Text is plain: the page shows it escaped, with line breaks kept.

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/smtp"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	SeverityUrgent  = "urgent"
)

type Announcement struct {
	ID         uint       `json:"id"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Severity   string     `json:"severity"`
	Lab        string     `json:"lab"` // "" = the whole centre
	StartsAt   time.Time  `json:"starts_at" gorm:"index"`
	EndsAt     *time.Time `json:"ends_at" gorm:"index"` // nil = until ended by hand
	Pinned     bool       `json:"pinned"`
	AuthorID   uint       `json:"author_id"`
	AuthorName string     `json:"author_name"`
	// When the notifications (and emails) went out; nil until it starts.
	NotifiedAt *time.Time `json:"notified_at"`
}

// AnnouncementDismissal remembers that someone closed a banner.
type AnnouncementDismissal struct {
	ID             uint `gorm:"primaryKey"`
	AnnouncementID uint `gorm:"uniqueIndex:idx_dismissal"`
	UserID         uint `gorm:"uniqueIndex:idx_dismissal;index"`
	CreatedAt      time.Time
}

func setupAnnouncements(db *gorm.DB) error {
	return db.AutoMigrate(&Announcement{}, &AnnouncementDismissal{})
}

// activeAnnouncementSQL picks announcements running at a time: Where(activeAnnouncementSQL, now, now).
const activeAnnouncementSQL = "starts_at <= ? AND (ends_at IS NULL OR ends_at > ?)"

func (a Announcement) activeAt(now time.Time) bool {
	return !a.StartsAt.After(now) && (a.EndsAt == nil || a.EndsAt.After(now))
}

// bannerAnnouncements is what the banner shows userID at now: running
// announcements they haven't dismissed (urgent ones even if they have),
// urgent first, then pinned, then newest.
func bannerAnnouncements(db *gorm.DB, userID uint, now time.Time) ([]Announcement, error) {
	var out []Announcement
	err := db.Where(activeAnnouncementSQL, now, now).
		Where("severity = ? OR id NOT IN (?)", SeverityUrgent,
			db.Model(&AnnouncementDismissal{}).Select("announcement_id").Where("user_id = ?", userID)).
		Order("CASE severity WHEN 'urgent' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, pinned DESC, starts_at DESC").
		Find(&out).Error
	return out, err
}

var errUrgentStays = errors.New("An urgent announcement stays up until it ends.")

// dismissAnnouncement hides a running announcement's banner for userID.
func dismissAnnouncement(db *gorm.DB, id, userID uint, now time.Time) error {
	var a Announcement
	if err := db.First(&a, "id = ?", id).Error; err != nil {
		return err
	}
	if a.Severity == SeverityUrgent && a.activeAt(now) {
		return errUrgentStays
	}
	return db.Where(AnnouncementDismissal{AnnouncementID: id, UserID: userID}).FirstOrCreate(&AnnouncementDismissal{}).Error
}

type announcementInput struct {
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	Severity string     `json:"severity"`
	Lab      string     `json:"lab"`
	StartsAt *time.Time `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
	Pinned   bool       `json:"pinned"`
}

func validateAnnouncement(in *announcementInput, db *gorm.DB, now time.Time) error {
	in.Title, in.Body, in.Lab = strings.TrimSpace(in.Title), strings.TrimSpace(in.Body), strings.TrimSpace(in.Lab)
	in.Body = strings.ReplaceAll(in.Body, "\r\n", "\n")
	if in.Title == "" || tooLong(in.Title, 150) {
		return errors.New("Give the announcement a title (up to 150 characters).")
	}
	if tooLong(in.Body, 5000) {
		return errors.New("The text is too long (up to 5000 characters).")
	}
	if in.Severity == "" {
		in.Severity = SeverityInfo
	}
	if in.Severity != SeverityInfo && in.Severity != SeverityWarning && in.Severity != SeverityUrgent {
		return errors.New("Pick info, warning or urgent.")
	}
	if in.Lab != "" && !isKnownLab(db, in.Lab) {
		return errors.New("Pick a lab from the list, or leave it empty for everyone.")
	}
	if in.StartsAt == nil {
		in.StartsAt = &now
	}
	if in.EndsAt != nil && !in.EndsAt.After(*in.StartsAt) {
		return errors.New("The end must be after the start.")
	}
	return nil
}

// deliverAnnouncements sends the notifications (and emails) for every
// announcement that has started and not gone out yet. Claiming each one with
// a conditional update means two runs never send twice.
func deliverAnnouncements(db *gorm.DB, mail *mailer, now time.Time) {
	var due []Announcement
	db.Where("notified_at IS NULL").Where(activeAnnouncementSQL, now, now).Order("id").Find(&due)
	for _, a := range due {
		res := db.Model(&Announcement{}).Where("id = ? AND notified_at IS NULL", a.ID).Update("notified_at", now)
		if res.Error != nil || res.RowsAffected == 0 {
			continue
		}
		var users []User
		db.Where("status = ?", UserActive).Find(&users)
		ids := make([]uint, 0, len(users))
		to := make([]string, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.ID)
			to = append(to, u.Email)
		}
		text := "Announcement: " + a.Title
		if a.Lab != "" {
			text = fmt.Sprintf("Announcement for %s: %s", a.Lab, a.Title)
		}
		notify(db, ids, text, fmt.Sprintf("/announcements?id=%d", a.ID))
		if mail != nil {
			mail.sendLater(to, announcementSubject(a), announcementEmailBody(a))
		}
	}
}

func announcementSubject(a Announcement) string {
	prefix := "[RRC] "
	if a.Severity == SeverityUrgent {
		prefix = "[RRC] Urgent: "
	}
	return prefix + a.Title
}

func announcementEmailBody(a Announcement) string {
	var b strings.Builder
	b.WriteString(a.Title + "\n\n")
	if a.Lab != "" {
		b.WriteString("For: " + a.Lab + "\n\n")
	}
	if a.Body != "" {
		b.WriteString(a.Body + "\n\n")
	}
	if a.EndsAt != nil {
		b.WriteString("Until " + a.EndsAt.Format("2 Jan 2006, 15:04") + ".\n")
	}
	b.WriteString("Posted by " + a.AuthorName + " on the RRC lab site.\n")
	return b.String()
}

// --- EMAIL ---

// mailer sends plain-text email over SMTP with STARTTLS. It is configured
// from SMTP_HOST, SMTP_PORT, SMTP_USER, SMTP_PASS and SMTP_FROM; without
// SMTP_HOST it is nil and nothing is sent.
type mailer struct {
	host, port, user, pass, from string
	interval                     time.Duration // pause between messages
	tlsConfig                    *tls.Config   // nil: verify against the system roots
	dial                         func(addr string) (net.Conn, error)
}

// mailSendMu makes batches go out one at a time, so the rate limit holds
// across announcements.
var mailSendMu sync.Mutex

// mailWG lets tests wait for background sends.
var mailWG sync.WaitGroup

func mailerFromEnv() *mailer {
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	if host == "" {
		return nil
	}
	m := &mailer{host: host, port: strings.TrimSpace(os.Getenv("SMTP_PORT")), user: os.Getenv("SMTP_USER"),
		pass: os.Getenv("SMTP_PASS"), from: strings.TrimSpace(os.Getenv("SMTP_FROM")), interval: time.Second}
	if m.port == "" {
		m.port = "587"
	}
	if m.from == "" {
		m.from = m.user
	}
	if !plainAddress(m.from) {
		log.Printf("SMTP_FROM %q is not an email address: announcements will not be emailed", m.from)
		return nil
	}
	return m
}

// plainAddress accepts a bare address with no characters that could start a
// new header line.
func plainAddress(a string) bool {
	return a != "" && !strings.ContainsAny(a, "\r\n<>,; \t") && strings.Count(a, "@") == 1 &&
		!strings.HasPrefix(a, "@") && !strings.HasSuffix(a, "@")
}

// sendLater emails each address in the background, one message each, a
// pause apart. Failures are logged.
func (m *mailer) sendLater(to []string, subject, body string) {
	mailWG.Add(1)
	go func() {
		defer mailWG.Done()
		mailSendMu.Lock()
		defer mailSendMu.Unlock()
		sent := 0
		for i, addr := range to {
			if !plainAddress(addr) {
				continue
			}
			if i > 0 && m.interval > 0 {
				time.Sleep(m.interval)
			}
			if err := m.send(addr, subject, body); err != nil {
				log.Printf("email to %s: %v", addr, err)
				continue
			}
			sent++
		}
		log.Printf("Emailed %q to %d people", subject, sent)
	}()
}

// buildMessage is the RFC 5322 message. Header values have line breaks
// removed and the subject is encoded, so no text can add a header.
func (m *mailer) buildMessage(to, subject, body string) []byte {
	clean := func(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }
	var b strings.Builder
	b.WriteString("From: " + clean(m.from) + "\r\n")
	b.WriteString("To: " + clean(to) + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", clean(subject)) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	return []byte(b.String())
}

// send delivers one message. It insists on STARTTLS: credentials and mail
// never cross the network in the clear.
func (m *mailer) send(to, subject, body string) error {
	addr := net.JoinHostPort(m.host, m.port)
	dial := m.dial
	if dial == nil {
		dial = func(addr string) (net.Conn, error) { return net.DialTimeout("tcp", addr, 15*time.Second) }
	}
	conn, err := dial(addr)
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(time.Minute))
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); !ok {
		return errors.New("the mail server does not offer STARTTLS")
	}
	cfg := m.tlsConfig
	if cfg == nil {
		cfg = &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
	}
	if err := c.StartTLS(cfg); err != nil {
		return err
	}
	if m.user != "" {
		if err := c.Auth(smtp.PlainAuth("", m.user, m.pass, m.host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(m.buildMessage(to, subject, body)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// --- ROUTES ---

func registerAnnouncementRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	g := api.Group("/announcements", limitBody(defaultBodyLimit), requireLogin)
	post := requirePerm(PermPostAnnouncements)

	// The banner: running announcements this person hasn't dismissed.
	g.GET("/active", func(c *gin.Context) {
		out, err := bannerAnnouncements(db, currentUser(c).ID, time.Now())
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load announcements."})
			return
		}
		if out == nil {
			out = []Announcement{}
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, out)
	})

	// Current and past ones (the last 200); posters also see upcoming ones.
	g.GET("", func(c *gin.Context) {
		now := time.Now()
		q := db.Order("pinned DESC, starts_at DESC").Limit(200)
		if !currentUser(c).can(PermPostAnnouncements) {
			q = q.Where("starts_at <= ?", now)
		}
		var all []Announcement
		if err := q.Find(&all).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load announcements."})
			return
		}
		var dismissed []uint
		db.Model(&AnnouncementDismissal{}).Where("user_id = ?", currentUser(c).ID).Pluck("announcement_id", &dismissed)
		c.JSON(200, gin.H{"announcements": append([]Announcement{}, all...), "dismissed": append([]uint{}, dismissed...), "labs": knownLabs(db)})
	})

	g.POST("", post, func(c *gin.Context) {
		var in announcementInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the announcement. Please try again."})
			return
		}
		now := time.Now()
		if err := validateAnnouncement(&in, db, now); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		me := currentUser(c)
		a := Announcement{Title: in.Title, Body: in.Body, Severity: in.Severity, Lab: in.Lab, StartsAt: *in.StartsAt,
			EndsAt: in.EndsAt, Pinned: in.Pinned, AuthorID: me.ID, AuthorName: me.Name}
		if err := db.Create(&a).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not post the announcement. Please try again."})
			return
		}
		deliverAnnouncements(db, mailerFromEnv(), now)
		c.JSON(200, gin.H{"message": "Announcement posted", "id": a.ID})
	})

	g.PUT("/:id", post, func(c *gin.Context) {
		var in announcementInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the announcement. Please try again."})
			return
		}
		id, ok := pathUint(c, "id")
		var a Announcement
		if !ok || db.First(&a, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Announcement not found."})
			return
		}
		now := time.Now()
		if in.StartsAt == nil {
			in.StartsAt = &a.StartsAt
		}
		if err := validateAnnouncement(&in, db, now); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		if err := db.Model(&a).Updates(map[string]interface{}{"title": in.Title, "body": in.Body, "severity": in.Severity,
			"lab": in.Lab, "starts_at": *in.StartsAt, "ends_at": in.EndsAt, "pinned": in.Pinned}).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		deliverAnnouncements(db, mailerFromEnv(), now)
		c.JSON(200, gin.H{"message": "Saved"})
	})

	// End it now: the banner goes away for everyone.
	g.POST("/:id/end", post, func(c *gin.Context) {
		id, ok := pathUint(c, "id")
		var a Announcement
		if !ok || db.First(&a, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Announcement not found."})
			return
		}
		now := time.Now()
		if a.EndsAt != nil && !a.EndsAt.After(now) {
			c.JSON(409, gin.H{"error": "It has already ended."})
			return
		}
		updates := map[string]interface{}{"ends_at": now}
		if a.StartsAt.After(now) {
			updates["starts_at"] = now // never started: end it before it begins
			updates["notified_at"] = now
		}
		if err := db.Model(&a).Updates(updates).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Announcement ended"})
	})

	g.POST("/:id/dismiss", func(c *gin.Context) {
		id, ok := pathUint(c, "id")
		if !ok {
			c.JSON(404, gin.H{"error": "Announcement not found."})
			return
		}
		err := dismissAnnouncement(db, id, currentUser(c).ID, time.Now())
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(404, gin.H{"error": "Announcement not found."})
		case errors.Is(err, errUrgentStays):
			c.JSON(409, gin.H{"error": err.Error()})
		case err != nil:
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
		default:
			c.JSON(200, gin.H{"message": "Dismissed"})
		}
	})
}
