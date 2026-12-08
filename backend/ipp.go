package main

// A minimal IPP/2.0 client (RFC 8010/8011): just enough to hand a document to
// the CUPS queue in front of the paper printer, follow the job, cancel it, and
// read the printer's state and ink levels.
//
// Written here rather than pulled in as a library because only four
// operations are needed and the encoding is a few dozen lines.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
)

const (
	ippOpPrintJob                  = 0x0002
	ippOpCancelJob                 = 0x0008
	ippOpGetJobAttributes          = 0x0009
	ippOpGetPrinterAttributes      = 0x000B
	ippTagOperation           byte = 0x01
	ippTagJob                 byte = 0x02
	ippTagEnd                 byte = 0x03
	ippTagInteger             byte = 0x21
	ippTagBoolean             byte = 0x22
	ippTagEnum                byte = 0x23
	ippTagRange               byte = 0x33
	ippTagBegCollection       byte = 0x34
	ippTagEndCollection       byte = 0x37
	ippTagText                byte = 0x41
	ippTagName                byte = 0x42
	ippTagKeyword             byte = 0x44
	ippTagURI                 byte = 0x45
	ippTagCharset             byte = 0x47
	ippTagLanguage            byte = 0x48
	ippTagMimeType            byte = 0x49
	ippStatusOKMax                 = 0x00FF
	ippStatusNotFound              = 0x0406
)

// ippAttr is one attribute to send.
type ippAttr struct {
	tag    byte
	name   string
	values [][]byte
}

func ippString(tag byte, name string, values ...string) ippAttr {
	a := ippAttr{tag: tag, name: name}
	for _, v := range values {
		a.values = append(a.values, []byte(v))
	}
	return a
}

func ippInt(tag byte, name string, v int) ippAttr {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(int32(v)))
	return ippAttr{tag: tag, name: name, values: [][]byte{b}}
}

func ippRanges(name string, ranges [][2]int) ippAttr {
	a := ippAttr{tag: ippTagRange, name: name}
	for _, r := range ranges {
		b := make([]byte, 8)
		binary.BigEndian.PutUint32(b, uint32(r[0]))
		binary.BigEndian.PutUint32(b[4:], uint32(r[1]))
		a.values = append(a.values, b)
	}
	return a
}

var ippRequestID atomic.Uint32

// encodeIPPRequest builds a request: the operation attributes always start
// with charset and language, as the standard requires.
func encodeIPPRequest(op uint16, operation, job []ippAttr) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{2, 0})
	binary.Write(&buf, binary.BigEndian, op)
	binary.Write(&buf, binary.BigEndian, ippRequestID.Add(1))

	writeGroup := func(tag byte, attrs []ippAttr) {
		buf.WriteByte(tag)
		for _, a := range attrs {
			for i, v := range a.values {
				buf.WriteByte(a.tag)
				name := a.name
				if i > 0 {
					name = "" // additional value of the same attribute
				}
				binary.Write(&buf, binary.BigEndian, uint16(len(name)))
				buf.WriteString(name)
				binary.Write(&buf, binary.BigEndian, uint16(len(v)))
				buf.Write(v)
			}
		}
	}
	head := []ippAttr{
		ippString(ippTagCharset, "attributes-charset", "utf-8"),
		ippString(ippTagLanguage, "attributes-natural-language", "en"),
	}
	writeGroup(ippTagOperation, append(head, operation...))
	if len(job) > 0 {
		writeGroup(ippTagJob, job)
	}
	buf.WriteByte(ippTagEnd)
	return buf.Bytes()
}

// ippValue is one decoded value: integers and enums in Int, text in Str.
type ippValue struct {
	Tag byte
	Int int
	Str string
}

// ippResponse is a decoded response. Attributes from every group are merged,
// which is fine for the single-object responses used here.
type ippResponse struct {
	Status uint16
	Attrs  map[string][]ippValue
}

func (r ippResponse) str(name string) string {
	if v := r.Attrs[name]; len(v) > 0 {
		return v[0].Str
	}
	return ""
}

func (r ippResponse) num(name string) int {
	if v := r.Attrs[name]; len(v) > 0 {
		return v[0].Int
	}
	return 0
}

func (r ippResponse) strs(name string) []string {
	var out []string
	for _, v := range r.Attrs[name] {
		out = append(out, v.Str)
	}
	return out
}

func (r ippResponse) nums(name string) []int {
	var out []int
	for _, v := range r.Attrs[name] {
		out = append(out, v.Int)
	}
	return out
}

var errIPPShort = errors.New("ipp: response cut short")

// decodeIPPResponse reads a response. Collections (media-col and the like)
// are skipped; nothing here needs them.
func decodeIPPResponse(data []byte) (ippResponse, error) {
	if len(data) < 8 {
		return ippResponse{}, errIPPShort
	}
	resp := ippResponse{Status: binary.BigEndian.Uint16(data[2:4]), Attrs: map[string][]ippValue{}}
	pos, last, depth := 8, "", 0
	for pos < len(data) {
		tag := data[pos]
		pos++
		if tag == ippTagEnd {
			return resp, nil
		}
		if tag < 0x10 { // the start of another group
			continue
		}
		if pos+2 > len(data) {
			return resp, errIPPShort
		}
		nameLen := int(binary.BigEndian.Uint16(data[pos:]))
		pos += 2
		if pos+nameLen+2 > len(data) {
			return resp, errIPPShort
		}
		name := string(data[pos : pos+nameLen])
		pos += nameLen
		valueLen := int(binary.BigEndian.Uint16(data[pos:]))
		pos += 2
		if pos+valueLen > len(data) {
			return resp, errIPPShort
		}
		value := data[pos : pos+valueLen]
		pos += valueLen

		switch tag {
		case ippTagBegCollection:
			depth++
			continue
		case ippTagEndCollection:
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth > 0 {
			continue
		}
		if name != "" {
			last = name
		}
		if last == "" {
			continue
		}
		v := ippValue{Tag: tag}
		switch tag {
		case ippTagInteger, ippTagEnum:
			if len(value) == 4 {
				v.Int = int(int32(binary.BigEndian.Uint32(value)))
			}
		case ippTagBoolean:
			if len(value) == 1 && value[0] != 0 {
				v.Int = 1
			}
		default:
			v.Str = string(value)
		}
		resp.Attrs[last] = append(resp.Attrs[last], v)
	}
	return resp, errIPPShort
}

// ippStatusError is a non-successful IPP status.
type ippStatusError struct {
	Status  uint16
	Message string
}

func (e ippStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("ipp status 0x%04x: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("ipp status 0x%04x", e.Status)
}

// ippDo posts one request (and an optional document after it) to an IPP
// endpoint given as an http:// URL.
func ippDo(ctx context.Context, client *http.Client, url string, request []byte, document io.Reader) (ippResponse, error) {
	body := io.Reader(bytes.NewReader(request))
	if document != nil {
		body = io.MultiReader(body, document)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return ippResponse{}, err
	}
	req.Header.Set("Content-Type", "application/ipp")
	res, err := client.Do(req)
	if err != nil {
		return ippResponse{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ippResponse{}, fmt.Errorf("ipp: http %d from %s", res.StatusCode, url)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return ippResponse{}, err
	}
	resp, err := decodeIPPResponse(data)
	if err != nil {
		return resp, err
	}
	if resp.Status > ippStatusOKMax {
		return resp, ippStatusError{Status: resp.Status, Message: resp.str("status-message")}
	}
	return resp, nil
}
