package main

// Rules for purchase requests, announcements and Who's In that need no
// database, and announcement email through an in-process fake SMTP server
// (no real mail server is ever contacted).

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"math/big"
	"mime/quotedprintable"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPurchaseMoves(t *testing.T) {
	requester := authUser{User: User{}, Perms: map[string]bool{PermRequestPurchases: true}}
	requester.ID = 1
	other := authUser{Perms: map[string]bool{PermRequestPurchases: true}}
	other.ID = 2
	approver := authUser{Perms: map[string]bool{PermApprovePurchases: true}}
	approver.ID = 3

	cases := []struct {
		status, action string
		who            authUser
		want           error
	}{
		{PurchaseDraft, "submit", requester, nil},
		{PurchaseDraft, "submit", other, errPurchaseWho},
		{PurchaseSubmitted, "submit", requester, errPurchaseState},
		{PurchaseDraft, "withdraw", requester, nil},
		{PurchaseSubmitted, "withdraw", requester, nil},
		{PurchaseApproved, "withdraw", requester, errPurchaseState},
		{PurchaseSubmitted, "withdraw", approver, errPurchaseWho},
		{PurchaseSubmitted, "approve", approver, nil},
		{PurchaseSubmitted, "approve", requester, errPurchaseWho},
		{PurchaseDraft, "approve", approver, errPurchaseState},
		{PurchaseRejected, "approve", approver, errPurchaseState},
		{PurchaseSubmitted, "reject", approver, nil},
		{PurchaseApproved, "order", approver, nil},
		{PurchaseSubmitted, "order", approver, errPurchaseState},
		{PurchaseOrdered, "receive", approver, nil},
		{PurchasePartiallyReceived, "receive", approver, nil},
		{PurchaseApproved, "receive", approver, errPurchaseState},
		{PurchaseReceived, "receive", approver, errPurchaseState},
		{PurchaseReceived, "close", approver, nil},
		{PurchasePartiallyReceived, "close", approver, nil},
		{PurchaseOrdered, "close", approver, errPurchaseState},
		{PurchaseClosed, "close", approver, errPurchaseState},
		{PurchaseWithdrawn, "submit", requester, errPurchaseState},
		{PurchaseApproved, "cancel", approver, nil},
		{PurchaseOrdered, "cancel", approver, nil},
		{PurchaseSubmitted, "cancel", approver, errPurchaseState},
		{PurchasePartiallyReceived, "cancel", approver, errPurchaseState},
		{PurchaseCancelled, "cancel", approver, errPurchaseState},
		{PurchaseOrdered, "cancel", requester, errPurchaseWho},
	}
	for _, tc := range cases {
		r := PurchaseRequest{RequesterID: 1, Status: tc.status}
		if got := checkPurchaseMove(r, tc.who, tc.action, 2); got != tc.want {
			t.Errorf("%s from %s by user %d: got %v, want %v", tc.action, tc.status, tc.who.ID, got, tc.want)
		}
	}
	if checkPurchaseMove(PurchaseRequest{Status: PurchaseDraft}, requester, "explode", 2) == nil {
		t.Error("an unknown action was allowed")
	}

	// An approver's own request: someone else decides, unless they are the
	// only approver. Other steps are theirs to take.
	own := PurchaseRequest{RequesterID: approver.ID, Status: PurchaseSubmitted}
	for _, a := range []string{"approve", "reject"} {
		if got := checkPurchaseMove(own, approver, a, 2); got != errPurchaseOwn {
			t.Errorf("%s own request with 2 approvers: %v", a, got)
		}
		if got := checkPurchaseMove(own, approver, a, 1); got != nil {
			t.Errorf("%s own request as the only approver: %v", a, got)
		}
	}
	own.Status = PurchaseApproved
	if got := checkPurchaseMove(own, approver, "order", 2); got != nil {
		t.Errorf("ordering own approved request: %v", got)
	}
}

func TestPurchaseItemName(t *testing.T) {
	long := strings.Repeat("x", 150)
	for _, tc := range []struct{ base, tag, want string }{
		{"Oscilloscope", "", "Oscilloscope"},
		{"Oscilloscope", "RRC-0153", "Oscilloscope (RRC-0153)"},
		{"Oscilloscope (RRC-0012)", "RRC-0153", "Oscilloscope (RRC-0153)"},
		{long, "RRC-0153", strings.Repeat("x", 100-len(" (RRC-0153)")) + " (RRC-0153)"},
		{long, "", strings.Repeat("x", 100)},
	} {
		if got := purchaseItemName(tc.base, tc.tag); got != tc.want {
			t.Errorf("purchaseItemName(%q, %q) = %q, want %q", tc.base, tc.tag, got, tc.want)
		}
	}
}

