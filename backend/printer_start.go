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
	// AMSMapping maps each of the file's filaments to an AMS tray: index i is
	// filament id i+1 (as slice_info.config numbers them), the value a global
	// tray (unit*4 + slot) or -1 for a filament this plate does not use. When
	// empty, the single AMSSlot above feeds filament 1 (the old behaviour).
	AMSMapping []int `json:"ams_mapping"`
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
	// The same mapping as unit and slot, which newer firmware reads; left
	// out when the AMS is not used.
	AMSMapping2 []amsTray `json:"ams_mapping2,omitempty"`
	ProfileID   string    `json:"profile_id"`
	ProjectID   string    `json:"project_id"`
	SubtaskID   string    `json:"subtask_id"`
	TaskID      string    `json:"task_id"`
}

// amsTray is one ams_mapping2 entry. An unused filament is 255/255.
type amsTray struct {
	AmsID  int `json:"ams_id"`
	SlotID int `json:"slot_id"`
}

// maxAMSMapping is the most filaments a mapping may cover.
const maxAMSMapping = 32

// amsMappings builds ams_mapping and ams_mapping2 for a request.
func amsMappings(req StartRequest) ([]int, []amsTray) {
	if !req.UseAMS {
		return []int{}, nil
	}
	mapping := req.AMSMapping
	if len(mapping) == 0 {
		mapping = []int{req.AMSSlot}
	}
	out := make([]int, len(mapping))
	trays := make([]amsTray, len(mapping))
	for i, tray := range mapping {
		out[i] = tray
		if tray < 0 {
			out[i] = -1
			trays[i] = amsTray{AmsID: 255, SlotID: 255}
		} else {
			trays[i] = amsTray{AmsID: tray / 4, SlotID: tray % 4}
		}
	}
	return out, trays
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
	amsMapping, amsMapping2 := amsMappings(req)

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
		AMSMapping2:   amsMapping2,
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

	if !req.UseAMS {
		req.AMSMapping = nil
	} else if len(req.AMSMapping) == 0 {
		if req.AMSSlot < 0 || req.AMSSlot > 15 {
			return fmt.Errorf("AMS slot %d is not valid", req.AMSSlot)
		}
	} else {
		if len(req.AMSMapping) > maxAMSMapping {
			return fmt.Errorf("the AMS mapping covers too many filaments")
		}
		mapped := false
		for i, tray := range req.AMSMapping {
			if tray < -1 || tray > 15 {
				return fmt.Errorf("filament %d is mapped to AMS slot %d, which is not valid", i+1, tray)
			}
			if tray >= 0 {
				mapped = true
			}
		}
		if !mapped {
			return fmt.Errorf("map at least one filament to an AMS slot, or print from the external spool")
		}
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
	var found *PrinterFile
	for i := range files {
		if files[i].Name == req.FileName {
			found = &files[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("%s is not on the printer - send it first", req.FileName)
	}
	if err := p.checkAMSMapping(req, found.Size); err != nil {
		return err
	}

	sequence := p.nextSequence()
	if err := p.sendCommand(sequence, "project_file", projectFilePayload(sequence, req)); err != nil {
		return err
	}
	started = true

	p.recordAction("start", adminName)
	mapping, _ := amsMappings(req)
	log.Printf("printer %s: start %s (plate %d, bed %s, ams %v mapping %v) requested by %s",
		p.cfg.Name, req.FileName, req.Plate, req.BedType, req.UseAMS, mapping, adminName)
	return nil
}

// checkAMSMapping refuses a mapping that would leave a filament unfed or
// point at a tray that is not there: every filament the plate uses (when the
// file has been read, see Plates) must map to a tray, and every tray must be
// a loaded slot in an AMS the printer reports right now.
func (p *printer) checkAMSMapping(req StartRequest, size uint64) error {
	if !req.UseAMS {
		return nil
	}
	mapping, _ := amsMappings(req)

	if info, ok := cachedPlatesFor(p.cfg.ID, req.FileName, size); ok && len(info.Plates) > 0 {
		var plate *PlateInfo
		for i := range info.Plates {
			if info.Plates[i].Index == req.Plate {
				plate = &info.Plates[i]
				break
			}
		}
		if plate == nil {
			return fmt.Errorf("%s has no plate %d", req.FileName, req.Plate)
		}
		for _, f := range plate.Filaments {
			if f.ID > len(mapping) || mapping[f.ID-1] < 0 {
				kind := f.Type
				if kind == "" {
					kind = "filament"
				}
				return fmt.Errorf("filament %d (%s) is used on plate %d but not mapped to an AMS slot", f.ID, kind, req.Plate)
			}
		}
	}

	p.mu.RLock()
	defer p.mu.RUnlock()
	for i, tray := range mapping {
		if tray < 0 {
			continue
		}
		unitID, slotNo := tray/4, tray%4+1
		var unit *AMSUnit
		for u := range p.amsUnits {
			if p.amsUnits[u].ID == unitID {
				unit = &p.amsUnits[u]
				break
			}
		}
		if unit == nil {
			return fmt.Errorf("filament %d is mapped to AMS %d, which the printer does not report", i+1, unitID+1)
		}
		loaded := false
		for _, slot := range unit.Slots {
			if slot.Slot == slotNo && !slot.Empty {
				loaded = true
				break
			}
		}
		if !loaded {
			return fmt.Errorf("filament %d is mapped to AMS %d slot %d, which is empty", i+1, unitID+1, slotNo)
		}
	}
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
