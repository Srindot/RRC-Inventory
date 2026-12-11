package main

// Photos (PNG and JPEG) are turned into a one-page PDF on upload, so they go
// through the same layout, preview and grey conversion as documents. A JPEG
// is put in as it is (no loss); a PNG is put on white, since transparent
// parts would otherwise print as solid black. The page is turned the way the
// camera's EXIF orientation says, as phones and browsers show it.

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"math"
)

// maxPhotoPixels caps the photos decoded in memory: a PNG, or a JPEG that is
// not RGB or grey. JPEGs that go in as they are have no cap but the file size.
const maxPhotoPixels = 40_000_000

func base64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// photoToPDF wraps a PNG or JPEG in a one-page PDF the shape of the photo.
func photoToPDF(data []byte, format string) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("this image could not be read - it may be damaged")
	}
	if cfg.Width < 1 || cfg.Height < 1 {
		return nil, fmt.Errorf("this image is empty")
	}
	orientation := 1
	var stream []byte
	var filter, colorSpace string
	if format == "image/jpeg" && (cfg.ColorModel == color.YCbCrModel || cfg.ColorModel == color.GrayModel) {
		orientation = jpegOrientation(data)
		stream, filter, colorSpace = data, "/DCTDecode", "/DeviceRGB"
		if cfg.ColorModel == color.GrayModel {
			colorSpace = "/DeviceGray"
		}
	} else {
		if cfg.Width*cfg.Height > maxPhotoPixels {
			return nil, fmt.Errorf("this image is %d × %d pixels; it can be at most %d megapixels", cfg.Width, cfg.Height, maxPhotoPixels/1_000_000)
		}
		if format == "image/jpeg" {
			orientation = jpegOrientation(data)
		}
		src, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("this image could not be read - it may be damaged")
		}
		rgb := image.NewRGBA(src.Bounds())
		draw.Draw(rgb, rgb.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(rgb, rgb.Bounds(), src, src.Bounds().Min, draw.Over)
		var buf bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&buf, zlib.BestSpeed)
		row := make([]byte, 3*cfg.Width)
		for y := 0; y < rgb.Rect.Dy(); y++ {
			line := rgb.Pix[y*rgb.Stride:]
			for x := 0; x < rgb.Rect.Dx(); x++ {
				copy(row[3*x:3*x+3], line[4*x:4*x+3])
			}
			zw.Write(row[:3*rgb.Rect.Dx()])
		}
		zw.Close()
		stream, filter, colorSpace = buf.Bytes(), "/FlateDecode", "/DeviceRGB"
	}

	// The page is the photo's shape; its size only matters for "actual
	// size", which photos do not offer. Keep it within PDF's limits.
	w, h := float64(cfg.Width), float64(cfg.Height)
	if orientation >= 5 {
		w, h = h, w
	}
	if k := 14000 / math.Max(w, h); k < 1 {
		w, h = w*k, h*k
	}
	matrix := exifMatrix(orientation, w, h)
	content := fmt.Sprintf("q %s %s %s %s %s %s cm /Im0 Do Q", pdfNum(matrix[0]), pdfNum(matrix[1]),
		pdfNum(matrix[2]), pdfNum(matrix[3]), pdfNum(matrix[4]), pdfNum(matrix[5]))

	objects := [][]byte{
		[]byte("<< /Type /Catalog /Pages 2 0 R >>"),
		[]byte("<< /Type /Pages /Kids [3 0 R] /Count 1 >>"),
		[]byte(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] /Resources << /XObject << /Im0 5 0 R >> >> /Contents 4 0 R >>", pdfNum(w), pdfNum(h))),
		pdfStream("", []byte(content)),
		pdfStream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 /Filter %s",
			cfg.Width, cfg.Height, colorSpace, filter), stream),
	}
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objects))
	for i, o := range objects {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n", i+1)
		out.Write(o)
		out.WriteString("\nendobj\n")
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return out.Bytes(), nil
}

func pdfStream(dict string, data []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "<< %s /Length %d >>\nstream\n", dict, len(data))
	b.Write(data)
	b.WriteString("\nendstream")
	return b.Bytes()
}

func pdfNum(f float64) string {
	if f == math.Trunc(f) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%.3f", f)
}

// exifMatrix maps the image's unit square onto a w × h page so that it shows
// the way EXIF orientation o (1-8) says.
func exifMatrix(o int, w, h float64) [6]float64 {
	switch o {
	case 2: // mirrored left to right
		return [6]float64{-w, 0, 0, h, w, 0}
	case 3: // upside down
		return [6]float64{-w, 0, 0, -h, w, h}
	case 4: // mirrored top to bottom
		return [6]float64{w, 0, 0, -h, 0, h}
	case 5: // transposed
		return [6]float64{0, -h, -w, 0, w, h}
	case 6: // needs a quarter turn clockwise
		return [6]float64{0, -h, w, 0, 0, h}
	case 7: // transversed
		return [6]float64{0, h, w, 0, 0, 0}
	case 8: // needs a quarter turn anticlockwise
		return [6]float64{0, h, -w, 0, w, 0}
	}
	return [6]float64{w, 0, 0, h, 0, 0}
}

// jpegOrientation reads the EXIF orientation tag (1 when there is none).
func jpegOrientation(data []byte) int {
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return 1
		}
		marker := data[pos+1]
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			pos += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // image data: no EXIF before it
			return 1
		}
		length := int(binary.BigEndian.Uint16(data[pos+2:]))
		if length < 2 || pos+2+length > len(data) {
			return 1
		}
		seg := data[pos+4 : pos+2+length]
		if marker == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			return exifOrientation(seg[6:])
		}
		pos += 2 + length
	}
	return 1
}

func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	ifd := int(order.Uint32(tiff[4:]))
	if ifd < 8 || ifd+2 > len(tiff) {
		return 1
	}
	n := int(order.Uint16(tiff[ifd:]))
	for i := 0; i < n; i++ {
		e := ifd + 2 + 12*i
		if e+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[e:]) == 0x0112 {
			if v := int(order.Uint16(tiff[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}
