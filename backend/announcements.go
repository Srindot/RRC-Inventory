package main

// Announcements: staff with post_announcements put a notice in front of
// everyone. While it runs (StartsAt to EndsAt) it is a banner at the top of
// every page; each person can dismiss it, except an urgent one, which stays
// until it ends. When it starts, everyone with an active account gets a
// notification, and an email if SMTP is configured (the mailer below;
// announcements are the only thing the site emails). Emails go through an
// outbox table, one row per person, drained by the background loop.
//
// Text is plain: the page shows it escaped, with line breaks kept.

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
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
	return db.AutoMigrate(&Announcement{}, &AnnouncementDismissal{}, &OutboxEmail{})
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

// deliverAnnouncements sends the notifications for every announcement that
// has started and not gone out yet, and (with a mailer) queues an email per
// person in the outbox, in the same transaction as the claim: claiming each
// one with a conditional update means two runs never send twice, and a
// restart never loses the emails. drainOutbox sends them.
func deliverAnnouncements(db *gorm.DB, mail *mailer, now time.Time) {
	var due []Announcement
	db.Where("notified_at IS NULL").Where(activeAnnouncementSQL, now, now).Order("id").Find(&due)
	for _, a := range due {
		var users []User
		err := db.Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&Announcement{}).Where("id = ? AND notified_at IS NULL", a.ID).Update("notified_at", now)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errAlreadyDelivered
			}
			if err := tx.Where("status = ?", UserActive).Find(&users).Error; err != nil {
				return err
			}
			if mail == nil {
				return nil
			}
			to := make([]string, 0, len(users))
			for _, u := range users {
				to = append(to, u.Email)
			}
			return queueEmails(tx, to, announcementSubject(a), announcementEmailBody(a), now)
		})
		if err != nil {
			if !errors.Is(err, errAlreadyDelivered) {
				log.Printf("announcement %d: %v", a.ID, err)
			}
			continue
		}
		ids := make([]uint, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.ID)
		}
		text := "Announcement: " + a.Title
		if a.Lab != "" {
			text = fmt.Sprintf("Announcement for %s: %s", a.Lab, a.Title)
		}
		notify(db, ids, text, fmt.Sprintf("/announcements?id=%d", a.ID))
	}
}

var errAlreadyDelivered = errors.New("already delivered")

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

// mailer sends plain-text email over SMTP, always encrypted: STARTTLS, or
// TLS from the start on port 465 (or with SMTP_TLS=implicit). It is
// configured from SMTP_HOST, SMTP_PORT, SMTP_USER, SMTP_PASS, SMTP_FROM and
// SMTP_TLS; without SMTP_HOST it is nil and nothing is sent.
type mailer struct {
	host, port, user, pass string
	from                   string        // the From header: "site@lab.in" or "RRC Lab <site@lab.in>"
	envelopeFrom           string        // the bare address for MAIL FROM; "" = from
	implicitTLS            bool          // TLS from the first byte (port 465) instead of STARTTLS
	interval               time.Duration // pause between messages
	tlsConfig              *tls.Config   // nil: verify against the system roots
	dial                   func(addr string) (net.Conn, error)
}

// Timeouts for one SMTP connection, short so a slow or hung server costs
// seconds, not minutes. Variables so tests can shorten them.
var (
	mailDialTimeout     = 10 * time.Second
	mailGreetingTimeout = 20 * time.Second // greeting, EHLO, TLS and login together
	mailMessageTimeout  = 30 * time.Second // one message, MAIL FROM to the final reply
)

