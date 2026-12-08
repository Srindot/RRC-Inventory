package main

// Sending sliced files to a printer.
//
// Bambu printers run an FTPS server on port 990 using implicit TLS - the
// connection is encrypted from the first byte rather than starting plain and
// upgrading. Logging in with the LAN access code puts a file on the printer's
// storage, which is exactly what Bambu Studio does behind its Print button.
//
// This deliberately only *uploads*. Nothing here starts a print: somebody
// walks to the machine, checks the plate is clear, and picks the file on the
// screen. That keeps a human in the loop for the one action that can crash a
// toolhead into somebody else's finished print.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
)

const (
	printerFTPPort = 990
	// A sliced plate is usually a few MB; 3mf files with embedded previews can
	// reach tens. This is a sanity limit, not a target.
	maxUploadBytes = 200 * 1024 * 1024
	// Time allowed to reach the printer. This caps connecting only; the
	// transfer itself is covered by ftpIdleTimeout. A printer on the lab
	// network answers in milliseconds, so anything near this means it is off,
	// and the public file listing should say so rather than hang for a minute.
	ftpDialTimeout = 10 * time.Second
	// Longest a single read or write may make no progress, on the control or
	// the data connection. Without it a transfer whose network disappears -
	// a USB adapter pulled, a laptop's wifi dropping - sits in the kernel's
	// TCP retransmit timer for a quarter of an hour before anything notices.
	ftpIdleTimeout = 30 * time.Second
	// How long a file listing is reused. The public files page and the start
	// dialog both ask for it, often several browsers at once, and every ask
	// would otherwise be a fresh login on a printer that only has a few FTP
	// sessions to give.
	ftpListCacheFor = 10 * time.Second
	// FTP sessions this code holds open on one printer at a time, and how long
	// a request waits for one before giving up.
	ftpMaxSessions = 2
	ftpSlotWait    = 20 * time.Second
	// Time allowed for the printer to acknowledge a finished transfer.
	//
	// The control connection sits idle while the file goes over the data
	// connection, and the printer drops it if that takes long enough. The
	// client then waits for a "closing data connection" reply that is never
	// coming, with no deadline of its own: the upload reaches 100%, and hangs
	// there. Small files beat the idle timeout and work, which is why this
	// looks intermittent.
	ftpShutTimeout = 30 * time.Second
)

// allowedUploadSuffixes are the only things worth putting on a printer, longest
// first so ".gcode.3mf" is recognised before the ".3mf" it ends with.
//
// ".gcode.3mf" is one suffix, not an extension sitting on a base name ending in
// ".gcode". A sliced plate whose name loses the ".gcode" part still uploads and
// still lists on the printer's screen, but the screen browser reads it as an
// unsliced project and selecting it does nothing.
var allowedUploadSuffixes = []string{".gcode.3mf", ".3mf", ".gcode"}

// maxUploadNameLength is what the printer's own file browser copes with.
const maxUploadNameLength = 120

// splitUploadSuffix separates a file name into its base and one of the allowed
// suffixes, matching the suffix case-insensitively but returning it as written.
func splitUploadSuffix(name string) (base, suffix string, ok bool) {
	lower := strings.ToLower(name)
	for _, candidate := range allowedUploadSuffixes {
		if strings.HasSuffix(lower, candidate) {
			cut := len(name) - len(candidate)
			return name[:cut], name[cut:], true
		}
	}
	return "", "", false
}

