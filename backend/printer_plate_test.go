package main

import (
	"archive/zip"
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

const sampleSliceInfo = `<?xml version="1.0" encoding="UTF-8"?>
<config>
  <header><header_item key="X-BBL-Client-Type" value="slicer"/></header>
  <plate>
    <metadata key="index" value="1"/>
    <metadata key="prediction" value="1200"/>
    <filament id="3" tray_info_idx="GFG99" type="PETG" color="#FF0000FF" used_m="2.1" used_g="6.40"/>
    <filament id="1" tray_info_idx="GFA00" type="PLA" color="#FFFFFF" used_m="1.0" used_g="3.00"/>
  </plate>
  <plate>
    <metadata key="index" value="2"/>
  </plate>
</config>`

func make3MF(t *testing.T, sliceInfo string, projectSettings ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if sliceInfo != "" {
		w, _ := zw.Create("Metadata/slice_info.config")
		w.Write([]byte(sliceInfo))
	}
	for _, ps := range projectSettings {
		w, _ := zw.Create("Metadata/project_settings.config")
		w.Write([]byte(ps))
	}
	w, _ := zw.Create("Metadata/plate_1.gcode")
	w.Write([]byte("G28\n"))
	zw.Close()
	return buf.Bytes()
}

func TestParseSliceInfo(t *testing.T) {
	plates, err := parseSliceInfo([]byte(sampleSliceInfo))
	if err != nil {
		t.Fatal(err)
	}
	if len(plates) != 2 || plates[0].Index != 1 || plates[1].Index != 2 {
		t.Fatalf("plates = %+v", plates)
	}
	f := plates[0].Filaments
	if len(f) != 2 || f[0].ID != 1 || f[1].ID != 3 {
		t.Fatalf("filaments not sorted by id: %+v", f)
	}
	if f[1].Type != "PETG" || f[1].Color != "#ff0000" || f[1].UsedG != 6.4 {
		t.Errorf("filament 3 = %+v", f[1])
	}
	if len(plates[1].Filaments) != 0 {
		t.Errorf("empty plate has filaments: %+v", plates[1].Filaments)
	}
	if _, err := parseSliceInfo([]byte("<config><plate>")); err == nil {
		t.Error("broken XML accepted")
	}
}

func TestPlatesFromPrinterAreCached(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.cfg.ID = "plate-test"
	fake.put("part.gcode.3mf", make3MF(t, sampleSliceInfo))
	fake.put("unsliced.3mf", make3MF(t, ""))
	fake.put("raw.gcode", []byte("G28"))

	got, err := p.Plates(context.Background(), "part.gcode.3mf")
	if err != nil {
		t.Fatal(err)
	}
	if plates := got.Plates; len(plates) != 2 || len(plates[0].Filaments) != 2 {
		t.Fatalf("plates = %+v", plates)
	}
	if got.FilamentCount != 0 {
		t.Errorf("filament_count = %d without project settings, want 0", got.FilamentCount)
	}
	if _, err := p.Plates(context.Background(), "part.gcode.3mf"); err != nil {
		t.Fatal(err)
	}
	if n := fake.retrCount(); n != 1 {
		t.Errorf("file downloaded %d times, want once (cached)", n)
	}

	if _, err := p.Plates(context.Background(), "unsliced.3mf"); err == nil || !strings.Contains(err.Error(), "sliced") {
		t.Errorf("unsliced file: %v", err)
	}
	if _, err := p.Plates(context.Background(), "raw.gcode"); err == nil {
		t.Error("bare gcode accepted")
	}
	if _, err := p.Plates(context.Background(), "missing.3mf"); err == nil || !strings.Contains(err.Error(), "not on the printer") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := p.Plates(context.Background(), "../x.3mf"); err == nil {
		t.Error("path accepted")
	}
}

func TestAMSMappingPayload(t *testing.T) {
	print := decodePayload(t, projectFilePayload(1, StartRequest{
		FileName: "a.gcode.3mf", Plate: 1, BedType: "cool_plate", UseAMS: true,
		AMSMapping: []int{5, -1, 0},
	}))
	m, _ := print["ams_mapping"].([]any)
	if len(m) != 3 || m[0] != float64(5) || m[1] != float64(-1) || m[2] != float64(0) {
		t.Errorf("ams_mapping = %v", print["ams_mapping"])
	}
	m2, _ := print["ams_mapping2"].([]any)
	if len(m2) != 3 {
		t.Fatalf("ams_mapping2 = %v", print["ams_mapping2"])
	}
	want := [][2]float64{{1, 1}, {255, 255}, {0, 0}}
	for i, w := range want {
		e := m2[i].(map[string]any)
		if e["ams_id"] != w[0] || e["slot_id"] != w[1] {
			t.Errorf("ams_mapping2[%d] = %v, want %v", i, e, w)
		}
	}

	// Without the AMS neither mapping says anything
	print = decodePayload(t, projectFilePayload(1, StartRequest{
		FileName: "a.gcode.3mf", Plate: 1, BedType: "cool_plate", AMSMapping: []int{3},
	}))
	if m, _ := print["ams_mapping"].([]any); len(m) != 0 {
		t.Errorf("ams_mapping without AMS = %v", m)
	}
	if _, ok := print["ams_mapping2"]; ok {
		t.Error("ams_mapping2 sent without AMS")
	}
}

func TestValidateAMSMapping(t *testing.T) {
	base := StartRequest{FileName: "a.gcode.3mf", BedType: "cool_plate", PlateClear: true, UseAMS: true}
	ok := base
	ok.AMSMapping = []int{-1, 7}
	if err := validateStart(&ok); err != nil {
		t.Errorf("valid mapping refused: %v", err)
	}
	for _, mapping := range [][]int{{-1, -1}, {16}, {-2}, make([]int, maxAMSMapping+1)} {
		req := base
		req.AMSMapping = mapping
		if err := validateStart(&req); err == nil {
			t.Errorf("mapping %v accepted", mapping)
		}
	}
	off := base
	off.UseAMS = false
	off.AMSMapping = []int{99}
	if err := validateStart(&off); err != nil || off.AMSMapping != nil {
		t.Errorf("mapping not ignored without AMS: %v %v", err, off.AMSMapping)
	}
}

// A project with four filaments whose plate 1 uses only filament 2: the
// mapping is as long as the project (as Bambu Studio sends it), -1 padded.
func TestMappingSizedToProjectFilaments(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.cfg.ID = "plate-count-test"
	slice := `<config><plate><metadata key="index" value="1"/>` +
		`<filament id="2" type="PETG" color="#00FF00" used_g="5.0" used_m="1.6"/></plate></config>`
	settings := `{"filament_colour":["#FFFFFF","#00FF00","#000000","#FF0000"],"filament_type":["PLA","PETG","PLA","PLA"]}`
	fake.put("four.gcode.3mf", make3MF(t, slice, settings))

	got, err := p.Plates(context.Background(), "four.gcode.3mf")
	if err != nil {
		t.Fatal(err)
	}
	if got.FilamentCount != 4 {
		t.Fatalf("filament_count = %d, want 4", got.FilamentCount)
	}

	// What the start dialog builds: max(filament_count, highest id), -1
	// padded, the plate's filaments mapped
	length := got.FilamentCount
	for _, f := range got.Plates[0].Filaments {
		length = max(length, f.ID)
	}
	mapping := make([]int, length)
	for i := range mapping {
		mapping[i] = -1
	}
	for _, f := range got.Plates[0].Filaments {
		mapping[f.ID-1] = 6 // AMS 2 slot 3
	}

	req := StartRequest{FileName: "four.gcode.3mf", BedType: "cool_plate", PlateClear: true,
		UseAMS: true, AMSMapping: mapping}
	if err := validateStart(&req); err != nil {
		t.Fatal(err)
	}
	print := decodePayload(t, projectFilePayload(1, req))
	m, _ := print["ams_mapping"].([]any)
	want := []float64{-1, 6, -1, -1}
	if len(m) != len(want) {
		t.Fatalf("ams_mapping = %v, want %v", m, want)
	}
	for i := range want {
		if m[i] != want[i] {
			t.Errorf("ams_mapping = %v, want %v", m, want)
			break
		}
	}
	m2, _ := print["ams_mapping2"].([]any)
	want2 := [][2]float64{{255, 255}, {1, 2}, {255, 255}, {255, 255}}
	if len(m2) != len(want2) {
		t.Fatalf("ams_mapping2 = %v", m2)
	}
	for i, w := range want2 {
		e := m2[i].(map[string]any)
		if e["ams_id"] != w[0] || e["slot_id"] != w[1] {
			t.Errorf("ams_mapping2[%d] = %v, want %v", i, e, w)
		}
	}
}

func TestProjectFilamentCount(t *testing.T) {
	cases := map[string]int{
		`{"filament_colour":["#FFF","#000"]}`:            2,
		`{"filament_type":["PLA","PLA","PETG"]}`:         3,
		`{"filament_colour":[],"filament_type":["PLA"]}`: 1,
		`{"other":1}`:                   0,
		`not json`:                      0,
		`{"filament_colour":"#FFFFFF"}`: 0,
	}
	for in, want := range cases {
		if got := projectFilamentCount([]byte(in)); got != want {
			t.Errorf("%s: %d, want %d", in, got, want)
		}
	}
}

// threeFilamentPlate: plate 1 uses filaments 1 and 3.
const threeFilamentPlate = `<config><plate><metadata key="index" value="1"/>` +
	`<filament id="1" type="PLA" color="#FFFFFF" used_g="2"/>` +
	`<filament id="3" type="PETG" color="#000000" used_g="4"/></plate></config>`

// startablePrinter is a fake printer holding name, idle, with one AMS unit
// whose slots 1 and 3 are loaded and 2 and 4 empty.
func startablePrinter(t *testing.T, id, name string, body []byte) (*printer, *fakePrinterFTP) {
	t.Helper()
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.cfg.ID = id
	p.state = "IDLE"
	p.amsUnits = []AMSUnit{{ID: 0, Slots: []AMSSlot{
		{Slot: 1, Material: "PLA"}, {Slot: 2, Empty: true}, {Slot: 3, Material: "PETG"}, {Slot: 4, Empty: true},
	}}}
	fake.put(name, body)
	t.Cleanup(func() { forgetPlates(id, "") })
	return p, fake
}

// Once the file has been read, a filament the plate uses must be mapped.
func TestStartRequiresEveryUsedFilamentMapped(t *testing.T) {
	p, _ := startablePrinter(t, "start-map", "two.gcode.3mf", make3MF(t, threeFilamentPlate))
	if _, err := p.Plates(context.Background(), "two.gcode.3mf"); err != nil {
		t.Fatal(err)
	}
	req := StartRequest{FileName: "two.gcode.3mf", Plate: 1, BedType: "cool_plate", PlateClear: true,
		UseAMS: true, AMSMapping: []int{0, -1, -1}}
	err := p.startPrint(req, "tester")
	if err == nil || !strings.Contains(err.Error(), "filament 3") {
		t.Fatalf("expected filament 3 to be reported unmapped, got %v", err)
	}

	// Mapped in full, it gets past every check (and fails only for want of
	// an MQTT session)
	req.AMSMapping = []int{0, -1, 2}
	if err := p.startPrint(req, "tester"); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("full mapping should reach the publish, got %v", err)
	}

	req.Plate = 7
	if err := p.startPrint(req, "tester"); err == nil || !strings.Contains(err.Error(), "no plate 7") {
		t.Errorf("missing plate: %v", err)
	}
}

