package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

func ginTestContext(rec *httptest.ResponseRecorder, method, path string) (*gin.Context, *gin.Engine) {
	c, engine := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, nil)
	return c, engine
}

// Watching is open to everyone on the lab network: status, camera, the file
// list. The controls need an account.
func TestWatchingIsOpenControlsNeedALogin(t *testing.T) {
	m := &PrinterManager{byID: map[string]*printer{}}
	router := newRouter(nil, m, nil, newLoginLimiter())

	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/printers", http.StatusOK},
		{http.MethodGet, "/api/printers/printer-1/snapshot", http.StatusNotFound}, // no such printer, but not a 401
		{http.MethodGet, "/api/printers/printer-1/files", http.StatusBadRequest},
		{http.MethodPost, "/api/admin/printers/printer-1/light", http.StatusUnauthorized},
		{http.MethodPost, "/api/admin/printers/printer-1/stop", http.StatusUnauthorized},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
}

func TestQuietRequestOnlySkipsSuccessfulPolling(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		status       int
		quiet        bool
	}{
		{"GET", "/api/printers", 200, true},
		{"GET", "/api/printers/printer-1/snapshot", 200, true},
		{"GET", "/api/printers/printer-1/snapshot", 304, true},
		{"GET", "/api/printers/printer-1/snapshot", 404, false},
		{"GET", "/api/printers/printer-1/files", 200, false},
		{"POST", "/api/admin/printers/printer-1/stop", 200, false},
	} {
		rec := httptest.NewRecorder()
		c, _ := ginTestContext(rec, tc.method, tc.path)
		c.Status(tc.status)
		c.Writer.WriteHeaderNow()
		if got := quietRequest(c); got != tc.quiet {
			t.Errorf("%s %s %d: quiet = %v, want %v", tc.method, tc.path, tc.status, got, tc.quiet)
		}
	}
}

func TestCheckUploadRefusesBeforeTheBodyIsRead(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	markOnline(p)
	fake.put("taken.gcode.3mf", []byte("x"))
	m := &PrinterManager{byID: map[string]*printer{"p": p}}

	if _, err := m.CheckUpload("p", "Taken.gcode.3mf"); !errors.Is(err, ErrFileExists) {
		t.Errorf("a name already on the printer was not refused up front: %v", err)
	}
	if _, err := m.CheckUpload("p", "notes.txt"); err == nil {
		t.Error("a file that cannot be printed was accepted")
	}
	name, err := m.CheckUpload("p", "asha bracket.gcode.3mf")
	if err != nil {
		t.Fatalf("a good name was refused: %v", err)
	}
	if again, err := sanitizeUploadName(name); err != nil || again != name {
		t.Errorf("checked name %q does not survive the upload's own check (%q, %v)", name, again, err)
	}
}

// Two people sending the same file name at the same moment: one gets it, the
// other is told the name is taken. Neither silently overwrites the other.
func TestConcurrentUploadsOfOneNameDoNotOverwrite(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)

	bodies := [][]byte{bytes.Repeat([]byte("A"), 256*1024), bytes.Repeat([]byte("B"), 256*1024)}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = p.UploadFile("same.gcode.3mf", bytes.NewReader(bodies[i]), int64(len(bodies[i])))
		}(i)
	}
	wg.Wait()

	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrFileExists) {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d uploads succeeded, want exactly 1 (errors: %v)", ok, errs)
	}
	stored, _ := fake.stored("same.gcode.3mf")
	winner := bodies[0]
	if errs[0] != nil {
		winner = bodies[1]
	}
	if !bytes.Equal(stored, winner) {
		t.Error("the stored file is not the upload that succeeded")
	}
}