func TestValidatePurchase(t *testing.T) {
	ok := func() purchaseInput {
		return purchaseInput{Reason: "For the arm", Lines: []purchaseLineInput{{Description: "Servo", Quantity: 2, UnitCostPaise: 150000}}}
	}
	in := ok()
	lines, err := validatePurchase(&in)
	if err != nil || len(lines) != 1 || in.Urgency != UrgencyNormal || estimateOf(lines) != 300000 {
		t.Fatalf("valid request: %v %+v", err, lines)
	}
	bad := map[string]func(*purchaseInput){
		"no reason":          func(p *purchaseInput) { p.Reason = " " },
		"no lines":           func(p *purchaseInput) { p.Lines = nil },
		"zero quantity":      func(p *purchaseInput) { p.Lines[0].Quantity = 0 },
		"negative cost":      func(p *purchaseInput) { p.Lines[0].UnitCostPaise = -1 },
		"javascript link":    func(p *purchaseInput) { p.Lines[0].Link = "javascript:alert(1)" },
		"bad urgency":        func(p *purchaseInput) { p.Urgency = "yesterday" },
		"bad into":           func(p *purchaseInput) { p.Lines[0].Into = "furniture" },
		"too much equipment": func(p *purchaseInput) { p.Lines[0].Into, p.Lines[0].Quantity = LineIntoEquipment, 500 },
	}
	for name, spoil := range bad {
		in := ok()
		spoil(&in)
		if _, err := validatePurchase(&in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	in = ok()
	in.Lines[0].Link = "https://example.com/servo"
	if _, err := validatePurchase(&in); err != nil {
		t.Errorf("https link refused: %v", err)
	}
}

func TestRupees(t *testing.T) {
	for paise, want := range map[int64]string{0: "₹0.00", 5: "₹0.05", 150000: "₹1,500.00", 12345678: "₹1,23,456.78", 1000000000: "₹1,00,00,000.00"} {
		if got := rupees(paise); got != want {
			t.Errorf("rupees(%d) = %s, want %s", paise, got, want)
		}
	}
}

func TestAfterHoursAndDeadline(t *testing.T) {
	cfg := presenceConfig{maxStay: 14 * time.Hour, signOutAt: -1, afterStart: 22 * 60, afterEnd: 7 * 60}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, time.Local) }
	for _, tc := range []struct {
		h, m int
		want bool
	}{{21, 59, false}, {22, 0, true}, {23, 30, true}, {3, 0, true}, {6, 59, true}, {7, 0, false}, {12, 0, false}} {
		if got := cfg.afterHours(at(tc.h, tc.m)); got != tc.want {
			t.Errorf("%02d:%02d after hours = %v, want %v", tc.h, tc.m, got, tc.want)
		}
	}
	day := presenceConfig{afterStart: 9 * 60, afterEnd: 17 * 60}
	if !day.afterHours(at(10, 0)) || day.afterHours(at(18, 0)) {
		t.Error("a window that doesn't cross midnight")
	}
	if got := cfg.signOutDeadline(at(9, 0)); !got.Equal(at(23, 0)) {
		t.Errorf("14 hours after 09:00 = %v", got)
	}
	cfg.signOutAt = 20 * 60
	if got := cfg.signOutDeadline(at(9, 0)); !got.Equal(at(20, 0)) {
		t.Errorf("sign-out at 20:00 for 09:00: %v", got)
	}
	// Signed in after the cut-off: the next day's cut-off, or 14 hours, whichever first.
	cfg.signOutAt = 1 * 60
	if got := cfg.signOutDeadline(at(21, 0)); !got.Equal(at(21, 0).Add(4 * time.Hour)) {
		t.Errorf("sign-out at 01:00 for 21:00: %v", got)
	}
	// A session started after hours only gets the maximum stay: signing in
	// at 22:30 is not ended at 23:59.
	cfg.signOutAt = 23*60 + 59
	if got := cfg.signOutDeadline(at(22, 30)); !got.Equal(at(22, 30).Add(14 * time.Hour)) {
		t.Errorf("after-hours session with sign-out at 23:59: %v", got)
	}
	if got := cfg.signOutDeadline(at(9, 0)); !got.Equal(at(23, 0)) {
		t.Errorf("daytime session with sign-out at 23:59: %v", got)
	}
}

