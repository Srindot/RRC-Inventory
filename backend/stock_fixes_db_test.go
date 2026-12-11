package main

// Regression tests for the consumables and stock-take review fixes. Like
// the other _db_test files they need TEST_DATABASE_URL.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The pages key rows and build URLs on "id": the consumables list carries it.
func TestDBConsumablesCarryLowercaseID(t *testing.T) {
	lt := newLabTest(t)
	_, token := lt.user("asha", "Student")
	item := lt.consumable("Zip ties", 8, 5, nil)
	code, raw, _ := lt.send("GET", "/api/consumables", token, "", nil)
	var body []map[string]any
	json.Unmarshal(raw, &body)
	if code != 200 || len(body) != 1 || body[0]["id"] != float64(item.ID) {
		t.Fatalf("list: %d %v", code, body)
	}
	_, res := lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", item.ID), token, map[string]any{"quantity": 1})
	if res["item"].(map[string]any)["id"] != float64(item.ID) {
		t.Fatalf("take reply: %v", res)
	}
}

// Taking follows the borrowing rules: equipment and unknown ids are told
// apart, and retired or out-of-service items, people with a long-overdue
// loan and people without the training are refused.
func TestDBTakeFollowsBorrowRules(t *testing.T) {
	lt := newLabTest(t)
	asha, token := lt.user("asha", "Student")
	_, staff := lt.user("meera", labAdminGroup)
	take := func(tok string, id uint) (int, string) {
		code, body := lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", id), tok, map[string]any{"quantity": 1})
		return code, errText(body)
	}
	scope := Item{Name: "Oscilloscope", NameKey: itemKey("Oscilloscope")}
	lt.db.Create(&scope)
	if code, msg := take(token, scope.ID); code != 400 || msg != "That item is not a consumable." {
		t.Errorf("equipment: %d %q", code, msg)
	}
	if code, msg := take(token, 99999); code != 404 || msg != "That consumable no longer exists." {
		t.Errorf("unknown: %d %q", code, msg)
	}

	retired := lt.consumable("Old glue", 5, 0, nil)
	lt.db.Model(&Item{}).Where("id = ?", retired.ID).Update("status", ItemRetired)
	if code, msg := take(token, retired.ID); code != 409 || !strings.Contains(msg, "retired") {
		t.Errorf("retired: %d %q", code, msg)
	}
	broken := lt.consumable("Bad resin", 5, 0, nil)
	lt.db.Model(&Item{}).Where("id = ?", broken.ID).Update("status", ItemOutOfService)
	if code, msg := take(token, broken.ID); code != 409 || !strings.Contains(msg, "out of service") {
		t.Errorf("out of service: %d %q", code, msg)
	}

	solder := lt.training("Soldering", 0)
	flux := lt.consumable("Flux", 5, 0, nil)
	lt.db.Model(&Item{}).Where("id = ?", flux.ID).Update("requires_training_id", solder.ID)
	if code, msg := take(token, flux.ID); code != 403 || !strings.Contains(msg, "'Soldering'") {
		t.Errorf("untrained: %d %q", code, msg)
	}
	if code, msg := take(staff, flux.ID); code != 200 {
		t.Errorf("inventory manager bypass: %d %q", code, msg)
	}
	lt.trained(asha.ID, solder, time.Now())
	if code, msg := take(token, flux.ID); code != 200 {
		t.Errorf("trained: %d %q", code, msg)
	}

	uid := asha.ID
	lt.db.Create(&Loan{UserID: &uid, ItemName: "Drill", BorrowerName: "asha", QuantityBorrowed: 1, Status: LoanActive,
		ExpectedReturnDate: time.Now().AddDate(0, 0, -20).Format("2006-01-02")})
	if code, msg := take(token, flux.ID); code != 403 || !strings.Contains(msg, "overdue") {
		t.Errorf("overdue borrower: %d %q", code, msg)
	}
	if got := lt.stockOf(flux.ID); got != 3 {
		t.Errorf("flux stock %d, want 3", got)
	}
}