// sanitizeUploadName reduces whatever the browser sent to a plain, safe file
// name. Directory components are stripped, so an upload cannot escape the
// printer's upload directory.
//
// Only the base name is cleaned or shortened; the suffix is carried through
// untouched.
func sanitizeUploadName(raw string) (string, error) {
	name := strings.TrimSpace(raw)

	// Drop any path the browser included, both separators
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)

	if name == "" || name == "." || name == ".." || name == "/" {
		return "", fmt.Errorf("that file name is not usable")
	}

	base, suffix, ok := splitUploadSuffix(name)
	if !ok {
		return "", fmt.Errorf("only .3mf and .gcode files can be sent to a printer")
	}

	// Anything outside this set risks confusing the printer's own file browser
	var cleaned strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			cleaned.WriteRune(r)
		case r == '.' || r == '-' || r == '_':
			cleaned.WriteRune(r)
		case r == ' ':
			cleaned.WriteRune('_')
		}
	}

	base = strings.Trim(cleaned.String(), "._-")

	// A name written entirely in characters we strip - any non-Latin script -
	// would otherwise clean down to nothing and leave every such upload sharing
	// the bare suffix as its name, each one overwriting the last.
	if base == "" {
		return "", fmt.Errorf(
			"that file name is not usable - please rename it using letters and numbers")
	}

	// Shorten the base, never the suffix
	if len(base)+len(suffix) > maxUploadNameLength {
		base = strings.Trim(base[:maxUploadNameLength-len(suffix)], "._-")
		if base == "" {
			return "", fmt.Errorf("that file name is not usable")
		}
	}

	return base + suffix, nil
}

// ftpAddress is the printer's FTPS endpoint. The port is a field so tests can
// point at a local server.
func (p *printer) ftpAddress() string {
	port := p.ftpPort
	if port == 0 {
		port = printerFTPPort
	}
	return fmt.Sprintf("%s:%d", p.cfg.Host, port)
}

// ErrFileExists is returned by UploadFile when the printer already holds a
// file under that name. The message is written for the person uploading,
// because the HTTP layer passes it through as it is.
//
// Overwriting is refused rather than allowed because the old file is usually
// somebody else's plate: with everyone naming files "bracket" or "part", a
// silent overwrite swaps another person's job out from under them, and they
// find out when the wrong thing comes off the bed. The comparison ignores case
// because the printer's card is FAT, where "Bracket.3mf" and "bracket.3mf" are
// the same file.
var ErrFileExists = errors.New("a file with that name is already on the printer")

// ErrPrinterOffline is returned by the file listing when the printer has not
// reported recently, instead of spending the dial timeout finding out.
var ErrPrinterOffline = errors.New("the printer is offline, so its files cannot be listed")

// idleConn arms a fresh deadline before every read and write, so a transfer
// fails once it stops making progress rather than when the kernel gives up.
// A deadline the FTP library sets itself (its shut timeout) is still honoured:
// whichever comes first wins.
type idleConn struct {
	net.Conn
	idle time.Duration

	mu       sync.Mutex
	explicit time.Time
}

func (c *idleConn) deadline() time.Time {
	d := time.Now().Add(c.idle)
	c.mu.Lock()
	explicit := c.explicit
	c.mu.Unlock()
	if !explicit.IsZero() && explicit.Before(d) {
		return explicit
	}
	return d
}

