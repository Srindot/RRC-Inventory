package main

// Database-backed tests of the catalogue routes (catalogue*.go): who may
// change what, validation, asset tags, locations, documents, the CSV import
// and the borrowing rules. They need TEST_DATABASE_URL, like loans_db_test.go.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// send makes a request with a raw body and returns the status, body and
// headers.
func (lt *labTest) send(method, path, token, contentType string, body []byte) (int, []byte, http.Header) {
	lt.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

// upload posts a multipart form with one file.
func (lt *labTest) upload(path, token string, fields map[string]string, field, filename string, content []byte) (int, map[string]interface{}) {
	lt.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	fw, _ := w.CreateFormFile(field, filename)
	fw.Write(content)
	w.Close()
	code, raw, _ := lt.send("POST", path, token, w.FormDataContentType(), buf.Bytes())
	out := map[string]interface{}{}
	json.Unmarshal(raw, &out)
	return code, out
}

func (lt *labTest) item(id uint) Item {
	lt.t.Helper()
	var it Item
	if err := lt.db.First(&it, id).Error; err != nil {
		lt.t.Fatal(err)
	}
	return it
}

func (lt *labTest) createItem(token string, body map[string]interface{}) Item {
	lt.t.Helper()
	code, out := lt.do("POST", "/api/catalogue/items", token, body)
	if code != 200 {
		lt.t.Fatalf("create %v: %d %v", body, code, out)
	}
	id := uint(out["item"].(map[string]interface{})["ID"].(float64))
	return lt.item(id)
}

func TestDBCatalogueNeedsManageInventory(t *testing.T) {
	lt := newLabTest(t)
	_, student := lt.user("asha", "Student")
	_, admin := lt.user("meera", labAdminGroup)
	body := map[string]interface{}{"name": "Oscilloscope"}

	if code, _ := lt.do("POST", "/api/catalogue/items", "", body); code != 401 {
		t.Errorf("create without logging in: got %d, want 401", code)
	}
	if code, _ := lt.do("POST", "/api/catalogue/items", student, body); code != 403 {
		t.Errorf("create as a student: got %d, want 403", code)
	}
	for _, path := range []string{"/api/catalogue/locations", "/api/catalogue/move", "/api/catalogue/labels/printed"} {
		if code, _ := lt.do("POST", path, student, map[string]interface{}{}); code != 403 {
			t.Errorf("POST %s as a student: got %d, want 403", path, code)
		}
	}
	if code, _, _ := lt.send("GET", "/api/catalogue/export.csv", student, "", nil); code != 403 {
		t.Errorf("export as a student: got %d, want 403", code)
	}
	if code, _ := lt.upload("/api/catalogue/import", student, nil, "file", "x.csv", []byte("name\nDrill\n")); code != 403 {
		t.Errorf("import as a student: got %d, want 403", code)
	}
	it := lt.createItem(admin, body)
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", it.ID), student, body); code != 403 {
		t.Errorf("edit as a student: got %d, want 403", code)
	}
	if code, _ := lt.upload(fmt.Sprintf("/api/catalogue/items/%d/documents", it.ID), student, nil, "file", "a.pdf", []byte("%PDF-1.4\n")); code != 403 {
		t.Errorf("attach as a student: got %d, want 403", code)
	}

	// Reading is public.
	if code, raw, _ := lt.send("GET", "/api/catalogue/items?q=oscillo", "", "", nil); code != 200 || !strings.Contains(string(raw), "Oscilloscope") {
		t.Errorf("public list: %d %s", code, raw)
	}
	if code, out := lt.do("GET", "/api/catalogue/items/"+*it.AssetTag, "", nil); code != 200 || out["item"].(map[string]interface{})["name"] != "Oscilloscope" {
		t.Errorf("lookup by tag: %d %v", code, out)
	}
	lower := strings.ToLower(strings.Replace(*it.AssetTag, "-000", "-", 1)) // "rrc-1"
	if code, _ := lt.do("GET", "/api/catalogue/items/"+lower, "", nil); code != 200 {
		t.Errorf("lookup by a loosely typed tag %q: %d", lower, code)
	}
	if code, _ := lt.do("GET", "/api/catalogue/items/no-such-thing'", "", nil); code != 404 {
		t.Errorf("lookup of nonsense: got %d, want 404", code)
	}
}