func mailerFromEnv() *mailer {
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	if host == "" {
		return nil
	}
	m := &mailer{host: host, port: strings.TrimSpace(os.Getenv("SMTP_PORT")), user: os.Getenv("SMTP_USER"),
		pass: os.Getenv("SMTP_PASS"), interval: time.Second}
	if m.port == "" {
		m.port = "587"
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SMTP_TLS"))) {
	case "implicit", "tls", "ssl":
		m.implicitTLS = true
	case "starttls":
	default:
		m.implicitTLS = m.port == "465"
	}
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if from == "" {
		from = strings.TrimSpace(m.user)
	}
	header, bare, ok := parseFrom(from)
	if !ok {
		log.Printf("SMTP_FROM %q is not an email address (like site@lab.in or RRC Lab <site@lab.in>): announcements will not be emailed", from)
		return nil
	}
	m.from, m.envelopeFrom = header, bare
	return m
}

// parseFrom reads a From address, bare or with a name ("RRC Lab
// <site@lab.in>"), and returns the header form and the bare address. Line
// breaks are refused outright, so it can never add a header.
func parseFrom(s string) (header, bare string, ok bool) {
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || !plainAddress(a.Address) {
		return "", "", false
	}
	if a.Name == "" {
		return a.Address, a.Address, true
	}
	return a.String(), a.Address, true
}

// plainAddress accepts a bare address with no characters that could start a
// new header line.
func plainAddress(a string) bool {
	return a != "" && !strings.ContainsAny(a, "\r\n<>,; \t") && strings.Count(a, "@") == 1 &&
		!strings.HasPrefix(a, "@") && !strings.HasSuffix(a, "@")
}

func (m *mailer) envelope() string {
	if m.envelopeFrom != "" {
		return m.envelopeFrom
	}
	return m.from
}

var (
	siteMailerOnce sync.Once
	siteMailerVal  *mailer
)

// siteMailer is the mailer from the environment, read once: a bad setting
// is logged at start, not every minute.
func siteMailer() *mailer {
	siteMailerOnce.Do(func() { siteMailerVal = mailerFromEnv() })
	return siteMailerVal
}

// buildMessage is the RFC 5322 message. Header values have line breaks
// removed and the subject is encoded, so no text can add a header. The body
// is quoted-printable, so no line is ever longer than SMTP allows.
func (m *mailer) buildMessage(to, subject, body string) []byte {
	clean := func(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }
	var b bytes.Buffer
	b.WriteString("From: " + clean(m.from) + "\r\n")
	b.WriteString("To: " + clean(to) + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", clean(subject)) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")))
	qp.Close()
	return b.Bytes()
}

var errNoSTARTTLS = errors.New("the mail server does not offer STARTTLS")

// mailSession is one SMTP connection, logged in, that sends many messages.
type mailSession struct {
	m    *mailer
	conn net.Conn
	c    *smtp.Client
}

// open connects, secures the connection (credentials and mail never cross
// the network in the clear) and logs in.
func (m *mailer) open() (*mailSession, error) {
	dial := m.dial
	if dial == nil {
		dial = func(addr string) (net.Conn, error) { return net.DialTimeout("tcp", addr, mailDialTimeout) }
	}
	conn, err := dial(net.JoinHostPort(m.host, m.port))
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Now().Add(mailGreetingTimeout))
	cfg := m.tlsConfig
	if cfg == nil {
		cfg = &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
	}
	raw := conn
	if m.implicitTLS {
		tc := tls.Client(conn, cfg)
		if err := tc.Handshake(); err != nil {
			conn.Close()
			return nil, err
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		conn.Close()
		return nil, err
	}
	fail := func(err error) (*mailSession, error) {
		c.Close()
		return nil, err
	}
	if !m.implicitTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fail(errNoSTARTTLS)
		}
		if err := c.StartTLS(cfg); err != nil {
			return fail(err)
		}
	}
	if m.user != "" {
		if err := c.Auth(smtp.PlainAuth("", m.user, m.pass, m.host)); err != nil {
			return fail(err)
		}
	}
	return &mailSession{m: m, conn: raw, c: c}, nil
}