func (c *idleConn) Read(b []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(c.deadline()); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(c.deadline()); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func (c *idleConn) setExplicit(t time.Time) {
	c.mu.Lock()
	c.explicit = t
	c.mu.Unlock()
}

func (c *idleConn) SetDeadline(t time.Time) error {
	c.setExplicit(t)
	return c.Conn.SetDeadline(t)
}

func (c *idleConn) SetReadDeadline(t time.Time) error {
	c.setExplicit(t)
	return c.Conn.SetReadDeadline(t)
}

func (c *idleConn) SetWriteDeadline(t time.Time) error {
	c.setExplicit(t)
	return c.Conn.SetWriteDeadline(t)
}

// ftpSendBuffer is the socket send buffer for printer FTP connections.
const ftpSendBuffer = 256 * 1024

// ftpDialFunc opens every connection of a session - control and data - with
// the idle watchdog underneath.
//
// Supplying a dial function means the library no longer adds TLS itself, so it
// is layered on here, over the watchdog so the handshake is covered too. The
// handshake is left to the first read or write, which is what the library does
// for data connections: some servers hang on an eager one.
func (p *printer) ftpDialFunc() func(network, address string) (net.Conn, error) {
	idle := p.ftpIdle
	if idle == 0 {
		idle = ftpIdleTimeout
	}
	plaintext := p.ftpPlaintext
	serial := p.cfg.Serial

	return func(network, address string) (net.Conn, error) {
		dialer := &net.Dialer{Timeout: ftpDialTimeout}
		raw, err := dialer.Dial(network, address)
		if err != nil {
			return nil, err
		}
		// A small send buffer keeps the progress count honest: with the
		// default, the kernel swallows a several-MB file at once, the count
		// jumps to 100% and the bar then sits there while the bytes crawl
		// over Wi-Fi to the printer. Progress now leads delivery by roughly
		// twice ftpSendBuffer (the kernel doubles the value asked for), a
		// fraction of a typical file, and the printer writes to its card far
		// slower than this buffer allows, so it costs no speed.
		if tcp, ok := raw.(*net.TCPConn); ok {
			_ = tcp.SetWriteBuffer(ftpSendBuffer)
		}
		conn := net.Conn(&idleConn{Conn: raw, idle: idle})
		if !plaintext {
			conn = tls.Client(conn, printerTLSConfig(serial))
		}
		return conn, nil
	}
}

// ftpSession is one logged-in session holding one of the printer's FTP slots.
// Close gives the slot back.
type ftpSession struct {
	*ftp.ServerConn
	release func()
}

func (s *ftpSession) Close() {
	_ = s.Quit()
	s.release()
}

// ftpSlots is the per-printer semaphore. Created lazily so a printer built in
// a test without NewPrinterManager still has one.
func (p *printer) ftpSlots() chan struct{} {
	p.ftpSlotsOnce.Do(func() {
		p.ftpSlotsCh = make(chan struct{}, ftpMaxSessions)
	})
	return p.ftpSlotsCh
}

// acquireFTP waits for a free session slot. A P1S only serves a handful of
// FTP sessions, and Bambu Studio or Handy may hold one; letting every browser
// open its own makes the printer start refusing logins to all of them.
func (p *printer) acquireFTP() (func(), error) {
	return p.acquireFTPContext(context.Background())
}

func (p *printer) acquireFTPContext(ctx context.Context) (func(), error) {
	slots := p.ftpSlots()
	timer := time.NewTimer(ftpSlotWait)
	defer timer.Stop()

	select {
	case slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slots }) }, nil
	case <-timer.C:
		return nil, fmt.Errorf("the printer is busy with other file transfers - try again in a moment")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// connTracker remembers every connection a session opens, so a cancelled
// request can close them all - a blocked read on the data connection only
// ends when its socket does.
type connTracker struct {
	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

func (t *connTracker) add(c net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		c.Close()
		return
	}
	t.conns = append(t.conns, c)
}

func (t *connTracker) closeAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for _, c := range t.conns {
		c.Close()
	}
}

// connectFTP opens an authenticated FTP session with the printer. The caller
// must Close it, which also frees the slot for the next request.
func (p *printer) connectFTP() (*ftpSession, error) {
	return p.connectFTPContext(context.Background())
}

// connectFTPContext is connectFTP for a request that can be abandoned: when
// ctx ends, every connection of the session is closed, so whatever it is
// doing fails at once and the slot is given back on Close.
func (p *printer) connectFTPContext(ctx context.Context) (*ftpSession, error) {
	acquired, err := p.acquireFTPContext(ctx)
	if err != nil {
		return nil, err
	}

	tracker := &connTracker{}
	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(done) }) }
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				tracker.closeAll()
			case <-done:
			}
		}()
	}
	release := func() {
		stop()
		acquired()
	}
	dial := p.ftpDialFunc()
	dialTracked := func(network, address string) (net.Conn, error) {
		c, err := dial(network, address)
		if err == nil {
			tracker.add(c)
		}
		return c, err
	}

	shut := p.ftpShut
	if shut == 0 {
		shut = ftpShutTimeout
	}

	options := []ftp.DialOption{
		ftp.DialWithDialFunc(dialTracked),
		// Without this an upload that outlives the printer's control-connection
		// idle timeout blocks forever instead of failing.
		ftp.DialWithShutTimeout(shut),
	}

	// Printers use implicit TLS with a self-signed certificate. Tests run
	// against a plain server, so this is switchable. The dial function does
	// the encrypting; this option is still needed so the library asks for an
	// encrypted data channel (PBSZ/PROT).
	if !p.ftpPlaintext {
		options = append(options, ftp.DialWithTLS(printerTLSConfig(p.cfg.Serial)))
	}

	conn, err := ftp.Dial(p.ftpAddress(), options...)
	if err != nil {
		release()
		return nil, fmt.Errorf("could not connect to the printer's file service: %w", err)
	}

	if err := conn.Login("bblp", p.accessCode()); err != nil {
		conn.Quit()
		release()
		return nil, fmt.Errorf("the printer rejected our access code: %w", err)
	}

	return &ftpSession{ServerConn: conn, release: release}, nil
}