func TestDBCatalogueValidationAndTags(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)

	bad := []map[string]interface{}{
		{"name": "  "},
		{"name": "Scope", "kind": "gadget"},
		{"name": "Scope", "status": "broken"},
		{"name": "Scope", "purchase_date": "18/03/2024"},
		{"name": "Scope", "purchase_cost_paise": -5},
		{"name": "Scope", "location_id": 999},
		{"name": "Scope", "asset_tag": "not a tag!"},
		{"name": strings.Repeat("x", 101)},
	}
	for _, b := range bad {
		if code, out := lt.do("POST", "/api/catalogue/items", admin, b); code != 400 {
			t.Errorf("create %v: got %d %v, want 400", b, code, out)
		}
	}

	// A tag from an old label is tidied up and kept; the next new item
	// carries on after it.
	old := lt.createItem(admin, map[string]interface{}{"name": "Old scope", "asset_tag": "rrc-77"})
	if *old.AssetTag != "RRC-0077" {
		t.Fatalf("typed tag: got %s, want RRC-0077", *old.AssetTag)
	}
	next := lt.createItem(admin, map[string]interface{}{"name": "New scope", "kind": "consumable", "unit": "pcs", "stock_level": 40, "reorder_level": 10})
	if *next.AssetTag != "RRC-0078" || next.Kind != ItemKindConsumable || next.StockLevel != 40 || next.ReorderLevel != 10 {
		t.Fatalf("next item: %+v", next)
	}
	if code, _ := lt.do("POST", "/api/catalogue/items", admin, map[string]interface{}{"name": "Third", "asset_tag": "RRC-0077"}); code != 400 {
		t.Errorf("a tag already in use: got %d, want 400", code)
	}
	if code, _ := lt.do("POST", "/api/catalogue/items", admin, map[string]interface{}{"name": "old-SCOPE"}); code != 400 {
		t.Errorf("a name already in use: got %d, want 400", code)
	}
	// Deleted items keep their tags.
	lt.db.Delete(&Item{}, old.ID)
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", next.ID), admin, map[string]interface{}{"asset_tag": "RRC-0077"}); code != 400 {
		t.Errorf("reusing a deleted item's tag: got %d, want 400", code)
	}
	// Other label styles are allowed, upper-cased.
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", next.ID), admin, map[string]interface{}{"asset_tag": "mech-17"}); code != 200 {
		t.Fatalf("an older label style: %d %v", code, out)
	}
	if got := lt.item(next.ID); *got.AssetTag != "MECH-17" || got.StockLevel != 40 {
		t.Errorf("after edit: tag %s, stock %d (an edit must not touch stock)", *got.AssetTag, got.StockLevel)
	}
	if code, _ := lt.do("PUT", "/api/catalogue/items/abc", admin, map[string]interface{}{"name": "x"}); code != 404 {
		t.Errorf("edit with a non-numeric id: got %d, want 404", code)
	}
}