// A stock-take count is applied as the count plus the takes and restocks
// since, even when someone set the count meanwhile (no double counting).
func TestDBStockTakeCountAfterSetCount(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("manager", labAdminGroup)
	_, student := lt.user("asha", "Student")
	shelf := Location{Name: "Shelf A", Kind: LocationShelf}
	lt.db.Create(&shelf)
	tape := lt.consumable("Tape", 10, 0, &shelf.ID)

	_, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": shelf.ID})
	id := uint(body["id"].(float64))
	if code, body := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/scan", id), staff, map[string]any{"item_id": tape.ID, "count": 7}); code != 200 {
		t.Fatalf("count: %d %v", code, body)
	}
	time.Sleep(10 * time.Millisecond)
	// Someone sets the count to 7 too, then 2 are taken and 5 restocked.
	lt.do("POST", fmt.Sprintf("/api/consumables/%d/adjust", tape.ID), staff, map[string]any{"mode": "count", "quantity": 7})
	lt.do("POST", fmt.Sprintf("/api/consumables/%d/take", tape.ID), student, map[string]any{"quantity": 2})
	lt.do("POST", fmt.Sprintf("/api/consumables/%d/restock", tape.ID), staff, map[string]any{"quantity": 5})
	if got := lt.stockOf(tape.ID); got != 10 {
		t.Fatalf("before applying: %d", got)
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/apply", id), staff, map[string]any{}); code != 200 {
		t.Fatalf("apply: %d %v", code, body)
	}
	if got := lt.stockOf(tape.ID); got != 10 {
		t.Fatalf("after applying: %d, want 10 (7 counted - 2 + 5)", got)
	}
}

// Overlapping stock-takes can't both be open.
func TestDBStockTakesDoNotOverlap(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("manager", labAdminGroup)
	lab := Location{Name: "Main Lab", Kind: LocationLab}
	lt.db.Create(&lab)
	shelf := Location{Name: "Shelf B", Kind: LocationShelf, ParentID: &lab.ID}
	lt.db.Create(&shelf)
	other := Location{Name: "Mech Lab", Kind: LocationLab}
	lt.db.Create(&other)

	if code, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": shelf.ID}); code != 200 {
		t.Fatalf("shelf: %d %v", code, body)
	}
	if code, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": lab.ID}); code != 409 || !strings.Contains(errText(body), "Shelf B") {
		t.Fatalf("the lab around an open shelf: %d %v", code, body)
	}
	if code, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": other.ID}); code != 200 {
		t.Fatalf("another lab: %d %v", code, body)
	}
}

