package main

// Talks to the lab's Bambu Lab P1S printers over their local network protocol:
//
//   * status - MQTT over TLS on port 8883, user "bblp" + the printer's LAN
//     access code. The printer publishes JSON on device/<serial>/report.
//   * camera - a plain TLS socket on port 6000. After an 80 byte auth packet
//     the printer streams JPEG frames, each preceded by a 16 byte header whose
//     first 4 bytes are the payload length. Roughly one frame every 2 seconds.
//
// Commands (stop, pause, resume, light, start) go out on the same MQTT session,
// and only for people with the Control printers permission.
//
// Every connection checks the printer's certificate names it: Bambu signs each
// printer's certificate with its own CA and puts the serial number in the CN
// (checked on all three lab P1S, on ports 8883, 6000 and 990). The CA is not
// published, so the chain cannot be verified, but the CN check stops the access
// code going to some other device that has picked up the printer's address.

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"gorm.io/gorm"
)

const (
	printerMQTTPort   = 8883
	printerCameraPort = 6000
	cameraAuthSize    = 80
	cameraHeaderSize  = 16
	// A frame older than this means the camera has gone quiet
	cameraStaleAfter = 30 * time.Second
	// Reports stop arriving if the printer is switched off or leaves the network
	statusStaleAfter = 2 * time.Minute
)

// PrinterConfig is one printer, as configured in the PRINTERS env var.
type PrinterConfig struct {
	ID         string
	Name       string
	Host       string
	Serial     string
	AccessCode string
}

// PrinterStatus is what the frontend sees. Access codes never appear here.
type PrinterStatus struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Online           bool       `json:"online"`
	State            string     `json:"state"`    // IDLE, RUNNING, FINISH, FAILED, PAUSE
	Progress         int        `json:"progress"` // percent
	RemainingMinutes int        `json:"remaining_minutes"`
	FileName         string     `json:"file_name"`
	NozzleTemp       float64    `json:"nozzle_temp"`
	BedTemp          float64    `json:"bed_temp"`
	ChamberTemp      float64    `json:"chamber_temp"`
	LightOn          bool       `json:"light_on"`
	Faults           []HMSFault `json:"faults"`
	AMS              []AMSUnit  `json:"ams"`
	ExternalSpool    *AMSSlot   `json:"external_spool"`
	CameraOnline     bool       `json:"camera_online"`
	// Reachable but rejecting our credentials - almost always a changed
	// access code, which the printer does when LAN mode is toggled.
	AccessCodeProblem bool    `json:"access_code_problem"`
	UpdatedAt         *string `json:"updated_at"`
	// The last command someone sent from the site (stop, pause, resume,
	// start), so the action is visible rather than silent.
	LastAction   *string `json:"last_action"`
	LastActionBy *string `json:"last_action_by"`
	LastActionAt *string `json:"last_action_at"`
	// Who sent the file being printed (or just finished), when it came
	// through the site. Empty when it was sent from Bambu Studio or a card.
	SentBy *string `json:"sent_by"`
}

// printerReport mirrors the fields we care about from the printer's JSON.
// Every field is a pointer because the printer sends partial updates - a
// missing field means "unchanged", not "zero".
type printerReport struct {
	Print struct {
		GcodeState    *string `json:"gcode_state"`
		Percent       *int    `json:"mc_percent"`
		RemainingTime *int    `json:"mc_remaining_time"`
		SubtaskName   *string `json:"subtask_name"`
		// The printer's last error, as a number. 0x0300400C means the job was
		// cancelled (see bambuPrintCancelled).
		PrintError    *int     `json:"print_error"`
		NozzleTemper  *float64 `json:"nozzle_temper"`
		BedTemper     *float64 `json:"bed_temper"`
		ChamberTemper *float64 `json:"chamber_temper"`

		// Chamber light state, reported as a list of nodes
		LightsReport *[]struct {
			Node string `json:"node"`
			Mode string `json:"mode"`
		} `json:"lights_report"`

		// The AMS spool changer, when one is fitted. Bambu reports most of
		// these as strings, including the numbers.
		AMS *struct {
			AMS []struct {
				ID       string `json:"id"`
				Humidity string `json:"humidity"`
				Temp     string `json:"temp"`
				Tray     []struct {
					ID        string `json:"id"`
					Type      string `json:"tray_type"`
					Color     string `json:"tray_color"`
					SubBrands string `json:"tray_sub_brands"`
					Remain    int    `json:"remain"`
				} `json:"tray"`
			} `json:"ams"`
			TrayNow string `json:"tray_now"`
		} `json:"ams"`

		// The spool feeding directly into the printer, bypassing the AMS
		VTTray *struct {
			ID        string `json:"id"`
			Type      string `json:"tray_type"`
			Color     string `json:"tray_color"`
			SubBrands string `json:"tray_sub_brands"`
			Remain    int    `json:"remain"`
		} `json:"vt_tray"`

		// Health Management System - the printer's own fault list. An empty
		// array means "no faults", which is different from the field being
		// absent, so this stays a pointer.
		HMS *[]struct {
			Attr uint32 `json:"attr"`
			Code uint32 `json:"code"`
		} `json:"hms"`
	} `json:"print"`
}

// AMSSlot is one filament position, either in an AMS unit or the external
// spool holder.
type AMSSlot struct {
	Slot     int    `json:"slot"`
	Material string `json:"material"`
	Color    string `json:"color"`  // #RRGGBB, empty when unknown
	Remain   int    `json:"remain"` // percent, -1 when the printer does not know
	Active   bool   `json:"active"`
	Empty    bool   `json:"empty"`
}

// AMSUnit is one spool changer.
type AMSUnit struct {
	ID       int       `json:"id"`
	Humidity string    `json:"humidity"`
	Temp     string    `json:"temp"`
	Slots    []AMSSlot `json:"slots"`
}

// trayColor turns Bambu's RRGGBBAA into a CSS colour, dropping the alpha.
func trayColor(raw string) string {
	if len(raw) < 6 {
		return ""
	}
	return "#" + strings.ToUpper(raw[:6])
}

// trayMaterial prefers the detailed name ("PLA Basic") over the bare type.
func trayMaterial(subBrands, trayType string) string {
	if strings.TrimSpace(subBrands) != "" {
		return strings.TrimSpace(subBrands)
	}
	return strings.TrimSpace(trayType)
}

// HMSFault is one fault, formatted the way Bambu's own documentation writes it.
type HMSFault struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	URL      string `json:"url"`
}

// hmsSeverity reads the severity out of the top half of the code word.
func hmsSeverity(code uint32) string {
	switch (code >> 16) & 0xFFFF {
	case 1:
		return "fatal"
	case 2:
		return "serious"
	case 3:
		return "common"
	case 4:
		return "info"
	default:
		return "unknown"
	}
}

// formatHMS builds the canonical HMS_XXXX_XXXX_XXXX_XXXX string from the two
// words the printer reports.
func formatHMS(attr, code uint32) string {
	return fmt.Sprintf("HMS_%04X_%04X_%04X_%04X",
		attr>>16, attr&0xFFFF, code>>16, code&0xFFFF)
}

// hmsWikiURL points at Bambu's page for one code.
//
// Two things the obvious guess gets wrong. The page lives under the
// troubleshooting tree, not /en/hms/, and the address carries the bare code
// without the "HMS_" prefix that Bambu uses when it writes the code out. Both
// together sent people to a 404.
//
// The path is the X1 one because that is the tree Bambu keeps populated and
// search-indexed; the codes themselves are shared across models, so a P1S
// fault resolves there too.
func hmsWikiURL(code string) string {
	return "https://wiki.bambulab.com/en/x1/troubleshooting/hmscode/" +
		strings.TrimPrefix(code, "HMS_")
}