func TestDBCatalogueEditsWriteHistory(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	shelf := createLocationPath(t, lt, admin, "Main Lab", "Room 2", "Shelf B")
	it := lt.createItem(admin, map[string]interface{}{"name": "Drill"})

	code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", it.ID), admin, map[string]interface{}{
		"name": "Cordless drill", "category": "Tools", "status": "needs_repair", "location_id": shelf, "purchase_cost_paise": 1234550,
	})
	if code != 200 {
		t.Fatalf("edit: %d %v", code, out)
	}
	evs := lt.events(it.ID)
	if got := fmt.Sprint(eventKinds(evs)); got != fmt.Sprint([]string{EventCreated, EventEdited, EventMoved, EventStatusChanged}) {
		t.Fatalf("history: %s", got)
	}
	if !strings.Contains(evs[1].Detail, "name: Drill → Cordless drill") || !strings.Contains(evs[1].Detail, "₹12,345.50") {
		t.Errorf("edited detail: %q", evs[1].Detail)
	}
	if evs[2].Detail != "Moved from no location to Main Lab › Room 2 › Shelf B" {
		t.Errorf("moved detail: %q", evs[2].Detail)
	}

	// The history pages.
	for i := 0; i < 5; i++ {
		logItemEvent(lt.db, it.ID, systemActor, EventVerified, fmt.Sprint(i), 0)
	}
	code, out = lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d/history?page=2&per=3", it.ID), "", nil)
	if code != 200 || out["total"].(float64) != 9 || len(out["events"].([]interface{})) != 3 {
		t.Errorf("history page 2: %d %v", code, out)
	}

	// Retiring needs the item back first.
	_, student := lt.user("asha", "Student")
	if code, body := lt.do("POST", "/api/borrow", student, form{"item_id": fmt.Sprint(it.ID), "quantity_borrowed": "1",
		"expected_return_date": lt.borrowForm("x", 1)["expected_return_date"]}); code != 200 {
		t.Fatalf("borrow a needs-repair item: %d %v", code, body)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/catalogue/items/%d/retire", it.ID), admin, nil); code != 400 {
		t.Errorf("retire while out: got %d, want 400", code)
	}
}

func createLocationPath(t *testing.T, lt *labTest, token string, names ...string) uint {
	t.Helper()
	var parent uint
	for _, n := range names {
		code, out := lt.do("POST", "/api/catalogue/locations", token, map[string]interface{}{"name": n, "parent_id": parent})
		if code != 200 {
			t.Fatalf("create location %s: %d %v", n, code, out)
		}
		parent = uint(out["location"].(map[string]interface{})["ID"].(float64))
	}
	return parent
}

func TestDBLocations(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	shelf := createLocationPath(t, lt, admin, "Main Lab", "Room 2", "Shelf B")
	var locs []Location
	lt.db.Order("id").Find(&locs)
	if len(locs) != 3 || locs[0].Kind != LocationLab || locs[1].Kind != LocationRoom || locs[2].Kind != LocationShelf {
		t.Fatalf("kinds: %+v", locs)
	}
	lab, room := locs[0].ID, locs[1].ID

	if code, _ := lt.do("POST", "/api/catalogue/locations", admin, map[string]interface{}{"name": "room 2", "parent_id": lab}); code != 400 {
		t.Errorf("a second Room 2 in the same lab: got %d, want 400", code)
	}
	if code, _ := lt.do("POST", "/api/catalogue/locations", admin, map[string]interface{}{"name": "A > B"}); code != 400 {
		t.Errorf("a name with the path separator: got %d, want 400", code)
	}
	// No loops.
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/locations/%d", room), admin, map[string]interface{}{"name": "Room 2", "parent_id": shelf}); code != 400 {
		t.Errorf("moving a room into its own shelf: got %d, want 400", code)
	}

	it := lt.createItem(admin, map[string]interface{}{"name": "Drill", "location_id": shelf})
	other := lt.createItem(admin, map[string]interface{}{"name": "Saw"})
	// Browsing a location includes what is inside it.
	code, raw, _ := lt.send("GET", fmt.Sprintf("/api/catalogue/items?location_id=%d", lab), "", "", nil)
	if code != 200 || !strings.Contains(string(raw), "Drill") || strings.Contains(string(raw), "Saw") {
		t.Errorf("browse the lab: %d %s", code, raw)
	}
	if code, _ := lt.do("DELETE", fmt.Sprintf("/api/catalogue/locations/%d", shelf), admin, nil); code != 400 {
		t.Errorf("deleting a shelf with an item on it: got %d, want 400", code)
	}

	// Moving items logs it; moving a location moves its path.
	code, out := lt.do("POST", "/api/catalogue/move", admin, map[string]interface{}{"item_ids": []uint{it.ID, other.ID}, "location_id": room})
	if code != 200 || out["moved"].(float64) != 2 {
		t.Fatalf("move: %d %v", code, out)
	}
	if evs := lt.events(other.ID); evs[len(evs)-1].Kind != EventMoved || evs[len(evs)-1].Detail != "Moved from no location to Main Lab › Room 2" {
		t.Errorf("move event: %+v", evs[len(evs)-1])
	}
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/locations/%d", room), admin, map[string]interface{}{"name": "Room 3", "parent_id": 0}); code != 200 {
		t.Fatalf("move the room to the top: %d %v", code, out)
	}
	if p, _ := locationPath(lt.db, shelf); p != "Room 3 › Shelf B" {
		t.Errorf("path after the move: %q", p)
	}
	if code, out := lt.do("DELETE", fmt.Sprintf("/api/catalogue/locations/%d", shelf), admin, nil); code != 200 {
		t.Errorf("deleting the empty shelf: %d %v", code, out)
	}
}

