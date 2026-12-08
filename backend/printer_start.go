package main

// Starting a print.
//
// Everything else this system sends a printer is either read-only or a way to
// stop something. This is the one command that makes a machine move on its own,
// so it needs the Control printers permission, the printer must not be busy,
// the file has to be there already, and the sender has to confirm the plate is
// clear (the start dialog shows the latest camera frame for that).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

// startPendingFor is how long an accepted start blocks another one while the
// printer has yet to leave its idle state.
const startPendingFor = 60 * time.Second

// startableStates are the states where a new job can be dispatched. Sending a
// project_file to a printer that is already running is rejected by the
// firmware, and on some models cancels the running job.
var startableStates = map[string]bool{
	"IDLE":   true,
	"FINISH": true,
	"FAILED": true,
}

// bedTypes are the plate names the firmware accepts. An unknown string gets the
// job refused with nothing useful said about why.
var bedTypes = map[string]bool{
	"cool_plate":      true,
	"eng_plate":       true,
	"high_temp_plate": true,
	"textured_plate":  true,
	"supertack_plate": true,
}

// StartRequest is one dispatch, as the admin page describes it.
type StartRequest struct {
	// FileName is a file already on the printer, as ListFiles reports it.
	FileName string `json:"file_name"`
	// Plate is the plate inside the 3MF. A file exported with "export plate
	// sliced file" holds a single plate, numbered 1.
	Plate int `json:"plate"`
	// BedType must match the plate actually fitted. The printer checks it, and
	// a mismatch is what raises the bed-detect fault.
	BedType string `json:"bed_type"`
	// UseAMS false prints from the external spool holder instead.
	UseAMS bool `json:"use_ams"`
	// AMSSlot is the global slot index to print from, zero based and counted
	// across units: unit 1 holds 0-3, unit 2 holds 4-7. Only read when UseAMS
	// is set.
	AMSSlot int `json:"ams_slot"`
	// BedLevelling is worth leaving on: it is the recovery for a marginal bed
	// probe, which is the fault this lab keeps hitting.
	BedLevelling bool `json:"bed_levelling"`
	FlowCali     bool `json:"flow_cali"`
	Timelapse    bool `json:"timelapse"`
	// PlateClear is the sender saying they have looked and the plate is
	// empty. A P1S has no sensor for it, and FINISH or FAILED - both states a
	// print can be started from - usually mean the last part is still there.
	PlateClear bool `json:"plate_clear"`
}

// projectFileCommand is the body of a project_file command, in the order Bambu
// Studio sends it.
type projectFileCommand struct {
	SequenceID    string `json:"sequence_id"`
	Command       string `json:"command"`
	Param         string `json:"param"`
	URL           string `json:"url"`
	SubtaskName   string `json:"subtask_name"`
	BedType       string `json:"bed_type"`
	BedLeveling   bool   `json:"bed_leveling"`
	FlowCali      bool   `json:"flow_cali"`
	VibrationCali bool   `json:"vibration_cali"`
	LayerInspect  bool   `json:"layer_inspect"`
	Timelapse     bool   `json:"timelapse"`
	UseAMS        bool   `json:"use_ams"`
	AMSMapping    []int  `json:"ams_mapping"`
	ProfileID     string `json:"profile_id"`
	ProjectID     string `json:"project_id"`
	SubtaskID     string `json:"subtask_id"`
	TaskID        string `json:"task_id"`
}

// projectFilePayload builds the MQTT command that starts a print.
//
// The shape matches what Bambu Studio sends for a file already on the printer's
// storage. Two details are easy to get wrong and silent when wrong: `url` is an
// ftp URL with an empty host, so it carries three slashes, and `param` names the
// plate's gcode inside the 3MF rather than the file itself. `subtask_name` is
// what the printer puts on its screen; without it the job shows as unnamed.
//
// Built with encoding/json rather than formatted by hand: file names now come
// from the printer's own listing, and a name with a quote or a backslash in it
// would otherwise produce a command the firmware cannot parse.
//
// Split out from publishing so it can be asserted in tests without a printer.
func projectFilePayload(sequence int, req StartRequest) string {
	amsMapping := []int{}
	if req.UseAMS {
		amsMapping = []int{req.AMSSlot}
	}

	subtask := strings.TrimSuffix(req.FileName, ".gcode.3mf")
	subtask = strings.TrimSuffix(subtask, ".3mf")
	subtask = strings.TrimSuffix(subtask, ".gcode")

	command := struct {
		Print projectFileCommand `json:"print"`
	}{projectFileCommand{
		SequenceID:    strconv.Itoa(sequence),
		Command:       "project_file",
		Param:         fmt.Sprintf("Metadata/plate_%d.gcode", req.Plate),
		URL:           "ftp:///" + req.FileName,
		SubtaskName:   subtask,
		BedType:       req.BedType,
		BedLeveling:   req.BedLevelling,
		FlowCali:      req.FlowCali,
		VibrationCali: true,
		LayerInspect:  false,
		Timelapse:     req.Timelapse,
		UseAMS:        req.UseAMS,
		AMSMapping:    amsMapping,
		ProfileID:     "0",
		ProjectID:     "0",
		SubtaskID:     "0",
		TaskID:        "0",
	}}

	// HTML escaping off, so "Tom & Jerry.3mf" goes out as written rather than
	// as \u0026 - correct JSON either way, but there is no reason to test the
	// firmware's parser on it. Encoding strings, bools and ints cannot fail.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(command)
	return strings.TrimSuffix(encoded.String(), "\n")
}

