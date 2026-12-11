package main

// Running the document tools (Ghostscript and poppler) for the paper printer:
// laying documents out, counting their pages and drawing previews
// (paper_impose.go). They run on documents strangers upload, so every run is
// capped in memory and time.

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

const previewTimeout = 25 * time.Second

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

// pdfPagesOf counts a PDF's pages.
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
