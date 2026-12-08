package main

// Black-and-white prints.
//
// Asking CUPS for print-color-mode=monochrome is not enough here: with the
// cups-filters 2.0 in the print queue the raster comes out as colour (sRGB)
// whatever the job asks for, and the printer, told "color", mixes coloured
// inks into everything. So a black-and-white document is made grey before it
// is handed over: PDFs with Ghostscript, photos in Go.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"time"
)

const grayTimeout = 60 * time.Second

// toGrayscale returns the document with every colour turned to grey, and its
// format afterwards (photos come back as PNG).
func toGrayscale(ctx context.Context, data []byte, format string) ([]byte, string, error) {
	switch format {
	case "application/pdf":
		out, err := grayPDF(ctx, data)
		return out, format, err
	case "image/png", "image/jpeg":
		out, err := grayImage(data)
		return out, "image/png", err
	}
	return nil, "", fmt.Errorf("cannot make %s grey", format)
}

func grayPDF(ctx context.Context, pdf []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, grayTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "paper-gray-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, pdf, 0o600); err != nil {
		return nil, err
	}
	if _, err := runTool(ctx, "gs", "-q", "-dSAFER", "-dBATCH", "-dNOPAUSE",
		"-sDEVICE=pdfwrite", "-dCompatibilityLevel=1.5",
		"-sColorConversionStrategy=Gray", "-dProcessColorModel=/DeviceGray",
		"-o", out, in); err != nil {
		return nil, err
	}
	return os.ReadFile(out)
}

// maxGrayPixels caps the photo size converted in memory (a 60 MP photo
// needs a few hundred MB on the way through).
const maxGrayPixels = 60_000_000

func grayImage(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > maxGrayPixels {
		return nil, fmt.Errorf("image is %dx%d, too large to convert", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// Onto white first: transparent parts of a PNG would otherwise turn
	// black and print as solid ink.
	gray := image.NewGray(src.Bounds())
	draw.Draw(gray, gray.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(gray, gray.Bounds(), src, src.Bounds().Min, draw.Over)
	var buf bytes.Buffer
	if err := png.Encode(&buf, gray); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
