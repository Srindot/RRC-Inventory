package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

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
	if got.num("copies") != 3 || len(got.Attrs["page-ranges"]) != 2 {
		t.Errorf("job attributes lost: %+v", got.Attrs)
	}
	if _, err := decodeIPPResponse(req[:len(req)-3]); err == nil {
		t.Error("a truncated message decoded without error")
	}
}

func TestParsePageRanges(t *testing.T) {
	good := map[string]int{"": 0, "1": 1, "1-3,5": 2, " 2 - 4 , 7-9 ": 2}
	for in, n := range good {
		r, err := parsePageRanges(in)
		if err != nil || len(r) != n {
			t.Errorf("%q: %v %v", in, r, err)
		}
	}
	for _, in := range []string{"0", "3-1", "1,1", "5,2", "a", "1-", "1;2"} {
		if _, err := parsePageRanges(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestSniffAndValidate(t *testing.T) {
	st := PaperStatus{Duplex: false}
	pdf := []byte("%PDF-1.7 ...")
	cases := []struct {
		req PaperRequest
		ok  bool
	}{
		{PaperRequest{FileName: "a.pdf", Data: pdf}, true},
		{PaperRequest{FileName: "a.png", Data: []byte("\x89PNG\r\n\x1a\nxx")}, true},
		{PaperRequest{FileName: "a.docx", Data: []byte("PK\x03\x04")}, false},
		{PaperRequest{FileName: "a.pdf", Data: pdf, Copies: 21}, false},
		{PaperRequest{FileName: "a.pdf", Data: pdf, Sides: "two-sided-long-edge"}, false},
		{PaperRequest{FileName: "a.jpg", Data: []byte{0xFF, 0xD8, 0xFF, 0}, Pages: "1"}, false},
		{PaperRequest{FileName: "a.pdf", Data: nil}, false},
	}
	for i, c := range cases {
		_, _, err := c.req.validate(st)
		if (err == nil) != c.ok {
			t.Errorf("case %d: err=%v", i, err)
		}
	}
	if got := cleanJobName("../../etc/x\n.pdf"); got != "x.pdf" {
		t.Errorf("cleanJobName = %q", got)
	}
}

// fakeIPP answers like CUPS: Print-Job returns a job id, Get-Job-Attributes
// the state the test sets, Get-Printer-Attributes a printer.
type fakeIPP struct {
	mu       sync.Mutex
	ops      []uint16
	lastJob  ippResponse
	jobState int
	reasons  string
}

func ippReply(status uint16, attrs ...ippAttr) []byte {
	var b bytes.Buffer
	b.Write([]byte{2, 0})
	binary.Write(&b, binary.BigEndian, status)
	b.Write([]byte{0, 0, 0, 1, ippTagOperation})
	for _, a := range attrs {
		for i, v := range a.values {
			name := a.name
			if i > 0 {
				name = ""
			}
			b.WriteByte(a.tag)
			binary.Write(&b, binary.BigEndian, uint16(len(name)))
			b.WriteString(name)
			binary.Write(&b, binary.BigEndian, uint16(len(v)))
			b.Write(v)
		}
	}
	b.WriteByte(ippTagEnd)
	return b.Bytes()
}

func (f *fakeIPP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req, _ := decodeIPPResponse(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, req.Status)
	switch req.Status {
	case ippOpPrintJob:
		f.lastJob = req
		w.Write(ippReply(0, ippInt(ippTagInteger, "job-id", 42), ippInt(ippTagEnum, "job-state", 3)))
	case ippOpGetJobAttributes:
		w.Write(ippReply(0, ippInt(ippTagEnum, "job-state", f.jobState),
			ippString(ippTagKeyword, "job-state-reasons", f.reasons)))
	case ippOpGetPrinterAttributes:
		w.Write(ippReply(0, ippInt(ippTagEnum, "printer-state", 3),
			ippString(ippTagKeyword, "printer-state-reasons", "none"),
			ippString(ippTagName, "marker-names", "Black", "Cyan"),
			ippInt(ippTagInteger, "marker-levels", 80),
			ippString(ippTagKeyword, "sides-supported", "one-sided"),
			ippString(ippTagKeyword, "print-color-mode-supported", "monochrome", "color")))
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
}