// Trays are checked against the AMS the printer reports right now.
func TestStartChecksLiveAMS(t *testing.T) {
	p, _ := startablePrinter(t, "start-live", "one.gcode.3mf", make3MF(t, sampleSliceInfo))
	cases := map[int]string{
		1: "AMS 1 slot 2, which is empty",
		5: "AMS 2, which the printer does not report",
	}
	for tray, want := range cases {
		req := StartRequest{FileName: "one.gcode.3mf", BedType: "cool_plate", PlateClear: true,
			UseAMS: true, AMSMapping: []int{tray}}
		if err := p.startPrint(req, "tester"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("tray %d: got %v, want %q", tray, err, want)
		}
	}
	// The old single-slot form is checked too
	req := StartRequest{FileName: "one.gcode.3mf", BedType: "cool_plate", PlateClear: true, UseAMS: true, AMSSlot: 3}
	if err := p.startPrint(req, "tester"); err == nil || !strings.Contains(err.Error(), "slot 4, which is empty") {
		t.Errorf("legacy slot: %v", err)
	}
}

// Replacing or deleting a file drops what was read from the old one.
func TestPlateCacheDroppedOnReplaceAndDelete(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.cfg.ID = "plate-replace"
	t.Cleanup(func() { forgetPlates("plate-replace", "") })
	ctx := context.Background()

	fake.put("part.gcode.3mf", make3MF(t, sampleSliceInfo))
	if _, err := p.Plates(ctx, "part.gcode.3mf"); err != nil {
		t.Fatal(err)
	}

	// Same name, new content
	replacement := make3MF(t, threeFilamentPlate)
	if err := p.ReplaceFile("part.gcode.3mf", bytes.NewReader(replacement), int64(len(replacement))); err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedPlatesFor("plate-replace", "part.gcode.3mf", uint64(len(replacement))); ok {
		t.Error("cache kept after replace")
	}
	got, err := p.Plates(ctx, "part.gcode.3mf")
	if err != nil {
		t.Fatal(err)
	}
	if f := got.Plates[0].Filaments; len(f) != 2 || f[1].ID != 3 {
		t.Errorf("stale plates after replace: %+v", got.Plates)
	}

	if err := p.DeleteFile("part.gcode.3mf"); err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedPlatesFor("plate-replace", "part.gcode.3mf", uint64(len(replacement))); ok {
		t.Error("cache kept after delete")
	}

	fake.put("a.gcode.3mf", make3MF(t, sampleSliceInfo))
	p.Plates(ctx, "a.gcode.3mf")
	p.state = "IDLE"
	if _, err := p.DeleteAllFiles(); err != nil {
		t.Fatal(err)
	}
	plateCache.Lock()
	for key := range plateCache.entries {
		if strings.HasPrefix(key, "plate-replace\x00") {
			t.Errorf("cache kept after delete-all: %q", key)
		}
	}
	plateCache.Unlock()
}