// Models with no chamber temperature sensor still send chamber_temper, as a
// fixed placeholder (5 on the P1S), which the page would show as a real
// reading. They are known by their serial prefix: 01P is the P1S, 01S the
// P1P, 030 the A1 mini and 039 the A1.
var noChamberSensorPrefixes = []string{"01P", "01S", "030", "039"}

func hasChamberSensor(serial string) bool {
	for _, prefix := range noChamberSensorPrefixes {
		if strings.HasPrefix(strings.ToUpper(serial), prefix) {
			return false
		}
	}
	return true
}

// printer holds the live state of one machine.
type printer struct {
	cfg PrinterConfig

	mu           sync.RWMutex
	state        string
	progress     int
	remaining    int
	fileName     string
	nozzleTemp   float64
	bedTemp      float64
	chamberTemp  float64
	lastReport   time.Time
	lastFrame    []byte
	lastFrameAt  time.Time
	frameVersion uint64

	lastAction   string
	lastActionBy string
	lastActionAt time.Time
	// The last Stop sent from the site, kept apart from other actions so a
	// later pause or light switch cannot hide who stopped a job.
	lastStopBy string
	lastStopAt time.Time

	// The printer's last reported print_error
	printError int

	// The access code PRINTERS gave this printer, before any code saved
	// from the admin page replaced it
	envCode string

	// The file being copied onto the printer right now (see SendProgress)
	send     SendProgress
	sendBusy bool // a file is being received for this printer (BeginSend)

	lightOn  bool
	faults   []HMSFault
	amsUnits []AMSUnit
	external *AMSSlot

	// The job currently being tracked for the print log. Only the file name
	// lives under mu; the row itself belongs to the job writer (see
	// flushJobEvents), so the database is never touched with mu held.
	currentJob *trackedJob
	jobEvents  []jobEvent
	jobs       *gorm.DB
	// reconciled is set once the first report after startup has been
	// matched against the print log rows a previous run left open.
	reconciled bool
	// Who sent the current (or last) job's file, and that file's name, for
	// the status card
	jobSentBy   string
	jobSentFile string

	// jobsMu orders database writes for the print log. Taken before mu, never
	// while holding it.
	jobsMu sync.Mutex
	dbJob  *PrintJob
	// Events that could not be written yet (the database was unreachable),
	// retried in order on the next report. Owned by the writer, under jobsMu.
	jobBacklog []jobEvent

	// Held across "is this name taken?" and the transfer itself, so two
	// people sending the same file name at once cannot overwrite each other
	uploadMu sync.Mutex

	// Credential health, derived from the camera handshake: the printer
	// accepts the TCP connection and then hangs up when the code is wrong.
	authFailed bool

	// Closed and replaced when the access code changes, to force a reconnect.
	// codeGeneration counts the changes, so a camera connection opened with
	// the old code can tell it is stale before registering itself.
	cameraConn     net.Conn
	codeGeneration uint64
	restart        chan struct{}
	// Closed to stop the background loops; nil (never closed) in production
	quit chan struct{}

	// Set once the MQTT client is running, so commands can be published
	client mqtt.Client

	// Overridable so tests can point at a mock printer
	cameraPort int
	mqttPort   int
	// Zero means the real backoff; tests shorten it
	statusRetry time.Duration
	// FTP settings, also overridable for tests
	ftpPort      int
	ftpPlaintext bool
	// Zero means ftpShutTimeout. Tests shorten it so the hang case does not
	// take half a minute to prove.
	ftpShut time.Duration
	// Zero means ftpIdleTimeout
	ftpIdle time.Duration

	// One semaphore of FTP sessions per printer, and its cached listing
	ftpSlotsOnce sync.Once
	ftpSlotsCh   chan struct{}
	files        filesCache

	// Commands carry an incrementing sequence id
	sequence int
	// Commands waiting for the printer's answer, by sequence id (printer_ack.go)
	pending map[string]pendingCommand
	// Zero means defaultAckTimeout; tests shorten it
	ackTimeout time.Duration
	// Set when a start is accepted, so a second start cannot go out while the
	// printer still reports the old idle state. Cleared when the state moves.
	startPendingUntil time.Time
}

// PrinterManager owns the connections to every configured printer.
type PrinterManager struct {
	printers []*printer
	byID     map[string]*printer
	db       *gorm.DB
	quit     chan struct{}
}

