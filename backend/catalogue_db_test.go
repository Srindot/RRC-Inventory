package main

// Database-backed tests of the shared catalogue pieces: asset tags, item
// history and locations. Like loans_db_test.go they need TEST_DATABASE_URL.

import (
	"fmt"
	"sync"
	"testing"

	"gorm.io/gorm"
)

func (lt *labTest) events(itemID uint) []ItemEvent {
	lt.t.Helper()
	var evs []ItemEvent
	if err := lt.db.Where("item_id = ?", itemID).Order("id").Find(&evs).Error; err != nil {
		lt.t.Fatal(err)
	}
	return evs
}

func eventKinds(evs []ItemEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

func TestDBBorrowAndReturnWriteHistory(t *testing.T) {
	lt := newLabTest(t)
	asha, token := lt.user("asha", "Student")
	// Free-text borrows of something new start as a request (see
	// TestDBFreeTextBorrowOfANewItemNeedsApproval), so the item is listed first.
	lt.db.Create(&Item{Name: "Oscilloscope", NameKey: itemKey("Oscilloscope")})
	if code, body := lt.do("POST", "/api/borrow", token, lt.borrowForm("Oscilloscope", 2)); code != 200 {
		t.Fatalf("borrow: %d %v", code, body)
	}
	var item Item
	if err := lt.db.Where("name_key = ?", itemKey("Oscilloscope")).First(&item).Error; err != nil {
		t.Fatal(err)
	}
	if item.AssetTag == nil || *item.AssetTag == "" || item.Kind != ItemKindEquipment || item.Status != ItemWorking {
		t.Fatalf("new item missing its tag or defaults: %+v", item)
	}
	var loan Loan
	lt.db.First(&loan)
	if code, body := lt.do("POST", fmt.Sprintf("/api/return/%d", loan.ID), token, struct{}{}); code != 200 {
		t.Fatalf("return: %d %v", code, body)
	}

	evs := lt.events(item.ID)
	if got := fmt.Sprint(eventKinds(evs)); got != fmt.Sprint([]string{EventBorrowed, EventReturned}) {
		t.Fatalf("history: got %s", got)
	}
	borrowed, returned := evs[0], evs[1]
	if borrowed.QuantityDelta != -2 || returned.QuantityDelta != 2 {
		t.Errorf("deltas: borrowed %d, returned %d; want -2 and +2", borrowed.QuantityDelta, returned.QuantityDelta)
	}
	if borrowed.UserID == nil || *borrowed.UserID != asha.ID || borrowed.Actor != "asha" {
		t.Errorf("borrow actor: %+v", borrowed)
	}
	if borrowed.LoanID == nil || *borrowed.LoanID != loan.ID {
		t.Errorf("borrow event not linked to the loan: %+v", borrowed)
	}

	// Without an account the borrower's name is the actor.
	anon := lt.borrowForm("Oscilloscope", 1)
	anon["borrower_name"], anon["borrower_phone"] = "Ravi", "9123456780"
	if code, body := lt.do("POST", "/api/borrow", "", anon); code != 200 {
		t.Fatalf("anonymous borrow: %d %v", code, body)
	}
	evs = lt.events(item.ID)
	last := evs[len(evs)-1]
	if last.Kind != EventBorrowed || last.UserID != nil || last.Actor != "Ravi" {
		t.Errorf("anonymous borrow event: %+v", last)
	}
}

func TestDBApprovalMissingFoundAndEditWriteHistory(t *testing.T) {
	lt := newLabTest(t)
	lidar := Item{Name: "Lidar", NameKey: itemKey("Lidar"), NeedsApproval: true}
	lt.db.Create(&lidar)
	_, token := lt.user("asha", "Student")
	_, staff := lt.user("maya", "Lab Admin")
	if code, body := lt.do("POST", "/api/borrow", token, lt.borrowForm("Lidar", 1)); code != 200 {
		t.Fatalf("request: %d %v", code, body)
	}
	var loan Loan
	lt.db.First(&loan)
	steps := []struct{ path, token string }{
		{fmt.Sprintf("/api/loans/%d/approve", loan.ID), staff},
		{fmt.Sprintf("/api/admin/loans/%d/mark-missing", loan.ID), staff},
		{fmt.Sprintf("/api/admin/loans/%d/mark-found", loan.ID), staff},
	}
	for _, s := range steps {
		if code, body := lt.do("POST", s.path, s.token, struct{}{}); code != 200 {
			t.Fatalf("%s: %d %v", s.path, code, body)
		}
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/items/%d/issue", lidar.ID), token, map[string]string{"issue": "Cable frayed"}); code != 200 {
		t.Fatalf("issue: %d %v", code, body)
	}
	if code, body := lt.do("PUT", fmt.Sprintf("/api/admin/items/%d", lidar.ID), staff, map[string]interface{}{
		"name": "Lidar", "total_quantity": 2, "needs_approval": true,
	}); code != 200 {
		t.Fatalf("edit: %d %v", code, body)
	}
	// Lidar was made directly in the database, so has no "created" line.
	want := []string{EventRequested, EventApproved, EventMissing, EventFound, EventIssueReported, EventEdited}
	evs := lt.events(lidar.ID)
	if got := fmt.Sprint(eventKinds(evs)); got != fmt.Sprint(want) {
		t.Fatalf("history: got %s, want %v", got, want)
	}
	if edit := evs[len(evs)-1]; edit.Detail != "total quantity: 0 → 2" {
		t.Errorf("edit detail: %q", edit.Detail)
	}
}

func TestDBMergeMovesHistory(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("maya", "Lab Admin")
	dup := Item{Name: "D435", NameKey: itemKey("D435")}
	real := Item{Name: "RealSense D435i", NameKey: itemKey("RealSense D435i")}
	lt.db.Create(&dup)
	lt.db.Create(&real)
	lt.db.Transaction(func(tx *gorm.DB) error {
		return logItemEvent(tx, dup.ID, systemActor, EventCounted, "1 on the shelf", 0)
	})
	if code, body := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", dup.ID), staff, map[string]interface{}{"into_id": real.ID}); code != 200 {
		t.Fatalf("merge: %d %v", code, body)
	}
	if got := fmt.Sprint(eventKinds(lt.events(real.ID))); got != fmt.Sprint([]string{EventCounted, EventMerged}) {
		t.Fatalf("merged history: %s", got)
	}
}

func TestDBAssetTagsAreUnique(t *testing.T) {
	lt := newLabTest(t)
	// A tag typed in from an old label moves the counter past it.
	old := "RRC-0142"
	lt.db.Create(&Item{Name: "Old label", NameKey: "oldlabel", AssetTag: &old})

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("Part %d", i)
			errs <- lt.db.Create(&Item{Name: name, NameKey: itemKey(name)}).Error
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var tags []string
	lt.db.Model(&Item{}).Where("asset_tag <> ?", old).Order("asset_tag").Pluck("asset_tag", &tags)
	if len(tags) != n {
		t.Fatalf("want %d tags, got %d", n, len(tags))
	}
	seen := map[string]bool{}
	for _, tag := range tags {
		if seen[tag] {
			t.Fatalf("tag %s handed out twice", tag)
		}
		seen[tag] = true
	}
	if tags[0] != "RRC-0143" || tags[n-1] != formatAssetTag(142+n) {
		t.Errorf("tags run %s..%s, want RRC-0143..%s", tags[0], tags[n-1], formatAssetTag(142+n))
	}
	if _, err := nextAssetTag(lt.db); err != errNotInTransaction {
		t.Errorf("nextAssetTag outside a transaction: got %v", err)
	}
}

func TestDBBackfillAssetTagsIsIdempotent(t *testing.T) {
	lt := newLabTest(t)
	for _, name := range []string{"Drill", "Scope", "Vice"} {
		it := Item{Name: name, NameKey: itemKey(name)}
		lt.db.Create(&it)
	}
	// As if they came from before tags existed.
	lt.db.Exec("UPDATE items SET asset_tag = NULL WHERE name <> 'Scope'")
	tagOf := func() map[string]string {
		var items []Item
		lt.db.Find(&items)
		out := map[string]string{}
		for _, it := range items {
			if it.AssetTag == nil {
				out[it.Name] = ""
			} else {
				out[it.Name] = *it.AssetTag
			}
		}
		return out
	}
	scope := tagOf()["Scope"]
	if err := backfillAssetTags(lt.db); err != nil {
		t.Fatal(err)
	}
	first := tagOf()
	if first["Scope"] != scope {
		t.Errorf("backfill changed an existing tag: %s → %s", scope, first["Scope"])
	}
	for name, tag := range first {
		if tag == "" {
			t.Errorf("%s has no tag after the backfill", name)
		}
	}
	if first["Drill"] == first["Vice"] || first["Drill"] == scope || first["Vice"] == scope {
		t.Errorf("duplicate tags: %v", first)
	}
	if err := backfillAssetTags(lt.db); err != nil {
		t.Fatal(err)
	}
	if second := tagOf(); fmt.Sprint(second) != fmt.Sprint(first) {
		t.Errorf("second backfill changed tags: %v → %v", first, second)
	}
}

func TestDBLocationPath(t *testing.T) {
	lt := newLabTest(t)
	lab := Location{Name: "Main Lab", Kind: LocationLab}
	lt.db.Create(&lab)
	room := Location{Name: "Room 2", Kind: LocationRoom, ParentID: &lab.ID}
	lt.db.Create(&room)
	shelf := Location{Name: "Shelf B", Kind: LocationShelf, ParentID: &room.ID}
	lt.db.Create(&shelf)

	got, err := locationPath(lt.db, shelf.ID)
	if err != nil || got != "Main Lab › Room 2 › Shelf B" {
		t.Fatalf("path: %q, %v", got, err)
	}
	paths, err := locationPaths(lt.db)
	if err != nil || paths[room.ID] != "Main Lab › Room 2" || paths[lab.ID] != "Main Lab" {
		t.Fatalf("paths: %v, %v", paths, err)
	}
	// A loop made by mistake still ends.
	lt.db.Model(&lab).Update("parent_id", shelf.ID)
	if got, err := locationPath(lt.db, shelf.ID); err != nil || got == "" {
		t.Fatalf("path with a loop: %q, %v", got, err)
	}
	if _, err := locationPath(lt.db, 9999); err == nil {
		t.Error("a missing location gave no error")
	}
}
