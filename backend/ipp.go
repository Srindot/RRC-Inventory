package main

// A minimal IPP/2.0 client (RFC 8010/8011): just enough to hand a document to
// the CUPS queue in front of the paper printer, follow the job, cancel it, and
// read the printer's state, ink levels and the paper and settings it takes.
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
	ippTagMemberName          byte = 0x4A
	ippStatusOKMax                 = 0x00FF
	ippStatusNotFound              = 0x0406
)

// ippAttr is one attribute to send. A collection (media-col) has members
// instead of values.
type ippAttr struct {
	tag     byte
	name    string
	values  [][]byte
	members []ippAttr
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

// ippCollection is a collection attribute, or a member of one when nested.
func ippCollection(name string, members ...ippAttr) ippAttr {
	return ippAttr{tag: ippTagBegCollection, name: name, members: members}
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
			writeIPPAttr(&buf, a, a.name)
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

// writeIPPAttr writes one attribute under name: "" for a collection member's
// value (the member's name goes before it in a memberAttrName).
func writeIPPAttr(buf *bytes.Buffer, a ippAttr, name string) {
	writeOne := func(tag byte, name string, value []byte) {
		buf.WriteByte(tag)
		binary.Write(buf, binary.BigEndian, uint16(len(name)))
		buf.WriteString(name)
		binary.Write(buf, binary.BigEndian, uint16(len(value)))
		buf.Write(value)
	}
	if a.tag == ippTagBegCollection {
		writeOne(ippTagBegCollection, name, nil)
		for _, m := range a.members {
			writeOne(ippTagMemberName, "", []byte(m.name))
			writeIPPAttr(buf, m, "")
		}
		writeOne(ippTagEndCollection, "", nil)
		return
	}
	for i, v := range a.values {
		if i > 0 {
			name = "" // additional value of the same attribute
		}
		writeOne(a.tag, name, v)
	}
}

// ippValue is one decoded value: integers and enums in Int, text in Str, a
// range in Int to Hi, and a collection's members in Col.
type ippValue struct {
	Tag byte
	Int int
	Hi  int
	Str string
	Col map[string][]ippValue
}

// member is a collection member's first value.
func (v ippValue) member(name string) (ippValue, bool) {
	if m := v.Col[name]; len(m) > 0 {
		return m[0], true
	}
	return ippValue{}, false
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

// ippReader walks the attributes of a message.
type ippReader struct {
	data []byte
	pos  int
}

// next reads one attribute, or a group delimiter (tag below 0x10, no name).
func (r *ippReader) next() (tag byte, name string, value []byte, err error) {
	if r.pos >= len(r.data) {
		return 0, "", nil, errIPPShort
	}
	tag = r.data[r.pos]
	r.pos++
	if tag < 0x10 {
		return tag, "", nil, nil
	}
	if r.pos+2 > len(r.data) {
		return 0, "", nil, errIPPShort
	}
	nameLen := int(binary.BigEndian.Uint16(r.data[r.pos:]))
	r.pos += 2
	if r.pos+nameLen+2 > len(r.data) {
		return 0, "", nil, errIPPShort
	}
	name = string(r.data[r.pos : r.pos+nameLen])
	r.pos += nameLen
	valueLen := int(binary.BigEndian.Uint16(r.data[r.pos:]))
	r.pos += 2
	if r.pos+valueLen > len(r.data) {
		return 0, "", nil, errIPPShort
	}
	value = r.data[r.pos : r.pos+valueLen]
	r.pos += valueLen
	return tag, name, value, nil
}

func decodeIPPValue(tag byte, value []byte) ippValue {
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
	case ippTagRange:
		if len(value) == 8 {
			v.Int = int(int32(binary.BigEndian.Uint32(value)))
			v.Hi = int(int32(binary.BigEndian.Uint32(value[4:])))
		}
	default:
		v.Str = string(value)
	}
	return v
}

// collection reads members up to the matching end-collection.
func (r *ippReader) collection(depth int) (map[string][]ippValue, error) {
	if depth > 8 {
		return nil, errors.New("ipp: collections nested too deep")
	}
	out := map[string][]ippValue{}
	member := ""
	for {
		tag, _, value, err := r.next()
		if err != nil {
			return out, err
		}
		switch {
		case tag < 0x10:
			return out, errIPPShort
		case tag == ippTagEndCollection:
			return out, nil
		case tag == ippTagMemberName:
			member = string(value)
			continue
		}
		v := decodeIPPValue(tag, value)
		if tag == ippTagBegCollection {
			if v.Col, err = r.collection(depth + 1); err != nil {
				return out, err
			}
		}
		if member != "" {
			out[member] = append(out[member], v)
		}
	}
}

// decodeIPPResponse reads a response, collections (media-col-database and
// the like) included.
func decodeIPPResponse(data []byte) (ippResponse, error) {
	if len(data) < 8 {
		return ippResponse{}, errIPPShort
	}
	resp := ippResponse{Status: binary.BigEndian.Uint16(data[2:4]), Attrs: map[string][]ippValue{}}
	r := &ippReader{data: data, pos: 8}
	last := ""
	for {
		tag, name, value, err := r.next()
		if err != nil {
			return resp, err
		}
		if tag == ippTagEnd {
			return resp, nil
		}
		if tag < 0x10 { // the start of another group
			continue
		}
		if name != "" {
			last = name
		}
		v := decodeIPPValue(tag, value)
		if tag == ippTagBegCollection {
			if v.Col, err = r.collection(0); err != nil {
				return resp, err
			}
		}
		if last == "" || tag == ippTagEndCollection {
			continue
		}
		resp.Attrs[last] = append(resp.Attrs[last], v)
	}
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
	// media-col-database makes a full Get-Printer-Attributes about 60 KB
	data, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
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