func TestMailerAddressesAndHeaders(t *testing.T) {
	for addr, want := range map[string]bool{"a@lab.in": true, "": false, "a@b@c": false, "a@lab.in\r\nBcc: x@y": false, "Name <a@lab.in>": false} {
		if plainAddress(addr) != want {
			t.Errorf("plainAddress(%q) = %v", addr, !want)
		}
	}
	m := &mailer{from: "site@lab.in"}
	msg := string(m.buildMessage("a@lab.in", "Hi\r\nBcc: evil@x.com", "line1\nline2"))
	if strings.Contains(msg, "\r\nBcc:") {
		t.Fatalf("subject added a header:\n%s", msg)
	}
	if !strings.Contains(msg, "line1\r\nline2") {
		t.Errorf("body line breaks not CRLF:\n%q", msg)
	}

	// Long lines are wrapped by quoted-printable, never over SMTP's 998.
	long := strings.Repeat("ā", 1500) + "\n" + strings.Repeat("word ", 400)
	msg = string(m.buildMessage("a@lab.in", "x", long))
	if !strings.Contains(msg, "Content-Transfer-Encoding: quoted-printable\r\n") {
		t.Errorf("no quoted-printable header:\n%s", msg[:300])
	}
	for _, l := range strings.Split(msg, "\r\n") {
		if len(l) > 76 {
			t.Fatalf("a %d-octet line: %q", len(l), l[:80])
		}
	}
	_, body, _ := strings.Cut(msg, "\r\n\r\n")
	decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
	if err != nil || string(decoded) != strings.ReplaceAll(long, "\n", "\r\n") {
		t.Errorf("body does not decode back: %v", err)
	}

	// From may carry a name; line breaks are refused.
	for from, want := range map[string]string{
		"site@lab.in":               "site@lab.in",
		"RRC Lab <site@lab.in>":     `"RRC Lab" <site@lab.in>`,
		"x@y\r\nBcc: z@w":           "",
		"RRC <site@lab.in>\nBcc: z": "",
		"not an address":            "",
	} {
		header, bare, ok := parseFrom(from)
		if ok != (want != "") || (ok && (header != want || bare != "site@lab.in")) {
			t.Errorf("parseFrom(%q) = %q %q %v, want %q", from, header, bare, ok, want)
		}
	}
	named := &mailer{from: `"RRC Lab" <site@lab.in>`, envelopeFrom: "site@lab.in"}
	if msg := string(named.buildMessage("a@lab.in", "x", "y")); !strings.Contains(msg, "From: \"RRC Lab\" <site@lab.in>\r\n") {
		t.Errorf("named From header:\n%s", msg)
	}
}

// --- A fake SMTP server ---

type fakeSMTP struct {
	ln       net.Listener
	tls      *tls.Config
	pool     *x509.CertPool
	mu       sync.Mutex
	messages []fakeMail
	noTLS    bool // don't offer STARTTLS
	implicit bool // TLS from the first byte, like port 465
	conns    int  // connections accepted
}

type fakeMail struct {
	from, to, data, auth string
	tls                  bool
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cert, pool := selfSigned(t)
	f := &fakeSMTP{ln: ln, tls: &tls.Config{Certificates: []tls.Certificate{cert}}, pool: pool}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns++
			f.mu.Unlock()
			go f.serve(conn)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeSMTP) mailer() *mailer {
	_, port, _ := net.SplitHostPort(f.ln.Addr().String())
	return &mailer{host: "localhost", port: port, user: "site", pass: "secret", from: "site@lab.in",
		tlsConfig: &tls.Config{ServerName: "localhost", RootCAs: f.pool},
		dial:      func(string) (net.Conn, error) { return net.Dial("tcp", f.ln.Addr().String()) }}
}

func (f *fakeSMTP) serve(conn net.Conn) {
	defer func() { conn.Close() }()
	secure := false
	if f.implicit {
		tc := tls.Server(conn, f.tls)
		if err := tc.Handshake(); err != nil {
			return
		}
		conn, secure = tc, true
	}
	r, w := bufio.NewReader(conn), conn
	say := func(s string) { w.Write([]byte(s + "\r\n")) }
	say("220 fake ESMTP")
	var cur fakeMail
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			say("250-fake")
			if !secure && !f.noTLS {
				say("250-STARTTLS")
			}
			if secure {
				say("250-AUTH PLAIN")
			}
			say("250 8BITMIME")
		case up == "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(conn, f.tls)
			if err := tc.Handshake(); err != nil {
				return
			}
			conn, secure = tc, true
			r, w = bufio.NewReader(tc), tc
		case strings.HasPrefix(up, "AUTH PLAIN"):
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(cmd[len("AUTH PLAIN"):]))
			cur.auth = string(raw)
			say("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			cur.from, _, _ = strings.Cut(strings.TrimLeft(cmd[len("MAIL FROM:"):], "< "), ">")
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			cur.to, _, _ = strings.Cut(strings.TrimLeft(cmd[len("RCPT TO:"):], "< "), ">")
			if strings.HasPrefix(cur.to, "nobody@") {
				say("550 no such user")
				continue
			}
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			cur.data, cur.tls = b.String(), secure
			f.mu.Lock()
			f.messages = append(f.messages, cur)
			f.mu.Unlock()
			cur = fakeMail{}
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (f *fakeSMTP) got() []fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMail{}, f.messages...)
}