func TestDBDocumentsAreSniffed(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	it := lt.createItem(admin, map[string]interface{}{"name": "Oscilloscope"})
	path := fmt.Sprintf("/api/catalogue/items/%d/documents", it.ID)

	// A web page called .pdf is refused; the name doesn't count.
	if code, out := lt.upload(path, admin, nil, "file", "manual.pdf", []byte("<html><script>alert(1)</script></html>")); code != 400 {
		t.Errorf("html named .pdf: %d %v", code, out)
	}
	if code, _ := lt.upload(path, admin, nil, "file", "big.pdf", append([]byte("%PDF-1.4\n"), make([]byte, maxDocBytes+10)...)); code != 400 && code != 413 {
		t.Errorf("an oversized file: got %d, want 400 or 413", code)
	}
	code, out := lt.upload(path, admin, map[string]string{"title": "User manual"}, "file", "../../etc/passwd.pdf", []byte("%PDF-1.4\nhello"))
	if code != 200 {
		t.Fatalf("a real PDF: %d %v", code, out)
	}
	var doc ItemDocument
	lt.db.Last(&doc)
	t.Cleanup(func() { os.Remove(docDir + "/" + doc.StoredName) })
	if doc.ContentType != "application/pdf" || strings.Contains(doc.StoredName, "/") || doc.OriginalName != "passwd.pdf" || doc.Title != "User manual" {
		t.Errorf("stored document: %+v", doc)
	}
	if !doc.StaffOnly {
		t.Errorf("an uploaded file should start staff-only: %+v", doc)
	}
	_, student := lt.user("asha", "Student")
	docPath := fmt.Sprintf("/api/catalogue/documents/%d", doc.ID)
	if code, _, _ := lt.send("GET", docPath, "", "", nil); code != 401 {
		t.Errorf("download without logging in: got %d, want 401", code)
	}
	if code, _, _ := lt.send("GET", docPath, student, "", nil); code != 404 {
		t.Errorf("a staff-only file as a student: got %d, want 404", code)
	}
	code, raw, hdr := lt.send("GET", docPath, admin, "", nil)
	if code != 200 || string(raw) != "%PDF-1.4\nhello" || !strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment") || hdr.Get("Content-Type") != "application/pdf" {
		t.Errorf("download: %d %q %v", code, raw, hdr)
	}

	if code, _ := lt.do("POST", path, admin, map[string]string{"title": "Bad", "url": "javascript:alert(1)"}); code != 400 {
		t.Errorf("a javascript: link: got %d, want 400", code)
	}
	if code, out := lt.do("POST", path, admin, map[string]string{"title": "Datasheet", "url": "https://example.com/ds.pdf"}); code != 200 {
		t.Errorf("a link: %d %v", code, out)
	}
	evs := lt.events(it.ID)
	if n := strings.Count(fmt.Sprint(eventKinds(evs)), EventDocAdded); n != 2 {
		t.Errorf("doc_added events: %v", eventKinds(evs))
	}
	_, detail := lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d", it.ID), admin, nil)
	if docs := detail["documents"].([]interface{}); len(docs) != 2 {
		t.Errorf("documents on the item for staff: %v", docs)
	}
	_, detail = lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d", it.ID), "", nil)
	if docs := detail["documents"].([]interface{}); len(docs) != 1 {
		t.Errorf("documents on the item for everyone (the link only): %v", docs)
	}
	// Opened up, a student can read it.
	if code, out := lt.do("PUT", docPath, admin, map[string]interface{}{"staff_only": false}); code != 200 {
		t.Fatalf("open up a document: %d %v", code, out)
	}
	if code, _, _ := lt.send("GET", docPath, student, "", nil); code != 200 {
		t.Errorf("an opened-up file as a student: got %d, want 200", code)
	}
}

