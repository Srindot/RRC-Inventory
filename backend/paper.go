package main

// The paper (2D) printer: a Brother DCP-T730DW ink tank printer on the lab
// network.
//
// Documents go through a CUPS container (cups/ in the repo), which turns a
// PDF or a photo into whatever the printer accepts using its driverless IPP
// Everywhere support - the printer itself cannot read a PDF. The site keeps
// its own log of who printed what, follows each job in CUPS so a failure (out
// of paper, a jam) reaches the person who sent it, and reads the printer's
// state and ink levels straight from the printer.
//
// Configured with PAPER_PRINTER=Name|host in .env; unset hides the page.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	paperQueue        = "paper"
	paperMaxBytes     = 25 << 20
	paperMaxCopies    = 20
	paperRateWindow   = 15 * time.Minute
	paperRateJobs     = 10
	paperPollEvery    = 8 * time.Second
	paperStatusMaxAge = 10 * time.Second
	paperMedia        = "iso_a4_210x297mm"
)

// Job states as the site shows them.
const (
	PaperQueued    = "queued"
	PaperPrinting  = "printing"
	PaperDone      = "done"
	PaperFailed    = "failed"
	PaperCancelled = "cancelled"
)

// PaperJob is one document sent to the paper printer.
type PaperJob struct {
	ID        uint       `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"-"`
	UserID    uint       `json:"-" gorm:"index"`
	UserName  string     `json:"user_name"`
	FileName  string     `json:"file_name"`
	Copies    int        `json:"copies"`
	Color     bool       `json:"color"`
	Sides     string     `json:"sides"`
	Pages     string     `json:"pages"`
	CupsJobID int        `json:"-" gorm:"index"`
	State     string     `json:"state" gorm:"index"`
	Detail    string     `json:"detail"`
	Sheets    int        `json:"sheets"`
	EndedAt   *time.Time `json:"ended_at"`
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

	mu     sync.Mutex
	status PaperStatus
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
func (pp *PaperPrinter) Status(ctx context.Context) PaperStatus {
	pp.mu.Lock()
	cached := pp.status
	pp.mu.Unlock()
	if !cached.CheckedAt.IsZero() && time.Since(cached.CheckedAt) < paperStatusMaxAge {
		return cached
	}

	st := PaperStatus{Configured: true, Name: pp.cfg.Name, State: "offline",
		Reasons: []string{}, Inks: []PaperInk{}, CheckedAt: time.Now()}
	wanted := []string{"printer-state", "printer-state-reasons", "printer-state-message",
		"printer-make-and-model", "marker-names", "marker-levels", "marker-colors",
		"sides-supported", "print-color-mode-supported", "queued-job-count", "printer-is-accepting-jobs"}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// The printer itself is the truth about paper, ink and errors.
	resp, err := ippDo(ctx, pp.client, pp.cfg.PrinterURL, encodeIPPRequest(ippOpGetPrinterAttributes, []ippAttr{
		ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.PrinterURL)),
		ippString(ippTagKeyword, "requested-attributes", wanted...),
	}, nil), nil)
	if err == nil {
		st.Online = true
		applyPrinterAttrs(&st, resp)
	}

	// The CUPS queue knows how many jobs are waiting and whether it is set up.
	if q, qerr := ippDo(ctx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpGetPrinterAttributes, []ippAttr{
		ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
		ippString(ippTagKeyword, "requested-attributes", "queued-job-count", "printer-is-accepting-jobs",
			"sides-supported", "print-color-mode-supported", "marker-names", "marker-levels", "marker-colors"),
	}, nil), nil); qerr == nil {
		st.QueueReady = len(q.Attrs["printer-is-accepting-jobs"]) == 0 || q.num("printer-is-accepting-jobs") == 1
		st.Queued = q.num("queued-job-count")
		if !st.Online {
			// Last known supplies and capabilities, from the queue
			applyPrinterAttrs(&st, q)
			st.State, st.Message, st.Reasons = "offline", "", []string{}
		}
	}

	pp.mu.Lock()
	pp.status = st
	pp.mu.Unlock()
	return st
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