// countingReader records how many bytes were handed to the FTP session, so the
// upload can be checked against what actually landed on the printer.
type countingReader struct {
	inner  io.Reader
	n      int64
	onRead func(n int64) // optional: told the running total after each read
}

func (c *countingReader) Read(p []byte) (int, error) {
	read, err := c.inner.Read(p)
	c.n += int64(read)
	if c.onRead != nil {
		c.onRead(c.n)
	}
	return read, err
}

// SendProgress is how far the server has got copying a file onto the
// printer. The browser's own progress bar only covers the hop to this server;
// this covers the slower hop from here to the printer's card.
type SendProgress struct {
	Active bool   `json:"active"`
	Name   string `json:"name"`
	Sent   int64  `json:"sent"`
	Total  int64  `json:"total"`
}

func (p *printer) setSend(sp SendProgress) {
	p.mu.Lock()
	p.send = sp
	p.mu.Unlock()
}

// BeginSend claims the printer for one incoming file. Only one file is sent
// to a printer at a time: a second FTPS transfer onto the same card only
// slows both down, and lets a burst of sends pile up on one machine.
// It reports false while another send is under way. Call EndSend after.
func (m *PrinterManager) BeginSend(id string) bool {
	p, ok := m.byID[id]
	if !ok {
		return true // unknown printers fail later with a clear error
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sendBusy {
		return false
	}
	p.sendBusy = true
	return true
}

func (m *PrinterManager) EndSend(id string) {
	if p, ok := m.byID[id]; ok {
		p.mu.Lock()
		p.sendBusy = false
		p.mu.Unlock()
	}
}

func (m *PrinterManager) SendProgress(id string) (SendProgress, bool) {
	p, ok := m.byID[id]
	if !ok {
		return SendProgress{}, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.send, true
}

// removePartial deletes a half-written upload, best effort. It opens its own
// connection because the one that failed cannot be trusted to carry a command.
// The caller must have closed its own session first, or with every slot taken
// this would wait on itself.
func (p *printer) removePartial(name string) {
	conn, err := p.connectFTP()
	if err != nil {
		return
	}
	defer conn.Close()

	_ = conn.Delete(name)
}

// UploadFile sends one sliced file to the printer's storage.
//
// A dropped session part way through leaves a short file under the right name,
// which the printer lists happily and then chokes on, so the size is checked
// afterwards and a partial file is removed rather than left to be printed.
// expected is the size the browser said the file is. Checking against that
// rather than against what we managed to read catches a body that was cut short
// on its way to us: counting our own reads only ever proves we copied whatever
// we got, however little that was.
//
// A file already on the printer under the same name is never replaced; that
// returns an error wrapping ErrFileExists. ReplaceFile is the same, but
// replaces it.
func (p *printer) UploadFile(name string, contents io.Reader, expected int64) error {
	return p.sendFile(name, contents, expected, false)
}

func (p *printer) ReplaceFile(name string, contents io.Reader, expected int64) error {
	return p.sendFile(name, contents, expected, true)
}

func (p *printer) sendFile(name string, contents io.Reader, expected int64, overwrite bool) error {
	// One upload per printer at a time: the name check and the transfer
	// must not interleave with another upload of the same name, or the second
	// would overwrite the first after both saw the name free.
	p.uploadMu.Lock()
	defer p.uploadMu.Unlock()

	// Whatever happens, the listing may have changed, and so may what a
	// file of this name holds
	defer p.invalidateFiles()
	defer forgetPlates(p.cfg.ID, name)

	partial, err := p.uploadFile(name, contents, expected, overwrite)
	if partial {
		// Done here, after the failed session has given its slot back
		p.removePartial(name)
	}
	return err
}

// uploadFile does the transfer on one session. partial reports that something
// may have been left on the card under name and needs clearing on a fresh
// connection, since this one is in an unknown state.
func (p *printer) uploadFile(name string, contents io.Reader, expected int64, overwrite bool) (partial bool, err error) {
	conn, err := p.connectFTP()
	if err != nil {
		return false, err
	}
	defer conn.Close()

	entries, err := conn.List("")
	if err != nil {
		return false, fmt.Errorf("could not check the printer's files: %w", err)
	}
	for _, entry := range entries {
		if entry.Type == ftp.EntryTypeFile && strings.EqualFold(entry.Name, name) {
			if overwrite {
				if err := conn.Delete(entry.Name); err != nil {
					return false, fmt.Errorf("could not replace %s on the printer: %w", entry.Name, err)
				}
				continue
			}
			return false, fmt.Errorf("%w (%s) - rename yours or delete the old one first",
				ErrFileExists, entry.Name)
		}
	}

	p.setSend(SendProgress{Active: true, Name: name, Total: expected})
	defer p.setSend(SendProgress{Name: name, Total: expected})
	counted := &countingReader{inner: contents, onRead: func(n int64) {
		p.mu.Lock()
		p.send.Sent = n
		p.mu.Unlock()
	}}
	if err := conn.Stor(name, counted); err != nil {
		// A transfer that died part way still leaves what arrived on the card,
		// under the name somebody is about to pick on the printer's screen. It
		// shows "--" for time and filament because the metadata never made it,
		// and the job exits the moment it starts.
		return true, fmt.Errorf("the printer refused the file: %w", err)
	}

	if expected > 0 && counted.n != expected {
		return true, fmt.Errorf(
			"only %d of %d bytes arrived from the browser, so the file was removed - please send it again",
			counted.n, expected)
	}

	stored, ok := p.storedSize(conn.ServerConn, name)
	if !ok {
		// Neither SIZE nor the listing would tell us. Better to say so than to
		// let a half file sit on the card looking finished.
		log.Printf("printer %s: could not verify the size of %s after upload",
			p.cfg.Name, name)
		return false, nil
	}

	want := counted.n
	if expected > 0 {
		want = expected
	}

	if stored != want {
		if delErr := conn.Delete(name); delErr != nil {
			return false, fmt.Errorf(
				"only %d of %d bytes reached the printer, and the partial file "+
					"could not be removed - delete %s from the printer before printing: %w",
				stored, want, name, delErr)
		}
		return false, fmt.Errorf(
			"only %d of %d bytes reached the printer, so the file was removed - please send it again",
			stored, want)
	}

	return false, nil
}

// storedSize asks the printer how big a file ended up.
//
// SIZE is optional in FTP and not every printer answers it, so fall back to the
// listing, which this code already relies on elsewhere and which carries the
// size too. Giving up on SIZE alone left the check silently doing nothing.
func (p *printer) storedSize(conn *ftp.ServerConn, name string) (int64, bool) {
	if size, err := conn.FileSize(name); err == nil {
		return size, true
	}

	entries, err := conn.List("")
	if err != nil {
		return 0, false
	}
	for _, entry := range entries {
		if entry.Type == ftp.EntryTypeFile && entry.Name == name {
			return int64(entry.Size), true
		}
	}
	return 0, false
}

// PrinterFile is one file already on a printer.
type PrinterFile struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
	Time string `json:"time"`
}

// ListFiles reports the printable files already on the printer, always asking
// the printer itself. A successful answer also refreshes the cached listing.
func (p *printer) ListFiles() ([]PrinterFile, error) {
	generation := p.filesGeneration()

	files, err := p.fetchFiles()
	if err == nil {
		p.storeFiles(files, nil, generation)
	}
	return files, err
}

func (p *printer) fetchFiles() ([]PrinterFile, error) {
	conn, err := p.connectFTP()
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	entries, err := conn.List("")
	if err != nil {
		return nil, fmt.Errorf("could not list the printer's files: %w", err)
	}

	files := make([]PrinterFile, 0, len(entries))
	for _, entry := range entries {
		if !printableEntry(entry) {
			continue
		}
		files = append(files, PrinterFile{
			Name: entry.Name,
			Size: entry.Size,
			Time: entry.Time.Local().Format("2006-01-02 15:04"),
		})
	}

	return files, nil
}

// filesCache is the short-lived copy of one printer's listing.
type filesCache struct {
	mu sync.Mutex
	// generation moves on whenever the card changes, so a listing that was
	// already in flight when an upload landed is not stored as current.
	generation uint64
	files      []PrinterFile
	err        error
	at         time.Time

	// Held while asking the printer, so a crowd of requests for the same
	// listing makes one FTP session between them rather than one each.
	fetching sync.Mutex
}

func (p *printer) filesGeneration() uint64 {
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	return p.files.generation
}

// storeFiles records a listing (or a failure to get one), unless the card has
// changed since it was asked for.
func (p *printer) storeFiles(files []PrinterFile, err error, generation uint64) {
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	if p.files.generation != generation {
		return
	}
	p.files.files = append([]PrinterFile(nil), files...)
	p.files.err = err
	p.files.at = time.Now()
}

// cachedFiles returns the stored listing while it is still fresh. A failure is
// cached too: otherwise every waiting request retries a printer that has just
// failed, one dial timeout after another.
func (p *printer) cachedFiles() ([]PrinterFile, error, bool) {
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	if p.files.at.IsZero() || time.Since(p.files.at) > ftpListCacheFor {
		return nil, nil, false
	}
	if p.files.err != nil {
		return nil, p.files.err, true
	}
	return append([]PrinterFile{}, p.files.files...), nil, true
}

// invalidateFiles drops the cached listing after anything that changes the
// card, so the person who just uploaded sees their file straight away.
func (p *printer) invalidateFiles() {
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	p.files.generation++
	p.files.files = nil
	p.files.err = nil
	p.files.at = time.Time{}
}

// listFilesCached is the listing as the public files page sees it: refused at
// once when the printer is offline, and otherwise shared between requests for
// ftpListCacheFor.
func (p *printer) listFilesCached() ([]PrinterFile, error) {
	if !p.online() {
		return nil, ErrPrinterOffline
	}

	if files, err, ok := p.cachedFiles(); ok {
		return files, err
	}

	p.files.fetching.Lock()
	defer p.files.fetching.Unlock()

	// Somebody else may have fetched it while this request waited
	if files, err, ok := p.cachedFiles(); ok {
		return files, err
	}

	generation := p.filesGeneration()
	files, err := p.fetchFiles()
	p.storeFiles(files, err, generation)
	if err != nil {
		return nil, err
	}
	return append([]PrinterFile{}, files...), nil
}

// printableEntry reports whether a listing entry is a file somebody could
// actually print, and therefore one this code will show or delete.
func printableEntry(entry *ftp.Entry) bool {
	if entry.Type != ftp.EntryTypeFile {
		return false
	}
	lower := strings.ToLower(entry.Name)
	if !strings.HasSuffix(lower, ".3mf") && !strings.HasSuffix(lower, ".gcode") {
		return false
	}
	// macOS sidecar files ("._something.3mf") are not printable
	return !strings.HasPrefix(entry.Name, ".")
}

// plainFileName rejects anything that could step outside the printer's upload
// directory. Names are otherwise taken as they come, because they have to match
// what is on the printer rather than what this code would have named it.
func plainFileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("that file name is not usable")
	}
	if strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("that file name is not usable")
	}
	return name, nil
}

