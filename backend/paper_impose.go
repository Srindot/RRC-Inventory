package main

// Laying a document out for the paper printer: the layout from
// paper_settings.go is drawn into a new PDF by Ghostscript, one page per
// side of paper, each the size of the paper and the right way up. The same
// code makes the preview (just the sides on screen) and the document that is
// printed (every side), so the preview is what comes out.
//
// Ghostscript reads the uploaded PDF with its PDF interpreter's PostScript
// operators (.PDFInit, .PDFPageInfo, .PDFDrawPage) and draws each page where
// the layout says, scaled and clipped to its space. Black and white is done
// in the same pass: the output is converted to grey, so it uses only black
// ink (see the note in paper.go on why CUPS cannot be asked for it).

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	imposeTimeout = 90 * time.Second
	// The most pages a document may have: past this the layout and preview
	// get slow, and nobody prints it on a lab printer.
	paperMaxPages = 2000
)

// pdfPageBoxes reads every page's upright size with poppler.
func pdfPageBoxes(ctx context.Context, path string) ([]pageBox, error) {
	n, err := pdfPagesOf(ctx, path)
	if err != nil {
		return nil, err
	}
	if n > paperMaxPages {
		return nil, fmt.Errorf("this PDF has %d pages; documents can have at most %d", n, paperMaxPages)
	}
	out, err := runTool(ctx, "pdfinfo", "-f", "1", "-l", strconv.Itoa(n), path)
	if err != nil {
		return nil, fmt.Errorf("this PDF could not be read - it may be damaged or password protected")
	}
	boxes := make([]pageBox, n)
	for i := range boxes {
		boxes[i] = pageBox{W: 595, H: 842}
	}
	for _, m := range pdfSizeLine.FindAllSubmatch(out, -1) {
		p, _ := strconv.Atoi(string(m[1]))
		w, _ := strconv.ParseFloat(string(m[2]), 64)
		h, _ := strconv.ParseFloat(string(m[3]), 64)
		if p >= 1 && p <= n && w > 0 && h > 0 {
			boxes[p-1] = pageBox{W: w, H: h}
		}
	}
	for _, m := range pdfRotLine.FindAllSubmatch(out, -1) {
		p, _ := strconv.Atoi(string(m[1]))
		r, _ := strconv.Atoi(string(m[2]))
		if p >= 1 && p <= n && (r/90)%2 != 0 {
			boxes[p-1].W, boxes[p-1].H = boxes[p-1].H, boxes[p-1].W
		}
	}
	return boxes, nil
}

var (
	pdfSizeLine = regexp.MustCompile(`(?m)^Page\s+(\d+) size:\s+([0-9.]+) x ([0-9.]+) pts`)
	pdfRotLine  = regexp.MustCompile(`(?m)^Page\s+(\d+) rot:\s+(-?\d+)`)
)

// psString quotes s as a PostScript string.
func psString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)
	return "(" + r.Replace(s) + ")"
}

func psNum(f float64) string { return strconv.FormatFloat(f, 'f', 3, 64) }

// imposeProlog defines the drawing procedures. place draws source page pn
// (1-based) in the cell x y w h: fitted (mode 0), filling it (1), at actual
// size (2) or at pct per cent (3), centred and clipped to the cell, with a
// thin border round the page when border is true.
const imposeProlog = `
/PDFFile << >> .PDFInit def
SRC (r) file PDFFile .PDFStream
/pagebox {
  PDFFile exch 1 sub .PDFPageInfo /pinfo exch def
  pinfo /CropBox known { pinfo /CropBox get } { pinfo /MediaBox get } ifelse aload pop
  pinfo /Rotate known { pinfo /Rotate get cvi } { 0 } ifelse
} bind def
/place {
  /border exch def /pct exch def /mode exch def
  /ch exch def /cw exch def /cy exch def /cx exch def /pn exch def
  mark { pn pagebox } stopped { cleartomark } {
    /rot exch 90 idiv 4 mod dup 0 lt { 4 add } if def
    /y1 exch def /x1 exch def /y0 exch def /x0 exch def
    x0 x1 gt { x0 x1 /x0 exch def /x1 exch def } if
    y0 y1 gt { y0 y1 /y0 exch def /y1 exch def } if
    rot 2 mod 1 eq { /bw y1 y0 sub def /bh x1 x0 sub def } { /bw x1 x0 sub def /bh y1 y0 sub def } ifelse
    bw 0 le bh 0 le or { /bw 595 def /bh 842 def } if
    mode 0 eq { /s cw bw div ch bh div 2 copy gt { exch } if pop def } if
    mode 1 eq { /s cw bw div ch bh div 2 copy lt { exch } if pop def } if
    mode 2 eq { /s 1 def } if
    mode 3 eq { /s pct 100 div def } if
    /px cx cw bw s mul sub 2 div add def
    /py cy ch bh s mul sub 2 div add def
    gsave
      cx cy cw ch rectclip
      px py translate s s scale
      0 0 bw bh rectclip
      rot 0 eq { [1 0 0 1 x0 neg y0 neg] } if
      rot 1 eq { [0 -1 1 0 y0 neg x1] } if
      rot 2 eq { [-1 0 0 -1 x1 y1] } if
      rot 3 eq { [0 1 -1 0 y1 x0 neg] } if
      concat
      { PDFFile pn 1 sub .PDFDrawPage } stopped
    grestore
    cleartomark
    border {
      gsave cx cy cw ch rectclip 0 setgray 0.5 setlinewidth
      px py bw s mul bh s mul rectstroke grestore
    } if
  } ifelse
} bind def
`