// Borrowed after the stock-take started: on loan, never flagged missing.
// The applied stock-take shows what happened to each line; Remove works
// twice; finding an item clears the issue an earlier stock-take left.
func TestDBStockTakeLoansAndOutcomes(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("manager", labAdminGroup)
	_, student := lt.user("asha", "Student")
	shelf := Location{Name: "Shelf A", Kind: LocationShelf}
	lt.db.Create(&shelf)
	elsewhere := Location{Name: "Mech Lab", Kind: LocationLab}
	lt.db.Create(&elsewhere)
	mk := func(name string, loc uint) Item {
		it := Item{Name: name, NameKey: itemKey(name), TotalQuantity: 1, LocationID: &loc}
		if err := lt.db.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
		return it
	}
	drill := mk("Drill", shelf.ID)
	lidar := mk("Lidar", shelf.ID)
	camera := mk("Camera", shelf.ID)
	scope := mk("Scope", shelf.ID)
	stray := mk("Hex keys", elsewhere.ID)
	glue := lt.consumable("Glue", 4, 0, &shelf.ID)
	lt.db.Model(&Item{}).Where("id = ?", scope.ID).Updates(map[string]any{
		"issue": "Not found in stock-take #1 of Shelf A", "missing_reported_at": time.Now()})

	_, body := lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": shelf.ID})
	id := uint(body["id"].(float64))
	scan := func(b map[string]any) map[string]any {
		t.Helper()
		code, body := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/scan", id), staff, b)
		if code != 200 {
			t.Fatalf("scan %v: %d %v", b, code, body)
		}
		return body
	}
	// Borrowed after the start.
	f := lt.borrowForm("Drill", 1)
	f["item_id"] = fmt.Sprint(drill.ID)
	if code, body := lt.do("POST", "/api/borrow", student, f); code != 200 {
		t.Fatalf("borrow: %d %v", code, body)
	}
	states := func() map[string]map[string]any {
		_, view := lt.do("GET", fmt.Sprintf("/api/stocktakes/%d", id), staff, nil)
		out := map[string]map[string]any{}
		for _, l := range view["lines"].([]any) {
			m := l.(map[string]any)
			out[m["name"].(string)] = m
		}
		return out
	}
	if st := states()["Drill"]["state"]; st != "on_loan" {
		t.Fatalf("drill borrowed after the start: %v", st)
	}

	// Remove an unexpected line twice: both say removed.
	scan(map[string]any{"tag": *stray.AssetTag})
	for i := 0; i < 2; i++ {
		got := scan(map[string]any{"item_id": stray.ID, "found": false})
		if got["removed"] != true || got["item_id"] != float64(stray.ID) {
			t.Fatalf("remove %d: %v", i, got)
		}
	}
	if _, ok := states()["Hex keys"]; ok {
		t.Fatal("removed line still listed")
	}

	scan(map[string]any{"item_id": scope.ID})
	code, body := lt.do("POST", fmt.Sprintf("/api/stocktakes/%d/apply", id), staff, map[string]any{
		"missing_item_ids": []uint{drill.ID, lidar.ID}})
	if code != 200 {
		t.Fatalf("apply: %d %v", code, body)
	}
	var d, s Item
	lt.db.First(&d, drill.ID)
	lt.db.First(&s, scope.ID)
	if d.MissingReportedAt != nil {
		t.Error("equipment borrowed during the stock-take was flagged missing")
	}
	if s.MissingReportedAt != nil || s.Issue != "" {
		t.Errorf("found item keeps its missing flag or issue: %+v", s)
	}
	after := states()
	for name, want := range map[string]string{"Drill": "on_loan", "Lidar": "missing", "Camera": "pending", "Glue": "pending", "Scope": "found"} {
		if got := after[name]["state"]; got != want {
			t.Errorf("%s after applying: %v, want %s", name, got, want)
		}
	}
	_ = camera
	_ = glue
}

// Merging consumables carries the stock over and moves open stock-take
// lines.
func TestDBMergeConsumableStock(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("manager", labAdminGroup)
	shelf := Location{Name: "Shelf A", Kind: LocationShelf}
	lt.db.Create(&shelf)
	a := lt.consumable("M3 screws", 4, 0, &shelf.ID)
	b := lt.consumable("M3 screw", 6, 20, nil)
	lt.do("POST", "/api/stocktakes", staff, map[string]any{"location_id": shelf.ID})

	tx := lt.db.Begin()
	alert, err := mergeConsumableStock(tx, a, b, systemActor)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	tx.Commit()
	if !alert {
		t.Error("10 against a reorder level of 20 should alert")
	}
	if lt.stockOf(a.ID) != 0 || lt.stockOf(b.ID) != 10 {
		t.Fatalf("stock after merge: %d %d", lt.stockOf(a.ID), lt.stockOf(b.ID))
	}
	var n int64
	lt.db.Model(&StockTakeLine{}).Where("item_id = ?", b.ID).Count(&n)
	if n != 1 {
		t.Fatalf("open stock-take line not moved: %d", n)
	}
	if evs := lt.events(b.ID); evs[len(evs)-1].Kind != EventMerged || evs[len(evs)-1].QuantityDelta != 4 {
		t.Fatalf("merge event %+v", evs[len(evs)-1])
	}
	scope := Item{Name: "Scope", NameKey: "scope"}
	lt.db.Create(&scope)
	if _, err := mergeConsumableStock(lt.db, b, scope, systemActor); err == nil {
		t.Error("merging stock into equipment was allowed")
	}
}