// send delivers one message on the session. maybeDelivered is true when the
// connection broke after the whole message went out but before the server
// answered: it may have been accepted, so it must not be sent again.
func (s *mailSession) send(to, subject, body string) (maybeDelivered bool, err error) {
	s.conn.SetDeadline(time.Now().Add(mailMessageTimeout))
	if err := s.c.Mail(s.m.envelope()); err != nil {
		return false, err
	}
	if err := s.c.Rcpt(to); err != nil {
		return false, err
	}
	w, err := s.c.Data()
	if err != nil {
		return false, err
	}
	if _, err := w.Write(s.m.buildMessage(to, subject, body)); err != nil {
		return false, err
	}
	if err := w.Close(); err != nil {
		var reply *textproto.Error
		return !errors.As(err, &reply), err
	}
	return false, nil
}

func (s *mailSession) close() {
	s.conn.SetDeadline(time.Now().Add(5 * time.Second))
	if s.c.Quit() != nil {
		s.c.Close()
	}
}

// send delivers one message on its own connection.
func (m *mailer) send(to, subject, body string) error {
	s, err := m.open()
	if err != nil {
		return err
	}
	defer s.close()
	_, err = s.send(to, subject, body)
	return err
}

// --- THE OUTBOX ---

// OutboxEmail is one email to one person, waiting in the database until it
// is sent, so a restart never loses the rest of a batch. A message is
// marked sending before it goes out and sent once the server accepts it; one
// left sending by a crash may have been delivered, so it is given up rather
// than sent twice.
type OutboxEmail struct {
	ID            uint       `json:"id"`
	CreatedAt     time.Time  `json:"created_at"`
	To            string     `json:"to" gorm:"not null"`
	Subject       string     `json:"subject"`
	Body          string     `json:"body"`
	Attempts      int        `json:"attempts" gorm:"not null;default:0"`
	NextAttemptAt time.Time  `json:"next_attempt_at" gorm:"index"`
	SendingAt     *time.Time `json:"sending_at"`
	SentAt        *time.Time `json:"sent_at" gorm:"index"`
	FailedAt      *time.Time `json:"failed_at" gorm:"index"` // given up
	LastError     string     `json:"last_error"`
}

const (
	outboxBatch          = 300 // messages per run of drainOutbox
	maxMailConnFailures  = 3   // connection failures in a row before a run stops
	maxMailAttempts      = 8   // tries of one message before giving up
	maxOutboxPause       = time.Hour
	firstOutboxPause     = time.Minute
	errInterruptedDetail = "Sending was interrupted; it may have been delivered, so it is not sent again."
)

var (
	outboxMu    sync.Mutex // one run at a time
	outboxPause struct {
		sync.Mutex
		until time.Time
		wait  time.Duration
	}
)

