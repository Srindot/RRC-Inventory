package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
)

// paperTest is a lab test with the paper routes on a fake printer and queue.
func paperTest(t *testing.T) (*labTest, *fakeIPP) {
	t.Helper()
	lt := newLabTest(t)
	if err := lt.db.AutoMigrate(&PaperJob{}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeIPP{duplex: true}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	pp := &PaperPrinter{cfg: PaperConfig{Name: "Brother", CupsURL: srv.URL + "/printers/paper", PrinterURL: srv.URL + "/ipp/print"},
		db: lt.db, client: srv.Client()}
	registerPaperRoutes(lt.router.Group("/api"), lt.db, lt.sessions, pp)
	return lt, fake
}

func (lt *labTest) paperUpload(path, token string, fields map[string]string, file []byte) (int, map[string]interface{}) {
	lt.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	if file != nil {
		fw, _ := w.CreateFormFile("file", "notes.pdf")
		fw.Write(file)
	}
	w.Close()
	req := httptest.NewRequest("POST", path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, req)
	out := map[string]interface{}{}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// The whole paper printer needs an account; printing needs print_paper.
func TestPaperNeedsLogin(t *testing.T) {
	lt, _ := paperTest(t)
	for _, path := range []string{"/api/paper", "/api/paper/options", "/api/paper/jobs"} {
		if code, _ := lt.do("GET", path, "", nil); code != 401 {
			t.Errorf("GET %s logged out: %d, want 401", path, code)
		}
	}
	if code, _ := lt.do("POST", "/api/paper/preview", "", map[string]any{}); code != 401 {
		t.Errorf("preview logged out: %d", code)
	}
	if code, _ := lt.paperUpload("/api/paper/uploads", "", nil, []byte(tinyPDF)); code != 401 {
		t.Errorf("upload logged out: %d", code)
	}

	_, token := lt.user("asha", "Student")
	code, st := lt.do("GET", "/api/paper", token, nil)
	if code != 200 || st["configured"] != true || st["online"] != true {
		t.Errorf("status logged in: %d %v", code, st)
	}
	code, caps := lt.do("GET", "/api/paper/options", token, nil)
	if code != 200 || caps["duplex"] != true || len(caps["sizes"].([]interface{})) != 5 {
		t.Errorf("options: %d %v", code, caps)
	}

	// An account without print_paper sees the status but cannot print
	group := Group{Name: "Visitors"}
	lt.db.Create(&group)
	lt.groups["Visitors"] = group.ID
	_, visitor := lt.user("vik", "Visitors")
	if code, _ := lt.do("GET", "/api/paper", visitor, nil); code != 200 {
		t.Errorf("status for a visitor: %d", code)
	}
	if code, _ := lt.paperUpload("/api/paper/uploads", visitor, nil, []byte(tinyPDF)); code != 403 {
		t.Errorf("upload without print_paper: %d", code)
	}
	if code, _ := lt.do("POST", "/api/paper/jobs", visitor, map[string]any{"upload": "x"}); code != 403 {
		t.Errorf("print without print_paper: %d", code)
	}
}

// Upload, preview, print: the queue gets the laid-out PDF and the settings.
func TestPaperPrintFlow(t *testing.T) {
	needTool(t, "gs", "pdfinfo", "pdftoppm")
	lt, fake := paperTest(t)
	_, token := lt.user("asha", "Student")
	_, other := lt.user("ben", "Student")

	code, up := lt.paperUpload("/api/paper/uploads", token, nil, testPDF(portraitPages(9)))
	if code != 200 || up["pages"] != float64(9) || up["photo"] != false {
		t.Fatalf("upload: %d %v", code, up)
	}
	id := up["id"].(string)

	settings := map[string]any{"copies": 2, "number_up": 2, "sides": "two-sided-long-edge", "page_set": "odd", "quality": 5}
	code, prev := lt.do("POST", "/api/paper/preview", token, map[string]any{"upload": id, "settings": settings, "sheets": []int{0}})
	// 5 odd pages, 2 a side: 3 sides, 2 sheets a copy, 4 in all
	if code != 200 || prev["sheets"] != float64(2) || prev["total_sheets"] != float64(4) || prev["selected"] != float64(5) {
		t.Fatalf("preview: %d %v", code, prev)
	}
	if sides := prev["sides"].([]interface{}); len(sides) != 2 || !strings.HasPrefix(sides[0].(map[string]any)["image"].(string), "data:image/jpeg") {
		t.Errorf("preview sides %v", len(sides))
	}
	if prev["max_per_job"] != float64(paperMaxSheetsPerJob) || prev["day_left"] != float64(paperMaxSheetsPerDay) {
		t.Errorf("limits %v %v", prev["max_per_job"], prev["day_left"])
	}

	// Someone else cannot use the upload
	if code, _ := lt.do("POST", "/api/paper/preview", other, map[string]any{"upload": id, "settings": settings}); code != 410 {
		t.Errorf("another person's upload: %d", code)
	}
	// Bad settings are refused with a reason
	code, bad := lt.do("POST", "/api/paper/preview", token, map[string]any{"upload": id, "settings": map[string]any{"number_up": 5}})
	if code != 422 || !strings.Contains(bad["error"].(string), "Pages per sheet") {
		t.Errorf("bad settings: %d %v", code, bad)
	}
	// Over the limit for one job
	code, big := lt.do("POST", "/api/paper/jobs", token, map[string]any{"upload": id, "settings": map[string]any{"copies": 7}})
	if code != 400 || !strings.Contains(big["error"].(string), "63 sheets") {
		t.Errorf("over the limit: %d %v", code, big)
	}

	code, job := lt.do("POST", "/api/paper/jobs", token, map[string]any{"upload": id, "settings": settings})
	if code != 200 || job["planned"] != float64(4) || job["pages"] != "odd" || !strings.Contains(job["summary"].(string), "2 per sheet") {
		t.Fatalf("print: %d %v", code, job)
	}
	fake.mu.Lock()
	sent, doc := fake.lastJob, fake.lastDoc
	fake.mu.Unlock()
	// Uncollated: both copies are in the document
	if sent.num("copies") != 1 || sent.str("sides") != "two-sided-long-edge" || sent.num("print-quality") != 5 ||
		sent.str("document-format") != "application/pdf" || sent.str("print-color-mode") != "monochrome" {
		t.Errorf("job attributes %+v", sent.Attrs)
	}
	if boxes := pdfBoxesOf(t, doc); len(boxes) != 8 { // 3 sides and a blank back, twice
		t.Errorf("printed %d pages, want 8", len(boxes))
	}
	// The upload is gone once printed
	if code, _ := lt.do("POST", "/api/paper/jobs", token, map[string]any{"upload": id, "settings": settings}); code != 410 {
		t.Errorf("printing a used upload: %d", code)
	}

	// A file and settings in one request also prints
	code, job = lt.paperUpload("/api/paper/jobs", token, map[string]string{"settings": `{"color": true}`}, []byte(tinyPDF))
	if code != 200 || job["color"] != true || job["planned"] != float64(1) {
		t.Errorf("one-step print: %d %v", code, job)
	}
}
