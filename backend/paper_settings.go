package main

// Print settings and the layout they give: which pages go on which side of
// which sheet, where, and how big.
//
// The backend lays the document out itself (paper_impose.go) rather than
// asking CUPS to, because the preview has to show exactly what comes out, and
// several of these (odd or even pages, reverse order, scaling to the
// printable area, two-sided with reverse) are not done reliably by the
// queue's filters. CUPS gets one finished page per side of paper and only
// the settings the printer itself carries out: copies, collation, two-sided,
// paper size and type, borderless, colour and quality.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// PaperSettings is what the print dialog sends.
type PaperSettings struct {
	Copies       int    `json:"copies"`
	Collate      bool   `json:"collate"`
	PageSet      string `json:"page_set"` // all, odd, even, range
	Pages        string `json:"pages"`    // for range: "1-4, 7"
	Reverse      bool   `json:"reverse"`
	Orientation  string `json:"orientation"` // auto, portrait, landscape
	Media        string `json:"media"`       // IPP media keyword
	MediaType    string `json:"media_type"`
	Sides        string `json:"sides"`
	Color        bool   `json:"color"`
	Quality      int    `json:"quality"`   // print-quality 3, 4, 5
	NumberUp     int    `json:"number_up"` // 1, 2, 4, 6, 9, 16
	Layout       string `json:"layout"`    // horizontal, vertical
	Borders      bool   `json:"borders"`
	Scale        string `json:"scale"` // fit, fill (photos), actual, custom
	ScalePercent int    `json:"scale_percent"`
	Borderless   bool   `json:"borderless"`
}

var (
	paperNumberUps   = []int{1, 2, 4, 6, 9, 16}
	paperOrientation = []string{"auto", "portrait", "landscape"}
)

const (
	paperMinScale = 25
	paperMaxScale = 400
)

// parsePaperSettings reads the settings JSON. Empty means every default.
func parsePaperSettings(raw string) (PaperSettings, error) {
	var s PaperSettings
	if strings.TrimSpace(raw) == "" {
		return s, nil
	}
	if len(raw) > 4096 {
		return s, fmt.Errorf("the print settings are too long")
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("the print settings could not be read")
	}
	return s, nil
}