// DeleteFile removes a file from the printer, so the storage does not fill up
// with everyone's old plates.
//
// The name is matched against the printer's own listing rather than pushed
// through sanitizeUploadName. Sanitising is right for an upload, where this
// code chooses the name, and wrong here: a file put on the card by Bambu Studio
// keeps its spaces and brackets, and cleaning "Benchy (1).gcode.3mf" into
// "Benchy_1.gcode.3mf" sent DELE after a file that was never there. The listing
// showed it, the delete reported success, and the file stayed put.
//
// Matching a real entry is also what keeps this safe: nothing outside the
// directory can ever be named.
func (p *printer) DeleteFile(name string) error {
	wanted, err := plainFileName(name)
	if err != nil {
		return err
	}

	defer p.invalidateFiles()
	defer forgetPlates(p.cfg.ID, wanted)

	conn, err := p.connectFTP()
	if err != nil {
		return err
	}
	defer conn.Close()

	entries, err := conn.List("")
	if err != nil {
		return fmt.Errorf("could not list the printer's files: %w", err)
	}

	for _, entry := range entries {
		if printableEntry(entry) && entry.Name == wanted {
			if err := conn.Delete(entry.Name); err != nil {
				return fmt.Errorf("could not delete %s: %w", entry.Name, err)
			}
			return nil
		}
	}

	return fmt.Errorf("%s is not on the printer", wanted)
}