func (f *fakeSMTP) connections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns
}

func TestMailerImplicitTLS(t *testing.T) {
	f := newFakeSMTP(t)
	f.implicit = true
	m := f.mailer()
	m.implicitTLS = true
	if err := m.send("asha@lab.in", "Port 465", "Hello"); err != nil {
		t.Fatal(err)
	}
	if got := f.got(); len(got) != 1 || !got[0].tls || got[0].auth != "\x00site\x00secret" {
		t.Fatalf("implicit TLS message: %+v", got)
	}
}

// A server that accepts connections and never says hello costs a short
// timeout per connection, not a minute per message.
func TestMailerGreetingTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // hold it open, silent
		}
	}()
	old := mailGreetingTimeout
	mailGreetingTimeout = 200 * time.Millisecond
	defer func() { mailGreetingTimeout = old }()
	m := &mailer{host: "localhost", port: "25", from: "site@lab.in",
		dial: func(string) (net.Conn, error) { return net.Dial("tcp", ln.Addr().String()) }}
	start := time.Now()
	if _, err := m.open(); err == nil {
		t.Fatal("a silent server let a session open")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %s for a silent server", d)
	}
}

func TestMailerSendsOverSTARTTLS(t *testing.T) {
	f := newFakeSMTP(t)
	m := f.mailer()
	if err := m.send("asha@lab.in", "Lab closed", "The lab is closed on Friday.\n.\nThanks"); err != nil {
		t.Fatal(err)
	}
	got := f.got()
	if len(got) != 1 {
		t.Fatalf("want 1 message, got %d", len(got))
	}
	msg := got[0]
	if !msg.tls || msg.to != "asha@lab.in" || msg.from != "site@lab.in" || msg.auth != "\x00site\x00secret" {
		t.Fatalf("message: %+v", msg)
	}
	if !strings.Contains(msg.data, "Subject: Lab closed") || !strings.Contains(msg.data, "\r\n..\r\n") {
		t.Errorf("headers or dot-stuffing wrong:\n%s", msg.data)
	}

	// Without STARTTLS nothing is sent, credentials included.
	f.noTLS = true
	if err := m.send("asha@lab.in", "x", "y"); err == nil {
		t.Fatal("sent without STARTTLS")
	}
	if len(f.got()) != 1 {
		t.Fatal("a message went through in the clear")
	}
}

func TestMailerFromEnv(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	if mailerFromEnv() != nil {
		t.Fatal("a mailer without SMTP_HOST")
	}
	t.Setenv("SMTP_HOST", "mail.example.org")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_USER", "site@lab.in")
	t.Setenv("SMTP_FROM", "")
	m := mailerFromEnv()
	if m == nil || m.port != "587" || m.from != "site@lab.in" {
		t.Fatalf("defaults: %+v", m)
	}
	if m.implicitTLS || m.envelope() != "site@lab.in" {
		t.Fatalf("587 should use STARTTLS: %+v", m)
	}
	t.Setenv("SMTP_FROM", "x@y\r\nBcc: z@w")
	if mailerFromEnv() != nil {
		t.Fatal("accepted a From with a line break")
	}
	t.Setenv("SMTP_FROM", "RRC Lab <rrc@lab.in>")
	t.Setenv("SMTP_PORT", "465")
	m = mailerFromEnv()
	if m == nil || !m.implicitTLS || m.envelope() != "rrc@lab.in" || m.from != `"RRC Lab" <rrc@lab.in>` {
		t.Fatalf("named From on port 465: %+v", m)
	}
	t.Setenv("SMTP_TLS", "starttls")
	if m = mailerFromEnv(); m == nil || m.implicitTLS {
		t.Fatalf("SMTP_TLS=starttls on 465: %+v", m)
	}
}