// PaperRequest is one document and how to print it.
type PaperRequest struct {
	FileName string
	Data     []byte
	Copies   int
	Color    bool
	Sides    string
	Pages    string
}

var pageRangesPattern = regexp.MustCompile(`^\d{1,4}(-\d{1,4})?(,\d{1,4}(-\d{1,4})?){0,19}$`)

// parsePageRanges reads "1-3,5" into ranges. Empty means every page.
func parsePageRanges(s string) ([][2]int, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	if s == "" {
		return nil, nil
	}
	if !pageRangesPattern.MatchString(s) {
		return nil, fmt.Errorf("pages should look like 1-3,5")
	}
	var out [][2]int
	last := 0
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
		// IPP wants them ascending and not overlapping
		if a <= last {
			return nil, fmt.Errorf("list page ranges in order without overlaps")
		}
		last = b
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
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	if name == "" || name == "." || name == "/" {
		name = "document"
	}
	return name
}

// validate checks a request before anything is sent.
func (req *PaperRequest) validate(st PaperStatus) ([][2]int, string, error) {
	if len(req.Data) == 0 {
		return nil, "", fmt.Errorf("the file is empty")
	}
	format, ok := sniffDocument(req.Data)
	if !ok {
		return nil, "", fmt.Errorf("only PDF, PNG and JPEG files can be printed - save other documents as PDF first")
	}
	if req.Copies == 0 {
		req.Copies = 1
	}
	if req.Copies < 1 || req.Copies > paperMaxCopies {
		return nil, "", fmt.Errorf("copies must be between 1 and %d", paperMaxCopies)
	}
	switch req.Sides {
	case "", "one-sided":
		req.Sides = "one-sided"
	case "two-sided-long-edge", "two-sided-short-edge":
		if !st.Duplex {
			return nil, "", fmt.Errorf("this printer cannot print on both sides")
		}
	default:
		return nil, "", fmt.Errorf("unknown sides setting %q", req.Sides)
	}
	ranges, err := parsePageRanges(req.Pages)
	if err != nil {
		return nil, "", err
	}
	if ranges != nil && format != "application/pdf" {
		return nil, "", fmt.Errorf("page ranges only apply to PDFs")
	}
	req.FileName = cleanJobName(req.FileName)
	return ranges, format, nil
}

