package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"time"
)

func timeNowForTest() time.Time { return time.Now() }

func decodeDataURL(t *testing.T, u string) image.Image {
	t.Helper()
	_, data, ok := strings.Cut(u, ";base64,")
	if !ok || !strings.HasPrefix(u, "data:image/") {
		t.Fatalf("not an image data URL: %.40s", u)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// withOrientation puts an EXIF orientation tag into a JPEG.
func withOrientation(jpg []byte, o uint16) []byte {
	var tiff bytes.Buffer
	tiff.WriteString("MM\x00\x2a")
	binary.Write(&tiff, binary.BigEndian, uint32(8))
	binary.Write(&tiff, binary.BigEndian, uint16(1))
	binary.Write(&tiff, binary.BigEndian, []uint16{0x0112, 3})
	binary.Write(&tiff, binary.BigEndian, uint32(1))
	binary.Write(&tiff, binary.BigEndian, []uint16{o, 0})
	binary.Write(&tiff, binary.BigEndian, uint32(0))
	seg := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(jpg[:2])
	out.Write([]byte{0xFF, 0xE1})
	binary.Write(&out, binary.BigEndian, uint16(len(seg)+2))
	out.Write(seg)
	out.Write(jpg[2:])
	return out.Bytes()
}

func testJPEG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 30, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, nil)
	return buf.Bytes()
}

func TestJPEGOrientation(t *testing.T) {
	jpg := testJPEG(40, 20)
	if o := jpegOrientation(jpg); o != 1 {
		t.Errorf("no EXIF read as %d", o)
	}
	for _, o := range []uint16{3, 6, 8} {
		if got := jpegOrientation(withOrientation(jpg, o)); got != int(o) {
			t.Errorf("orientation %d read as %d", o, got)
		}
	}
	// Every orientation maps the unit square onto the whole page
	for o := 1; o <= 8; o++ {
		m := exifMatrix(o, 30, 50)
		xs := []float64{m[4], m[0] + m[4], m[2] + m[4], m[0] + m[2] + m[4]}
		ys := []float64{m[5], m[1] + m[5], m[3] + m[5], m[1] + m[3] + m[5]}
		for i := range xs {
			if xs[i] < 0 || xs[i] > 30 || ys[i] < 0 || ys[i] > 50 {
				t.Errorf("orientation %d puts a corner at %v,%v", o, xs[i], ys[i])
			}
		}
	}
}

func TestPhotoToPDF(t *testing.T) {
	// A JPEG goes in as it is; turned by its EXIF tag the page is upright
	pdf, err := photoToPDF(withOrientation(testJPEG(40, 20), 6), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(pdf, []byte("/MediaBox [0 0 20 40]")) || !bytes.Contains(pdf, []byte("/DCTDecode")) {
		t.Errorf("JPEG PDF: %.300s", pdf)
	}
	// A transparent PNG goes on white
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	png.Encode(&buf, src)
	pdf, err = photoToPDF(buf.Bytes(), "image/png")
	if err != nil || !bytes.Contains(pdf, []byte("/FlateDecode")) {
		t.Fatalf("PNG PDF: %v", err)
	}
	if _, err := photoToPDF([]byte("\x89PNG\r\n\x1a\nbroken"), "image/png"); err == nil {
		t.Error("a broken PNG was converted")
	}

	needTool(t, "gs", "pdfinfo", "pdftoppm")
	u, err := (&paperUploads{byID: map[string]*paperUpload{}}).add(context.Background(), 1, "photo.png", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	defer u.remove()
	if !u.Photo || len(u.Pages) != 1 {
		t.Errorf("photo upload %+v", u)
	}
	pp := &PaperPrinter{caps: brotherCaps(t)}
	pp.caps.fetched, pp.caps.Source = time.Now(), "printer"
	prev, err := pp.Preview(context.Background(), authUser{}, true, u, PaperSettings{Scale: "fill", Borderless: true}, []int{0}, true)
	if err != nil {
		t.Fatal(err)
	}
	img := decodeDataURL(t, prev.Sides[0].Image)
	if r, _, _, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA(); r>>8 < 240 {
		t.Errorf("transparent photo printed dark: %d", r>>8)
	}
}

func TestUploadStoreLimits(t *testing.T) {
	needTool(t, "pdfinfo")
	s := &paperUploads{byID: map[string]*paperUpload{}}
	ctx := context.Background()
	var ids []string
	for i := 0; i < 3; i++ {
		u, err := s.add(ctx, 7, "a.pdf", []byte(tinyPDF))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, u.ID)
		time.Sleep(2 * time.Millisecond)
	}
	if s.get(ids[0], 7) != nil {
		t.Error("a third upload did not push out the first")
	}
	if s.get(ids[2], 7) == nil || s.get(ids[2], 8) != nil {
		t.Error("uploads must belong to their owner")
	}
	if _, err := s.add(ctx, 7, "a.docx", []byte("PK\x03\x04")); err == nil {
		t.Error("a Word file was taken")
	}
	for _, id := range ids {
		s.drop(id)
	}
}