// busyStates are the states in which the printer has a file open: printing,
// paused, or still getting ready to print it. PREPARE (heating, levelling)
// and SLICING come before RUNNING, and the file is already in use then -
// deleting or replacing it there kills the job before it has visibly begun.
var busyStates = map[string]bool{
	"RUNNING": true,
	"PAUSE":   true,
	"PREPARE": true,
	"SLICING": true,
}

// isPrinting reports whether the printer is part way through name, so an upload
// does not rewrite a file the printer is still reading. The printer reports the
// job by subtask name, which usually carries no extension, so the comparison is
// made on the base name.
func (p *printer) isPrinting(name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if !busyStates[strings.ToUpper(p.state)] {
		return false
	}

	current, _, _ := splitUploadSuffix(p.fileName)
	if current == "" {
		current = p.fileName
	}
	candidate, _, _ := splitUploadSuffix(name)

	return current != "" && strings.EqualFold(current, candidate)
}

// --- manager wrappers ---------------------------------------------------

func (m *PrinterManager) UploadFile(id, name string, contents io.Reader, expected int64) (string, error) {
	return m.SendFile(id, name, contents, expected, false)
}

// SendFile is UploadFile, optionally replacing a file of the same name.
func (m *PrinterManager) SendFile(id, name string, contents io.Reader, expected int64, overwrite bool) (string, error) {
	p, ok := m.byID[id]
	if !ok {
		return "", fmt.Errorf("unknown printer")
	}

	safe, err := sanitizeUploadName(name)
	if err != nil {
		return "", err
	}

	if p.isPrinting(safe) {
		return "", fmt.Errorf(
			"%s is printing right now - rename your file or wait for it to finish", safe)
	}

	if err := p.sendFile(safe, contents, expected, overwrite); err != nil {
		return "", err
	}
	return safe, nil
}