// normalise checks every setting against the allowed values and what the
// printer can do, fills in defaults, and drops what does not apply to a
// photo. It returns an error a person can act on.
func (s *PaperSettings) normalise(caps PaperCaps, photo bool) error {
	if s.Copies == 0 {
		s.Copies = 1
	}
	maxCopies := min(paperMaxCopies, caps.MaxCopies)
	if s.Copies < 1 || s.Copies > maxCopies {
		return fmt.Errorf("copies must be between 1 and %d", maxCopies)
	}
	if s.Media == "" {
		s.Media = caps.DefaultSize
	}
	size := caps.size(s.Media)
	if size == nil {
		return fmt.Errorf("the printer does not take that paper size")
	}
	if s.MediaType == "" {
		s.MediaType = caps.DefaultType
	}
	if !caps.hasType(s.MediaType) {
		return fmt.Errorf("the printer does not take that paper type")
	}
	if s.Quality == 0 {
		s.Quality = 4
		if !caps.hasQuality(4) {
			s.Quality = caps.Qualities[0]
		}
	}
	if !caps.hasQuality(s.Quality) {
		return fmt.Errorf("the printer does not offer that print quality")
	}
	if s.Color && !caps.Color {
		return fmt.Errorf("this printer cannot print in colour")
	}
	if s.Orientation == "" {
		s.Orientation = "auto"
	}
	if !containsString(paperOrientation, s.Orientation) {
		return fmt.Errorf("unknown orientation %q", s.Orientation)
	}

	if photo {
		// A photo is one page: no page choice, layout or two-sided.
		s.PageSet, s.Pages, s.Reverse, s.NumberUp, s.Layout, s.Borders = "all", "", false, 1, "horizontal", false
		s.Sides = "one-sided"
		if s.Scale == "" {
			s.Scale = "fit"
		}
		if s.Scale != "fit" && s.Scale != "fill" {
			return fmt.Errorf("a photo can only be fitted to the paper or fill it")
		}
		s.ScalePercent = 0
	} else {
		switch s.PageSet {
		case "", "all":
			s.PageSet, s.Pages = "all", ""
		case "odd", "even":
			s.Pages = ""
		case "range":
			s.Pages = strings.TrimSpace(s.Pages)
			if s.Pages == "" {
				return fmt.Errorf("type the pages to print, such as 1-4, 7")
			}
			if _, err := parsePageRanges(s.Pages); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown page choice %q", s.PageSet)
		}
		switch s.Sides {
		case "", "one-sided":
			s.Sides = "one-sided"
		case "two-sided-long-edge", "two-sided-short-edge":
			if !caps.Duplex {
				return fmt.Errorf("this printer cannot print on both sides")
			}
		default:
			return fmt.Errorf("unknown two-sided setting %q", s.Sides)
		}
		if s.NumberUp == 0 {
			s.NumberUp = 1
		}
		if !containsInt(paperNumberUps, s.NumberUp) {
			return fmt.Errorf("pages per sheet must be 1, 2, 4, 6, 9 or 16")
		}
		switch s.Layout {
		case "":
			s.Layout = "horizontal"
		case "horizontal", "vertical":
		default:
			return fmt.Errorf("unknown page order %q", s.Layout)
		}
		if s.NumberUp == 1 {
			s.Layout, s.Borders = "horizontal", false
		}
		switch s.Scale {
		case "", "fit":
			s.Scale, s.ScalePercent = "fit", 0
		case "actual":
			s.ScalePercent = 0
		case "custom":
			if s.ScalePercent < paperMinScale || s.ScalePercent > paperMaxScale {
				return fmt.Errorf("scale must be between %d%% and %d%%", paperMinScale, paperMaxScale)
			}
		default:
			return fmt.Errorf("unknown scale %q", s.Scale)
		}
		if s.NumberUp > 1 {
			// Several pages on a sheet are always fitted into their spaces
			s.Scale, s.ScalePercent = "fit", 0
		}
	}
	if s.Copies == 1 {
		s.Collate = true
	}
	if s.Borderless && !size.Borderless {
		return fmt.Errorf("%s cannot be printed borderless", size.Name)
	}

	if c := caps.refused(s.ippJobValues(size)); c != nil {
		switch {
		case c["sides"] != nil && c["media"] != nil:
			return fmt.Errorf("the printer cannot print on both sides of %s", size.Name)
		case c["sides"] != nil && c["media-type"] != nil:
			return fmt.Errorf("the printer can only print on both sides of plain paper")
		case c["sides"] != nil:
			return fmt.Errorf("borderless prints cannot be two-sided")
		case c["media"] != nil:
			return fmt.Errorf("%s cannot be printed borderless", size.Name)
		}
		return fmt.Errorf("the printer cannot print with those settings together")
	}
	return nil
}

// ippJobValues are the job's values for checking job-constraints-supported.
func (s PaperSettings) ippJobValues(size *PaperSize) map[string]string {
	m := s.margins(size)
	return map[string]string{
		"media": s.Media, "media-type": s.MediaType, "sides": s.Sides,
		"media-top-margin": strconv.Itoa(m[0]), "media-right-margin": strconv.Itoa(m[1]),
		"media-bottom-margin": strconv.Itoa(m[2]), "media-left-margin": strconv.Itoa(m[3]),
	}
}

// margins are the paper's unprintable edges for this job.
func (s PaperSettings) margins(size *PaperSize) [4]int {
	if s.Borderless {
		return [4]int{}
	}
	return size.Margins
}

func (s PaperSettings) duplex() bool { return s.Sides != "one-sided" }

