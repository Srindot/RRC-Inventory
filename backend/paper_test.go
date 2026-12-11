package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func needTool(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not installed", name)
		}
	}
}

func TestIPPRoundTrip(t *testing.T) {
	req := encodeIPPRequest(ippOpPrintJob, []ippAttr{
		ippString(ippTagURI, "printer-uri", "ipp://cups:631/printers/paper"),
		ippString(ippTagKeyword, "requested-attributes", "a", "b"),
	}, []ippAttr{
		ippInt(ippTagInteger, "copies", 3),
		ippRanges("page-ranges", [][2]int{{1, 2}, {5, 5}}),
	})
	// A request has the same layout as a response, with the operation in
	// place of the status.
	got, err := decodeIPPResponse(req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ippOpPrintJob || got.str("printer-uri") != "ipp://cups:631/printers/paper" {
		t.Errorf("decoded %+v", got)
	}
	if s := got.strs("requested-attributes"); len(s) != 2 || s[1] != "b" {
		t.Errorf("multi-value lost: %v", s)
	}
	if got.num("copies") != 3 || len(got.Attrs["page-ranges"]) != 2 || got.Attrs["page-ranges"][0].Hi != 2 {
		t.Errorf("job attributes lost: %+v", got.Attrs)
	}
	if _, err := decodeIPPResponse(req[:len(req)-3]); err == nil {
		t.Error("a truncated message decoded without error")
	}
}

func TestIPPCollections(t *testing.T) {
	req := encodeIPPRequest(ippOpPrintJob, nil, []ippAttr{
		ippCollection("media-col",
			ippCollection("media-size", ippInt(ippTagInteger, "x-dimension", 21000), ippInt(ippTagInteger, "y-dimension", 29700)),
			ippString(ippTagKeyword, "media-type", "photographic-glossy"),
			ippInt(ippTagInteger, "media-top-margin", 0)),
		ippInt(ippTagInteger, "copies", 2), // after the collection, still read
	})
	got, err := decodeIPPResponse(req)
	if err != nil {
		t.Fatal(err)
	}
	col := got.Attrs["media-col"]
	if len(col) != 1 {
		t.Fatalf("media-col: %+v", col)
	}
	size, _ := col[0].member("media-size")
	x, _ := size.member("x-dimension")
	typ, _ := col[0].member("media-type")
	if x.Int != 21000 || typ.Str != "photographic-glossy" || got.num("copies") != 2 {
		t.Errorf("collection decoded as %+v, copies %d", col[0], got.num("copies"))
	}
}

func TestParsePageRanges(t *testing.T) {
	good := map[string]int{"": 0, "1": 1, "1-3,5": 2, " 2 - 4 , 7-9 ": 2, "7, 1-4": 2}
	for in, n := range good {
		r, err := parsePageRanges(in)
		if err != nil || len(r) != n {
			t.Errorf("%q: %v %v", in, r, err)
		}
	}
	for _, in := range []string{"0", "3-1", "a", "1-", "1;2"} {
		if _, err := parsePageRanges(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestSniffAndCleanName(t *testing.T) {
	for in, want := range map[string]string{"%PDF-1.7": "application/pdf", "\x89PNG\r\n\x1a\nxx": "image/png", "\xFF\xD8\xFF\x00": "image/jpeg"} {
		if got, ok := sniffDocument([]byte(in)); !ok || got != want {
			t.Errorf("%q sniffed as %q", in, got)
		}
	}
	if _, ok := sniffDocument([]byte("PK\x03\x04")); ok {
		t.Error("a Word file was taken")
	}
	if got := cleanJobName("../../etc/x\n.pdf"); got != "x.pdf" {
		t.Errorf("cleanJobName = %q", got)
	}
}

// --- The printer's capabilities ------------------------------------------

func mediaColEntry(w, h int, typ string, margin int) ippAttr {
	return ippCollection("media-col-database",
		ippCollection("media-size", ippInt(ippTagInteger, "x-dimension", w), ippInt(ippTagInteger, "y-dimension", h)),
		ippString(ippTagKeyword, "media-type", typ),
		ippInt(ippTagInteger, "media-top-margin", margin), ippInt(ippTagInteger, "media-right-margin", margin),
		ippInt(ippTagInteger, "media-bottom-margin", margin), ippInt(ippTagInteger, "media-left-margin", margin))
}

// brotherAttrs is a cut-down copy of what the Brother DCP-T730DW answers.
func brotherAttrs() []ippAttr {
	attrs := []ippAttr{
		ippString(ippTagKeyword, "media-supported", "iso_a4_210x297mm", "na_letter_8.5x11in", "na_legal_8.5x14in",
			"iso_a5_148x210mm", "na_index-4x6_4x6in", "custom_min_88.9x127mm"),
		ippString(ippTagKeyword, "media-type-supported", "stationery", "photographic-glossy", "stationery-inkjet", "com.brother-bp71", "com.brother-unknown"),
		ippInt(ippTagEnum, "print-quality-supported", 4), ippInt(ippTagEnum, "", 5), ippInt(ippTagEnum, "", 3),
		ippString(ippTagKeyword, "sides-supported", "one-sided", "two-sided-long-edge", "two-sided-short-edge"),
		ippString(ippTagKeyword, "print-color-mode-supported", "monochrome", "color"),
		ippString(ippTagKeyword, "media-default", "iso_a4_210x297mm"),
		ippCollection("job-constraints-supported",
			ippString(ippTagKeyword, "resolver-name", "duplex-sizes"),
			ippString(ippTagKeyword, "media", "na_legal_8.5x14in", "na_index-4x6_4x6in"),
			ippString(ippTagKeyword, "sides", "two-sided-long-edge", "two-sided-short-edge")),
		ippCollection("", // a second value of the same attribute
			ippString(ippTagKeyword, "resolver-name", "duplex-types"),
			ippString(ippTagKeyword, "media-type", "photographic-glossy", "stationery-inkjet", "com.brother-bp71"),
			ippString(ippTagKeyword, "sides", "two-sided-long-edge", "two-sided-short-edge")),
		ippCollection("",
			ippString(ippTagKeyword, "resolver-name", "duplex-fullbleed"),
			ippInt(ippTagInteger, "media-top-margin", 0), ippInt(ippTagInteger, "media-bottom-margin", 0),
			ippInt(ippTagInteger, "media-left-margin", 0), ippInt(ippTagInteger, "media-right-margin", 0),
			ippString(ippTagKeyword, "sides", "two-sided-long-edge", "two-sided-short-edge")),
	}
	entries := []ippAttr{
		mediaColEntry(21000, 29700, "stationery", 300), mediaColEntry(21000, 29700, "stationery", 0),
		mediaColEntry(21590, 27940, "stationery", 300), mediaColEntry(21590, 35560, "stationery", 300),
		mediaColEntry(14800, 21000, "stationery", 300), mediaColEntry(10160, 15240, "photographic-glossy", 300),
		mediaColEntry(10160, 15240, "photographic-glossy", 0),
	}
	for i := range entries {
		if i > 0 {
			entries[i].name = ""
		}
	}
	return append(attrs, entries...)
}

func brotherCaps(t *testing.T) PaperCaps {
	t.Helper()
	resp, err := decodeIPPResponse(ippReply(0, brotherAttrs()...))
	if err != nil {
		t.Fatal(err)
	}
	return capsFromIPP(resp, "printer")
}

func TestCapsFromPrinter(t *testing.T) {
	caps := brotherCaps(t)
	var names []string
	for _, s := range caps.Sizes {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "A4,Letter,Legal,A5,Photo 10 × 15 cm" {
		t.Errorf("sizes %s", got)
	}
	a4 := caps.size("iso_a4_210x297mm")
	if a4 == nil || !a4.Borderless || a4.Margins != [4]int{300, 300, 300, 300} || a4.Dims != "210 × 297 mm" {
		t.Errorf("A4 %+v", a4)
	}
	if caps.size("iso_a5_148x210mm").Borderless {
		t.Error("A5 offered borderless")
	}
	if caps.size("na_letter_8.5x11in").Dims != "8.5 × 11 in" {
		t.Errorf("letter dims %q", caps.size("na_letter_8.5x11in").Dims)
	}
	if len(caps.Types) != 4 || caps.Types[3].Name != "Brother BP71 photo paper" {
		t.Errorf("types %+v", caps.Types)
	}
	if fmt.Sprint(caps.Qualities) != "[3 4 5]" || !caps.Duplex || !caps.Color {
		t.Errorf("qualities %v duplex %v colour %v", caps.Qualities, caps.Duplex, caps.Color)
	}
	if len(caps.Constraints) != 3 || caps.DefaultSize != "iso_a4_210x297mm" || caps.DefaultType != "stationery" {
		t.Errorf("constraints %v default %s %s", caps.Constraints, caps.DefaultSize, caps.DefaultType)
	}
}

// --- Settings -------------------------------------------------------------

func TestSettingsValidation(t *testing.T) {
	caps := brotherCaps(t)
	cases := []struct {
		name  string
		s     PaperSettings
		photo bool
		err   string // part of the error, "" for none
	}{
		{"defaults", PaperSettings{}, false, ""},
		{"everything", PaperSettings{Copies: 3, Collate: false, PageSet: "range", Pages: "1-4, 7", Reverse: true,
			Orientation: "landscape", Media: "na_letter_8.5x11in", Sides: "two-sided-short-edge", Color: true, Quality: 5,
			NumberUp: 4, Layout: "vertical", Borders: true}, false, ""},
		{"too many copies", PaperSettings{Copies: 21}, false, "copies"},
		{"unknown size", PaperSettings{Media: "iso_a3_297x420mm"}, false, "paper size"},
		{"unknown type", PaperSettings{MediaType: "transparency"}, false, "paper type"},
		{"unknown quality", PaperSettings{Quality: 7}, false, "quality"},
		{"odd", PaperSettings{PageSet: "odd"}, false, ""},
		{"bad page set", PaperSettings{PageSet: "first"}, false, "page choice"},
		{"empty range", PaperSettings{PageSet: "range"}, false, "type the pages"},
		{"bad range", PaperSettings{PageSet: "range", Pages: "4-2"}, false, "not valid"},
		{"bad sides", PaperSettings{Sides: "both"}, false, "two-sided"},
		{"three up", PaperSettings{NumberUp: 3}, false, "pages per sheet"},
		{"bad layout", PaperSettings{NumberUp: 2, Layout: "spiral"}, false, "page order"},
		{"bad orientation", PaperSettings{Orientation: "diagonal"}, false, "orientation"},
		{"custom scale", PaperSettings{Scale: "custom", ScalePercent: 150}, false, ""},
		{"scale too big", PaperSettings{Scale: "custom", ScalePercent: 900}, false, "scale"},
		{"fill is for photos", PaperSettings{Scale: "fill"}, false, "scale"},
		{"borderless A4", PaperSettings{Borderless: true}, false, ""},
		{"borderless A5", PaperSettings{Borderless: true, Media: "iso_a5_148x210mm"}, false, "borderless"},
		// The printer's own constraints
		{"duplex on legal", PaperSettings{Media: "na_legal_8.5x14in", Sides: "two-sided-long-edge"}, false, "both sides of Legal"},
		{"duplex on photo paper", PaperSettings{MediaType: "photographic-glossy", Sides: "two-sided-long-edge"}, false, "plain paper"},
		{"duplex borderless", PaperSettings{Borderless: true, Sides: "two-sided-long-edge"}, false, "borderless"},
		{"photo fill", PaperSettings{Scale: "fill", Media: "na_index-4x6_4x6in", MediaType: "photographic-glossy", Borderless: true}, true, ""},
		{"photo actual size", PaperSettings{Scale: "actual"}, true, "photo"},
	}
	for _, c := range cases {
		s := c.s
		err := s.normalise(caps, c.photo)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: got %v, want an error about %q", c.name, err, c.err)
		}
	}

	// Defaults and what a photo drops
	s := PaperSettings{NumberUp: 4, Sides: "two-sided-long-edge", PageSet: "odd", Reverse: true}
	if err := s.normalise(caps, true); err != nil {
		t.Fatal(err)
	}
	if s.NumberUp != 1 || s.Sides != "one-sided" || s.PageSet != "all" || s.Reverse || s.Copies != 1 ||
		s.Media != "iso_a4_210x297mm" || s.MediaType != "stationery" || s.Quality != 4 || s.Scale != "fit" {
		t.Errorf("photo settings %+v", s)
	}
	// Several pages a sheet are always fitted
	s = PaperSettings{NumberUp: 2, Scale: "custom", ScalePercent: 150}
	if err := s.normalise(caps, false); err != nil || s.Scale != "fit" {
		t.Errorf("2-up scale %q %v", s.Scale, err)
	}
	if _, err := parsePaperSettings(`{"copies": "lots"}`); err == nil {
		t.Error("bad JSON accepted")
	}
}

func TestIPPAttrsForSettings(t *testing.T) {
	caps := brotherCaps(t)
	encode := func(s PaperSettings) ippResponse {
		t.Helper()
		if err := s.normalise(caps, false); err != nil {
			t.Fatal(err)
		}
		r, err := decodeIPPResponse(encodeIPPRequest(ippOpPrintJob, nil, s.ippAttrs(caps.size(s.Media))))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	member := func(r ippResponse, path ...string) ippValue {
		v := r.Attrs[path[0]][0]
		for _, p := range path[1:] {
			v, _ = v.member(p)
		}
		return v
	}

	r := encode(PaperSettings{Copies: 2, Collate: true, Sides: "two-sided-long-edge", Color: true, Quality: 5, Media: "na_letter_8.5x11in"})
	if r.num("copies") != 2 || r.str("multiple-document-handling") != "separate-documents-collated-copies" ||
		r.str("sides") != "two-sided-long-edge" || r.str("print-color-mode") != "color" || r.num("print-quality") != 5 ||
		r.num("orientation-requested") != 3 || r.str("print-scaling") != "none" {
		t.Errorf("attributes %+v", r.Attrs)
	}
	if member(r, "media-col", "media-size", "x-dimension").Int != 21590 || member(r, "media-col", "media-size", "y-dimension").Int != 27940 ||
		member(r, "media-col", "media-type").Str != "stationery" || member(r, "media-col", "media-top-margin").Int != 300 {
		t.Errorf("media-col %+v", r.Attrs["media-col"])
	}

	if r.str("media") != "na_letter_8.5x11in" || len(r.Attrs["PageSize"]) != 0 {
		t.Errorf("media %q PageSize %v", r.str("media"), r.Attrs["PageSize"])
	}

	// Uncollated copies are in the document, so the queue gets one
	r = encode(PaperSettings{Copies: 3, Collate: false, Quality: 3, Borderless: true, MediaType: "photographic-glossy"})
	if r.num("copies") != 1 || len(r.Attrs["multiple-document-handling"]) != 0 || r.num("print-quality") != 3 ||
		r.str("print-color-mode") != "monochrome" || r.str("sides") != "one-sided" {
		t.Errorf("attributes %+v", r.Attrs)
	}
	for _, m := range []string{"media-top-margin", "media-right-margin", "media-bottom-margin", "media-left-margin"} {
		if v := member(r, "media-col", m); v.Tag != ippTagInteger || v.Int != 0 {
			t.Errorf("borderless %s = %+v", m, v)
		}
	}
	if member(r, "media-col", "media-type").Str != "photographic-glossy" || r.str("PageSize") != "A4.Borderless" {
		t.Errorf("paper type %q, PageSize %q", member(r, "media-col", "media-type").Str, r.str("PageSize"))
	}
	// One copy: no collation attribute at all
	if r := encode(PaperSettings{}); len(r.Attrs["multiple-document-handling"]) != 0 || r.num("copies") != 1 {
		t.Errorf("single copy %+v", r.Attrs)
	}
}

// --- Layout and sheet counts ------------------------------------------------

func portraitPages(n int) []pageBox {
	out := make([]pageBox, n)
	for i := range out {
		out[i] = pageBox{W: 595, H: 842}
	}
	return out
}

func layoutFor(t *testing.T, s PaperSettings, pages []pageBox) paperLayout {
	t.Helper()
	caps := brotherCaps(t)
	if err := s.normalise(caps, false); err != nil {
		t.Fatal(err)
	}
	l, err := layoutDocument(s, caps.size(s.Media), pages)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestSheetCounts(t *testing.T) {
	cases := []struct {
		name   string
		s      PaperSettings
		pages  int
		sides  int
		sheets int // all copies
	}{
		{"10 pages", PaperSettings{}, 10, 10, 10},
		{"10 pages, 3 copies", PaperSettings{Copies: 3}, 10, 10, 30},
		{"10 pages two-sided", PaperSettings{Sides: "two-sided-long-edge"}, 10, 10, 5},
		{"9 pages two-sided, 2 copies", PaperSettings{Sides: "two-sided-long-edge", Copies: 2}, 9, 10, 10},
		{"10 pages 2 up", PaperSettings{NumberUp: 2}, 10, 5, 5},
		{"10 pages 4 up two-sided", PaperSettings{NumberUp: 4, Sides: "two-sided-short-edge"}, 10, 4, 2},
		{"9 pages 16 up", PaperSettings{NumberUp: 16}, 9, 1, 1},
		{"odd of 9", PaperSettings{PageSet: "odd"}, 9, 5, 5},
		{"even of 9", PaperSettings{PageSet: "even"}, 9, 4, 4},
		{"even of 9, 2 up, two-sided", PaperSettings{PageSet: "even", NumberUp: 2, Sides: "two-sided-long-edge"}, 9, 2, 1},
		{"range", PaperSettings{PageSet: "range", Pages: "1-4, 7"}, 9, 5, 5},
		{"range past the end", PaperSettings{PageSet: "range", Pages: "8-20"}, 9, 2, 2},
		{"6 up, 3 copies", PaperSettings{NumberUp: 6, Copies: 3}, 13, 3, 9},
	}
	for _, c := range cases {
		l := layoutFor(t, c.s, portraitPages(c.pages))
		if len(l.Sides) != c.sides || countSheets(l, max(c.s.Copies, 1)) != c.sheets {
			t.Errorf("%s: %d sides, %d sheets; want %d, %d", c.name, len(l.Sides), countSheets(l, max(c.s.Copies, 1)), c.sides, c.sheets)
		}
	}

	caps := brotherCaps(t)
	s := PaperSettings{PageSet: "range", Pages: "12-14"}
	s.normalise(caps, false)
	if _, err := layoutDocument(s, caps.size(s.Media), portraitPages(9)); err == nil || !strings.Contains(err.Error(), "9 pages") {
		t.Errorf("range past the end: %v", err)
	}
	s = PaperSettings{PageSet: "even"}
	s.normalise(caps, false)
	if _, err := layoutDocument(s, caps.size(s.Media), portraitPages(1)); err == nil {
		t.Error("even pages of a one-page document")
	}
}

func TestPrintSidesCopies(t *testing.T) {
	l := layoutFor(t, PaperSettings{Sides: "two-sided-long-edge"}, portraitPages(3)) // sides 0,1 | 2,blank
	if got := fmt.Sprint(printSides(l, PaperSettings{Copies: 2, Collate: true})); got != "[0 1 2 3]" {
		t.Errorf("collated: %s", got)
	}
	if got := fmt.Sprint(printSides(l, PaperSettings{Copies: 2, Collate: false})); got != "[0 1 0 1 2 3 2 3]" {
		t.Errorf("uncollated two-sided: %s", got)
	}
	l = layoutFor(t, PaperSettings{}, portraitPages(2))
	if got := fmt.Sprint(printSides(l, PaperSettings{Copies: 3, Collate: false})); got != "[0 0 0 1 1 1]" {
		t.Errorf("uncollated: %s", got)
	}
}

func pagesOn(side paperSide) []int {
	var out []int
	for _, c := range side.Cells {
		out = append(out, c.Page)
	}
	return out
}

func TestLayoutOrderAndPlaces(t *testing.T) {
	// Reverse, one-sided: last page first
	l := layoutFor(t, PaperSettings{Reverse: true}, portraitPages(3))
	if fmt.Sprint(pagesOn(l.Sides[0]), pagesOn(l.Sides[2])) != "[3] [1]" {
		t.Errorf("reverse: %v %v", pagesOn(l.Sides[0]), pagesOn(l.Sides[2]))
	}
	// Reverse, two-sided: last sheet first, each still front then back
	l = layoutFor(t, PaperSettings{Reverse: true, Sides: "two-sided-long-edge"}, portraitPages(5))
	var got []string
	for _, side := range l.Sides {
		got = append(got, fmt.Sprint(pagesOn(side)))
	}
	if strings.Join(got, " ") != "[5] [] [3] [4] [1] [2]" {
		t.Errorf("reverse two-sided: %v", got)
	}

	// 4 up, across then down: 1 top left, 2 top right, 3 bottom left
	l = layoutFor(t, PaperSettings{NumberUp: 4}, portraitPages(4))
	c := l.Sides[0].Cells
	if l.Sides[0].Landscape || !(c[0].Y > c[2].Y && c[1].X > c[0].X && c[0].X == c[2].X) {
		t.Errorf("4 up: %+v", c)
	}
	// Down then across: 2 under 1
	l = layoutFor(t, PaperSettings{NumberUp: 4, Layout: "vertical"}, portraitPages(4))
	c = l.Sides[0].Cells
	if !(c[1].Y < c[0].Y && c[1].X == c[0].X && c[2].X > c[0].X) {
		t.Errorf("4 up vertical: %+v", c)
	}
	// 2 up of portrait pages: a turned sheet, side by side, each half
	l = layoutFor(t, PaperSettings{NumberUp: 2}, portraitPages(2))
	c = l.Sides[0].Cells
	if !l.Sides[0].Landscape || c[1].X <= c[0].X || c[0].Y != c[1].Y || c[0].W > c[0].H {
		t.Errorf("2 up: landscape %v %+v", l.Sides[0].Landscape, c)
	}

	// Printable area: A4 minus 3 mm, or all of it when borderless
	l = layoutFor(t, PaperSettings{}, portraitPages(1))
	if c := l.Sides[0].Cells[0]; c.X < 8.4 || c.X > 8.6 || c.W < 577 || c.W > 579 {
		t.Errorf("A4 cell %+v", c)
	}
	l = layoutFor(t, PaperSettings{Borderless: true}, portraitPages(1))
	if c := l.Sides[0].Cells[0]; c.X != 0 || c.Y != 0 || c.W < 595 {
		t.Errorf("borderless cell %+v", c)
	}

	// Orientation: auto follows each page, landscape turns all
	mixed := []pageBox{{595, 842}, {842, 595}}
	l = layoutFor(t, PaperSettings{}, mixed)
	if l.Sides[0].Landscape || !l.Sides[1].Landscape {
		t.Error("auto orientation does not follow the pages")
	}
	l = layoutFor(t, PaperSettings{Orientation: "landscape"}, mixed)
	if !l.Sides[0].Landscape || !l.Sides[1].Landscape {
		t.Error("landscape not applied")
	}
	if c := l.Sides[0].Cells[0]; c.W < c.H {
		t.Errorf("landscape cell is upright: %+v", c)
	}
}

// --- Drawing (needs Ghostscript and poppler) --------------------------------

// testPDF builds a PDF with one page per box, each with a big coloured
// square and its number, for checking what comes out.
func testPDF(boxes []pageBox) []byte {
	var objs []string
	kids := ""
	for i, b := range boxes {
		page, content := 4+2*i, 5+2*i
		kids += fmt.Sprintf("%d 0 R ", page)
		stream := fmt.Sprintf("1 0 0 rg 0 0 %g %g re f 0 0 1 rg BT /F1 72 Tf 40 %g Td (Page %d) Tj ET", b.W, b.H/2, b.H-100, i+1)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %g %g] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", b.W, b.H, content),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	objs = append([]string{"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, len(boxes)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}, objs...)
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return out.Bytes()
}

// A one-page PDF with a line of text, also used by the end-to-end test.
var tinyPDF = string(testPDF([]pageBox{{595, 842}}))

func TestImposeOutput(t *testing.T) {
	needTool(t, "gs", "pdfinfo", "pdftoppm")
	ctx := context.Background()
	caps := brotherCaps(t)
	u, err := (&paperUploads{byID: map[string]*paperUpload{}}).add(ctx, 1, "test.pdf", testPDF(portraitPages(7)))
	if err != nil {
		t.Fatal(err)
	}
	defer u.remove()
	if len(u.Pages) != 7 || u.Photo {
		t.Fatalf("upload %+v", u)
	}

	cases := []struct {
		s     PaperSettings
		pages int
		w, h  float64
	}{
		{PaperSettings{}, 7, 595.3, 841.9},
		{PaperSettings{NumberUp: 4}, 2, 595.3, 841.9},
		{PaperSettings{NumberUp: 2, Sides: "two-sided-long-edge"}, 4, 595.3, 841.9},
		{PaperSettings{PageSet: "odd", Media: "na_letter_8.5x11in"}, 4, 612, 792},
		{PaperSettings{PageSet: "range", Pages: "2-3", Orientation: "landscape", Reverse: true}, 2, 595.3, 841.9},
	}
	for i, c := range cases {
		s := c.s
		if err := s.normalise(caps, false); err != nil {
			t.Fatal(err)
		}
		l, err := layoutDocument(s, caps.size(s.Media), u.Pages)
		if err != nil {
			t.Fatal(err)
		}
		all := make([]int, len(l.Sides))
		for j := range all {
			all[j] = j
		}
		pdf, err := impose(ctx, u.Path, l, all, !s.Color)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		boxes := pdfBoxesOf(t, pdf)
		if len(boxes) != c.pages {
			t.Errorf("case %d: %d pages, want %d", i, len(boxes), c.pages)
		}
		for _, b := range boxes {
			if b.W < c.w-1 || b.W > c.w+1 || b.H < c.h-1 || b.H > c.h+1 {
				t.Errorf("case %d: page %vx%v, want %vx%v", i, b.W, b.H, c.w, c.h)
			}
		}
	}
}

func pdfBoxesOf(t *testing.T, pdf []byte) []pageBox {
	t.Helper()
	u, err := (&paperUploads{byID: map[string]*paperUpload{}}).add(context.Background(), 1, "out.pdf", pdf)
	if err != nil {
		t.Fatal(err)
	}
	defer u.remove()
	return u.Pages
}

// The preview is drawn from the layout: grey when black and white, colour
// otherwise, landscape sides turned upright.
func TestPreviewImages(t *testing.T) {
	needTool(t, "gs", "pdfinfo", "pdftoppm")
	ctx := context.Background()
	u, err := (&paperUploads{byID: map[string]*paperUpload{}}).add(ctx, 1, "test.pdf", testPDF(portraitPages(3)))
	if err != nil {
		t.Fatal(err)
	}
	defer u.remove()
	pp := &PaperPrinter{caps: brotherCaps(t)}
	pp.caps.fetched = timeNowForTest()
	pp.caps.Source = "printer"

	gray, err := pp.Preview(ctx, authUser{}, true, u, PaperSettings{}, []int{0, 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if gray.Sheets != 3 || gray.TotalSheets != 3 || len(gray.Sides) != 2 || gray.Sides[1].Image == "" {
		t.Fatalf("preview %+v", gray)
	}
	img := decodeDataURL(t, gray.Sides[0].Image)
	b := img.Bounds()
	if b.Dx() >= b.Dy() {
		t.Errorf("portrait sheet drawn %dx%d", b.Dx(), b.Dy())
	}
	r, g, bl, _ := img.At(b.Dx()/2, b.Dy()*3/4).RGBA()
	if diff(r, g) > 0x1000 || diff(g, bl) > 0x1000 || r>>8 > 200 {
		t.Errorf("black and white preview still coloured: %d %d %d", r>>8, g>>8, bl>>8)
	}

	colour, err := pp.Preview(ctx, authUser{}, true, u, PaperSettings{Color: true, Orientation: "landscape", Sides: "two-sided-short-edge"}, []int{0}, true)
	if err != nil {
		t.Fatal(err)
	}
	if colour.Sheets != 2 || len(colour.Sides) != 2 || !colour.Sides[0].Landscape || colour.Sides[0].Back || !colour.Sides[1].Back {
		t.Fatalf("preview %+v", colour)
	}
	img = decodeDataURL(t, colour.Sides[0].Image)
	b = img.Bounds()
	if b.Dx() <= b.Dy() {
		t.Errorf("landscape sheet drawn %dx%d", b.Dx(), b.Dy())
	}
	r, g, _, _ = img.At(b.Dx()/2, b.Dy()*3/4).RGBA()
	if r>>8 < 200 || g>>8 > 80 {
		t.Errorf("colour preview lost its red: %d %d", r>>8, g>>8)
	}
	// Asked again, it comes from the cache
	again, _ := pp.Preview(ctx, authUser{}, true, u, PaperSettings{Color: true, Orientation: "landscape", Sides: "two-sided-short-edge", Copies: 4}, []int{0}, true)
	if again.Sides[0].Image != colour.Sides[0].Image || again.TotalSheets != 8 {
		t.Error("cached preview differs")
	}
}

func diff(a, b uint32) uint32 {
	if a > b {
		return a - b
	}
	return b - a
}

// --- The status and the queue ---------------------------------------------

// fakeIPP answers like CUPS: Print-Job returns a job id, Get-Job-Attributes
// the state the test sets, Get-Printer-Attributes a printer.
type fakeIPP struct {
	mu       sync.Mutex
	ops      []uint16
	lastJob  ippResponse
	lastDoc  []byte
	jobState int
	reasons  string
	duplex   bool
}

func ippReply(status uint16, attrs ...ippAttr) []byte {
	var b bytes.Buffer
	b.Write([]byte{2, 0})
	binary.Write(&b, binary.BigEndian, status)
	b.Write([]byte{0, 0, 0, 1, ippTagOperation})
	for _, a := range attrs {
		writeIPPAttr(&b, a, a.name)
	}
	b.WriteByte(ippTagEnd)
	return b.Bytes()
}

// splitIPP separates an IPP request from the document after it.
func splitIPP(body []byte) (ippResponse, []byte) {
	req, _ := decodeIPPResponse(body)
	r := &ippReader{data: body, pos: 8}
	for {
		tag, _, _, err := r.next()
		if err != nil {
			return req, nil
		}
		if tag == ippTagEnd {
			return req, body[r.pos:]
		}
	}
}

func (f *fakeIPP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req, doc := splitIPP(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, req.Status)
	switch req.Status {
	case ippOpPrintJob:
		f.lastJob, f.lastDoc = req, doc
		w.Write(ippReply(0, ippInt(ippTagInteger, "job-id", 42), ippInt(ippTagEnum, "job-state", 3)))
	case ippOpGetJobAttributes:
		w.Write(ippReply(0, ippInt(ippTagEnum, "job-state", f.jobState),
			ippString(ippTagKeyword, "job-state-reasons", f.reasons)))
	case ippOpGetPrinterAttributes:
		sides := ippString(ippTagKeyword, "sides-supported", "one-sided")
		attrs := []ippAttr{ippInt(ippTagEnum, "printer-state", 3),
			ippString(ippTagKeyword, "printer-state-reasons", "none"),
			ippString(ippTagName, "marker-names", "Black", "Cyan"),
			ippInt(ippTagInteger, "marker-levels", 80),
			ippString(ippTagKeyword, "print-color-mode-supported", "monochrome", "color")}
		if f.duplex {
			attrs = brotherAttrs()
			attrs = append(attrs, ippInt(ippTagEnum, "printer-state", 3))
		} else {
			attrs = append(attrs, sides)
		}
		w.Write(ippReply(0, attrs...))
	case ippOpCancelJob:
		w.Write(ippReply(0))
	default:
		w.Write(ippReply(0x0501))
	}
}

func TestPaperStatusFromPrinter(t *testing.T) {
	srv := httptest.NewServer(&fakeIPP{})
	defer srv.Close()
	pp := &PaperPrinter{cfg: PaperConfig{Name: "Brother", CupsURL: srv.URL + "/printers/paper",
		PrinterURL: srv.URL + "/ipp/print"}, client: srv.Client()}
	st := pp.Status(context.Background())
	if !st.Online || st.State != "idle" || !st.Color || st.Duplex {
		t.Errorf("status %+v", st)
	}
	if len(st.Inks) != 2 || st.Inks[0].Level != 80 || st.Inks[1].Level != -1 {
		t.Errorf("inks %+v", st.Inks)
	}
	if len(st.Reasons) != 0 {
		t.Errorf("'none' kept as a reason: %v", st.Reasons)
	}
	// Without a media database the dialog still gets A4
	caps := pp.Caps(context.Background())
	if caps.Source != "printer" || len(caps.Sizes) != 1 || caps.Sizes[0].Key != "iso_a4_210x297mm" || caps.Duplex {
		t.Errorf("caps %+v", caps)
	}
}

func TestPaperConfig(t *testing.T) {
	cfg, ok := parsePaperConfig("Lab printer|192.168.2.110", "")
	if !ok || cfg.PrinterURL != "http://192.168.2.110:631/ipp/print" || !strings.HasSuffix(cfg.CupsURL, "/printers/paper") {
		t.Errorf("%+v", cfg)
	}
	for _, bad := range []string{"", "nohost", "a|b c", "|1.2.3.4"} {
		if _, ok := parsePaperConfig(bad, ""); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if ippURI("http://cups:631/printers/paper") != "ipp://cups:631/printers/paper" {
		t.Error("ippURI")
	}
	if got := friendlyReasons([]string{"media-empty-error", "media-needed", "none"}); got != "out of paper" {
		t.Errorf("friendlyReasons = %q", got)
	}
	if sentence("the file is empty") != "The file is empty." || sentence("Done.") != "Done." {
		t.Error("sentence")
	}
}

func TestCleanJobNameCutsBytesSafely(t *testing.T) {
	name := strings.Repeat("印", 150) + ".pdf" // 3 bytes each
	got := cleanJobName(name)
	if len(got) > 200 || !utf8.ValidString(got) {
		t.Errorf("len %d valid %v", len(got), utf8.ValidString(got))
	}
}

// A cancel CUPS refuses (the job already printed) must not be logged as
// cancelled.
func TestCancelRefusedKeepsRealState(t *testing.T) {
	fake := &fakeIPP{jobState: 9}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req, _ := decodeIPPResponse(body)
		if req.Status == ippOpCancelJob {
			w.Write(ippReply(0x0507, ippString(ippTagText, "status-message", "job is already completed")))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	pp := &PaperPrinter{cfg: PaperConfig{CupsURL: srv.URL + "/printers/paper", PrinterURL: srv.URL + "/ipp/print"},
		client: srv.Client(), db: nil}
	job := &PaperJob{CupsJobID: 42, State: PaperPrinting}
	pp.updateRow = func(*PaperJob, map[string]any) {}
	if err := pp.Cancel(context.Background(), job, "Nav"); err == nil {
		t.Fatal("refused cancel reported as done")
	}
	if job.State != PaperDone {
		t.Errorf("state = %q, want done", job.State)
	}
}

// A printer that doesn't answer IPP but answers on its web page is asleep
// (the Brother's deep sleep), not offline; one that answers nothing is offline.
func TestPaperStatusAsleepWhenWebAnswers(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer web.Close()
	dead := "http://127.0.0.1:1/ipp/print" // nothing listens on port 1
	for _, tc := range []struct {
		wake, want string
	}{{strings.TrimPrefix(web.URL, "http://"), "asleep"}, {"127.0.0.1:1", "offline"}} {
		pp := &PaperPrinter{cfg: PaperConfig{CupsURL: dead, PrinterURL: dead}, client: web.Client(), wakeAddr: tc.wake}
		if st := pp.Status(context.Background()); st.State != tc.want || st.Online {
			t.Errorf("wake %s: state %q online %v, want %q", tc.wake, st.State, st.Online, tc.want)
		}
	}
}

// A slow (waking) printer never makes a page wait once a status is known:
// a stale status comes back at once and is refreshed in the background.
func TestPaperStatusDoesNotWaitForASlowPrinter(t *testing.T) {
	var slow atomic.Bool
	fake := &fakeIPP{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() && strings.HasSuffix(r.URL.Path, "/ipp/print") {
			time.Sleep(1500 * time.Millisecond)
		}
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	pp := &PaperPrinter{cfg: PaperConfig{Name: "Brother", CupsURL: srv.URL + "/printers/paper",
		PrinterURL: srv.URL + "/ipp/print"}, client: srv.Client()}
	if st := pp.Status(context.Background()); !st.Online {
		t.Fatalf("first check: %+v", st)
	}
	// Make it stale and the printer slow: the answer must still be instant.
	slow.Store(true)
	pp.mu.Lock()
	pp.status.CheckedAt = time.Now().Add(-time.Minute)
	pp.mu.Unlock()
	start := time.Now()
	if st := pp.Status(context.Background()); !st.Online || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("stale status took %v: %+v", time.Since(start), st)
	}
	// The background read finishes with the printer still online, and the
	// queue answered on its own time limit.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pp.mu.Lock()
		st, running := pp.status, pp.refreshing != nil
		pp.mu.Unlock()
		if !running && time.Since(st.CheckedAt) < 5*time.Second {
			if !st.Online || !st.QueueReady {
				t.Fatalf("refreshed status %+v", st)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("background refresh never finished")
}