// CheckUpload validates a file name before any of the file has been read, so a
// bad name or a name already on the printer is refused straight away rather
// than after a 200 MB upload. It returns the name the file will be stored as.
// The real checks happen again during the upload; this only saves the wait.
func (m *PrinterManager) CheckUpload(id, name string) (string, error) {
	p, ok := m.byID[id]
	if !ok {
		return "", fmt.Errorf("unknown printer")
	}
	safe, err := sanitizeUploadName(name)
	if err != nil {
		return "", err
	}
	if p.isPrinting(safe) {
		return "", fmt.Errorf(
			"%s is printing right now - rename your file or wait for it to finish", safe)
	}
	files, err := p.listFilesCached()
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if strings.EqualFold(f.Name, safe) {
			return "", fmt.Errorf("%w (%s) - rename yours or delete the old one first", ErrFileExists, f.Name)
		}
	}
	return safe, nil
}

func (m *PrinterManager) ListFiles(id string) ([]PrinterFile, error) {
	p, ok := m.byID[id]
	if !ok {
		return nil, fmt.Errorf("unknown printer")
	}
	return p.listFilesCached()
}

func (m *PrinterManager) DeleteFile(id, name string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}

	if p.isPrinting(name) {
		return fmt.Errorf("%s is printing right now - stop the job first", name)
	}
	return p.DeleteFile(name)
}

