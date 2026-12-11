package main

// What the paper printer can do: its paper sizes (with their margins and
// whether they print borderless), paper types, print qualities, two-sided
// printing and colour, and the combinations it refuses ("no two-sided on
// photo paper"). The print dialog offers only these, and every job is
// checked against them.
//
// Read from the printer itself (Get-Printer-Attributes), falling back to the
// CUPS queue's copy when the printer is asleep, and to plain A4 when neither
// answers.

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	paperCapsMaxAge   = 10 * time.Minute
	paperCapsRetry    = 30 * time.Second
	paperDefaultMedia = "iso_a4_210x297mm"
)

// PaperSize is one paper size the printer takes. Sizes are in hundredths of
// a millimetre, as IPP gives them; margins are top, right, bottom, left.
type PaperSize struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Dims       string `json:"dims"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Margins    [4]int `json:"margins"`
	Borderless bool   `json:"borderless"`
}

// PaperChoice is a keyword the printer takes, with its name in words.
type PaperChoice struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// PaperCaps is everything the print dialog may offer.
type PaperCaps struct {
	Sizes       []PaperSize   `json:"sizes"`
	Types       []PaperChoice `json:"types"`
	Qualities   []int         `json:"qualities"` // print-quality: 3 draft, 4 normal, 5 high
	Duplex      bool          `json:"duplex"`
	Color       bool          `json:"color"`
	MaxCopies   int           `json:"max_copies"`
	DefaultSize string        `json:"default_size"`
	DefaultType string        `json:"default_type"`
	// Constraints are combinations the printer refuses: a job matching every
	// attribute of one (media, media-type, sides, media-*-margin) is invalid.
	Constraints []map[string][]string `json:"constraints"`
	Source      string                `json:"source"` // printer, queue or builtin
	fetched     time.Time
}

// builtinCaps is used until the printer or the queue has answered once.
func builtinCaps() PaperCaps {
	return PaperCaps{
		Sizes:       []PaperSize{{Key: paperDefaultMedia, Name: "A4", Dims: "210 × 297 mm", Width: 21000, Height: 29700, Margins: [4]int{300, 300, 300, 300}}},
		Types:       []PaperChoice{{Key: "stationery", Name: "Plain paper"}},
		Qualities:   []int{4},
		MaxCopies:   paperMaxCopies,
		DefaultSize: paperDefaultMedia,
		DefaultType: "stationery",
		Constraints: []map[string][]string{},
		Source:      "builtin",
	}
}

var paperSizeNames = map[string]string{
	"iso_a3_297x420mm":           "A3",
	"iso_a4_210x297mm":           "A4",
	"iso_a5_148x210mm":           "A5",
	"iso_a6_105x148mm":           "A6",
	"iso_b5_176x250mm":           "B5",
	"jis_b5_182x257mm":           "B5 (JIS)",
	"na_letter_8.5x11in":         "Letter",
	"na_legal_8.5x14in":          "Legal",
	"na_executive_7.25x10.5in":   "Executive",
	"na_foolscap_8.5x13in":       "Foolscap",
	"na_oficio_8.5x13.4in":       "Oficio",
	"om_india-legal_215x345mm":   "India legal",
	"na_index-4x6_4x6in":         "Photo 10 × 15 cm",
	"oe_photo-l_3.5x5in":         "Photo L",
	"na_5x7_5x7in":               "Photo 13 × 18 cm",
	"na_index-5x8_5x8in":         "Index card",
	"na_number-10_4.125x9.5in":   "Envelope #10",
	"iso_dl_110x220mm":           "Envelope DL",
	"iso_c5_162x229mm":           "Envelope C5",
	"na_monarch_3.875x7.5in":     "Envelope Monarch",
	"na_govt-letter_8x10in":      "Photo 8 × 10",
	"om_small-photo_100x150mm":   "10 × 15 cm photo",
	"na_index-3x5_3x5in":         "3 × 5 in card",
	"oe_photo-2l_5x7in":          "Photo 2L",
	"iso_a4-extra_235.5x322.3mm": "A4 extra",
}

var paperTypeNames = map[string]string{
	"stationery":              "Plain paper",
	"stationery-inkjet":       "Inkjet paper",
	"stationery-letterhead":   "Letterhead",
	"stationery-heavyweight":  "Heavy paper",
	"stationery-lightweight":  "Thin paper",
	"photographic":            "Photo paper",
	"photographic-glossy":     "Glossy photo paper",
	"photographic-high-gloss": "High-gloss photo paper",
	"photographic-semi-gloss": "Semi-gloss photo paper",
	"photographic-matte":      "Matte photo paper",
	"photographic-satin":      "Satin photo paper",
	"com.brother-bp71":        "Brother BP71 photo paper",
	"cardstock":               "Card",
	"envelope":                "Envelope",
	"labels":                  "Labels",
	"transparency":            "Transparency",
}

// cupsPPDSizes are the names CUPS gives these sizes in the queue's PPD,
// needed to ask for the borderless variant ("4x6.Borderless").
var cupsPPDSizes = map[string]string{
	"iso_a4_210x297mm": "A4", "iso_a5_148x210mm": "A5", "iso_a6_105x148mm": "A6",
	"na_letter_8.5x11in": "Letter", "na_legal_8.5x14in": "Legal", "na_executive_7.25x10.5in": "Executive",
	"na_index-4x6_4x6in": "4x6", "oe_photo-l_3.5x5in": "3.5x5", "na_5x7_5x7in": "5x7",
	"na_index-5x8_5x8in": "5x8", "na_govt-letter_8x10in": "8x10", "iso_b5_176x250mm": "ISOB5",
}

func cupsPageSizeName(key string) string { return cupsPPDSizes[key] }

// pwgDims reads the size out of a self-describing media name
// ("na_letter_8.5x11in"), in hundredths of a millimetre.
var pwgDimsPattern = regexp.MustCompile(`_([0-9.]+)x([0-9.]+)(mm|in)$`)

func pwgDims(key string) (w, h int, ok bool) {
	m := pwgDimsPattern.FindStringSubmatch(key)
	if m == nil {
		return 0, 0, false
	}
	a, err1 := strconv.ParseFloat(m[1], 64)
	b, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil || a <= 0 || b <= 0 {
		return 0, 0, false
	}
	unit := 100.0
	if m[3] == "in" {
		unit = 2540
	}
	return int(math.Round(a * unit)), int(math.Round(b * unit)), true
}

func trimNum(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// sizeName gives a size its everyday name and its dimensions.
func sizeName(key string, w, h int) (string, string) {
	dims := fmt.Sprintf("%s × %s mm", trimNum(math.Round(float64(w)/10)/10), trimNum(math.Round(float64(h)/10)/10))
	if strings.HasSuffix(key, "in") {
		dims = fmt.Sprintf("%s × %s in", trimNum(math.Round(float64(w)/2540*1000)/1000), trimNum(math.Round(float64(h)/2540*1000)/1000))
	}
	if n, ok := paperSizeNames[key]; ok {
		return n, dims
	}
	// "na_foo-bar_5x8in" -> "Foo bar"
	parts := strings.Split(key, "_")
	name := key
	if len(parts) >= 3 {
		name = strings.ReplaceAll(parts[1], "-", " ")
		name = strings.ToUpper(name[:1]) + name[1:]
	}
	return name, dims
}

func typeName(key string) (string, bool) {
	if n, ok := paperTypeNames[key]; ok {
		return n, true
	}
	if strings.Contains(key, ".") { // a vendor's own type we have no name for
		return "", false
	}
	n := strings.ReplaceAll(key, "-", " ")
	return strings.ToUpper(n[:1]) + n[1:], true
}

// capsFromIPP builds the capabilities from a Get-Printer-Attributes answer,
// from the printer or from the CUPS queue.
func capsFromIPP(r ippResponse, source string) PaperCaps {
	caps := PaperCaps{MaxCopies: paperMaxCopies, Constraints: []map[string][]string{}, Source: source}

	// Margins and borderless support per size, from media-col-database
	type sizeInfo struct {
		margins    [4]int
		haveNormal bool
		borderless bool
	}
	bySize := map[[2]int]*sizeInfo{}
	for _, col := range r.Attrs["media-col-database"] {
		size, ok := col.member("media-size")
		if !ok {
			continue
		}
		x, okx := size.member("x-dimension")
		y, oky := size.member("y-dimension")
		if !okx || !oky || x.Tag != ippTagInteger || y.Tag != ippTagInteger {
			continue // custom size ranges
		}
		var m [4]int
		for i, name := range []string{"media-top-margin", "media-right-margin", "media-bottom-margin", "media-left-margin"} {
			if v, ok := col.member(name); ok {
				m[i] = v.Int
			}
		}
		info := bySize[[2]int{x.Int, y.Int}]
		if info == nil {
			info = &sizeInfo{}
			bySize[[2]int{x.Int, y.Int}] = info
		}
		if m == [4]int{} {
			info.borderless = true
		} else if !info.haveNormal || m[0]+m[2] < info.margins[0]+info.margins[2] {
			info.margins, info.haveNormal = m, true
		}
	}
	findSize := func(w, h int) *sizeInfo {
		for k, v := range bySize {
			if abs(k[0]-w) <= 60 && abs(k[1]-h) <= 60 {
				return v
			}
		}
		return nil
	}

	seen := map[string]bool{}
	for _, key := range r.strs("media-supported") {
		if seen[key] || strings.HasPrefix(key, "custom_") {
			continue
		}
		seen[key] = true
		w, h, ok := pwgDims(key)
		if !ok {
			continue
		}
		if w > h {
			w, h = h, w
		}
		size := PaperSize{Key: key, Width: w, Height: h, Margins: [4]int{300, 300, 300, 300}}
		size.Name, size.Dims = sizeName(key, w, h)
		if info := findSize(w, h); info != nil {
			if info.haveNormal {
				size.Margins = info.margins
			}
			// Borderless needs the PPD's name for the size; see ippAttrs
			size.Borderless = info.borderless && cupsPageSizeName(key) != ""
		} else if len(bySize) > 0 {
			continue // listed but no database entry: not really offered
		}
		caps.Sizes = append(caps.Sizes, size)
	}

	for _, key := range r.strs("media-type-supported") {
		if name, ok := typeName(key); ok {
			caps.Types = append(caps.Types, PaperChoice{Key: key, Name: name})
		}
	}
	for _, q := range r.nums("print-quality-supported") {
		if q >= 3 && q <= 5 {
			caps.Qualities = append(caps.Qualities, q)
		}
	}
	sort.Ints(caps.Qualities)
	for _, s := range r.strs("sides-supported") {
		if strings.HasPrefix(s, "two-sided") {
			caps.Duplex = true
		}
	}
	for _, c := range r.strs("print-color-mode-supported") {
		if c == "color" {
			caps.Color = true
		}
	}
	if v := r.Attrs["copies-supported"]; len(v) > 0 && v[0].Tag == ippTagRange && v[0].Hi > 0 && v[0].Hi < caps.MaxCopies {
		caps.MaxCopies = v[0].Hi
	}

	for _, col := range r.Attrs["job-constraints-supported"] {
		c := map[string][]string{}
		for name, values := range col.Col {
			if name == "resolver-name" {
				continue
			}
			for _, v := range values {
				if v.Tag == ippTagInteger || v.Tag == ippTagEnum {
					c[name] = append(c[name], strconv.Itoa(v.Int))
				} else {
					c[name] = append(c[name], v.Str)
				}
			}
		}
		if len(c) > 0 {
			caps.Constraints = append(caps.Constraints, c)
		}
	}

	caps.DefaultSize = r.str("media-default")
	if def, ok := r.Attrs["media-col-default"]; ok && len(def) > 0 {
		if t, ok := def[0].member("media-type"); ok {
			caps.DefaultType = t.Str
		}
	}
	return caps.withDefaults()
}

// withDefaults fills in whatever the printer left out.
func (caps PaperCaps) withDefaults() PaperCaps {
	b := builtinCaps()
	if len(caps.Sizes) == 0 {
		caps.Sizes = b.Sizes
	}
	if len(caps.Types) == 0 {
		caps.Types = b.Types
	}
	if len(caps.Qualities) == 0 {
		caps.Qualities = b.Qualities
	}
	if caps.size(caps.DefaultSize) == nil {
		caps.DefaultSize = caps.Sizes[0].Key
		if caps.size(paperDefaultMedia) != nil {
			caps.DefaultSize = paperDefaultMedia
		}
	}
	if !caps.hasType(caps.DefaultType) {
		caps.DefaultType = caps.Types[0].Key
	}
	return caps
}

func (caps PaperCaps) size(key string) *PaperSize {
	for i := range caps.Sizes {
		if caps.Sizes[i].Key == key {
			return &caps.Sizes[i]
		}
	}
	return nil
}

func (caps PaperCaps) hasType(key string) bool {
	for _, t := range caps.Types {
		if t.Key == key {
			return true
		}
	}
	return false
}

func (caps PaperCaps) hasQuality(q int) bool {
	for _, v := range caps.Qualities {
		if v == q {
			return true
		}
	}
	return false
}

// refused returns the first constraint a job's attributes all match, or nil.
func (caps PaperCaps) refused(job map[string]string) map[string][]string {
	for _, c := range caps.Constraints {
		all := true
		for name, values := range c {
			v, ok := job[name]
			if !ok || !containsString(values, v) {
				all = false
				break
			}
		}
		if all {
			return c
		}
	}
	return nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// paperCapsAttrs are the attributes capsFromIPP reads.
var paperCapsAttrs = []string{"media-supported", "media-col-database", "media-type-supported",
	"print-quality-supported", "sides-supported", "print-color-mode-supported", "copies-supported",
	"job-constraints-supported", "media-default", "media-col-default"}

// Caps returns the printer's capabilities, read now and then.
func (pp *PaperPrinter) Caps(ctx context.Context) PaperCaps {
	pp.mu.Lock()
	cached := pp.caps
	pp.mu.Unlock()
	age := time.Since(cached.fetched)
	if !cached.fetched.IsZero() && (age < paperCapsRetry || (cached.Source == "printer" && age < paperCapsMaxAge)) {
		return cached
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ask := func(url string) (ippResponse, error) {
		return ippDo(ctx, pp.client, url, encodeIPPRequest(ippOpGetPrinterAttributes, []ippAttr{
			ippString(ippTagURI, "printer-uri", ippURI(url)),
			ippString(ippTagKeyword, "requested-attributes", paperCapsAttrs...),
		}, nil), nil)
	}
	var caps PaperCaps
	if r, err := ask(pp.cfg.PrinterURL); err == nil {
		caps = capsFromIPP(r, "printer")
	} else if cached.Source == "printer" {
		caps = cached // the printer has gone to sleep: what it said last still holds
	} else if r, err := ask(pp.cfg.CupsURL); err == nil {
		caps = capsFromIPP(r, "queue")
	} else if !cached.fetched.IsZero() {
		caps = cached
	} else {
		caps = builtinCaps()
	}
	caps.fetched = time.Now()
	pp.mu.Lock()
	pp.caps = caps
	pp.mu.Unlock()
	return caps
}