// ippAttrs are the job attributes for CUPS. Everything about the layout is
// already in the document; these are what the printer does itself.
//
// Tried against the queue (cups-filters 2.0, see cups/README.md): the paper
// size is only taken from the media keyword (media-col's media-size is
// ignored), borderless only from the PPD's PageSize name ("4x6.Borderless"),
// the paper type from media-col, and collated copies are made by the
// filters, but uncollated ones come out collated - so those are written
// into the document instead (see printSides) and sent as one copy.
func (s PaperSettings) ippAttrs(size *PaperSize) []ippAttr {
	m := s.margins(size)
	colorMode := "monochrome"
	if s.Color {
		colorMode = "color"
	}
	copies := s.Copies
	if !s.Collate {
		copies = 1
	}
	attrs := []ippAttr{
		ippInt(ippTagInteger, "copies", copies),
		ippString(ippTagKeyword, "sides", s.Sides),
		ippString(ippTagKeyword, "print-color-mode", colorMode),
		ippInt(ippTagEnum, "print-quality", s.Quality),
		ippString(ippTagKeyword, "media", s.Media),
		ippCollection("media-col",
			ippCollection("media-size",
				ippInt(ippTagInteger, "x-dimension", size.Width),
				ippInt(ippTagInteger, "y-dimension", size.Height)),
			ippString(ippTagKeyword, "media-type", s.MediaType),
			ippInt(ippTagInteger, "media-top-margin", m[0]),
			ippInt(ippTagInteger, "media-right-margin", m[1]),
			ippInt(ippTagInteger, "media-bottom-margin", m[2]),
			ippInt(ippTagInteger, "media-left-margin", m[3])),
		// Each page of the document is already one side of a sheet, the
		// size of the paper and the right way up.
		ippInt(ippTagEnum, "orientation-requested", 3),
		ippString(ippTagKeyword, "print-scaling", "none"),
	}
	if s.Borderless {
		attrs = append(attrs, ippString(ippTagName, "PageSize", cupsPageSizeName(size.Key)+".Borderless"))
	}
	if copies > 1 {
		attrs = append(attrs, ippString(ippTagKeyword, "multiple-document-handling", "separate-documents-collated-copies"))
	}
	return attrs
}

// printSides lists the sides to print, in order: every side once, or for
// uncollated copies each sheet (front and back) as many times as copies.
func printSides(l paperLayout, s PaperSettings) []int {
	var out []int
	for sheet := 0; sheet < l.Sheets(); sheet++ {
		n := 1
		if !s.Collate {
			n = s.Copies
		}
		for i := 0; i < n; i++ {
			out = append(out, l.sheetSides(sheet)...)
		}
	}
	return out
}