// queueEmails puts one message per valid address in the outbox.
func queueEmails(tx *gorm.DB, to []string, subject, body string, now time.Time) error {
	rows := make([]OutboxEmail, 0, len(to))
	for _, addr := range to {
		if plainAddress(addr) {
			rows = append(rows, OutboxEmail{To: addr, Subject: subject, Body: body, NextAttemptAt: now})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.CreateInBatches(&rows, 500).Error
}

// retryAfter is the wait before attempt n+1 of one message: 1, 2, 4 … 60 minutes.
func retryAfter(attempts int) time.Duration {
	d := time.Minute << min(attempts, 6)
	return min(d, time.Hour)
}

// drainOutbox sends what is due in the outbox over one SMTP session
// (reconnecting if the server drops it), a pause apart, and returns how many
// went out. After maxMailConnFailures failed connections in a row it stops
// and pauses the outbox, 1 minute, then 2, 4 … up to an hour, until a
// message goes through. A message the server refuses for good (5xx) is
// given up; one refused for now (4xx) is tried again later. Only one run
// happens at a time; a second caller returns at once.
func drainOutbox(db *gorm.DB, m *mailer, now time.Time) int {
	if m == nil || !outboxMu.TryLock() {
		return 0
	}
	defer outboxMu.Unlock()
	outboxPause.Lock()
	paused := now.Before(outboxPause.until)
	outboxPause.Unlock()
	if paused {
		return 0
	}
	// No run is in progress (we hold outboxMu), so anything still marked
	// sending was cut off by a crash or restart.
	db.Model(&OutboxEmail{}).Where("sending_at IS NOT NULL AND sent_at IS NULL AND failed_at IS NULL").
		Updates(map[string]interface{}{"failed_at": now, "last_error": errInterruptedDetail})

	var due []OutboxEmail
	db.Where("sent_at IS NULL AND failed_at IS NULL AND sending_at IS NULL AND next_attempt_at <= ?", now).
		Order("id").Limit(outboxBatch).Find(&due)
	var s *mailSession
	defer func() {
		if s != nil {
			s.close()
		}
	}()
	sent, connFails := 0, 0
	retryLater := func(e OutboxEmail, err error) {
		upd := map[string]interface{}{"sending_at": nil, "attempts": e.Attempts + 1, "last_error": truncate(err.Error(), 500),
			"next_attempt_at": time.Now().Add(retryAfter(e.Attempts))}
		if e.Attempts+1 >= maxMailAttempts {
			upd["failed_at"] = time.Now()
		}
		db.Model(&OutboxEmail{}).Where("id = ?", e.ID).Updates(upd)
	}
	for i, e := range due {
		if s == nil {
			var err error
			if s, err = m.open(); err != nil {
				s = nil
				connFails++
				log.Printf("email: could not connect to %s: %v", m.host, err)
				if connFails >= maxMailConnFailures {
					outboxPause.Lock()
					outboxPause.wait = min(max(outboxPause.wait*2, firstOutboxPause), maxOutboxPause)
					outboxPause.until = now.Add(outboxPause.wait)
					log.Printf("email: %d failed connections in a row; trying again in %s", connFails, outboxPause.wait)
					outboxPause.Unlock()
					break
				}
				continue
			}
		}
		if i > 0 && m.interval > 0 {
			time.Sleep(m.interval)
		}
		claimed := db.Model(&OutboxEmail{}).Where("id = ? AND sending_at IS NULL AND sent_at IS NULL AND failed_at IS NULL", e.ID).
			Update("sending_at", time.Now())
		if claimed.Error != nil || claimed.RowsAffected == 0 {
			continue
		}
		maybe, err := s.send(e.To, e.Subject, e.Body)
		if err == nil {
			db.Model(&OutboxEmail{}).Where("id = ?", e.ID).Updates(map[string]interface{}{"sent_at": time.Now(), "last_error": ""})
			sent++
			connFails = 0
			outboxPause.Lock()
			outboxPause.wait = 0
			outboxPause.Unlock()
			continue
		}
		var reply *textproto.Error
		switch {
		case maybe:
			db.Model(&OutboxEmail{}).Where("id = ?", e.ID).Updates(map[string]interface{}{"failed_at": time.Now(), "last_error": errInterruptedDetail})
		case errors.As(err, &reply) && reply.Code >= 500:
			db.Model(&OutboxEmail{}).Where("id = ?", e.ID).Updates(map[string]interface{}{"sending_at": nil, "failed_at": time.Now(),
				"attempts": e.Attempts + 1, "last_error": truncate(err.Error(), 500)})
		default:
			retryLater(e, err)
		}
		if errors.As(err, &reply) && !maybe && s.c.Reset() == nil {
			continue // the server said no to this message; the session is fine
		}
		log.Printf("email to %s: %v", e.To, err)
		s.c.Close()
		s = nil
	}
	if sent > 0 {
		log.Printf("Emailed %d people", sent)
	}
	return sent
}

// kickOutbox starts a run in the background, for mail queued just now.
func kickOutbox(db *gorm.DB, m *mailer) {
	if m != nil {
		go drainOutbox(db, m, time.Now())
	}
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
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
		deliverAnnouncements(db, siteMailer(), now)
		kickOutbox(db, siteMailer())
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
		deliverAnnouncements(db, siteMailer(), now)
		kickOutbox(db, siteMailer())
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