// DeleteAllFiles clears every printable file off the printer's storage and
// reports how many went.
//
// Deleting one file at a time is fine for tidying; this is for a card that has
// filled up with a term's worth of everyone's plates. It refuses outright while
// a job is running rather than trying to skip the file in use: the printer is
// reading from the card, and the name it reports for the job does not always
// match the file exactly enough to be sure which one to spare.
func (p *printer) DeleteAllFiles() (int, error) {
	p.mu.RLock()
	state := strings.ToUpper(p.state)
	p.mu.RUnlock()

	if busyStates[state] {
		return 0, fmt.Errorf(
			"the printer is busy (state: %s) - wait for the job to finish", state)
	}

	defer p.invalidateFiles()
	defer forgetPlates(p.cfg.ID, "")

	conn, err := p.connectFTP()
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	entries, err := conn.List("")
	if err != nil {
		return 0, fmt.Errorf("could not list the printer's files: %w", err)
	}

	deleted := 0
	var failed []string
	for _, entry := range entries {
		if !printableEntry(entry) {
			continue
		}
		if err := conn.Delete(entry.Name); err != nil {
			failed = append(failed, entry.Name)
			continue
		}
		deleted++
	}

	// Report what did go, even when something would not: a partial clear is
	// still worth knowing about, and the caller can show both numbers.
	if len(failed) > 0 {
		return deleted, fmt.Errorf("deleted %d, but could not delete: %s",
			deleted, strings.Join(failed, ", "))
	}
	return deleted, nil
}

// DeleteAllFiles clears one printer's storage.
func (m *PrinterManager) DeleteAllFiles(id, adminName string) (int, error) {
	p, ok := m.byID[id]
	if !ok {
		return 0, fmt.Errorf("unknown printer")
	}

	deleted, err := p.DeleteAllFiles()
	if deleted > 0 {
		log.Printf("printer %s: %d files cleared by %s", p.cfg.Name, deleted, adminName)
	}
	return deleted, err
}

// errSkipDownload, returned by downloadFile's check, ends it without
// transferring anything (the caller already has what it needs).
var errSkipDownload = errors.New("download skipped")

// downloadFile copies one printable file from the printer into w, refusing
// files larger than limit. The name must match the printer's listing exactly,
// as with DeleteFile, so nothing outside the directory can be named. check,
// when given, sees the listing entry first and can return errSkipDownload.
//
// When ctx ends the transfer is abandoned at once: its connections are closed
// and the FTP slot freed.
func (p *printer) downloadFile(ctx context.Context, name string, limit int64, check func(*ftp.Entry) error, w io.Writer) (*ftp.Entry, error) {
	wanted, err := plainFileName(name)
	if err != nil {
		return nil, err
	}

	conn, err := p.connectFTPContext(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	entries, err := conn.List("")
	if err != nil {
		return nil, fmt.Errorf("could not list the printer's files: %w", err)
	}
	var found *ftp.Entry
	for _, entry := range entries {
		if printableEntry(entry) && entry.Name == wanted {
			found = entry
			break
		}
	}
	if found == nil {
		return nil, fmt.Errorf("%s is not on the printer", wanted)
	}
	if int64(found.Size) > limit {
		return found, fmt.Errorf("%s is too large to read (%d MB)", wanted, found.Size>>20)
	}
	if check != nil {
		if err := check(found); err != nil {
			return found, err
		}
	}

	res, err := conn.Retr(found.Name)
	if err != nil {
		return found, fmt.Errorf("could not read %s from the printer: %w", wanted, err)
	}
	n, copyErr := io.Copy(w, io.LimitReader(res, limit+1))
	closeErr := res.Close()
	if ctx.Err() != nil {
		return found, ctx.Err()
	}
	if copyErr != nil {
		return found, fmt.Errorf("reading %s from the printer failed: %w", wanted, copyErr)
	}
	if n > limit {
		return found, fmt.Errorf("%s is too large to read", wanted)
	}
	if closeErr != nil {
		return found, fmt.Errorf("reading %s from the printer failed: %w", wanted, closeErr)
	}
	return found, nil
}