// PrintJob is one print, recorded automatically from the printer's own state
// changes. Nobody fills in a form: when the file was sent through the site the
// sender is recorded, otherwise the file name is all there is to go on.
type PrintJob struct {
	gorm.Model
	PrinterID   string     `json:"printer_id" gorm:"index"`
	PrinterName string     `json:"printer_name"`
	FileName    string     `json:"file_name"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	// finished, failed, stopped, interrupted (the site lost track of it while
	// restarting, or the printer moved on to another file mid-run), or
	// running while still in progress
	Result      string `json:"result"`
	StoppedBy   string `json:"stopped_by"`
	LastPercent int    `json:"last_percent"`
	// Who sent the file through the site, when they did
	SentByID *uint  `json:"sent_by_id"`
	SentBy   string `json:"sent_by"`
}

// PrinterCredential stores an access code changed from the admin page, so the
// new code survives a restart without anyone editing .env on the server.
//
// It overrides PRINTERS until PRINTERS itself changes: EnvCode is the code
// PRINTERS held when this one was saved, and if somebody has since edited
// .env on purpose, their edit wins.
type PrinterCredential struct {
	gorm.Model
	PrinterID  string `gorm:"uniqueIndex"`
	AccessCode string
	EnvCode    string
}

// PrinterAction is one command or change someone made to a printer from the
// site: the lasting record of who started, stopped or deleted what.
type PrinterAction struct {
	ID          uint      `json:"id" gorm:"primaryKey"`
	CreatedAt   time.Time `json:"created_at" gorm:"index"`
	PrinterID   string    `json:"printer_id" gorm:"index"`
	PrinterName string    `json:"printer_name"`
	UserID      uint      `json:"user_id"`
	UserName    string    `json:"user_name"`
	// start, stop, pause, resume, light, upload, delete-file, clear-files,
	// access-code
	Action string `json:"action"`
	Detail string `json:"detail"`
}

// bambuPrintCancelled is the print_error a Bambu printer reports when a job is
// cancelled from its screen, Bambu Handy or Studio: HMS 0300_400C, "printing
// was cancelled" (Bambu wiki, https://wiki.bambulab.com/en/hms/error-code).
// The printer then reports FAILED, so without this every cancel looked like a
// failed print.
const bambuPrintCancelled = 0x0300400C

// pinPrinterCerts switches the certificate check on. Only tests turn it off,
// because their stand-in printers use a throwaway certificate.
var pinPrinterCerts = true

// printerTLSConfig is the TLS setup for every connection to a printer.
func printerTLSConfig(serial string) *tls.Config {
	return &tls.Config{
		// Self-signed by Bambu's unpublished CA, so the chain cannot be
		// checked; the CN is checked instead, below.
		InsecureSkipVerify: true, // #nosec G402
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if !pinPrinterCerts {
				return nil
			}
			return verifyPrinterCert(rawCerts, serial)
		},
	}
}

// verifyPrinterCert checks the printer's certificate was issued to the serial
// number we expect.
func verifyPrinterCert(rawCerts [][]byte, serial string) error {
	if len(rawCerts) == 0 {
		return errors.New("the printer sent no certificate")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return fmt.Errorf("the printer's certificate is unreadable: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(cert.Subject.CommonName), strings.TrimSpace(serial)) {
		return fmt.Errorf("the device at this address presented a certificate for %q, not printer %s - "+
			"check the printer's IP address and serial in PRINTERS", cert.Subject.CommonName, serial)
	}
	return nil
}

// mqttClientSuffix makes this process's MQTT client ids unique. The printer
// drops a session when a second client connects with the same id, so a copy of
// the site started somewhere else (a laptop, a test run) used to knock the
// real one off every printer in turn.
var mqttClientSuffix = func() string {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano()%0xffffff, 16)
	}
	return hex.EncodeToString(b)
}()

// mqttClientID stays within 23 characters, the longest id MQTT 3.1.1 brokers
// must accept.
func mqttClientID(printerID string) string {
	id := "rrc-" + mqttClientSuffix + "-" + printerID
	if len(id) > 23 {
		id = id[:23]
	}
	return id
}

// parsePrinterConfig reads the PRINTERS environment variable. Format:
//
//	PRINTERS="Name|host|serial|accesscode,Name2|host2|serial2|accesscode2"
//
// Returns an empty slice when unset, so the feature simply stays switched off.
//
// A printer's id comes from its name, so renaming a printer in PRINTERS gives
// it a new id: its print log, saved access code and upload history stay under
// the old one.
func parsePrinterConfig(raw string) ([]PrinterConfig, error) {
	var configs []PrinterConfig
	seen := map[string]bool{}

	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}

		parts := strings.Split(entry, "|")
		if len(parts) != 4 {
			return nil, fmt.Errorf(
				"printer entry %q must be Name|host|serial|accesscode", entry)
		}

		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if parts[0] == "" || parts[1] == "" || parts[2] == "" || parts[3] == "" {
			return nil, fmt.Errorf("printer entry %q has an empty field", entry)
		}

		id := slugifyPrinterName(parts[0])
		if seen[id] {
			// Two names that reduce to the same id would share one card,
			// one print log and one saved access code. Keep the first.
			log.Printf("Ignoring printer %q in PRINTERS: its id %q is already used by another printer - give it a different name",
				parts[0], id)
			continue
		}
		seen[id] = true

		configs = append(configs, PrinterConfig{
			ID:         id,
			Name:       parts[0],
			Host:       parts[1],
			Serial:     parts[2],
			AccessCode: parts[3],
		})
	}

	return configs, nil
}

// slugifyPrinterName turns "3DP-01P-279" into a URL-safe id.
func slugifyPrinterName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune('-')
		case r == ' ':
			b.WriteRune('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "printer"
	}
	return slug
}

// NewPrinterManager starts background connections to every configured printer.
// Printers that are switched off simply show as offline and keep retrying.
func NewPrinterManager(configs []PrinterConfig, db *gorm.DB) *PrinterManager {
	m := &PrinterManager{
		byID: make(map[string]*printer),
		db:   db,
		quit: make(chan struct{}),
	}

	envCodes := make(map[string]string, len(configs))
	for _, cfg := range configs {
		envCodes[cfg.ID] = cfg.AccessCode
	}

	// A code changed from the admin page wins over the one in PRINTERS -
	// unless PRINTERS has been edited since, which is somebody fixing it on
	// purpose.
	if db != nil {
		var saved []PrinterCredential
		if err := db.Find(&saved).Error; err == nil {
			byID := make(map[string]PrinterCredential, len(saved))
			for _, credential := range saved {
				byID[credential.PrinterID] = credential
			}
			for i := range configs {
				credential, ok := byID[configs[i].ID]
				if !ok || credential.AccessCode == "" {
					continue
				}
				env := configs[i].AccessCode
				switch {
				case credential.EnvCode == "":
					// Saved before the env code was recorded: take today's
					// PRINTERS as the baseline from now on.
					db.Model(&credential).Update("env_code", env)
					configs[i].AccessCode = credential.AccessCode
					log.Printf("Printer %s: using the access code saved from the admin page", configs[i].Name)
				case credential.EnvCode != env:
					db.Delete(&credential)
					log.Printf("Printer %s: PRINTERS has a new access code since one was saved from the admin page - using PRINTERS",
						configs[i].Name)
				default:
					configs[i].AccessCode = credential.AccessCode
					log.Printf("Printer %s: using the access code saved from the admin page", configs[i].Name)
				}
			}
		}
	}

	for _, cfg := range configs {
		p := &printer{
			cfg:        cfg,
			envCode:    envCodes[cfg.ID],
			cameraPort: printerCameraPort,
			restart:    make(chan struct{}, 1),
			quit:       m.quit,
			jobs:       db,
			sequence:   initialSequence(),
		}
		m.printers = append(m.printers, p)
		m.byID[cfg.ID] = p

		go p.runStatus()
		go p.runCamera()
	}

	return m
}

// accessCode returns the current code, which an admin can change at runtime.
func (p *printer) accessCode() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.AccessCode
}

// online reports whether the printer has reported recently.
func (p *printer) online() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.onlineLocked()
}

func (p *printer) onlineLocked() bool {
	return !p.lastReport.IsZero() && time.Since(p.lastReport) < statusStaleAfter
}

// setAccessCode swaps the credential and forces both connections to restart.
func (p *printer) setAccessCode(code string) {
	p.mu.Lock()
	p.cfg.AccessCode = code
	p.codeGeneration++
	// Assume the new code works until the printer says otherwise
	p.authFailed = false
	conn := p.cameraConn
	p.cameraConn = nil
	p.mu.Unlock()

	// Dropping the camera socket makes the reader loop reconnect with the
	// new code; the MQTT loop is signalled separately.
	if conn != nil {
		conn.Close()
	}

	select {
	case p.restart <- struct{}{}:
	default:
	}
}

// --- status over MQTT ---------------------------------------------------

// runStatus keeps an MQTT session alive, rebuilding it whenever the access
// code changes (paho fixes credentials at client construction) or the
// connection drops.
//
// The connect loop is ours rather than paho's. With paho's ConnectRetry on,
// Connect().Wait() does not return until a connection succeeds - and against a
// printer whose code has changed it never does, because paho keeps retrying the
// rejected credentials. This loop was stuck inside that wait, so it never saw
// the restart signal, and a code fixed from the admin page never reached MQTT.
// Here every wait also watches for a restart, and a dropped connection comes
// back through the same path, so a new code is always the next one tried.
func (p *printer) runStatus() {
	const (
		minStatusRetry = 10 * time.Second
		maxStatusRetry = 60 * time.Second
		repeatAfter    = 10 * time.Minute
		// paho's own connect timeout is 10 s; this is the backstop
		connectWait = 20 * time.Second
	)

	minRetry := minStatusRetry
	if p.statusRetry != 0 {
		minRetry = p.statusRetry
	}
	maxRetry := maxStatusRetry
	if maxRetry < minRetry {
		maxRetry = minRetry
	}

	retry := minRetry
	var lastError string
	var lastLogged time.Time

	requestTopic := fmt.Sprintf("device/%s/request", p.cfg.Serial)

	for {
		client, lost := p.newStatusClient()

		restarted, quit, connErr := p.awaitConnect(client, connectWait)
		if quit {
			client.Disconnect(0)
			p.clearClient(client)
			return
		}
		if restarted {
			log.Printf("printer %s: reconnecting with the new access code", p.cfg.Name)
			client.Disconnect(0)
			p.clearClient(client)
			retry = minRetry
			continue
		}
		if connErr != nil {
			// Same quiet-logging rule as the camera: a printer that is off
			// fails every attempt, and one line per attempt buries the log.
			message := connErr.Error()
			if message != lastError || time.Since(lastLogged) > repeatAfter {
				log.Printf("printer %s: status connect failed: %v", p.cfg.Name, connErr)
				lastError = message
				lastLogged = time.Now()
			}
			client.Disconnect(0)
			p.clearClient(client)

			switch p.waitOrRestart(retry) {
			case waitQuit:
				return
			case waitRestarted:
				log.Printf("printer %s: reconnecting with the new access code", p.cfg.Name)
				retry = minRetry
			default:
				retry *= 2
				if retry > maxRetry {
					retry = maxRetry
				}
			}
			continue
		}

		lastError = ""
		connectedAt := time.Now()

		// Nudge the printer for a fresh dump periodically; some fields are only
		// sent on change and we want to recover after a reconnect.
		ticker := time.NewTicker(60 * time.Second)
		stop, dropped := false, false
	inner:
		for {
			select {
			case <-ticker.C:
				if client.IsConnected() {
					client.Publish(requestTopic, 0, false, `{"pushing":{"command":"pushall"}}`)
				}
			case <-p.restart:
				log.Printf("printer %s: reconnecting with the new access code", p.cfg.Name)
				break inner
			case err := <-lost:
				log.Printf("printer %s: status connection lost: %v", p.cfg.Name, err)
				dropped = true
				break inner
			case <-p.quit:
				stop = true
				break inner
			}
		}

		ticker.Stop()
		client.Disconnect(250)
		p.clearClient(client)
		if stop {
			return
		}

		// A session that lasted is a fresh start. One the printer dropped
		// straight after accepting - which it does to a client subscribing to
		// the wrong topic, or one it already has a session for - backs off
		// like a failed connect, rather than spinning reconnect-drop.
		if !dropped || time.Since(connectedAt) > maxRetry {
			retry = minRetry
			continue
		}
		switch p.waitOrRestart(retry) {
		case waitQuit:
			return
		case waitRestarted:
			retry = minRetry
		default:
			retry *= 2
			if retry > maxRetry {
				retry = maxRetry
			}
		}
	}
}

// awaitConnect starts a connection attempt and waits for it, a restart, or
// shutdown - whichever comes first. err is the failure when the attempt ends
// without connecting.
func (p *printer) awaitConnect(client mqtt.Client, timeout time.Duration) (restarted, quit bool, err error) {
	token := client.Connect()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-token.Done():
		return false, false, token.Error()
	case <-timer.C:
		return false, false, fmt.Errorf("timed out connecting")
	case <-p.restart:
		return true, false, nil
	case <-p.quit:
		return false, true, nil
	}
}

type waitResult int

const (
	waitElapsed waitResult = iota
	waitRestarted
	waitQuit
)

// waitOrRestart sleeps for the backoff, cut short by a new access code - which
// is exactly when an admin is waiting to see whether it worked.
func (p *printer) waitOrRestart(d time.Duration) waitResult {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return waitElapsed
	case <-p.restart:
		return waitRestarted
	case <-p.quit:
		return waitQuit
	}
}

func (p *printer) clearClient(client mqtt.Client) {
	p.mu.Lock()
	if p.client == client {
		p.client = nil
	}
	p.mu.Unlock()
}

// newStatusClient builds a client with the current access code. lost receives
// the error when an established connection drops.
func (p *printer) newStatusClient() (mqtt.Client, <-chan error) {
	port := p.mqttPort
	if port == 0 {
		port = printerMQTTPort
	}

	opts := mqtt.NewClientOptions()
	opts.AddBroker(fmt.Sprintf("ssl://%s", net.JoinHostPort(p.cfg.Host, strconv.Itoa(port))))
	opts.SetClientID(mqttClientID(p.cfg.ID))
	opts.SetUsername("bblp")
	opts.SetPassword(p.accessCode())
	opts.SetTLSConfig(printerTLSConfig(p.cfg.Serial))
	// Both off: runStatus does its own retrying, so that it can stop and
	// pick up a new access code between attempts.
	opts.SetAutoReconnect(false)
	opts.SetConnectRetry(false)
	opts.SetConnectTimeout(10 * time.Second)

	lost := make(chan error, 1)
	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		select {
		case lost <- err:
		default:
		}
	})

	reportTopic := fmt.Sprintf("device/%s/report", p.cfg.Serial)
	requestTopic := fmt.Sprintf("device/%s/request", p.cfg.Serial)

	opts.SetOnConnectHandler(func(c mqtt.Client) {
		// Subscribing to anything other than this printer's own topic gets the
		// connection dropped by the printer, so only ever use the exact topic.
		token := c.Subscribe(reportTopic, 0, func(_ mqtt.Client, msg mqtt.Message) {
			p.applyReport(msg.Payload())
		})
		if !token.WaitTimeout(10*time.Second) || token.Error() != nil {
			// Connected but deaf: no reports would ever arrive and nothing
			// would notice. Drop the session so runStatus reconnects.
			log.Printf("printer %s: subscribe failed: %v", p.cfg.Name, token.Error())
			go c.Disconnect(250)
			select {
			case lost <- fmt.Errorf("subscribe failed"):
			default:
			}
			return
		}

		// Ask for a full state dump rather than waiting for the next periodic
		// push, which can be minutes away on an idle printer.
		c.Publish(requestTopic, 0, false,
			`{"pushing":{"command":"pushall"}}`)
	})

	client := mqtt.NewClient(opts)

	p.mu.Lock()
	p.client = client
	p.mu.Unlock()

	return client, lost
}

// applyReport merges a report into the printer's state. Reports are partial,
// so only fields actually present are updated.
func (p *printer) applyReport(payload []byte) {
	// Answers to commands go to whoever is waiting for them first, before
	// the state lock is taken below.
	p.deliverReplies(payload)

	var report printerReport
	if err := json.Unmarshal(payload, &report); err != nil {
		return
	}

	info := report.Print

	// The print log is written once the lock is released: a slow database
	// must not stall every status read and camera frame behind it.
	defer p.flushJobEvents()

	p.mu.Lock()
	defer p.mu.Unlock()

	// Any well-formed report means the printer is alive and talking
	p.lastReport = time.Now()

	previousState := p.state
	if info.GcodeState != nil {
		p.state = *info.GcodeState
		if p.state != previousState {
			p.startPendingUntil = time.Time{}
		}
	}
	if info.Percent != nil {
		p.progress = *info.Percent
	}
	if info.RemainingTime != nil {
		p.remaining = *info.RemainingTime
	}
	if info.SubtaskName != nil {
		p.fileName = *info.SubtaskName
	}
	if info.PrintError != nil {
		p.printError = *info.PrintError
	}
	if info.NozzleTemper != nil {
		p.nozzleTemp = *info.NozzleTemper
	}
	if info.BedTemper != nil {
		p.bedTemp = *info.BedTemper
	}
	if info.ChamberTemper != nil && hasChamberSensor(p.cfg.Serial) {
		p.chamberTemp = *info.ChamberTemper
	}

	if info.LightsReport != nil {
		for _, light := range *info.LightsReport {
			if light.Node == "chamber_light" {
				p.lightOn = strings.EqualFold(light.Mode, "on")
			}
		}
	}

	if info.AMS != nil {
		units := make([]AMSUnit, 0, len(info.AMS.AMS))
		for _, raw := range info.AMS.AMS {
			unit := AMSUnit{Humidity: raw.Humidity, Temp: raw.Temp}
			if id, err := strconv.Atoi(raw.ID); err == nil {
				unit.ID = id
			}
			for i, tray := range raw.Tray {
				material := trayMaterial(tray.SubBrands, tray.Type)
				slot := AMSSlot{
					Slot:     i + 1,
					Material: material,
					Color:    trayColor(tray.Color),
					Remain:   tray.Remain,
					Active:   tray.ID != "" && tray.ID == info.AMS.TrayNow,
					Empty:    material == "",
				}
				if slot.Empty {
					slot.Remain = -1
				}
				unit.Slots = append(unit.Slots, slot)
			}
			units = append(units, unit)
		}
		p.amsUnits = units
	}

	if info.VTTray != nil {
		material := trayMaterial(info.VTTray.SubBrands, info.VTTray.Type)
		p.external = &AMSSlot{
			Material: material,
			Color:    trayColor(info.VTTray.Color),
			Remain:   info.VTTray.Remain,
			Empty:    material == "",
		}
		if p.external.Empty {
			p.external.Remain = -1
		}
	}

	if info.HMS != nil {
		faults := make([]HMSFault, 0, len(*info.HMS))
		for _, fault := range *info.HMS {
			if fault.Attr == 0 && fault.Code == 0 {
				continue
			}
			code := formatHMS(fault.Attr, fault.Code)
			faults = append(faults, HMSFault{
				Code:     code,
				Severity: hmsSeverity(fault.Code),
				URL:      hmsWikiURL(code),
			})
		}
		p.faults = faults
	}

	p.trackJobLocked(previousState)
}

// trackedJob is what the state machine needs to know about the open job.
type trackedJob struct {
	FileName string
}

type jobEventKind int

const (
	jobOpen  jobEventKind = iota
	jobClose              // close the current job
	// jobReconcile is the first report after startup: settle whatever rows
	// a previous run left "running", and open or adopt the current job.
	jobReconcile
)

// jobEvent is one change to the print log, decided under mu and written later
// by flushJobEvents, in the order it was decided.
type jobEvent struct {
	kind jobEventKind

	// for open, and reconcile
	fileName  string
	startedAt time.Time

	// for close
	result    string
	endedAt   time.Time
	stoppedBy string

	// for reconcile: what the printer is doing now
	state     string
	cancelled bool
	quiet     bool // close without telling anyone

	lastPercent int
}

// maxJobBacklog caps the events kept for retry while the database is down. A
// job opens and closes once per print, so this is hours of printing.
const maxJobBacklog = 100

// stopAttribution is how long after a Stop from the site the job ending is
// put down to it.
const stopAttribution = 2 * time.Minute

func isRunningState(state string) bool {
	return state == "RUNNING" || state == "PAUSE"
}

// trackJobLocked opens a print job when a machine starts running and closes it
// when it stops. Called with the lock held; it only queues the database work.
func (p *printer) trackJobLocked(previousState string) {
	if p.jobs == nil || p.state == "" {
		return
	}

	now := time.Now()
	running := isRunningState(p.state)

	// The first report since the site started. Memory of the open job died
	// with the last process, so the print log decides what to do with any
	// rows it left open (see reconcileJobs).
	if !p.reconciled {
		p.reconciled = true
		p.jobEvents = append(p.jobEvents, jobEvent{
			kind:        jobReconcile,
			state:       p.state,
			fileName:    p.fileName,
			startedAt:   now,
			cancelled:   p.printError == bambuPrintCancelled,
			lastPercent: p.progress,
		})
		if running {
			p.currentJob = &trackedJob{FileName: p.fileName}
		}
		return
	}

	// A new job, or the same printer moving on to a different file. A switch
	// mid-run means the old job ended without the site seeing how, so it is
	// closed as interrupted, quietly: its sender was not affected by a restart.
	if running && (p.currentJob == nil || p.currentJob.FileName != p.fileName) {
		if p.currentJob != nil {
			p.closeJobLocked("interrupted", now)
			p.jobEvents[len(p.jobEvents)-1].quiet = true
		}
		// An error code left over from the last job (say, its cancel) must
		// not decide how this one is recorded.
		p.printError = 0
		p.currentJob = &trackedJob{FileName: p.fileName}
		p.jobEvents = append(p.jobEvents, jobEvent{
			kind:        jobOpen,
			fileName:    p.fileName,
			startedAt:   now,
			lastPercent: p.progress,
		})
		return
	}

	if p.currentJob == nil {
		return
	}

	if !running && previousState != p.state {
		switch p.state {
		case "FINISH":
			p.closeJobLocked("finished", now)
		case "FAILED":
			p.closeJobLocked("failed", now)
		case "IDLE", "PREPARE":
			// A job that leaves RUNNING for idle was cancelled somehow
			p.closeJobLocked("stopped", now)
		}
	}
}

// endResultLocked turns what the printer reported into what happened. A
// cancel shows up as FAILED on a P1S, so a recent Stop from the site, or the
// printer's own "cancelled" error, makes it a stop rather than a failure.
func (p *printer) endResultLocked(result string, at time.Time) (string, string) {
	if result != "failed" && result != "stopped" {
		return result, ""
	}
	if p.lastStopBy != "" && at.Sub(p.lastStopAt) < stopAttribution {
		return "stopped", p.lastStopBy
	}
	if result == "failed" && p.printError == bambuPrintCancelled {
		return "stopped", "the printer's screen or the Bambu app"
	}
	return result, ""
}

func (p *printer) closeJobLocked(result string, at time.Time) {
	if p.currentJob == nil {
		return
	}
	result, stoppedBy := p.endResultLocked(result, at)
	p.jobEvents = append(p.jobEvents, jobEvent{
		kind:        jobClose,
		result:      result,
		endedAt:     at,
		stoppedBy:   stoppedBy,
		lastPercent: p.progress,
	})
	p.currentJob = nil
}

// flushJobEvents writes queued print-log changes. jobsMu keeps them in the
// order they were queued even if two reports race to flush. An event the
// database refuses is kept, with everything after it, and retried on the next
// report, so a blip at the start of a job no longer loses its end.
func (p *printer) flushJobEvents() {
	if p.jobs == nil {
		return
	}

	p.jobsMu.Lock()
	defer p.jobsMu.Unlock()

	p.mu.Lock()
	events := append(p.jobBacklog, p.jobEvents...)
	p.jobEvents = nil
	p.mu.Unlock()
	p.jobBacklog = nil

	for i, event := range events {
		var err error
		switch event.kind {
		case jobOpen:
			err = p.openJob(event)
		case jobClose:
			err = p.closeJob(event)
		case jobReconcile:
			err = p.reconcileJobs(event)
		}
		if err != nil {
			rest := events[i:]
			if len(rest) > maxJobBacklog {
				log.Printf("printer %s: print log backlog full, dropping %d old events",
					p.cfg.Name, len(rest)-maxJobBacklog)
				rest = rest[len(rest)-maxJobBacklog:]
			}
			p.jobBacklog = append([]jobEvent(nil), rest...)
			log.Printf("printer %s: print log not updated, will retry: %v", p.cfg.Name, err)
			return
		}
	}
}

// openJob records the start of a job, with its sender when the file came
// through the site.
func (p *printer) openJob(event jobEvent) error {
	job := &PrintJob{
		PrinterID:   p.cfg.ID,
		PrinterName: p.cfg.Name,
		FileName:    event.fileName,
		StartedAt:   event.startedAt,
		Result:      "running",
		LastPercent: event.lastPercent,
	}
	if id, name, ok := printSender(p.jobs, p.cfg.ID, event.fileName); ok {
		job.SentByID = &id
		job.SentBy = name
	}
	if err := p.jobs.Create(job).Error; err != nil {
		return fmt.Errorf("record the start of %s: %w", event.fileName, err)
	}
	p.dbJob = job
	p.setJobSender(job)
	return nil
}

// closeJob records how the open job ended and tells whoever needs to know.
func (p *printer) closeJob(event jobEvent) error {
	if p.dbJob == nil {
		// Only possible if its start was dropped from a full backlog
		return nil
	}
	endedAt := event.endedAt
	job := *p.dbJob
	job.Result = event.result
	job.EndedAt = &endedAt
	job.StoppedBy = event.stoppedBy
	job.LastPercent = event.lastPercent
	if err := p.jobs.Save(&job).Error; err != nil {
		return fmt.Errorf("record the end of %s: %w", job.FileName, err)
	}
	p.dbJob = nil
	if !event.quiet {
		announcePrintEnd(p.jobs, job)
	}
	return nil
}

// reconcileNotifyWindow is how recent an unfinished print must be for the
// site to take it as the one the printer is reporting on after a restart.
const reconcileNotifyWindow = 48 * time.Hour

// reconcileJobs settles the print log after a restart, from the first report
// the printer sends. Only one row can be the print the printer is reporting
// on: the newest unfinished row, and only if it is newer than the printer's
// newest finished row and started within reconcileNotifyWindow. That row:
//
//   - the same file still printing: carries on, start time and all
//   - the printer finished or failed that file while the site was down: is
//     closed with that result, and its sender hears about it
//   - otherwise: is closed as interrupted, and its sender is told
//
// Every other unfinished row is a leftover from restarts before this code
// existed. An idle printer keeps showing the state and file of its last print
// indefinitely, so a weeks-old row with the same name says nothing about how
// it ended. Those are closed as interrupted, silently, with ended_at set to
// their start: how long they ran is unknown, and a weeks-long duration in the
// print log would be wrong.
func (p *printer) reconcileJobs(event jobEvent) error {
	var open []PrintJob
	if err := p.jobs.Where("printer_id = ? AND result = ?", p.cfg.ID, "running").
		Order("started_at DESC").Find(&open).Error; err != nil {
		return fmt.Errorf("look up unfinished prints: %w", err)
	}

	var lastClosed PrintJob
	hasClosed := true
	if err := p.jobs.Where("printer_id = ? AND result <> ?", p.cfg.ID, "running").
		Order("started_at DESC").Limit(1).Find(&lastClosed).Error; err != nil {
		return fmt.Errorf("look up the last print: %w", err)
	} else if lastClosed.ID == 0 {
		hasClosed = false
	}

	running := isRunningState(event.state)
	var adopted *PrintJob
	now := time.Now()

	for i := range open {
		row := open[i]
		current := i == 0 && now.Sub(row.StartedAt) < reconcileNotifyWindow &&
			(!hasClosed || row.StartedAt.After(lastClosed.StartedAt))
		sameFile := current && row.FileName == event.fileName

		if running && sameFile {
			adopted = &open[i]
			continue
		}

		result := "interrupted"
		stoppedBy := ""
		endedAt := now
		if sameFile && (event.state == "FINISH" || event.state == "FAILED") {
			result = "finished"
			if event.state == "FAILED" {
				result = "failed"
				if event.cancelled {
					result, stoppedBy = "stopped", "the printer's screen or the Bambu app"
				}
			}
			row.LastPercent = event.lastPercent
		} else if !current {
			endedAt = row.StartedAt
		}
		row.Result = result
		row.StoppedBy = stoppedBy
		row.EndedAt = &endedAt
		if err := p.jobs.Save(&row).Error; err != nil {
			return fmt.Errorf("close unfinished print %s: %w", row.FileName, err)
		}
		log.Printf("printer %s: print log entry for %s closed as %s after a restart",
			p.cfg.Name, row.FileName, result)
		if current {
			announcePrintEnd(p.jobs, row)
		}
	}

	if adopted != nil {
		p.dbJob = adopted
		p.setJobSender(adopted)
		log.Printf("printer %s: picked up %s, still printing since %s",
			p.cfg.Name, adopted.FileName, adopted.StartedAt.Format(time.RFC3339))
		return nil
	}
	if running {
		return p.openJob(event)
	}
	return nil
}

// setJobSender remembers who sent the job's file, for the status card.
func (p *printer) setJobSender(job *PrintJob) {
	p.mu.Lock()
	p.jobSentBy = job.SentBy
	p.jobSentFile = job.FileName
	p.mu.Unlock()
}

// --- camera over TLS ----------------------------------------------------

// cameraAuthPacket builds the 80 byte handshake the printer expects:
// two little-endian magic values, two zero words, then username and access
// code in fixed 32 byte fields.
func cameraAuthPacket(username, accessCode string) []byte {
	packet := make([]byte, cameraAuthSize)
	binary.LittleEndian.PutUint32(packet[0:4], 0x40)
	binary.LittleEndian.PutUint32(packet[4:8], 0x3000)
	// packet[8:16] stays zero
	copy(packet[16:48], username)
	copy(packet[48:80], accessCode)
	return packet
}

// runCamera keeps the camera stream alive, backing off when it cannot.
//
// A printer that is switched off, or one holding its single camera slot open
// for somebody else, fails every retry. At a fixed ten seconds that is 8,640
// identical lines a day per printer, which buries everything else in the log.
// So: back off to a minute, and only print a repeat of the same failure when
// it has been quiet for a while.
//
// A working stream is different. A P1S resets its camera connection every few
// minutes on its own, so a drop after frames were flowing is routine: reconnect
// almost at once and start the backoff over. Backing off across those drops
// grew every gap to a minute and made the feed blink out for good stretches.
func (p *printer) runCamera() {
	const repeatAfter = 10 * time.Minute

	retry := minCameraRetry
	var lastError string
	var lastLogged time.Time

	for {
		before := p.frameCount()
		err := p.streamCamera()
		if err == nil {
			retry = minCameraRetry
			lastError = ""
			continue
		}
		gotFrames := p.frameCount() != before

		message := err.Error()
		if message != lastError || time.Since(lastLogged) > repeatAfter {
			log.Printf("printer %s: camera: %v", p.cfg.Name, err)
			lastError = message
			lastLogged = time.Now()
		}

		var wait time.Duration
		wait, retry = nextCameraRetry(retry, gotFrames)
		time.Sleep(wait)
	}
}

const (
	minCameraRetry = 10 * time.Second
	maxCameraRetry = 60 * time.Second
	// How soon to reconnect after a stream that was delivering frames drops
	cameraDropRetry = 2 * time.Second
)

// nextCameraRetry returns how long to wait before reconnecting, and the
// backoff to carry into the attempt after that. A connection that delivered
// frames proves the printer and the code are fine, so it resets the backoff;
// one that never did keeps doubling it up to the cap.
func nextCameraRetry(current time.Duration, gotFrames bool) (wait, next time.Duration) {
	if gotFrames {
		return cameraDropRetry, minCameraRetry
	}
	next = current * 2
	if next > maxCameraRetry {
		next = maxCameraRetry
	}
	return current, next
}

// frameCount is the number of frames received so far, across connections.
func (p *printer) frameCount() uint64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.frameVersion
}

func (p *printer) streamCamera() error {
	port := p.cameraPort
	if port == 0 {
		port = printerCameraPort
	}
	address := net.JoinHostPort(p.cfg.Host, fmt.Sprint(port))

	// Read the code and its generation together, so a change that lands
	// while we are dialling is caught below rather than missed.
	p.mu.RLock()
	code := p.cfg.AccessCode
	generation := p.codeGeneration
	p.mu.RUnlock()

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", address, printerTLSConfig(p.cfg.Serial))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	// Hold the connection so a credential change can drop it immediately.
	// If the code changed after we read it, setAccessCode has already been
	// and gone and will not close this one, so give up now and let the retry
	// use the new code.
	p.mu.Lock()
	if p.codeGeneration != generation {
		p.mu.Unlock()
		// Not a failure: retry straight away, with the new code
		return nil
	}
	p.cameraConn = conn
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		if p.cameraConn == conn {
			p.cameraConn = nil
		}
		p.mu.Unlock()
	}()

	if _, err := conn.Write(cameraAuthPacket("bblp", code)); err != nil {
		return fmt.Errorf("auth: %w", err)
	}

	framesThisConnection := 0
	header := make([]byte, cameraHeaderSize)
	for {
		// Frames arrive every couple of seconds; allow plenty of slack before
		// deciding the connection is dead.
		if err := conn.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return err
		}

		// Read the fixed-size header, then exactly as many payload bytes as it
		// declares. Reading exact lengths avoids the frame corruption you get
		// from trying to detect boundaries in a byte stream.
		if _, err := io.ReadFull(conn, header); err != nil {
			// The printer accepts the connection and then hangs up without
			// sending anything. A wrong access code does this - but so does a
			// P1S whose single camera slot is already taken by Bambu Studio,
			// Handy, or another viewer. The two are indistinguishable from
			// here, so say both rather than sending someone off to re-enter a
			// code that was never wrong.
			if framesThisConnection == 0 &&
				(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
				p.setAuthFailed(true)
				return fmt.Errorf(
					"printer accepted the connection then hung up - wrong access code, " +
						"or the camera is already in use by Bambu Studio or Handy")
			}
			return fmt.Errorf("read header: %w", err)
		}

		payloadSize := binary.LittleEndian.Uint32(header[0:4])
		if payloadSize == 0 || payloadSize > 8*1024*1024 {
			// Garbage instead of a length header means the handshake was not
			// accepted the way we expect
			if framesThisConnection == 0 {
				p.setAuthFailed(true)
			}
			return fmt.Errorf("implausible frame size %d (wrong access code?)", payloadSize)
		}

		frame := make([]byte, payloadSize)
		if _, err := io.ReadFull(conn, frame); err != nil {
			return fmt.Errorf("read frame: %w", err)
		}

		// Sanity check the JPEG markers before showing it to anyone
		if len(frame) < 4 || frame[0] != 0xFF || frame[1] != 0xD8 ||
			frame[len(frame)-2] != 0xFF || frame[len(frame)-1] != 0xD9 {
			continue
		}

		framesThisConnection++

		p.mu.Lock()
		p.lastFrame = frame
		p.lastFrameAt = time.Now()
		p.frameVersion++
		// Frames are proof the credentials are good
		p.authFailed = false
		p.mu.Unlock()
	}
}

func (p *printer) setAuthFailed(failed bool) {
	p.mu.Lock()
	p.authFailed = failed
	p.mu.Unlock()
}

// latestFrame returns the most recent JPEG and its version counter.
func (p *printer) latestFrame() ([]byte, uint64, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.lastFrame == nil || time.Since(p.lastFrameAt) > cameraStaleAfter {
		return nil, p.frameVersion, false
	}
	return p.lastFrame, p.frameVersion, true
}

// --- public accessors ---------------------------------------------------

func (p *printer) status() PrinterStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()

	online := p.onlineLocked()
	cameraOnline := p.lastFrame != nil && time.Since(p.lastFrameAt) < cameraStaleAfter

	// Empty rather than nil so the JSON carries [] and the frontend can loop
	// without a null check.
	status := PrinterStatus{
		ID:                p.cfg.ID,
		Name:              p.cfg.Name,
		Online:            online,
		CameraOnline:      cameraOnline,
		AccessCodeProblem: p.authFailed,
		AMS:               []AMSUnit{},
		Faults:            []HMSFault{},
	}

	if p.lastActionBy != "" {
		action := p.lastAction
		by := p.lastActionBy
		at := p.lastActionAt.Format(time.RFC3339)
		status.LastAction = &action
		status.LastActionBy = &by
		status.LastActionAt = &at
	}

	// Everything below is the printer's last word, which stops being true the
	// moment it goes quiet. A printer switched off overnight would otherwise
	// show its light on, yesterday's spools and a fault that has long been
	// cleared - so these are gated on online like the rest.
	if online {
		status.LightOn = p.lightOn
		if p.amsUnits != nil {
			status.AMS = p.amsUnits
		}
		status.ExternalSpool = p.external
		if p.faults != nil {
			status.Faults = p.faults
		}

		status.State = p.state
		status.Progress = p.progress
		status.RemainingMinutes = p.remaining
		status.FileName = p.fileName
		if p.jobSentBy != "" && p.jobSentFile == p.fileName {
			sender := p.jobSentBy
			status.SentBy = &sender
		}
		status.NozzleTemp = p.nozzleTemp
		status.BedTemp = p.bedTemp
		status.ChamberTemp = p.chamberTemp

		updated := p.lastReport.Format(time.RFC3339)
		status.UpdatedAt = &updated
	}

	return status
}

// Statuses returns the current state of every configured printer.
func (m *PrinterManager) Statuses() []PrinterStatus {
	statuses := make([]PrinterStatus, 0, len(m.printers))
	for _, p := range m.printers {
		statuses = append(statuses, p.status())
	}
	return statuses
}

// Frame returns the latest camera frame for one printer, and its version,
// which changes with every new frame.
func (m *PrinterManager) Frame(id string) ([]byte, uint64, bool) {
	p, ok := m.byID[id]
	if !ok {
		return nil, 0, false
	}
	return p.latestFrame()
}

// stoppableStates are the states where stopping a job makes sense.
var stoppableStates = map[string]bool{
	"RUNNING": true,
	"PAUSE":   true,
	"PREPARE": true,
	"SLICING": true,
}

// publishCommand sends one command on the printer's request topic. Every
// write the system can make goes through here.
func (p *printer) publishCommand(payload string) error {
	p.mu.Lock()
	client := p.client
	online := p.onlineLocked()
	p.mu.Unlock()

	if client == nil || !client.IsConnected() || !online {
		return fmt.Errorf("printer is not reachable")
	}

	topic := fmt.Sprintf("device/%s/request", p.cfg.Serial)
	token := client.Publish(topic, 0, false, payload)
	if !token.WaitTimeout(10*time.Second) || token.Error() != nil {
		if token.Error() != nil {
			return fmt.Errorf("could not send the command: %w", token.Error())
		}
		return fmt.Errorf("timed out sending the command")
	}
	return nil
}

func (p *printer) nextSequence() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sequence++
	return p.sequence
}

// pauseStates are the states where pausing makes sense.
var pauseStates = map[string]bool{"RUNNING": true, "PREPARE": true}

// pause halts the current job. Unlike stop this is reversible, though a long
// pause can still spoil a print.
func (p *printer) pause(adminName string) error {
	p.mu.RLock()
	state := strings.ToUpper(p.state)
	p.mu.RUnlock()

	if !pauseStates[state] {
		return fmt.Errorf("nothing is printing right now (state: %s)", state)
	}

	sequence := p.nextSequence()
	payload := fmt.Sprintf(`{"print":{"sequence_id":"%d","command":"pause"}}`, sequence)
	if err := p.sendCommand(sequence, "pause", payload); err != nil {
		return err
	}

	p.recordAction("pause", adminName)
	log.Printf("printer %s: pause requested by %s", p.cfg.Name, adminName)
	return nil
}

// resume continues a paused job.
func (p *printer) resume(adminName string) error {
	p.mu.RLock()
	state := strings.ToUpper(p.state)
	p.mu.RUnlock()

	if state != "PAUSE" {
		return fmt.Errorf("the printer is not paused (state: %s)", state)
	}

	sequence := p.nextSequence()
	payload := fmt.Sprintf(`{"print":{"sequence_id":"%d","command":"resume"}}`, sequence)
	if err := p.sendCommand(sequence, "resume", payload); err != nil {
		return err
	}

	p.recordAction("resume", adminName)
	log.Printf("printer %s: resume requested by %s", p.cfg.Name, adminName)
	return nil
}

// setLight switches the chamber light. Harmless, and it makes the camera
// usable when someone has left the light off.
func (p *printer) setLight(on bool) error {
	mode := "off"
	if on {
		mode = "on"
	}

	sequence := p.nextSequence()
	payload := fmt.Sprintf(
		`{"system":{"sequence_id":"%d","command":"ledctrl","led_node":"chamber_light","led_mode":"%s","led_on_time":500,"led_off_time":500,"loop_times":0,"interval_time":0}}`,
		sequence, mode)

	if err := p.sendCommand(sequence, "ledctrl", payload); err != nil {
		return err
	}

	// Not refused, so reflect it now; the printer confirms in its next report
	p.mu.Lock()
	p.lightOn = on
	p.mu.Unlock()
	return nil
}

func (p *printer) recordAction(action, adminName string) {
	p.mu.Lock()
	p.lastAction = action
	p.lastActionBy = adminName
	p.lastActionAt = time.Now()
	if action == "stop" {
		p.lastStopBy = adminName
		p.lastStopAt = p.lastActionAt
	}
	p.mu.Unlock()
}

// stop asks the printer to abort the current job. Read-only everywhere else,
// this is the single command the system can send, and only admins reach it.
func (p *printer) stop(adminName string) error {
	p.mu.RLock()
	state := p.state
	p.mu.RUnlock()

	if !stoppableStates[strings.ToUpper(state)] {
		return fmt.Errorf("nothing is printing right now (state: %s)", state)
	}

	sequence := p.nextSequence()
	payload := fmt.Sprintf(`{"print":{"sequence_id":"%d","command":"stop"}}`, sequence)
	if err := p.sendCommand(sequence, "stop", payload); err != nil {
		return err
	}

	p.recordAction("stop", adminName)

	log.Printf("printer %s: stop requested by %s", p.cfg.Name, adminName)
	return nil
}

// Stop aborts the current job on one printer.
func (m *PrinterManager) Stop(id, adminName string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}
	return p.stop(adminName)
}

// Pause halts the current job.
func (m *PrinterManager) Pause(id, adminName string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}
	return p.pause(adminName)
}

// Resume continues a paused job.
func (m *PrinterManager) Resume(id, adminName string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}
	return p.resume(adminName)
}

// SetLight switches a printer's chamber light.
func (m *PrinterManager) SetLight(id string, on bool) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}
	return p.setLight(on)
}

// UpdateAccessCode changes a printer's access code, saves it so it survives a
// restart, and reconnects. No downtime, no editing files on the server.
func (m *PrinterManager) UpdateAccessCode(id, code string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}

	code, err := validateAccessCode(code)
	if err != nil {
		return err
	}

	if m.db != nil {
		// EnvCode records what PRINTERS said at the time, so a later
		// deliberate edit of .env is noticed and wins (see NewPrinterManager)
		credential := PrinterCredential{PrinterID: id, AccessCode: code, EnvCode: p.envCode}
		err := m.db.Where(PrinterCredential{PrinterID: id}).
			Assign(PrinterCredential{AccessCode: code, EnvCode: p.envCode}).
			FirstOrCreate(&credential).Error
		if err != nil {
			return fmt.Errorf("could not save the new access code: %w", err)
		}
	}

	p.setAccessCode(code)
	log.Printf("printer %s: access code updated", p.cfg.Name)
	return nil
}

// maxAccessCodeLength is the size of the camera handshake's code field. A
// longer code is cut short there without complaint, so the camera fails while
// MQTT and FTP work - the kind of half-broken that takes an afternoon to find.
const maxAccessCodeLength = 32

// validateAccessCode trims and checks a code typed into the admin page. The
// printer shows an 8 character code; anything empty, too long or containing
// control characters or spaces is a paste gone wrong, not a code.
func validateAccessCode(code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", fmt.Errorf("access code cannot be empty")
	}
	if len(code) > maxAccessCodeLength {
		return "", fmt.Errorf("access code is too long (%d characters, the most is %d) - "+
			"copy the code shown on the printer's screen", len(code), maxAccessCodeLength)
	}
	for _, r := range code {
		if r <= ' ' || r > '~' {
			return "", fmt.Errorf("access code can only contain letters and numbers, " +
				"as shown on the printer's screen")
		}
	}
	return code, nil
}

// Close stops every printer's background loops. Used by tests; the server
// runs until the process exits.
func (m *PrinterManager) Close() {
	if m.quit == nil {
		return
	}
	select {
	case <-m.quit:
	default:
		close(m.quit)
	}
}

// Audit records one action someone took on a printer from the site. A failure
// to record is logged, not returned: the action itself has already happened.
func (m *PrinterManager) Audit(id string, userID uint, userName, action, detail string) {
	if m.db == nil {
		return
	}
	name := id
	if p, ok := m.byID[id]; ok {
		name = p.cfg.Name
	}
	entry := PrinterAction{PrinterID: id, PrinterName: name, UserID: userID, UserName: userName,
		Action: action, Detail: detail}
	if err := m.db.Create(&entry).Error; err != nil {
		log.Printf("printer %s: could not record %s by %s: %v", name, action, userName, err)
	}
}

// Has reports whether id names a configured printer.
func (m *PrinterManager) Has(id string) bool {
	_, ok := m.byID[id]
	return ok
}

// Configured reports whether any printers are set up at all.
func (m *PrinterManager) Configured() bool {
	return len(m.printers) > 0
}

// loadPrinterManager builds the manager from the environment.
func loadPrinterManager(db *gorm.DB) *PrinterManager {
	if db != nil {
		if err := db.AutoMigrate(&PrinterAction{}); err != nil {
			log.Printf("could not create the printer action log: %v", err)
		}
	}

	configs, err := parsePrinterConfig(os.Getenv("PRINTERS"))
	if err != nil {
		log.Printf("Ignoring PRINTERS setting: %v", err)
		return NewPrinterManager(nil, db)
	}

	if len(configs) == 0 {
		log.Println("No printers configured (set PRINTERS to enable the printer page)")
	} else {
		for _, cfg := range configs {
			log.Printf("Printer configured: %s at %s", cfg.Name, cfg.Host)
		}
	}

	return NewPrinterManager(configs, db)
}