// imposeScript writes the PostScript that draws the given sides (indexes
// into l.Sides) of the layout.
func imposeScript(src string, l paperLayout, sides []int) string {
	var b strings.Builder
	b.WriteString("/SRC " + psString(src) + " def\n")
	b.WriteString(imposeProlog)
	mode, pct := 0, 100
	switch l.Scale {
	case "fill":
		mode = 1
	case "actual":
		mode = 2
	case "custom":
		mode, pct = 3, l.ScalePercent
	}
	border := "false"
	if l.Borders {
		border = "true"
	}
	fmt.Fprintf(&b, "<< /PageSize [%s %s] >> setpagedevice\n", psNum(l.MediaW), psNum(l.MediaH))
	for _, i := range sides {
		side := l.Sides[i]
		b.WriteString("gsave\n")
		if side.Landscape {
			// Turn the side a quarter anticlockwise onto the paper: its
			// top goes along the paper's left edge.
			fmt.Fprintf(&b, "%s 0 translate 90 rotate\n", psNum(l.MediaW))
		}
		for _, c := range side.Cells {
			fmt.Fprintf(&b, "%d %s %s %s %s %d %d %s place\n", c.Page, psNum(c.X), psNum(c.Y), psNum(c.W), psNum(c.H), mode, pct, border)
		}
		b.WriteString("grestore showpage\n")
	}
	b.WriteString("PDFFile .PDFClose\n")
	return b.String()
}

// impose draws sides of the layout of the PDF at srcPath into a new PDF.
// gray turns everything grey on the way.
func impose(ctx context.Context, srcPath string, l paperLayout, sides []int, gray bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, imposeTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "paper-impose-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	script, out := filepath.Join(dir, "impose.ps"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(script, []byte(imposeScript(srcPath, l, sides)), 0o600); err != nil {
		return nil, err
	}
	args := []string{"-q", "-dQUIET", "-dSAFER", "-dBATCH", "-dNOPAUSE",
		"--permit-file-read=" + filepath.Dir(srcPath) + "/",
		"-sDEVICE=pdfwrite", "-dCompatibilityLevel=1.5", "-dAutoRotatePages=/None",
		// Fonts the document leaves out are embedded, so the printer and
		// the preview draw the same ones
		"-dEmbedAllFonts=true"}
	if gray {
		args = append(args, "-sColorConversionStrategy=Gray", "-dProcessColorModel=/DeviceGray")
	}
	args = append(args, "-o", out, "-c", "<< /NeverEmbed [ ] >> setdistillerparams", "-f", script)
	if _, err := runTool(ctx, "gs", args...); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("laying out the document took too long - try fewer pages")
		}
		return nil, fmt.Errorf("could not lay out this document for printing")
	}
	return os.ReadFile(out)
}

// renderSides draws each page of an imposed PDF as a JPEG data URL, size
// pixels on the longer side. Landscape sides are turned back upright, so
// they show as they are read.
func renderSides(ctx context.Context, pdf []byte, landscape []bool, size int) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "paper-render-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(input, pdf, 0o600); err != nil {
		return nil, err
	}
	if _, err := runTool(ctx, "pdftoppm", "-jpeg", "-jpegopt", "quality=85", "-scale-to", strconv.Itoa(size),
		input, filepath.Join(dir, "p")); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("the preview took too long - you can still print it")
		}
		return nil, fmt.Errorf("could not draw the preview - you can still print it")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "p-*.jpg"))
	sort.Strings(files)
	out := make([]string, 0, len(files))
	for i, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if i < len(landscape) && landscape[i] {
			if turned, err := turnClockwise(data); err == nil {
				data = turned
			}
		}
		out = append(out, "data:image/jpeg;base64,"+base64Std(data))
	}
	return out, nil
}

// turnClockwise rotates a JPEG a quarter turn clockwise.
func turnClockwise(data []byte) ([]byte, error) {
	src, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			// (x, y) -> (H-1-y, x)
			dst.Set(b.Max.Y-1-y, x-b.Min.X, src.At(x, y))
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