// validateStart checks and normalises a request before anything is published.
func validateStart(req *StartRequest) error {
	if strings.TrimSpace(req.FileName) == "" {
		return fmt.Errorf("choose a file to print")
	}
	if !req.PlateClear {
		return fmt.Errorf("confirm the plate is clear before starting - check the camera, or the printer itself")
	}

	// The name is taken as the printer lists it, for the same reason DeleteFile
	// does: a file Bambu Studio put on the card keeps its spaces and brackets,
	// and sanitising "Benchy (1).gcode.3mf" into "Benchy_1.gcode.3mf" asked
	// the printer for a file that is not there. plainFileName still refuses
	// anything that could name a path, and startPrint then requires an exact
	// match in the listing.
	name, err := plainFileName(req.FileName)
	if err != nil {
		return err
	}
	if _, _, ok := splitUploadSuffix(name); !ok {
		return fmt.Errorf("only .3mf and .gcode files can be printed")
	}
	// project_file opens Metadata/plate_N.gcode inside a 3MF. A bare .gcode
	// has no such entry, so the firmware would drop back to idle with nothing
	// said about why.
	if !strings.HasSuffix(strings.ToLower(name), ".3mf") {
		return fmt.Errorf("a plain .gcode file can only be started from the printer's screen - " +
			"export it from Bambu Studio as a sliced .gcode.3mf to start it from here")
	}
	req.FileName = name

	if req.Plate == 0 {
		req.Plate = 1
	}
	if req.Plate < 1 || req.Plate > 64 {
		return fmt.Errorf("plate number %d is not valid", req.Plate)
	}

	if req.BedType == "" {
		return fmt.Errorf("choose the plate that is on the printer")
	}
	if !bedTypes[req.BedType] {
		return fmt.Errorf("unknown plate type %q", req.BedType)
	}

	if req.UseAMS && (req.AMSSlot < 0 || req.AMSSlot > 15) {
		return fmt.Errorf("AMS slot %d is not valid", req.AMSSlot)
	}
	return nil
}

// startPrint dispatches one job, checking every guard before publishing.
func (p *printer) startPrint(req StartRequest, adminName string) error {
	if err := validateStart(&req); err != nil {
		return err
	}

	// Checked and claimed in one step: the state stays IDLE or FINISH for a
	// few seconds after an accepted start, and two admins (or one retrying)
	// must not both get a job out in that window.
	p.mu.Lock()
	state := strings.ToUpper(p.state)
	if !startableStates[state] {
		p.mu.Unlock()
		return fmt.Errorf("the printer is busy (state: %s) - wait for it to finish", state)
	}
	if time.Now().Before(p.startPendingUntil) {
		p.mu.Unlock()
		return fmt.Errorf("a print was just started on this printer - give it a minute to begin")
	}
	p.startPendingUntil = time.Now().Add(startPendingFor)
	p.mu.Unlock()

	started := false
	defer func() {
		if !started {
			p.mu.Lock()
			p.startPendingUntil = time.Time{}
			p.mu.Unlock()
		}
	}()

	// Refuse a file that is not actually there. Without this the firmware
	// accepts the command, fails to open the file, and drops back to idle with
	// nothing said about why - which is indistinguishable from the job simply
	// never starting.
	files, err := p.ListFiles()
	if err != nil {
		return fmt.Errorf("could not check the printer's files: %w", err)
	}
	found := false
	for _, f := range files {
		if f.Name == req.FileName {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%s is not on the printer - send it first", req.FileName)
	}

	sequence := p.nextSequence()
	if err := p.sendCommand(sequence, "project_file", projectFilePayload(sequence, req)); err != nil {
		return err
	}
	started = true

	p.recordAction("start", adminName)
	log.Printf("printer %s: start %s (plate %d, bed %s, ams %v slot %d) requested by %s",
		p.cfg.Name, req.FileName, req.Plate, req.BedType, req.UseAMS, req.AMSSlot, adminName)
	return nil
}

// StartPrint dispatches a job on one printer.
func (m *PrinterManager) StartPrint(id string, req StartRequest, adminName string) error {
	p, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("unknown printer")
	}
	return p.startPrint(req, adminName)
}
