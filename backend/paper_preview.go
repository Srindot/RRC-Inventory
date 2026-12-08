package main

// Previews for the paper printer: the pages of a PDF as small PNGs, rendered
// with poppler (the same library CUPS uses to print them), so people see what
// will come out - and how many sheets - before they spend paper on it.
// Photos are previewed in the browser and never come here.

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"
)

const (
	previewMaxPages = 40
	previewSize     = 480 // pixels on the longer side
	previewTimeout  = 25 * time.Second
)

// PaperPreview is what the page shows before printing.
type PaperPreview struct {
	Pages int `json:"pages"`
	// One image per page, as data: URLs, for the first previewMaxPages pages
	Images []string `json:"images"`
}

// previewSlot lets one preview render at a time.
var previewSlot = make(chan struct{}, 1)

// Ghostscript and poppler run on documents strangers upload, inside the
// container that also holds the database credentials. Each run is capped in
// memory and time, and only two run at once.
var heavyTools = make(chan struct{}, 2)

const toolMemoryKB = 1536 * 1024

// runTool runs gs/pdfinfo/pdftoppm under those limits and returns stdout.
func runTool(ctx context.Context, name string, args ...string) ([]byte, error) {
	select {
	case heavyTools <- struct{}{}:
		defer func() { <-heavyTools }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	shArgs := append([]string{"-c", fmt.Sprintf(`ulimit -v %d; exec "$0" "$@"`, toolMemoryKB), name}, args...)
	cmd := exec.CommandContext(ctx, "sh", shArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %v: %s", name, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// pdfPageCount counts a PDF's pages.
func pdfPageCount(ctx context.Context, pdf []byte) (int, error) {
	dir, err := os.MkdirTemp("", "paper-count-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(input, pdf, 0o600); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return pdfPagesOf(ctx, input)
}

func pdfPagesOf(ctx context.Context, path string) (int, error) {
	info, err := runTool(ctx, "pdfinfo", path)
	if err != nil {
		return 0, fmt.Errorf("this PDF could not be read - it may be damaged or password protected")
	}
	m := pdfPagesLine.FindSubmatch(info)
	if m == nil {
		return 0, fmt.Errorf("could not count the pages in this PDF")
	}
	pages, _ := strconv.Atoi(string(m[1]))
	if pages < 1 {
		return 0, fmt.Errorf("this PDF has no pages")
	}
	return pages, nil
}

var pdfPagesLine = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

// renderPreview renders a PDF's pages. The PDF is untrusted, so the tools run
// with a deadline and on a copy in a private temporary directory.
func renderPreview(ctx context.Context, pdf []byte) (PaperPreview, error) {
	if format, ok := sniffDocument(pdf); !ok || format != "application/pdf" {
		return PaperPreview{}, fmt.Errorf("only PDFs are previewed here")
	}
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()

	dir, err := os.MkdirTemp("", "paper-preview-")
	if err != nil {
		return PaperPreview{}, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(input, pdf, 0o600); err != nil {
		return PaperPreview{}, err
	}

	pages, err := pdfPagesOf(ctx, input)
	if err != nil {
		return PaperPreview{}, err
	}

	last := min(pages, previewMaxPages)
	if _, err := runTool(ctx, "pdftoppm", "-png", "-scale-to", strconv.Itoa(previewSize),
		"-f", "1", "-l", strconv.Itoa(last), input, filepath.Join(dir, "p")); err != nil {
		if ctx.Err() != nil {
			return PaperPreview{Pages: pages}, fmt.Errorf("the preview took too long - you can still print it")
		}
		return PaperPreview{Pages: pages}, fmt.Errorf("could not draw this PDF - you can still print it")
	}

	// pdftoppm names them p-01.png, p-02.png... with as many digits as the
	// page count needs, so sorting the names sorts the pages.
	files, _ := filepath.Glob(filepath.Join(dir, "p-*.png"))
	sort.Strings(files)
	out := PaperPreview{Pages: pages, Images: make([]string, 0, len(files))}
	for _, f := range files {
		png, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		out.Images = append(out.Images, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(png))
	}
	return out, nil
}