func TestDBBorrowRespectsStatus(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	_, student := lt.user("asha", "Student")
	due := lt.borrowForm("x", 1)["expected_return_date"]
	for status, want := range map[string]int{ItemRetired: 409, ItemOutOfService: 409, ItemNeedsRepair: 200, ItemWorking: 200} {
		it := lt.createItem(admin, map[string]interface{}{"name": "Thing " + status, "status": status})
		code, out := lt.do("POST", "/api/borrow", student, form{"item_id": fmt.Sprint(it.ID), "quantity_borrowed": "1", "expected_return_date": due})
		if code != want {
			t.Errorf("borrow a %s item: got %d %v, want %d", status, code, out, want)
		}
		_, detail := lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d", it.ID), student, nil)
		b := detail["borrow"].(map[string]interface{})
		if (want == 409) != (b["blocked"] != "") || (status == ItemNeedsRepair && b["warning"] == "") {
			t.Errorf("%s: borrow check on the item page: %v", status, b)
		}
	}
	// Typing the name of a retired item doesn't get round it.
	anon := lt.borrowForm("thing retired", 1)
	anon["borrower_name"], anon["borrower_phone"] = "Ravi", "9123456780"
	if code, _ := lt.do("POST", "/api/borrow", "", anon); code != 409 {
		t.Errorf("borrow a retired item by name: got %d, want 409", code)
	}
}

