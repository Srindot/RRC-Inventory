package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os/exec"
	"testing"
)

func needTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not installed", name)
	}
}

// A red page must come out with no colour left in it.
func TestGrayPDFRemovesColour(t *testing.T) {
	needTool(t, "gs")
	needTool(t, "pdftoppm")
	red := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Contents 4 0 R>>endobj\n" +
		"4 0 obj<</Length 30>>stream\n1 0 0 rg 20 20 160 160 re f\nendstream endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	out, format, err := toGrayscale(context.Background(), []byte(red), "application/pdf")
	if err != nil || format != "application/pdf" {
		t.Fatalf("convert: %v %s", err, format)
	}
	preview, err := renderPreview(context.Background(), out)
	if err != nil || preview.Pages != 1 || len(preview.Images) != 1 {
		t.Fatalf("preview of the grey PDF: %+v %v", preview.Pages, err)
	}
	img := decodeDataURL(t, preview.Images[0])
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Dx()/2, b.Dy()/2).RGBA()
	if r != g || g != bl {
		t.Errorf("centre pixel still coloured: %d %d %d", r>>8, g>>8, bl>>8)
	}
	if r>>8 > 200 {
		t.Errorf("the red square vanished instead of turning grey (level %d)", r>>8)
	}
}

func TestGrayImageKeepsTransparentWhite(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4)) // fully transparent
	src.Set(0, 0, color.NRGBA{R: 255, A: 255})
	var buf bytes.Buffer
	png.Encode(&buf, src)
	out, format, err := toGrayscale(context.Background(), buf.Bytes(), "image/png")
	if err != nil || format != "image/png" {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if g := color.GrayModel.Convert(img.At(3, 3)).(color.Gray); g.Y != 255 {
		t.Errorf("transparent area became %d, want white", g.Y)
	}
	if g := color.GrayModel.Convert(img.At(0, 0)).(color.Gray); g.Y == 255 || g.Y == 0 {
		t.Errorf("red pixel became %d, want a mid grey", g.Y)
	}
}

func TestPreviewRefusesNonPDF(t *testing.T) {
	if _, err := renderPreview(context.Background(), []byte("\x89PNG\r\n\x1a\n")); err == nil {
		t.Error("previewed a PNG")
	}
}

func decodeDataURL(t *testing.T, u string) image.Image {
	t.Helper()
	const prefix = "data:image/png;base64,"
	if len(u) < len(prefix) || u[:len(prefix)] != prefix {
		t.Fatalf("not a PNG data URL")
	}
	raw, err := base64Decode(u[len(prefix):])
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func base64Decode(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }
