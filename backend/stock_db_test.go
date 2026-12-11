package main

// Database-backed tests of consumables and stock-takes, through the real
// routes. Like loans_db_test.go they need TEST_DATABASE_URL.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func (lt *labTest) consumable(name string, stock, reorder int, loc *uint) Item {
	lt.t.Helper()
	it := Item{Name: name, NameKey: itemKey(name), Kind: ItemKindConsumable, Unit: "pcs", StockLevel: stock, ReorderLevel: reorder, LocationID: loc}
	if err := lt.db.Create(&it).Error; err != nil {
		lt.t.Fatal(err)
	}
	return it
}

func (lt *labTest) stockOf(id uint) int {
	lt.t.Helper()
	var it Item
	if err := lt.db.First(&it, "id = ?", id).Error; err != nil {
		lt.t.Fatal(err)
	}
	return it.StockLevel
}

func TestStockRules(t *testing.T) {
	cases := []struct {
		level, reorder int
		want           string
	}{{0, 0, "out_of_stock"}, {0, 5, "out_of_stock"}, {5, 5, "low_stock"}, {6, 5, "in_stock"}, {1, 0, "in_stock"}}
	for _, c := range cases {
		if got := stockStatus(c.level, c.reorder); got != c.want {
			t.Errorf("stockStatus(%d, %d) = %s, want %s", c.level, c.reorder, got, c.want)
		}
	}
	if isLowStock(0, 0) {
		t.Error("a reorder level of 0 must never alert")
	}
	if got := suggestedReorder(Item{StockLevel: 3, ReorderLevel: 5}); got != 7 {
		t.Errorf("suggested reorder: %d", got)
	}
}

// Many people taking the last few at once: exactly as many succeed as there
// were, and the level never goes below zero.
func TestDBConcurrentTakesNeverGoNegative(t *testing.T) {
	lt := newLabTest(t)
	_, token := lt.user("asha", "Student")
	item := lt.consumable("M3 screws", 10, 0, nil)

	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", item.ID), token, map[string]any{"quantity": 1})
			mu.Lock()
			codes[code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[200] != 10 || codes[409] != 15 {
		t.Fatalf("got %v, want 10 successes and 15 conflicts", codes)
	}
	if got := lt.stockOf(item.ID); got != 0 {
		t.Fatalf("stock %d, want 0", got)
	}
	evs := lt.events(item.ID)
	if len(evs) != 10 {
		t.Fatalf("%d events, want 10", len(evs))
	}
	for _, e := range evs {
		if e.Kind != EventTaken || e.QuantityDelta != -1 || e.Actor != "asha" {
			t.Errorf("event %+v", e)
		}
	}
	// Taking more than there is is refused without a change.
	lt.db.Model(&Item{}).Where("id = ?", item.ID).Update("stock_level", 2)
	if code, body := lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", item.ID), token, map[string]any{"quantity": 3}); code != 409 || !strings.Contains(fmt.Sprint(body["error"]), "Only 2 pcs") {
		t.Fatalf("over-take: %d %v", code, body)
	}
}

// The inventory managers are told once when an item runs low, and again only
// after it has been restocked above its reorder level and runs low again.
func TestDBLowStockAlertFiresOnceOnCrossing(t *testing.T) {
	lt := newLabTest(t)
	_, token := lt.user("asha", "Student")
	boss, bossToken := lt.user("manager", labAdminGroup)
	item := lt.consumable("Zip ties", 8, 5, nil)
	take := func(n int) {
		t.Helper()
		if code, body := lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", item.ID), token, map[string]any{"quantity": n}); code != 200 {
			t.Fatalf("take %d: %d %v", n, code, body)
		}
	}
	take(2) // 6: fine
	if n := len(lt.notes(boss.ID)); n != 0 {
		t.Fatalf("alert above the reorder level: %v", lt.notes(boss.ID))
	}
	take(2) // 4: low
	take(1) // 3: still low, no repeat
	code, _ := lt.do("POST", fmt.Sprintf("/api/consumables/%d/adjust", item.ID), bossToken, map[string]any{"mode": "write_off", "quantity": 1, "reason": "broken"})
	if code != 200 {
		t.Fatalf("write off: %d", code)
	}
	if notes := lt.notes(boss.ID); len(notes) != 1 || !strings.Contains(notes[0], "Zip ties") {
		t.Fatalf("want one alert, got %v", notes)
	}
	// A restock that leaves it low does not reset the alert.
	lt.do("POST", fmt.Sprintf("/api/consumables/%d/restock", item.ID), bossToken, map[string]any{"quantity": 1})
	take(1)
	if n := len(lt.notes(boss.ID)); n != 1 {
		t.Fatalf("alert repeated while still low: %v", lt.notes(boss.ID))
	}
	// Restocked above, then low again: a second alert.
	if code, body := lt.do("POST", fmt.Sprintf("/api/consumables/%d/restock", item.ID), bossToken, map[string]any{"quantity": 20, "cost_paise": 12550, "note": "Order 12"}); code != 200 {
		t.Fatalf("restock: %d %v", code, body)
	}
	take(20)
	if n := len(lt.notes(boss.ID)); n != 2 {
		t.Fatalf("want a second alert after restocking, got %v", lt.notes(boss.ID))
	}
	evs := lt.events(item.ID)
	var restock ItemEvent
	for _, e := range evs {
		if e.Kind == EventRestocked && e.QuantityDelta == 20 {
			restock = e
		}
	}
	if !strings.Contains(restock.Detail, "₹125.50") || !strings.Contains(restock.Detail, "Order 12") {
		t.Errorf("restock detail: %q", restock.Detail)
	}

	// The reorder list has it; the CSV too.
	low, err := lowStockItems(lt.db)
	if err != nil || len(low) != 1 || low[0].ID != item.ID {
		t.Fatalf("lowStockItems: %v %v", low, err)
	}
	req, _ := http.NewRequest("GET", "/api/consumables/reorder.csv", nil)
	req.Header.Set("Authorization", "Bearer "+bossToken)
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Zip ties") {
		t.Fatalf("csv: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDBStockPermissions(t *testing.T) {
	lt := newLabTest(t)
	_, token := lt.user("asha", "Student")
	item := lt.consumable("Solder", 10, 2, nil)
	loc := Location{Name: "Main Lab", Kind: LocationLab}
	lt.db.Create(&loc)
	path := func(s string) string { return fmt.Sprintf("/api/consumables/%d/%s", item.ID, s) }
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", path("restock"), map[string]any{"quantity": 1}},
		{"POST", path("adjust"), map[string]any{"mode": "count", "quantity": 1}},
		{"GET", "/api/consumables/reorder", nil},
		{"GET", "/api/consumables/reorder.csv", nil},
		{"GET", "/api/stocktakes", nil},
		{"POST", "/api/stocktakes", map[string]any{"location_id": loc.ID}},
	} {
		if code, _ := lt.do(c.method, c.path, token, c.body); code != 403 {
			t.Errorf("student %s %s: %d, want 403", c.method, c.path, code)
		}
		if code, _ := lt.do(c.method, c.path, "", c.body); code != 401 {
			t.Errorf("no login %s %s: %d, want 401", c.method, c.path, code)
		}
	}
	if code, _ := lt.do("POST", path("take"), "", map[string]any{"quantity": 1}); code != 401 {
		t.Errorf("take without login: %d", code)
	}
	// Someone whose borrowing is revoked can't take either.
	u, tok := lt.user("ravikumar", "Student")
	lt.db.Create(&UserPermission{UserID: u.ID, Perm: PermBorrowItems, Allow: false})
	if code, _ := lt.do("POST", path("take"), tok, map[string]any{"quantity": 1}); code != 403 {
		t.Errorf("take without borrow_items: %d", code)
	}
	if code, _ := lt.do("POST", path("take"), token, map[string]any{"quantity": 1}); code != 200 {
		t.Errorf("student take: %d", code)
	}
	// Consumables are not borrowed.
	f := lt.borrowForm("Solder", 1)
	f["item_id"] = fmt.Sprint(item.ID)
	if code, body := lt.do("POST", "/api/borrow", token, f); code != 400 || !strings.Contains(fmt.Sprint(body["error"]), "consumable") {
		t.Errorf("borrowing a consumable: %d %v", code, body)
	}
	// Taking for a thread you are not in is refused.
	th := Thread{Name: "Quadruped", Active: true, LeadID: 9999}
	lt.db.Create(&th)
	if code, _ := lt.do("POST", path("take"), token, map[string]any{"quantity": 1, "thread_id": th.ID}); code != 403 {
		t.Errorf("take for someone else's thread: %d", code)
	}
}

func TestDBStockTakeApply(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("manager", labAdminGroup)
	asha, student := lt.user("asha", "Student")
	_ = asha

	lab := Location{Name: "Main Lab", Kind: LocationLab}
	lt.db.Create(&lab)
	shelf := Location{Name: "Shelf B", Kind: LocationShelf, ParentID: &lab.ID}
	lt.db.Create(&shelf)
	other := Location{Name: "Mech Lab", Kind: LocationLab}
	lt.db.Create(&other)

	mk := func(name string, loc *uint) Item {
		it := Item{Name: name, NameKey: itemKey(name), TotalQuantity: 1, LocationID: loc}
		if err := lt.db.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
		return it
	}
	scope := mk("Oscilloscope", &shelf.ID)
	drill := mk("Drill", &shelf.ID)
	lidar := mk("Lidar", &shelf.ID)
	stray := mk("Hex keys", &other.ID)
	tape := lt.consumable("Tape", 10, 8, &shelf.ID)
	retired := Item{Name: "Old PSU", NameKey: "oldpsu", LocationID: &shelf.ID, Status: ItemRetired}
	lt.db.Create(&retired)

	// The drill is out on loan.
	if code, body := lt.do("POST", "/api/borrow", student, form{"item_id": fmt.Sprint(drill.ID), "item_name": "Drill", "lab_location": "Main Lab",
		"quantity_borrowed": "1", "expected_return_date": lt.borrowForm("x", 1)["expected_return_date"], "accept": "true"}); code != 200 {
		t.Fatalf("borrow: %d %v", code, body)
	}

	locReq := httptest.NewRequest("GET", "/api/stocktakes/locations", nil)
	locReq.Header.Set("Authorization", "Bearer "+staff)
	locRec := httptest.NewRecorder()
	lt.router.ServeHTTP(locRec, locReq)
	if locRec.Code != 200 || !strings.Contains(locRec.Body.String(), "Main Lab › Shelf B") {
		t.Fatalf("locations: %d %s", locRec.Code, locRec.Body.String())
	}

	code, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": lab.ID})
	if code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	id := uint(body["id"].(float64))
	// Starting again resumes it.
	if _, again := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": lab.ID}); again["resumed"] != true || uint(again["id"].(float64)) != id {
		t.Fatalf("second start did not resume: %v", again)
	}

	var lines []StockTakeLine
	lt.db.Where("stock_take_id = ?", id).Find(&lines)
	if len(lines) != 4 { // scope, drill, lidar, tape; not the retired PSU or the stray
		t.Fatalf("%d lines, want 4", len(lines))
	}

	scan := func(b map[string]any) map[string]any {
		t.Helper()
		code, body := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/scan", id), staff, b)
		if code != 200 {
			t.Fatalf("scan %v: %d %v", b, code, body)
		}
		return body
	}
	scan(map[string]any{"tag": strings.ToLower(*scope.AssetTag)})
	got := scan(map[string]any{"tag": *stray.AssetTag})
	if st := got["line"].(map[string]any)["state"]; st != "unexpected" {
		t.Fatalf("stray state %v", st)
	}
	scan(map[string]any{"item_id": tape.ID, "count": 7})
	if code, _ := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/scan", id), staff, map[string]any{"tag": "RRC-9999"}); code != 404 {
		t.Errorf("unknown tag: %d", code)
	}

	// Someone takes 1 tape after the count: it is kept.
	lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", tape.ID), student, map[string]any{"quantity": 1})

	_, view := lt.do("GET", fmt.Sprintf("/api/stocktakes/%d", id), staff, nil)
	states := map[string]string{}
	for _, l := range view["lines"].([]any) {
		m := l.(map[string]any)
		states[m["name"].(string)] = m["state"].(string)
	}
	want := map[string]string{"Oscilloscope": "found", "Drill": "on_loan", "Lidar": "pending", "Tape": "found", "Hex keys": "unexpected"}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Fatalf("states %v, want %v", states, want)
	}

	code, body = lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/apply", id), staff, map[string]any{
		"move_item_ids": []uint{stray.ID}, "missing_item_ids": []uint{lidar.ID, drill.ID}})
	if code != 200 {
		t.Fatalf("apply: %d %v", code, body)
	}
	if body["found"].(float64) != 2 || body["missing"].(float64) != 1 || body["unexpected"].(float64) != 1 || body["counted"].(float64) != 1 {
		t.Errorf("summary %v", body)
	}
	if got := lt.stockOf(tape.ID); got != 6 {
		t.Errorf("tape stock %d, want 6 (counted 7, 1 taken since)", got)
	}
	var s, l, d Item
	lt.db.First(&s, stray.ID)
	lt.db.First(&l, lidar.ID)
	lt.db.First(&d, drill.ID)
	if s.LocationID == nil || *s.LocationID != lab.ID {
		t.Errorf("stray not moved: %v", s.LocationID)
	}
	if l.MissingReportedAt == nil || !strings.Contains(l.Issue, "stock-take") {
		t.Errorf("lidar not flagged missing: %+v", l)
	}
	if d.MissingReportedAt != nil {
		t.Error("equipment out on loan was flagged missing")
	}
	last := func(id uint) ItemEvent { evs := lt.events(id); return evs[len(evs)-1] }
	if e := last(tape.ID); e.Kind != EventCounted || e.QuantityDelta != -3 {
		t.Errorf("tape event %+v", e)
	}
	if e := last(stray.ID); e.Kind != EventMoved {
		t.Errorf("stray event %+v", e)
	}
	if e := last(lidar.ID); e.Kind != EventMissing {
		t.Errorf("lidar event %+v", e)
	}
	// Applied once only.
	if code, _ := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/apply", id), staff, map[string]any{}); code != 409 {
		t.Errorf("second apply: %d", code)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/scan", id), staff, map[string]any{"item_id": lidar.ID}); code != 409 {
		t.Errorf("scan after apply: %d", code)
	}
	// Tape went below its reorder level of 8 during the count: the managers know.
	var mgr User
	lt.db.Where("name = ?", "manager").First(&mgr)
	if notes := lt.notes(mgr.ID); len(notes) != 1 || !strings.Contains(notes[0], "Tape") {
		t.Errorf("alerts %v", notes)
	}
}

// The consumables list is for every logged-in user, so it must not carry
// cost, funding or serial numbers to people who may not see them.
func TestDBConsumablesHidePrivateFields(t *testing.T) {
	lt := newLabTest(t)
	_, student := lt.user("asha", "Student")
	_, admin := lt.user("meera", labAdminGroup)
	item := lt.consumable("Solder wire", 5, 2, nil)
	if err := lt.db.Model(&Item{}).Where("id = ?", item.ID).Updates(map[string]interface{}{
		"serial_number": "SN-SOLDER-9", "funding_source": "GRANT-SOLDER", "purchase_cost_paise": 987654321}).Error; err != nil {
		t.Fatal(err)
	}
	_, raw, _ := lt.send("GET", "/api/consumables", student, "", nil)
	for _, s := range []string{"SN-SOLDER-9", "GRANT-SOLDER", "987654321"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("a student's consumables list shows %q: %s", s, raw)
		}
	}
	if !strings.Contains(string(raw), "Solder wire") || !strings.Contains(string(raw), `"id":`) {
		t.Errorf("the student's list lost the item or its id: %s", raw)
	}
	if _, raw, _ := lt.send("GET", "/api/consumables", admin, "", nil); !strings.Contains(string(raw), "SN-SOLDER-9") || !strings.Contains(string(raw), "987654321") {
		t.Errorf("staff should see the private fields: %s", raw)
	}
}