func TestFilamentIDAbove32IsAnError(t *testing.T) {
	xml := `<config><plate><metadata key="index" value="2"/><filament id="33" type="PLA"/></plate></config>`
	if _, err := parseSliceInfo([]byte(xml)); err == nil || !strings.Contains(err.Error(), "filament 33") {
		t.Errorf("expected an error naming filament 33, got %v", err)
	}
}

// Abandoning a read (the browser went away) frees the printer's FTP slot at
// once instead of holding it for the length of a stalled download.
func TestCancelledPlateReadReleasesSlot(t *testing.T) {
	fake := newFakePrinterFTP(t)
	fake.stallRetr = true
	p := fakePrinter(fake)
	p.cfg.ID = "plate-cancel"
	big := make3MF(t, sampleSliceInfo)
	fake.put("slow.gcode.3mf", big)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Plates(ctx, "slow.gcode.3mf")
		done <- err
	}()

	waitFor(t, 5*time.Second, "the download to start", func() bool { return fake.retrCount() == 1 })
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled read reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled read did not return")
	}
	waitFor(t, 5*time.Second, "the FTP slot to be released", func() bool { return len(p.ftpSlots()) == 0 })
	if len(plateSlot("plate-cancel")) != 0 {
		t.Error("plate read slot still held")
	}
}

// Two callers asking for the same file share one download.
func TestConcurrentPlateReadsShareOneDownload(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.cfg.ID = "plate-flight"
	t.Cleanup(func() { forgetPlates("plate-flight", "") })
	fake.put("shared.gcode.3mf", make3MF(t, sampleSliceInfo))

	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() {
			_, err := p.Plates(context.Background(), "shared.gcode.3mf")
			errs <- err
		}()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := fake.retrCount(); n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
}