// summary is the settings in a few words, for the job history.
func (s PaperSettings) summary(caps PaperCaps) string {
	var parts []string
	if size := caps.size(s.Media); size != nil {
		parts = append(parts, size.Name)
	}
	if s.MediaType != caps.DefaultType {
		for _, t := range caps.Types {
			if t.Key == s.MediaType {
				parts = append(parts, strings.ToLower(t.Name[:1])+t.Name[1:])
			}
		}
	}
	if s.NumberUp > 1 {
		parts = append(parts, fmt.Sprintf("%d per sheet", s.NumberUp))
	}
	switch s.PageSet {
	case "odd":
		parts = append(parts, "odd pages")
	case "even":
		parts = append(parts, "even pages")
	}
	if s.Reverse {
		parts = append(parts, "reversed")
	}
	switch s.Quality {
	case 3:
		parts = append(parts, "draft")
	case 5:
		parts = append(parts, "high quality")
	}
	if s.Borderless {
		parts = append(parts, "borderless")
	}
	if s.Copies > 1 && !s.Collate {
		parts = append(parts, "uncollated")
	}
	return strings.Join(parts, ", ")
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

// --- Layout -------------------------------------------------------------

// pageBox is a source page's size, upright, in points.
type pageBox struct{ W, H float64 }

// paperCell is one source page's place on a side of a sheet, in the side's
// own upright coordinates (points, origin bottom left).
type paperCell struct {
	Page       int // 1-based source page
	X, Y, W, H float64
}

// paperSide is one side of a sheet of paper.
type paperSide struct {
	// Landscape sides are read with the paper turned; they are drawn onto
	// the portrait paper turned a quarter anticlockwise.
	Landscape bool
	Cells     []paperCell // none for a blank back
}

// paperLayout is a whole document laid out for printing.
type paperLayout struct {
	MediaW, MediaH float64 // points, portrait
	Sides          []paperSide
	Selected       int // source pages printed
	Total          int // source pages in the document
	Duplex         bool
	Scale          string
	ScalePercent   int
	Borders        bool
}

// Sheets is the paper one copy takes.
func (l paperLayout) Sheets() int {
	if l.Duplex {
		return (len(l.Sides) + 1) / 2
	}
	return len(l.Sides)
}

// sheetSides lists the indexes into Sides of sheet n (0-based): front, then
// back when two-sided.
func (l paperLayout) sheetSides(n int) []int {
	if !l.Duplex {
		return []int{n}
	}
	if 2*n+1 < len(l.Sides) {
		return []int{2 * n, 2*n + 1}
	}
	return []int{2 * n}
}

func hmmToPt(v int) float64 { return float64(v) / 2540 * 72 }

// selectPages lists the source pages a setting prints.
func selectPages(s PaperSettings, total int) ([]int, error) {
	var pages []int
	switch s.PageSet {
	case "odd", "even":
		start := 1
		if s.PageSet == "even" {
			start = 2
		}
		for p := start; p <= total; p += 2 {
			pages = append(pages, p)
		}
		if len(pages) == 0 {
			return nil, fmt.Errorf("the document has only 1 page, so it has no even pages")
		}
	case "range":
		ranges, err := parsePageRanges(s.Pages)
		if err != nil {
			return nil, err
		}
		for _, r := range ranges {
			for p := r[0]; p <= min(r[1], total); p++ {
				pages = append(pages, p)
			}
		}
		if len(pages) == 0 {
			return nil, fmt.Errorf("the document has %s; none of the pages you chose are in it", plural(int64(total), "page"))
		}
	default:
		for p := 1; p <= total; p++ {
			pages = append(pages, p)
		}
	}
	return pages, nil
}

// grid gives the columns and rows for n pages on a side.
func grid(n int, landscapeSide bool) (cols, rows int) {
	switch n {
	case 2:
		cols, rows = 1, 2
	case 4:
		cols, rows = 2, 2
	case 6:
		cols, rows = 2, 3
	case 9:
		cols, rows = 3, 3
	case 16:
		cols, rows = 4, 4
	default:
		return 1, 1
	}
	if landscapeSide {
		cols, rows = rows, cols
	}
	return cols, rows
}

// layoutDocument works out every side of every sheet. It needs only the
// page sizes, so the sheet count is known before anything is drawn.
func layoutDocument(s PaperSettings, size *PaperSize, pages []pageBox) (paperLayout, error) {
	l := paperLayout{MediaW: hmmToPt(size.Width), MediaH: hmmToPt(size.Height), Total: len(pages),
		Duplex: s.duplex(), Scale: s.Scale, ScalePercent: s.ScalePercent, Borders: s.Borders}
	if len(pages) == 0 {
		return l, fmt.Errorf("the document has no pages")
	}
	chosen, err := selectPages(s, len(pages))
	if err != nil {
		return l, err
	}
	l.Selected = len(chosen)

	margins := s.margins(size)
	top, right, bottom, left := hmmToPt(margins[0]), hmmToPt(margins[1]), hmmToPt(margins[2]), hmmToPt(margins[3])

	n := max(s.NumberUp, 1)
	for start := 0; start < len(chosen); start += n {
		group := chosen[start:min(start+n, len(chosen))]
		first := pages[group[0]-1]
		pageLandscape := s.Orientation == "landscape" || (s.Orientation == "auto" && first.W > first.H)
		side := paperSide{Landscape: pageLandscape}
		if n == 2 || n == 6 {
			// Two or six pages sit best across the turned sheet
			side.Landscape = !pageLandscape
		}

		// The printable area in the side's own coordinates. A landscape
		// side is the paper turned a quarter anticlockwise, so its top is
		// the paper's left edge.
		w, h := l.MediaW, l.MediaH
		mt, mr, mb, ml := top, right, bottom, left
		if side.Landscape {
			w, h = h, w
			mt, mr, mb, ml = left, top, right, bottom
		}
		areaX, areaY, areaW, areaH := ml, mb, w-ml-mr, h-mt-mb

		cols, rows := grid(n, side.Landscape)
		cw, ch := areaW/float64(cols), areaH/float64(rows)
		for i, page := range group {
			col, row := i%cols, i/cols
			if s.Layout == "vertical" {
				col, row = i/rows, i%rows
			}
			side.Cells = append(side.Cells, paperCell{Page: page,
				X: areaX + float64(col)*cw, Y: areaY + float64(rows-1-row)*ch, W: cw, H: ch})
		}
		l.Sides = append(l.Sides, side)
	}

	if l.Duplex && len(l.Sides)%2 == 1 {
		// A blank back, so the next copy starts on a fresh sheet
		l.Sides = append(l.Sides, paperSide{Landscape: l.Sides[len(l.Sides)-1].Landscape})
	}
	if s.Reverse {
		// Last sheet first, each sheet still front then back
		step := 1
		if l.Duplex {
			step = 2
		}
		var out []paperSide
		for i := len(l.Sides) - step; i >= 0; i -= step {
			out = append(out, l.Sides[i:i+step]...)
		}
		l.Sides = out
	}
	return l, nil
}

// countSheets is the paper a job takes: sides of the layout (after page
// choice, pages per sheet and two-sided), times copies.
func countSheets(l paperLayout, copies int) int {
	return l.Sheets() * max(copies, 1)
}
