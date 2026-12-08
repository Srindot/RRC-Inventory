package main

// Which filaments a plate uses, read from the sliced 3MF on the printer, so
// an admin starting a print can map each one to an AMS slot.
//
// A sliced 3MF is a zip. Metadata/slice_info.config lists every plate with
// the filaments it actually uses:
//
//	<plate>
//	  <metadata key="index" value="1"/>
//	  <filament id="2" type="PETG" color="#FFFFFF" used_m="1.2" used_g="3.7"/>
//	</plate>
//
// The filament id is the slot in the file's own filament list (1-based), which
// is what project_file's ams_mapping is indexed by.

import (
	"archive/zip"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
)

// plateReadLimit caps how much of a file is downloaded to read its plates.
const plateReadLimit = 100 << 20

// plateReadWait is how long a plate read waits for another file's read on
// the same printer to finish before saying the printer is busy.
const plateReadWait = 3 * time.Second

// sliceInfoLimit caps the decompressed size of slice_info.config.
const sliceInfoLimit = 4 << 20

// PlateFilament is one filament a plate uses.
type PlateFilament struct {
	ID    int     `json:"id"`
	Type  string  `json:"type"`
	Color string  `json:"color"`
	UsedG float64 `json:"used_g"`
	UsedM float64 `json:"used_m"`
}

// PlateInfo is one plate in a sliced file.
type PlateInfo struct {
	Index     int             `json:"index"`
	Filaments []PlateFilament `json:"filaments"`
}

type sliceInfoXML struct {
	Plates []struct {
		Metadata []struct {
			Key   string `xml:"key,attr"`
			Value string `xml:"value,attr"`
		} `xml:"metadata"`
		Filaments []struct {
			ID    string `xml:"id,attr"`
			Type  string `xml:"type,attr"`
			Color string `xml:"color,attr"`
			UsedG string `xml:"used_g,attr"`
			UsedM string `xml:"used_m,attr"`
		} `xml:"filament"`
	} `xml:"plate"`
}

// parseSliceInfo reads the plates out of slice_info.config.
func parseSliceInfo(data []byte) ([]PlateInfo, error) {
	var doc sliceInfoXML
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the file's slice information could not be read: %w", err)
	}
	plates := make([]PlateInfo, 0, len(doc.Plates))
	for i, raw := range doc.Plates {
		plate := PlateInfo{Index: i + 1, Filaments: []PlateFilament{}}
		for _, m := range raw.Metadata {
			if m.Key == "index" {
				if n, err := strconv.Atoi(strings.TrimSpace(m.Value)); err == nil && n > 0 {
					plate.Index = n
				}
			}
		}
		for _, f := range raw.Filaments {
			id, err := strconv.Atoi(strings.TrimSpace(f.ID))
			if err != nil || id < 1 {
				continue
			}
			if id > maxAMSMapping {
				return nil, fmt.Errorf("plate %d uses filament %d; at most %d filaments can be mapped to the AMS",
					plate.Index, id, maxAMSMapping)
			}
			g, _ := strconv.ParseFloat(strings.TrimSpace(f.UsedG), 64)
			m, _ := strconv.ParseFloat(strings.TrimSpace(f.UsedM), 64)
			plate.Filaments = append(plate.Filaments, PlateFilament{
				ID: id, Type: strings.TrimSpace(f.Type), Color: normaliseColor(f.Color), UsedG: g, UsedM: m,
			})
		}
		sort.Slice(plate.Filaments, func(a, b int) bool { return plate.Filaments[a].ID < plate.Filaments[b].ID })
		plates = append(plates, plate)
	}
	sort.Slice(plates, func(a, b int) bool { return plates[a].Index < plates[b].Index })
	return plates, nil
}

// normaliseColor turns "#FFFFFF" or "FFFFFFFF" into "#ffffff"; anything else
// comes back empty.
func normaliseColor(c string) string {
	c = strings.TrimPrefix(strings.TrimSpace(c), "#")
	if len(c) == 8 {
		c = c[:6]
	}
	if len(c) != 6 {
		return ""
	}
	if _, err := strconv.ParseUint(c, 16, 32); err != nil {
		return ""
	}
	return "#" + strings.ToLower(c)
}

