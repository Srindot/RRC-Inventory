package main

// The paper (2D) printer: a Brother DCP-T730DW ink tank printer on the lab
// network.
//
// The print dialog's settings are applied here: the backend lays the document
// out (pages per sheet, page choice, order, scale, orientation; see
// paper_settings.go and paper_impose.go) and previews exactly that. The
// finished PDF goes through a CUPS container (cups/ in the repo), which turns
// it into PWG raster using the printer's driverless IPP Everywhere support -
// the printer itself cannot read a PDF. The site keeps
// its own log of who printed what, follows each job in CUPS so a failure (out
// of paper, a jam) reaches the person who sent it, and reads the printer's
// state and ink levels straight from the printer.
//
// Configured with PAPER_PRINTER=Name|host in .env; unset hides the page.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	paperQueue      = "paper"
	paperMaxBytes   = 25 << 20
	paperMaxCopies  = 20
	paperRateWindow = 15 * time.Minute
	paperRateJobs   = 10
	// Sheets of paper: per document, and per person per day. Staff who
	// control printers are not limited.
	paperMaxSheetsPerJob = 60
	paperMaxSheetsPerDay = 120
	// How long a submit may take once started, whether or not the browser
	// is still waiting: a job CUPS has taken must always be recorded.
	paperSubmitTimeout = 2 * time.Minute
	paperPollEvery     = 8 * time.Second
	paperStatusMaxAge  = 10 * time.Second
	paperPrinterWait   = 15 * time.Second // a waking printer answers slowly
	paperFirstWait     = 6 * time.Second  // the first check after a restart
)

// Job states as the site shows them.
const (
	PaperQueued    = "queued"
	PaperPrinting  = "printing"
	PaperDone      = "done"
	PaperFailed    = "failed"
	PaperCancelled = "cancelled"
)

var errPaperRate = errors.New("too many documents in a short time")

// PaperJob is one document sent to the paper printer.
type PaperJob struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"-"`
	UserID    uint      `json:"-" gorm:"index"`
	UserName  string    `json:"user_name"`
	FileName  string    `json:"file_name"`
	Copies    int       `json:"copies"`
	Color     bool      `json:"color"`
	Sides     string    `json:"sides"`
	Pages     string    `json:"pages"`
	// Summary is the other settings in words ("A4, 2 per sheet, draft")
	Summary   string `json:"summary"`
	CupsJobID int    `json:"-" gorm:"index"`
	State     string `json:"state" gorm:"index"`
	Detail    string `json:"detail"`
	Sheets    int    `json:"sheets"`
	// Planned is the sheet count worked out before printing, used for the
	// daily allowance
	Planned int        `json:"planned"`
	EndedAt *time.Time `json:"ended_at"`
}

// PaperConfig is the PAPER_PRINTER setting.
type PaperConfig struct {
	Name string
	Host string
	// CupsURL is the queue's http:// address inside the compose network.
	CupsURL string
	// PrinterURL is the printer's own IPP endpoint, for status.
	PrinterURL string
}

// parsePaperConfig reads "Name|host". The host may carry a port.
func parsePaperConfig(raw, cupsURL string) (PaperConfig, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return PaperConfig{}, false
	}
	name, host, ok := strings.Cut(raw, "|")
	name, host = strings.TrimSpace(name), strings.TrimSpace(host)
	if !ok || name == "" || host == "" || strings.ContainsAny(host, "/ ") {
		log.Printf("PAPER_PRINTER should be Name|host, got %q; the paper printer is off", raw)
		return PaperConfig{}, false
	}
	if !strings.Contains(host, ":") {
		host += ":631"
	}
	if cupsURL == "" {
		cupsURL = "http://cups:631/printers/" + paperQueue
	}
	return PaperConfig{Name: name, Host: host, CupsURL: cupsURL,
		PrinterURL: "http://" + host + "/ipp/print"}, true
}

// PaperStatus is what the page shows about the printer.
type PaperStatus struct {
	Configured bool       `json:"configured"`
	Name       string     `json:"name"`
	Model      string     `json:"model"`
	Online     bool       `json:"online"`
	State      string     `json:"state"` // idle, printing, stopped, offline
	Message    string     `json:"message"`
	Reasons    []string   `json:"reasons"`
	Inks       []PaperInk `json:"inks"`
	Duplex     bool       `json:"duplex"`
	Color      bool       `json:"color"`
	Queued     int        `json:"queued"`
	QueueReady bool       `json:"queue_ready"`
	CheckedAt  time.Time  `json:"checked_at"`
}

// PaperInk is one ink tank.
type PaperInk struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Level int    `json:"level"` // percent, -1 when unknown
}

// PaperPrinter sends jobs and keeps their log current.
type PaperPrinter struct {
	cfg    PaperConfig
	db     *gorm.DB
	client *http.Client
	// wakeAddr is where wake knocks; empty means the printer's port 80.
	wakeAddr string

	mu         sync.Mutex
	status     PaperStatus
	refreshing chan struct{} // closed when the running status read ends
	caps       PaperCaps

	// updateRow saves changes to a job row; tests replace it
	updateRow func(job *PaperJob, updates map[string]any)
}

func (pp *PaperPrinter) saveJob(job *PaperJob, updates map[string]any) {
	if pp.updateRow != nil {
		pp.updateRow(job, updates)
		return
	}
	pp.db.Model(job).Updates(updates)
}

func loadPaperPrinter(db *gorm.DB) *PaperPrinter {
	cfg, ok := parsePaperConfig(os.Getenv("PAPER_PRINTER"), os.Getenv("PAPER_CUPS_URL"))
	if !ok {
		return nil
	}
	pp := &PaperPrinter{cfg: cfg, db: db}
	pp.client = pp.defaultClient()
	log.Printf("Paper printer %s at %s, printing through %s", cfg.Name, cfg.Host, cfg.CupsURL)
	go pp.followJobs()
	return pp
}

// defaultClient allows for a large document going up a slow link.
func (pp *PaperPrinter) defaultClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second}
}

// ippURI is the printer-uri to put in a request sent to an http:// address.
func ippURI(httpURL string) string {
	return "ipp://" + strings.TrimPrefix(httpURL, "http://")
}

// Status reads the printer, cached briefly since every open page polls it.
//
// The Brother can take several seconds to answer while it wakes from sleep,
// so a page never waits for that: a stale status is returned at once while a
// fresh one is read in the background, and only the very first check waits
// (briefly; if it is still going the page sees "checking" and polls again).
func (pp *PaperPrinter) Status(ctx context.Context) PaperStatus {
	pp.mu.Lock()
	cached := pp.status
	fresh := !cached.CheckedAt.IsZero() && time.Since(cached.CheckedAt) < paperStatusMaxAge
	var done chan struct{}
	if !fresh {
		done = pp.startRefresh()
	}
	pp.mu.Unlock()
	if fresh || !cached.CheckedAt.IsZero() {
		return cached
	}
	select {
	case <-done:
	case <-time.After(paperFirstWait):
	case <-ctx.Done():
	}
	pp.mu.Lock()
	defer pp.mu.Unlock()
	if pp.status.CheckedAt.IsZero() {
		return PaperStatus{Configured: true, Name: pp.cfg.Name, State: "checking",
			Message: "Checking the printer…", Reasons: []string{}, Inks: []PaperInk{}}
	}
	return pp.status
}

// startRefresh starts one background status read, or returns the one already
// running. pp.mu must be held.
func (pp *PaperPrinter) startRefresh() chan struct{} {
	if pp.refreshing != nil {
		return pp.refreshing
	}
	done := make(chan struct{})
	pp.refreshing = done
	go func() {
		st := pp.readStatus(context.Background())
		pp.mu.Lock()
		pp.status, pp.refreshing = st, nil
		pp.mu.Unlock()
		close(done)
	}()
	return done
}

// readStatus asks the printer and the CUPS queue, side by side, each with
// its own time limit: a sleepy printer must not make the queue look broken.
func (pp *PaperPrinter) readStatus(ctx context.Context) PaperStatus {
	st := PaperStatus{Configured: true, Name: pp.cfg.Name, State: "offline",
		Reasons: []string{}, Inks: []PaperInk{}}
	wanted := []string{"printer-state", "printer-state-reasons", "printer-state-message",
		"printer-make-and-model", "marker-names", "marker-levels", "marker-colors",
		"sides-supported", "print-color-mode-supported", "queued-job-count", "printer-is-accepting-jobs"}

	var (
		wg        sync.WaitGroup
		resp, q   ippResponse
		err, qerr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		// The printer itself is the truth about paper, ink and errors.
		pctx, cancel := context.WithTimeout(ctx, paperPrinterWait)
		defer cancel()
		resp, err = ippDo(pctx, pp.client, pp.cfg.PrinterURL, encodeIPPRequest(ippOpGetPrinterAttributes, []ippAttr{
			ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.PrinterURL)),
			ippString(ippTagKeyword, "requested-attributes", wanted...),
		}, nil), nil)
	}()
	go func() {
		defer wg.Done()
		// The CUPS queue knows how many jobs are waiting and whether it is set up.
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		q, qerr = ippDo(qctx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpGetPrinterAttributes, []ippAttr{
			ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
			ippString(ippTagKeyword, "requested-attributes", "queued-job-count", "printer-is-accepting-jobs",
				"sides-supported", "print-color-mode-supported", "marker-names", "marker-levels", "marker-colors"),
		}, nil), nil)
	}()
	wg.Wait()

	if err == nil {
		st.Online = true
		applyPrinterAttrs(&st, resp)
	}
	if qerr == nil {
		st.QueueReady = len(q.Attrs["printer-is-accepting-jobs"]) == 0 || q.num("printer-is-accepting-jobs") == 1
		st.Queued = q.num("queued-job-count")
		if !st.Online {
			// Last known supplies and capabilities, from the queue
			applyPrinterAttrs(&st, q)
			st.State, st.Message, st.Reasons = "offline", "", []string{}
		}
	}
	if !st.Online && pp.wake(ctx) {
		st.State, st.Message = "asleep", "The printer is waking up. Jobs wait in the queue and print once it's ready."
	}
	st.CheckedAt = time.Now()
	return st
}

// wake knocks on the printer's web page. The Brother drops off IPP in deep
// sleep but still answers on port 80, and that request wakes it; IPP is back
// a few seconds later. True means something answered, so it is asleep rather
// than switched off or unplugged.
func (pp *PaperPrinter) wake(ctx context.Context) bool {
	addr := pp.wakeAddr
	if addr == "" {
		host, _, err := net.SplitHostPort(pp.cfg.Host)
		if err != nil {
			host = pp.cfg.Host
		}
		if host == "" {
			return false
		}
		addr = net.JoinHostPort(host, "80")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		return false
	}
	resp, err := pp.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

func applyPrinterAttrs(st *PaperStatus, r ippResponse) {
	switch r.num("printer-state") {
	case 3:
		st.State = "idle"
	case 4:
		st.State = "printing"
	case 5:
		st.State = "stopped"
	}
	if m := r.str("printer-make-and-model"); m != "" {
		st.Model = m
	}
	st.Message = r.str("printer-state-message")
	st.Reasons = []string{}
	for _, reason := range r.strs("printer-state-reasons") {
		if reason != "none" && reason != "" {
			st.Reasons = append(st.Reasons, reason)
		}
	}
	names, levels, colors := r.strs("marker-names"), r.nums("marker-levels"), r.strs("marker-colors")
	if len(names) > 0 {
		st.Inks = st.Inks[:0]
		for i, n := range names {
			ink := PaperInk{Name: n, Level: -1}
			if i < len(levels) && levels[i] >= 0 {
				ink.Level = levels[i]
			}
			if i < len(colors) {
				ink.Color = colors[i]
			}
			st.Inks = append(st.Inks, ink)
		}
	}
	for _, s := range r.strs("sides-supported") {
		if strings.HasPrefix(s, "two-sided") {
			st.Duplex = true
		}
	}
	for _, c := range r.strs("print-color-mode-supported") {
		if c == "color" {
			st.Color = true
		}
	}
}

var pageRangesPattern = regexp.MustCompile(`^\d{1,4}(-\d{1,4})?(,\d{1,4}(-\d{1,4})?){0,19}$`)

// parsePageRanges reads "1-3,5" into ranges. Empty means every page.
func parsePageRanges(s string) ([][2]int, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	if s == "" {
		return nil, nil
	}
	if !pageRangesPattern.MatchString(s) {
		return nil, fmt.Errorf("pages should look like 1-4, 7")
	}
	var out [][2]int
	for _, part := range strings.Split(s, ",") {
		lo, hi, found := strings.Cut(part, "-")
		a, _ := strconv.Atoi(lo)
		b := a
		if found {
			b, _ = strconv.Atoi(hi)
		}
		if a < 1 || b < a {
			return nil, fmt.Errorf("page range %q is not valid", part)
		}
		out = append(out, [2]int{a, b})
	}
	return out, nil
}

// sniffDocument names the format from the first bytes; the file name is not
// trusted for it.
func sniffDocument(data []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return "application/pdf", true
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", true
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg", true
	}
	return "", false
}

// cleanJobName keeps a file name printable for the queue and the log.
func cleanJobName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	// IPP names are at most 255 bytes; cut at a character boundary well
	// inside that, so a long CJK or emoji name cannot get the job refused.
	if len(name) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut]
	}
	if name == "" || name == "." || name == "/" {
		name = "document"
	}
	return name
}

// userLocks serialises one person's submits, so the rate and sheet checks
// and the job they let through cannot be raced by parallel uploads.
var userLocks sync.Map // uint -> *sync.Mutex

func lockUser(id uint) func() {
	m, _ := userLocks.LoadOrStore(id, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// prepare checks the settings against the printer and lays the document out.
func (pp *PaperPrinter) prepare(ctx context.Context, u *paperUpload, s *PaperSettings) (PaperCaps, *PaperSize, paperLayout, error) {
	caps := pp.Caps(ctx)
	if err := s.normalise(caps, u.Photo); err != nil {
		return caps, nil, paperLayout{}, err
	}
	size := caps.size(s.Media)
	layout, err := layoutDocument(*s, size, u.Pages)
	return caps, size, layout, err
}

// checkLimits applies the rate and sheet limits to someone who is not staff.
func (pp *PaperPrinter) checkLimits(me authUser, sheets int) error {
	var recent int64
	pp.db.Model(&PaperJob{}).Where("user_id = ? AND created_at > ?", me.ID, time.Now().Add(-paperRateWindow)).Count(&recent)
	if recent >= paperRateJobs {
		return errPaperRate
	}
	if sheets > paperMaxSheetsPerJob {
		return fmt.Errorf("that is %d sheets; one print can be at most %d - choose fewer pages or copies, or ask a staff member", sheets, paperMaxSheetsPerJob)
	}
	used := pp.sheetsToday(me.ID)
	if used+sheets > paperMaxSheetsPerDay {
		return fmt.Errorf("that is %d sheets, and you have used %d of your %d for the last 24 hours - ask a staff member if you need more", sheets, used, paperMaxSheetsPerDay)
	}
	return nil
}

// sheetsToday is the paper someone has used in the last 24 hours.
func (pp *PaperPrinter) sheetsToday(userID uint) int {
	var today int64
	pp.db.Model(&PaperJob{}).Where("user_id = ? AND created_at > ? AND state <> ?", userID, time.Now().Add(-24*time.Hour), PaperCancelled).
		Select("COALESCE(SUM(planned), 0)").Scan(&today)
	return int(today)
}

// Submit lays out an uploaded document, hands it to the queue and logs it.
// staff skips the rate and sheet limits.
func (pp *PaperPrinter) Submit(ctx context.Context, me authUser, staff bool, u *paperUpload, s PaperSettings) (PaperJob, error) {
	// Once the document is on its way it is finished even if the browser
	// goes away: otherwise CUPS could take a job the log never records, and
	// the sender would retry and print it twice.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), paperSubmitTimeout)
	defer cancel()

	caps, size, layout, err := pp.prepare(ctx, u, &s)
	if err != nil {
		return PaperJob{}, err
	}
	sheets := countSheets(layout, s.Copies)

	unlock := lockUser(me.ID)
	defer unlock()
	if !staff {
		if err := pp.checkLimits(me, sheets); err != nil {
			return PaperJob{}, err
		}
	}

	document, err := impose(ctx, u.Path, layout, printSides(layout, s), !s.Color)
	if err != nil {
		return PaperJob{}, err
	}

	resp, err := ippDo(ctx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpPrintJob, []ippAttr{
		ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
		ippString(ippTagName, "requesting-user-name", fmt.Sprintf("rrc-%d", me.ID)),
		ippString(ippTagName, "job-name", u.Name),
		ippString(ippTagMimeType, "document-format", "application/pdf"),
	}, s.ippAttrs(size)), bytes.NewReader(document))
	if err != nil {
		log.Printf("paper: print job from %s failed: %v", me.Name, err)
		return PaperJob{}, fmt.Errorf("the print queue did not take the job - try again, or tell a staff member if it keeps failing")
	}
	jobID := resp.num("job-id")
	if jobID <= 0 {
		log.Printf("paper: CUPS took %s from %s but gave no job id", u.Name, me.Name)
		return PaperJob{}, fmt.Errorf("the print queue answered oddly - check the printer before sending it again")
	}

	pages := ""
	switch s.PageSet {
	case "range":
		pages = strings.ReplaceAll(s.Pages, " ", "")
	case "odd", "even":
		pages = s.PageSet
	}
	record := PaperJob{UserID: me.ID, UserName: me.Name, FileName: u.Name, Copies: s.Copies,
		Color: s.Color, Sides: s.Sides, Pages: pages, Summary: s.summary(caps),
		CupsJobID: jobID, State: PaperQueued, Planned: sheets}
	if err := pp.db.Create(&record).Error; err != nil {
		log.Printf("paper: job %d from %s printed but not logged: %v", record.CupsJobID, me.Name, err)
	}
	log.Printf("paper: %s sent %s (%d copies, colour %v, %s, %s, %d sheets) as job %d",
		me.Name, u.Name, s.Copies, s.Color, s.Sides, record.Summary, sheets, record.CupsJobID)
	return record, nil
}

// PaperPreviewSide is one side of a sheet in the preview.
type PaperPreviewSide struct {
	Sheet     int    `json:"sheet"` // 0-based
	Back      bool   `json:"back"`
	Landscape bool   `json:"landscape"`
	Blank     bool   `json:"blank"`
	Image     string `json:"image,omitempty"`
}

// PaperPreview is the dialog's view of a document with some settings.
type PaperPreview struct {
	Settings    PaperSettings      `json:"settings"` // as the server reads them
	TotalPages  int                `json:"total_pages"`
	Selected    int                `json:"selected"`
	Sheets      int                `json:"sheets"`       // per copy
	TotalSheets int                `json:"total_sheets"` // all copies
	Duplex      bool               `json:"duplex"`
	Width       int                `json:"width"` // paper, hundredths of a mm
	Height      int                `json:"height"`
	Margins     [4]int             `json:"margins"`
	Sides       []PaperPreviewSide `json:"sides"`
	// The limits that apply to this person (0: none)
	MaxPerJob int `json:"max_per_job"`
	DayLeft   int `json:"day_left"`
}

const (
	paperPreviewLarge   = 1100
	paperPreviewThumb   = 180
	paperPreviewSheetsN = 12
)

// Preview lays the document out and draws the sides of the sheets asked
// for (at most a dozen per request), from the same layout a print uses.
func (pp *PaperPrinter) Preview(ctx context.Context, me authUser, staff bool, u *paperUpload, s PaperSettings, sheets []int, thumb bool) (PaperPreview, error) {
	_, size, layout, err := pp.prepare(ctx, u, &s)
	if err != nil {
		return PaperPreview{Settings: s, TotalPages: len(u.Pages)}, err
	}
	out := PaperPreview{Settings: s, TotalPages: layout.Total, Selected: layout.Selected, Sheets: layout.Sheets(),
		TotalSheets: countSheets(layout, s.Copies), Duplex: layout.Duplex, Width: size.Width, Height: size.Height,
		Margins: s.margins(size), Sides: []PaperPreviewSide{}}
	if !staff {
		out.MaxPerJob = paperMaxSheetsPerJob
		out.DayLeft = max(paperMaxSheetsPerDay-pp.sheetsToday(me.ID), 0)
	}

	px := paperPreviewLarge
	if thumb {
		px = paperPreviewThumb
	}
	// Everything that changes the drawing, and nothing that does not
	drawn := s
	drawn.Copies, drawn.Collate, drawn.Quality, drawn.MediaType = 0, false, 0, ""
	key, _ := json.Marshal(drawn)

	var missing []int
	seen := map[int]bool{}
	for i, n := range sheets {
		if i >= paperPreviewSheetsN || n < 0 || n >= layout.Sheets() {
			continue
		}
		for j, idx := range layout.sheetSides(n) {
			if seen[idx] {
				continue
			}
			seen[idx] = true
			side := PaperPreviewSide{Sheet: n, Back: j == 1, Landscape: layout.Sides[idx].Landscape, Blank: len(layout.Sides[idx].Cells) == 0}
			if img, ok := u.render(fmt.Sprintf("%s|%d|%d", key, idx, px)); ok {
				side.Image = img
			} else {
				missing = append(missing, idx)
			}
			out.Sides = append(out.Sides, side)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}

	pdf, err := impose(ctx, u.Path, layout, missing, !s.Color)
	if err != nil {
		return out, err
	}
	landscape := make([]bool, len(missing))
	for i, idx := range missing {
		landscape[i] = layout.Sides[idx].Landscape
	}
	images, err := renderSides(ctx, pdf, landscape, px)
	if err != nil {
		return out, err
	}
	rendered := map[int]string{}
	for i, idx := range missing {
		if i < len(images) {
			rendered[idx] = images[i]
			u.keep(fmt.Sprintf("%s|%d|%d", key, idx, px), images[i])
		}
	}
	for i := range out.Sides {
		if out.Sides[i].Image != "" {
			continue
		}
		idx := layout.sheetSides(out.Sides[i].Sheet)[0]
		if out.Sides[i].Back {
			idx++
		}
		out.Sides[i].Image = rendered[idx]
	}
	return out, nil
}

// Cancel stops a job that has not finished.
func (pp *PaperPrinter) Cancel(ctx context.Context, job *PaperJob, by string) error {
	if job.State != PaperQueued && job.State != PaperPrinting {
		return fmt.Errorf("this job has already finished")
	}
	_, err := ippDo(ctx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpCancelJob, []ippAttr{
		ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
		ippInt(ippTagInteger, "job-id", job.CupsJobID),
		ippString(ippTagName, "requesting-user-name", fmt.Sprintf("rrc-%d", job.UserID)),
	}, nil), nil)
	if err != nil {
		var se ippStatusError
		if !asIPPStatus(err, &se) {
			return fmt.Errorf("the print queue could not be reached")
		}
		// CUPS would not cancel it - usually because it has just printed.
		// Record what really happened instead of calling it cancelled.
		log.Printf("paper: cancel of job %d refused: %v", job.CupsJobID, err)
		pp.refreshJob(ctx, job)
		return fmt.Errorf("too late to cancel - it has already gone to the printer")
	}
	now := time.Now()
	job.State, job.EndedAt, job.Detail = PaperCancelled, &now, "Cancelled by "+by
	pp.saveJob(job, map[string]any{"state": job.State, "ended_at": now, "detail": job.Detail})
	log.Printf("paper: job %d (%s) cancelled by %s", job.CupsJobID, job.FileName, by)
	return nil
}

func asIPPStatus(err error, target *ippStatusError) bool {
	se, ok := err.(ippStatusError)
	if ok {
		*target = se
	}
	return ok
}

// followJobs keeps open jobs in the log in step with CUPS.
func (pp *PaperPrinter) followJobs() {
	for {
		time.Sleep(paperPollEvery)
		pp.pollOnce(context.Background())
	}
}

// paperJobState maps an IPP job-state onto the site's states.
func paperJobState(ippState int) string {
	switch ippState {
	case 3, 4: // pending, held
		return PaperQueued
	case 5, 6: // processing, stopped (waiting on the printer)
		return PaperPrinting
	case 7:
		return PaperCancelled
	case 8:
		return PaperFailed
	case 9:
		return PaperDone
	}
	return ""
}

// friendlyReasons turns IPP state keywords into words.
func friendlyReasons(reasons []string) string {
	words := map[string]string{
		"media-empty": "out of paper", "media-needed": "out of paper", "media-jam": "paper jam",
		"marker-supply-empty": "out of ink", "marker-supply-low": "ink is low",
		"door-open": "a cover is open", "cover-open": "a cover is open",
		"offline": "printer is offline", "connecting-to-device": "waiting for the printer",
		"other": "printer error", "input-tray-missing": "paper tray is out",
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range reasons {
		base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(r, "-error"), "-warning"), "-report")
		w, ok := words[base]
		if !ok || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return strings.Join(out, ", ")
}

func (pp *PaperPrinter) pollOnce(ctx context.Context) {
	var open []PaperJob
	if err := pp.db.Where("state IN ?", []string{PaperQueued, PaperPrinting}).Find(&open).Error; err != nil {
		return
	}
	for i := range open {
		pp.refreshJob(ctx, &open[i])
	}
}

// refreshJob brings one job's row in line with CUPS.
func (pp *PaperPrinter) refreshJob(ctx context.Context, job *PaperJob) {
	{
		jobCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := ippDo(jobCtx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpGetJobAttributes, []ippAttr{
			ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
			ippInt(ippTagInteger, "job-id", job.CupsJobID),
			ippString(ippTagKeyword, "requested-attributes", "job-state", "job-state-reasons",
				"job-printer-state-message", "job-impressions-completed", "job-media-sheets-completed"),
		}, nil), nil)
		cancel()

		updates := map[string]any{}
		state := ""
		detail := job.Detail
		if err != nil {
			var se ippStatusError
			if asIPPStatus(err, &se) && se.Status == ippStatusNotFound {
				state, detail = PaperFailed, "The print queue lost this job (it was restarted)"
			} else {
				return // CUPS unreachable: try again next round
			}
		} else {
			state = paperJobState(resp.num("job-state"))
			if sheets := resp.num("job-media-sheets-completed"); sheets > 0 {
				updates["sheets"] = sheets
			} else if imp := resp.num("job-impressions-completed"); imp > 0 {
				updates["sheets"] = imp
			}
			reasons := friendlyReasons(resp.strs("job-state-reasons"))
			if reasons == "" && state == PaperFailed {
				// CUPS's own plumbing messages ("Failed to connect to system
				// bus") are not the printer's reason; leave those out.
				if msg := resp.str("job-printer-state-message"); !strings.Contains(strings.ToLower(msg), "system bus") {
					reasons = msg
				}
			}
			if state == PaperQueued || state == PaperPrinting {
				// While waiting, say on what - the printer's own reasons
				// are the useful part ("out of paper").
				if pr := friendlyReasons(pp.Status(ctx).Reasons); pr != "" {
					reasons = pr
				}
			}
			if reasons != "" || state != job.State {
				detail = reasons
			}
		}
		if state == "" {
			return
		}
		if state != job.State {
			updates["state"] = state
		}
		if detail != job.Detail {
			updates["detail"] = detail
		}
		finished := state == PaperDone || state == PaperFailed || state == PaperCancelled
		if finished {
			now := time.Now()
			updates["ended_at"] = now
		}
		if len(updates) == 0 {
			return
		}
		previous := job.State
		pp.saveJob(job, updates)
		job.State, job.Detail = state, detail
		if state == PaperFailed && previous != PaperFailed {
			why := detail
			if why == "" {
				why = "the printer gave no reason"
			}
			notify(pp.db, []uint{job.UserID}, fmt.Sprintf("Your paper print %s failed: %s", job.FileName, why), "/paper")
			log.Printf("paper: job %d (%s) failed: %s", job.CupsJobID, job.FileName, why)
		}
	}
}

// registerPaperRoutes adds the paper printer's API. pp may be nil, in which
// case the page reports it as not set up. Everything needs an account.
func registerPaperRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, pp *PaperPrinter) {
	requireLogin := authMiddleware(db, sessions)
	paper := api.Group("/paper", requireLogin)

	paper.GET("", func(c *gin.Context) {
		if pp == nil {
			c.JSON(200, PaperStatus{Configured: false, Reasons: []string{}, Inks: []PaperInk{}})
			return
		}
		c.JSON(200, pp.Status(c.Request.Context()))
	})

	// What the print dialog may offer: paper sizes and types, qualities,
	// two-sided, colour, and the combinations the printer refuses.
	paper.GET("/options", func(c *gin.Context) {
		if pp == nil {
			c.JSON(404, gin.H{"error": "No paper printer is set up"})
			return
		}
		c.JSON(200, pp.Caps(c.Request.Context()))
	})

	// Your own jobs; staff who control printers can ask for everyone's.
	paper.GET("/jobs", func(c *gin.Context) {
		me := currentUser(c)
		q := db.Order("id DESC").Limit(50)
		if !(c.Query("all") == "1" && me.can(PermManagePrinters)) {
			q = q.Where("user_id = ?", me.ID)
		}
		jobs := []PaperJob{}
		if err := q.Find(&jobs).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load print jobs"})
			return
		}
		c.JSON(200, jobs)
	})

	canPrint := func(c *gin.Context) (authUser, bool) {
		me := currentUser(c)
		if pp == nil {
			c.JSON(404, gin.H{"error": "No paper printer is set up"})
			return me, false
		}
		if !me.can(PermPrintPaper) {
			c.JSON(403, gin.H{"error": "Your account is not allowed to print documents"})
			return me, false
		}
		return me, true
	}

	// readUpload takes the file of a multipart request into the store.
	readUpload := func(c *gin.Context, me authUser) (*paperUpload, bool) {
		header, err := c.FormFile("file")
		if err != nil {
			if bodyTooLarge(err) {
				c.JSON(413, gin.H{"error": fmt.Sprintf("Files can be at most %d MB", paperMaxBytes>>20)})
				return nil, false
			}
			c.JSON(400, gin.H{"error": "Choose a file to print"})
			return nil, false
		}
		if header.Size > paperMaxBytes {
			c.JSON(413, gin.H{"error": fmt.Sprintf("Files can be at most %d MB", paperMaxBytes>>20)})
			return nil, false
		}
		f, err := header.Open()
		if err != nil {
			c.JSON(400, gin.H{"error": "Could not read the file"})
			return nil, false
		}
		data, err := io.ReadAll(io.LimitReader(f, paperMaxBytes+1))
		f.Close()
		if err != nil || len(data) > paperMaxBytes {
			c.JSON(400, gin.H{"error": "Could not read the file"})
			return nil, false
		}
		if len(data) == 0 {
			c.JSON(400, gin.H{"error": "The file is empty"})
			return nil, false
		}
		u, err := paperStore.add(c.Request.Context(), me.ID, header.Filename, data)
		if err != nil {
			c.JSON(422, gin.H{"error": sentence(err.Error())})
			return nil, false
		}
		return u, true
	}

	// Upload a document to the dialog once; previews and the print refer to
	// it by id.
	paper.POST("/uploads", limitBody(paperMaxBytes+1<<20), func(c *gin.Context) {
		me, ok := canPrint(c)
		if !ok {
			return
		}
		u, ok := readUpload(c, me)
		if !ok {
			return
		}
		first := u.Pages[0]
		c.JSON(200, gin.H{"id": u.ID, "name": u.Name, "photo": u.Photo, "pages": len(u.Pages),
			"landscape": first.W > first.H})
	})

	// The preview: the sheets asked for, drawn from the same layout a print
	// uses, plus the sheet count.
	paper.POST("/preview", func(c *gin.Context) {
		me, ok := canPrint(c)
		if !ok {
			return
		}
		var body struct {
			Upload   string        `json:"upload"`
			Settings PaperSettings `json:"settings"`
			Sheets   []int         `json:"sheets"`
			Thumb    bool          `json:"thumb"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(400, gin.H{"error": "The preview request could not be read"})
			return
		}
		u := paperStore.get(body.Upload, me.ID)
		if u == nil {
			c.JSON(410, gin.H{"error": "The file is no longer on the server. Choose it again.", "code": "upload_gone"})
			return
		}
		// One preview at a time per server: each runs Ghostscript and poppler
		// on a stranger's PDF, which can take a while and a lot of memory.
		select {
		case previewSlot <- struct{}{}:
			defer func() { <-previewSlot }()
		case <-c.Request.Context().Done():
			return
		}
		preview, err := pp.Preview(c.Request.Context(), me, me.can(PermManagePrinters), u, body.Settings, body.Sheets, body.Thumb)
		if err != nil {
			c.JSON(422, gin.H{"error": sentence(err.Error()), "preview": preview})
			return
		}
		c.JSON(200, preview)
	})

	// Print: an upload by id with settings (JSON), or a file with settings
	// in one multipart request.
	paper.POST("/jobs", limitBody(paperMaxBytes+1<<20), func(c *gin.Context) {
		me, ok := canPrint(c)
		if !ok {
			return
		}
		var u *paperUpload
		var settings PaperSettings
		if strings.HasPrefix(c.ContentType(), "multipart/") {
			var err error
			if settings, err = parsePaperSettings(c.PostForm("settings")); err != nil {
				c.JSON(400, gin.H{"error": sentence(err.Error())})
				return
			}
			if u, ok = readUpload(c, me); !ok {
				return
			}
		} else {
			var body struct {
				Upload   string        `json:"upload"`
				Settings PaperSettings `json:"settings"`
			}
			if err := c.ShouldBindJSON(&body); err != nil {
				c.JSON(400, gin.H{"error": "The print request could not be read"})
				return
			}
			settings = body.Settings
			if u = paperStore.get(body.Upload, me.ID); u == nil {
				c.JSON(410, gin.H{"error": "The file is no longer on the server. Choose it again.", "code": "upload_gone"})
				return
			}
		}

		job, err := pp.Submit(c.Request.Context(), me, me.can(PermManagePrinters), u, settings)
		if errors.Is(err, errPaperRate) {
			c.JSON(429, gin.H{"error": "You have sent a lot of documents in a short time. Wait a few minutes and try again."})
			return
		}
		if err != nil {
			c.JSON(400, gin.H{"error": sentence(err.Error())})
			return
		}
		paperStore.drop(u.ID)
		c.JSON(200, job)
	})

	paper.POST("/jobs/:id/cancel", func(c *gin.Context) {
		me := currentUser(c)
		if pp == nil {
			c.JSON(404, gin.H{"error": "No paper printer is set up"})
			return
		}
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil {
			c.JSON(404, gin.H{"error": "Print job not found"})
			return
		}
		var job PaperJob
		if err := db.First(&job, "id = ?", id).Error; err != nil {
			c.JSON(404, gin.H{"error": "Print job not found"})
			return
		}
		if job.UserID != me.ID && !me.can(PermManagePrinters) {
			c.JSON(403, gin.H{"error": "You can only cancel your own prints"})
			return
		}
		if err := pp.Cancel(c.Request.Context(), &job, me.Name); err != nil {
			c.JSON(400, gin.H{"error": sentence(err.Error())})
			return
		}
		c.JSON(200, job)
	})
}

// sentence makes an error read as a sentence on the page: capital first
// letter and a full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}