func TestDBImportDryRunAndApply(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	existing := lt.createItem(admin, map[string]interface{}{"name": "RealSense D435i"})
	byTag := lt.createItem(admin, map[string]interface{}{"name": "Old name"})

	csvText := "Asset Tag,Item,Category,Location,Cost (Rs),Purchase date,Qty,Ignored\n" +
		",realsense-d435i,Cameras,Main Lab > Room 2 > Shelf B,\"32,000.50\",18/03/2024,2,x\n" +
		*byTag.AssetTag + ",Lidar,Sensors,Main Lab > Room 2,,,,\n" +
		",Soldering station,Tools,Mech Lab > Bench,1200,2024-01-05,1,\n" +
		",Bad date,Tools,,,31/31/2024,,\n" +
		",,,,,,,\n" +
		",Soldering Station,Tools,,,,,\n"
	file := []byte(csvText)

	code, out := lt.upload("/api/catalogue/import", admin, nil, "file", "c.csv", file)
	if code != 200 {
		t.Fatalf("dry run: %d %v", code, out)
	}
	mapping := fmt.Sprint(out["mapping"])
	if mapping != "[asset_tag name category location purchase_cost purchase_date total_quantity ]" {
		t.Errorf("guessed mapping: %s", mapping)
	}
	summary := out["summary"].(map[string]interface{})
	if summary["create"].(float64) != 1 || summary["update"].(float64) != 2 || summary["error"].(float64) != 2 {
		t.Errorf("summary: %v rows %v", summary, out["rows"])
	}
	rows := out["rows"].([]interface{})
	if len(rows) != 5 {
		t.Fatalf("rows (the blank line is skipped): %v", rows)
	}
	first := rows[0].(map[string]interface{})
	if first["action"] != "update" || first["item_id"].(float64) != float64(existing.ID) || len(first["new_locations"].([]interface{})) != 3 {
		t.Errorf("row 2 should update the existing item by name and create 3 locations: %v", first)
	}
	if last := rows[4].(map[string]interface{}); last["action"] != "error" || !strings.Contains(last["error"].(string), "row 4") {
		t.Errorf("a duplicate in the file: %v", last)
	}
	// Nothing changed yet.
	var locCount, itemCount int64
	lt.db.Model(&Location{}).Count(&locCount)
	lt.db.Model(&Item{}).Count(&itemCount)
	if locCount != 0 || itemCount != 2 || lt.item(existing.ID).Category != "" {
		t.Fatalf("the dry run changed the database: %d locations, %d items", locCount, itemCount)
	}

	// Apply refuses while rows have errors, unless told to skip them.
	if code, out := lt.upload("/api/catalogue/import", admin, map[string]string{"apply": "true"}, "file", "c.csv", file); code != 409 || out["applied"] != false {
		t.Errorf("apply with errors: %d %v", code, out["error"])
	}
	code, out = lt.upload("/api/catalogue/import", admin, map[string]string{"apply": "true", "skip_errors": "true"}, "file", "c.csv", file)
	if code != 200 || out["applied"] != true {
		t.Fatalf("apply skipping errors: %d %v", code, out)
	}
	got := lt.item(existing.ID)
	if got.Category != "Cameras" || got.PurchaseCostPaise != 3200050 || dateOf(got.PurchaseDate) != "2024-03-18" || got.TotalQuantity != 2 {
		t.Errorf("updated item: %+v", got)
	}
	if p := locationName(lt.db, got.LocationID); p != "Main Lab › Room 2 › Shelf B" {
		t.Errorf("location: %q", p)
	}
	if renamed := lt.item(byTag.ID); renamed.Name != "Lidar" {
		t.Errorf("matched by tag and renamed: %+v", renamed)
	}
	var created Item
	if err := lt.db.Where("name_key = ?", itemKey("Soldering station")).First(&created).Error; err != nil || created.AssetTag == nil {
		t.Fatalf("created item: %v %+v", err, created)
	}
	if kinds := eventKinds(lt.events(created.ID)); fmt.Sprint(kinds) != "[created]" {
		t.Errorf("created item's history: %v", kinds)
	}
	if kinds := eventKinds(lt.events(existing.ID)); fmt.Sprint(kinds) != "[created edited moved]" {
		t.Errorf("updated item's history: %v", kinds)
	}
	lt.db.Model(&Location{}).Count(&locCount)
	if locCount != 5 { // Main Lab, Room 2, Shelf B, Mech Lab, Bench
		t.Errorf("locations created: %d", locCount)
	}

	// Running the same file again changes nothing.
	_, out = lt.upload("/api/catalogue/import", admin, map[string]string{"skip_errors": "true"}, "file", "c.csv", file)
	if s := out["summary"].(map[string]interface{}); s["unchanged"].(float64) != 3 {
		t.Errorf("second run: %v %v", s, out["rows"])
	}

	// A mapping can be given; a field picked twice is refused.
	if code, _ := lt.upload("/api/catalogue/import", admin, map[string]string{"mapping": `["name","name","","","","","",""]`}, "file", "c.csv", file); code != 400 {
		t.Errorf("a field mapped twice: got %d, want 400", code)
	}

	// The export reads back in, and neutralises formulas.
	lt.createItem(admin, map[string]interface{}{"name": "=HYPERLINK(\"x\")"})
	code, raw, _ := lt.send("GET", "/api/catalogue/export.csv", admin, "", nil)
	if code != 200 || !strings.Contains(string(raw), "'=HYPERLINK") || !strings.Contains(string(raw), "Main Lab > Room 2 > Shelf B") {
		t.Fatalf("export: %d %s", code, raw)
	}
	_, out = lt.upload("/api/catalogue/import", admin, nil, "file", "export.csv", raw)
	if s := out["summary"].(map[string]interface{}); s["create"].(float64) != 0 || s["update"].(float64) != 0 || s["error"].(float64) != 0 {
		t.Errorf("re-importing the export: %v %v", s, out["rows"])
	}
}