// FilePlates is what a sliced file says about its filaments.
type FilePlates struct {
	Plates []PlateInfo `json:"plates"`
	// FilamentCount is how many filaments the project defines, which is how
	// long Bambu Studio makes ams_mapping. Zero when the file does not say.
	FilamentCount int `json:"filament_count"`
}

// projectSettingsLimit caps the decompressed size of project_settings.config.
const projectSettingsLimit = 8 << 20

// projectFilamentCount reads the project's filament count from
// project_settings.config: the length of filament_colour, or of
// filament_type when that is missing. Zero when neither can be read.
func projectFilamentCount(data []byte) int {
	var settings struct {
		Colour []json.RawMessage `json:"filament_colour"`
		Type   []json.RawMessage `json:"filament_type"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return 0
	}
	n := len(settings.Colour)
	if n == 0 {
		n = len(settings.Type)
	}
	if n > maxAMSMapping {
		return 0
	}
	return n
}

func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, limit))
}

// readPlatesFromZip opens a downloaded 3MF and parses its slice info and the
// project's filament count.
func readPlatesFromZip(r io.ReaderAt, size int64) (FilePlates, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return FilePlates{}, fmt.Errorf("this is not a sliced 3MF file")
	}
	var out FilePlates
	found := false
	for _, f := range zr.File {
		switch f.Name {
		case "Metadata/slice_info.config":
			data, err := readZipEntry(f, sliceInfoLimit)
			if err != nil {
				return FilePlates{}, fmt.Errorf("the file's slice information could not be read: %w", err)
			}
			plates, err := parseSliceInfo(data)
			if err != nil {
				return FilePlates{}, err
			}
			out.Plates, found = plates, true
		case "Metadata/project_settings.config":
			// Optional: without it the mapping is sized from the plates.
			if data, err := readZipEntry(f, projectSettingsLimit); err == nil {
				out.FilamentCount = projectFilamentCount(data)
			}
		}
	}
	if !found {
		return FilePlates{}, fmt.Errorf("this file has no slice information - is it sliced?")
	}
	return out, nil
}

// plateCache remembers what files hold, per printer and file name, with the
// size and time the file had when read: reopening the start dialog does not
// download it again, and startPrint can check a mapping against it. Entries
// are dropped when a file of that name is sent, replaced or deleted.
type cachedPlates struct {
	size  uint64
	mtime int64
	info  FilePlates
}

var plateCache = struct {
	sync.Mutex
	entries map[string]cachedPlates
}{entries: map[string]cachedPlates{}}

const plateCacheMax = 128

func plateKey(printerID, name string) string {
	return printerID + "\x00" + strings.ToLower(name)
}

// cachedPlatesFor returns what is known about a file whose listing shows size.
func cachedPlatesFor(printerID, name string, size uint64) (FilePlates, bool) {
	plateCache.Lock()
	defer plateCache.Unlock()
	c, ok := plateCache.entries[plateKey(printerID, name)]
	if !ok || c.size != size {
		return FilePlates{}, false
	}
	return c.info, true
}

// forgetPlates drops what is cached for one file on a printer, or for every
// file when name is empty.
func forgetPlates(printerID, name string) {
	plateCache.Lock()
	defer plateCache.Unlock()
	if name != "" {
		delete(plateCache.entries, plateKey(printerID, name))
		return
	}
	for key := range plateCache.entries {
		if strings.HasPrefix(key, printerID+"\x00") {
			delete(plateCache.entries, key)
		}
	}
}

// plateFlight is one read in progress; callers asking for the same file
// meanwhile wait for it instead of starting their own.
type plateFlight struct {
	done chan struct{}
	info FilePlates
	err  error
}

var plateReads = struct {
	sync.Mutex
	flights map[string]*plateFlight
	slots   map[string]chan struct{} // one read per printer at a time
}{flights: map[string]*plateFlight{}, slots: map[string]chan struct{}{}}

func plateSlot(printerID string) chan struct{} {
	plateReads.Lock()
	defer plateReads.Unlock()
	slot, ok := plateReads.slots[printerID]
	if !ok {
		slot = make(chan struct{}, 1)
		plateReads.slots[printerID] = slot
	}
	return slot
}

// Plates reads which filaments each plate of a file on the printer uses. The
// download stops when ctx ends (the browser went away or asked for another
// file).
func (p *printer) Plates(ctx context.Context, name string) (FilePlates, error) {
	if !strings.HasSuffix(strings.ToLower(name), ".3mf") {
		return FilePlates{}, fmt.Errorf("only sliced .3mf files list their filaments")
	}
	key := plateKey(p.cfg.ID, name)

	// A follower whose leader was cancelled tries again as the leader, once.
	for attempt := 0; attempt < 2; attempt++ {
		plateReads.Lock()
		flight, running := plateReads.flights[key]
		if !running {
			flight = &plateFlight{done: make(chan struct{})}
			plateReads.flights[key] = flight
		}
		plateReads.Unlock()

		if running {
			select {
			case <-flight.done:
			case <-ctx.Done():
				return FilePlates{}, ctx.Err()
			}
			if errors.Is(flight.err, context.Canceled) || errors.Is(flight.err, context.DeadlineExceeded) {
				continue
			}
			return flight.info, flight.err
		}

		flight.info, flight.err = p.readPlates(ctx, name)
		plateReads.Lock()
		delete(plateReads.flights, key)
		plateReads.Unlock()
		close(flight.done)
		return flight.info, flight.err
	}
	return FilePlates{}, fmt.Errorf("reading the file was interrupted - try again")
}

// readPlates does one read, one per printer at a time: each holds an FTP
// session (a printer only has two) for as long as the download takes.
func (p *printer) readPlates(ctx context.Context, name string) (FilePlates, error) {
	slot := plateSlot(p.cfg.ID)
	timer := time.NewTimer(plateReadWait)
	defer timer.Stop()
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-timer.C:
		return FilePlates{}, fmt.Errorf("the printer is busy reading another file - try again in a moment")
	case <-ctx.Done():
		return FilePlates{}, ctx.Err()
	}

	var cached FilePlates
	var entry *ftp.Entry
	check := func(e *ftp.Entry) error {
		entry = e
		plateCache.Lock()
		defer plateCache.Unlock()
		if c, ok := plateCache.entries[plateKey(p.cfg.ID, e.Name)]; ok && c.size == e.Size && c.mtime == e.Time.Unix() {
			cached = c.info
			return errSkipDownload
		}
		return nil
	}

	tmp, err := os.CreateTemp("", "plate-*.3mf")
	if err != nil {
		return FilePlates{}, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	_, err = p.downloadFile(ctx, name, plateReadLimit, check, tmp)
	if errors.Is(err, errSkipDownload) {
		return cached, nil
	}
	if err != nil {
		return FilePlates{}, err
	}

	info, err := tmp.Stat()
	if err != nil {
		return FilePlates{}, err
	}
	plates, err := readPlatesFromZip(tmp, info.Size())
	if err != nil {
		return FilePlates{}, err
	}

	plateCache.Lock()
	if len(plateCache.entries) >= plateCacheMax {
		plateCache.entries = map[string]cachedPlates{}
	}
	plateCache.entries[plateKey(p.cfg.ID, entry.Name)] = cachedPlates{size: entry.Size, mtime: entry.Time.Unix(), info: plates}
	plateCache.Unlock()
	return plates, nil
}

// Plates reads a file's plates on one printer.
func (m *PrinterManager) Plates(ctx context.Context, id, name string) (FilePlates, error) {
	p, ok := m.byID[id]
	if !ok {
		return FilePlates{}, fmt.Errorf("unknown printer")
	}
	return p.Plates(ctx, name)
}