// Submit hands a document to the queue and logs it.
func (pp *PaperPrinter) Submit(ctx context.Context, me authUser, req PaperRequest) (PaperJob, error) {
	ranges, format, err := req.validate(pp.Status(ctx))
	if err != nil {
		return PaperJob{}, err
	}

	colorMode := "monochrome"
	if req.Color {
		colorMode = "color"
	}
	job := []ippAttr{
		ippInt(ippTagInteger, "copies", req.Copies),
		ippString(ippTagKeyword, "sides", req.Sides),
		ippString(ippTagKeyword, "print-color-mode", colorMode),
		ippString(ippTagKeyword, "media", paperMedia),
	}
	if ranges != nil {
		job = append(job, ippRanges("page-ranges", ranges))
	}
	if format != "application/pdf" {
		// Photos and screenshots: shrink or grow to the page, keep the shape.
		job = append(job, ippString(ippTagKeyword, "print-scaling", "fit"))
	}

	resp, err := ippDo(ctx, pp.client, pp.cfg.CupsURL, encodeIPPRequest(ippOpPrintJob, []ippAttr{
		ippString(ippTagURI, "printer-uri", ippURI(pp.cfg.CupsURL)),
		ippString(ippTagName, "requesting-user-name", fmt.Sprintf("rrc-%d", me.ID)),
		ippString(ippTagName, "job-name", req.FileName),
		ippString(ippTagMimeType, "document-format", format),
	}, job), bytes.NewReader(req.Data))
	if err != nil {
		log.Printf("paper: print job from %s failed: %v", me.Name, err)
		return PaperJob{}, fmt.Errorf("the print queue did not take the job - try again, or tell a staff member if it keeps failing")
	}

	record := PaperJob{UserID: me.ID, UserName: me.Name, FileName: req.FileName, Copies: req.Copies,
		Color: req.Color, Sides: req.Sides, Pages: strings.ReplaceAll(req.Pages, " ", ""),
		CupsJobID: resp.num("job-id"), State: PaperQueued}
	if err := pp.db.Create(&record).Error; err != nil {
		log.Printf("paper: job %d from %s printed but not logged: %v", record.CupsJobID, me.Name, err)
	}
	log.Printf("paper: %s sent %s (%d copies, %s, %s) as job %d",
		me.Name, req.FileName, req.Copies, colorMode, req.Sides, record.CupsJobID)
	return record, nil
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
		// Already gone or finished in CUPS: the poller will record how.
		log.Printf("paper: cancel of job %d: %v", job.CupsJobID, err)
	}
	now := time.Now()
	job.State, job.EndedAt, job.Detail = PaperCancelled, &now, "Cancelled by "+by
	pp.db.Model(job).Updates(map[string]any{"state": job.State, "ended_at": now, "detail": job.Detail})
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
		job := &open[i]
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
				continue // CUPS unreachable: try again next round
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
				reasons = resp.str("job-printer-state-message")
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
			continue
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
			continue
		}
		pp.db.Model(job).Updates(updates)
		if state == PaperFailed && job.State != PaperFailed {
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
// case the page reports it as not set up.
func registerPaperRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, pp *PaperPrinter) {
	requireLogin := authMiddleware(db, sessions)

	// Status is public, like the 3D printers': nothing in it names anyone.
	api.GET("/paper", func(c *gin.Context) {
		if pp == nil {
			c.JSON(200, PaperStatus{Configured: false, Reasons: []string{}, Inks: []PaperInk{}})
			return
		}
		c.JSON(200, pp.Status(c.Request.Context()))
	})

	paper := api.Group("/paper", requireLogin)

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

	paper.POST("/jobs", limitBody(paperMaxBytes+1<<20), func(c *gin.Context) {
		me := currentUser(c)
		if pp == nil {
			c.JSON(404, gin.H{"error": "No paper printer is set up"})
			return
		}
		if !me.can(PermPrintPaper) {
			c.JSON(403, gin.H{"error": "Your account is not allowed to print documents"})
			return
		}
		if !me.can(PermManagePrinters) {
			var recent int64
			db.Model(&PaperJob{}).Where("user_id = ? AND created_at > ?", me.ID, time.Now().Add(-paperRateWindow)).Count(&recent)
			if recent >= paperRateJobs {
				c.JSON(429, gin.H{"error": "You have sent a lot of documents in a short time. Wait a few minutes and try again."})
				return
			}
		}

		header, err := c.FormFile("file")
		if err != nil {
			c.JSON(400, gin.H{"error": "Choose a file to print"})
			return
		}
		if header.Size > paperMaxBytes {
			c.JSON(413, gin.H{"error": fmt.Sprintf("Files can be at most %d MB", paperMaxBytes>>20)})
			return
		}
		f, err := header.Open()
		if err != nil {
			c.JSON(400, gin.H{"error": "Could not read the file"})
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, paperMaxBytes+1))
		f.Close()
		if err != nil || len(data) > paperMaxBytes {
			c.JSON(400, gin.H{"error": "Could not read the file"})
			return
		}
		copies, _ := strconv.Atoi(c.DefaultPostForm("copies", "1"))

		job, err := pp.Submit(c.Request.Context(), me, PaperRequest{
			FileName: header.Filename, Data: data, Copies: copies,
			Color: c.PostForm("color") == "true", Sides: c.PostForm("sides"), Pages: c.PostForm("pages"),
		})
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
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
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, job)
	})
}
