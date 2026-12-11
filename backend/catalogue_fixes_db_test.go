package main

// Regression tests for the inventory review: names shared by several items,
// the asset tag range, what logged-out readers see, the lab list, the
// borrowing rules on every path an item reaches someone, the CSV import's
// tag lock, tag lookups and retired tags, merges, and locations.

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

func (lt *labTest) rawItem(name string, mods ...func(*Item)) Item {
	lt.t.Helper()
	it := Item{Name: name, NameKey: itemKey(name)}
	for _, m := range mods {
		m(&it)
	}
	if err := lt.db.Create(&it).Error; err != nil {
		lt.t.Fatal(err)
	}
	return it
}

func (lt *labTest) csvImport(token, text string, apply bool) (int, map[string]interface{}) {
	lt.t.Helper()
	fields := map[string]string{}
	if apply {
		fields["apply"] = "true"
	}
	return lt.upload("/api/catalogue/import", token, fields, "file", "items.csv", []byte(text))
}

// I1: items that already share a name (one per unit received) can be edited
// by form and by CSV; only a new name is checked.
func TestDBSameNamedItemsCanBeEdited(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	a := lt.rawItem("Servo motor")
	b := lt.rawItem("Servo motor")
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", a.ID), admin, map[string]interface{}{"name": "Servo motor", "category": "Motors"}); code != 200 {
		t.Fatalf("edit a same-named item: %d %v", code, out)
	}
	if code, out := lt.do("PUT", fmt.Sprintf("/api/admin/items/%d", b.ID), admin, map[string]interface{}{"name": "Servo motor", "total_quantity": 1}); code != 200 {
		t.Fatalf("edit a same-named item (old form): %d %v", code, out)
	}
	code, out := lt.csvImport(admin, "asset_tag,name,category\n"+*b.AssetTag+",Servo motor,Motors\n", true)
	if code != 200 || out["applied"] != true {
		t.Fatalf("CSV edit of a same-named item: %d %v", code, out)
	}
	if got := lt.item(b.ID); got.Category != "Motors" {
		t.Errorf("CSV edit not applied: %+v", got)
	}
	// A new name is still checked.
	c := lt.rawItem("Stepper motor")
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", c.ID), admin, map[string]interface{}{"name": "servo-motor"}); code != 400 {
		t.Errorf("renaming onto a taken name: got %d, want 400", code)
	}
}

// I2: RRC numbers typed by hand are capped, an out-of-range tag already in
// the database doesn't break tagging, and running out is a clear error.
func TestDBAssetTagRange(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	if code, out := lt.do("POST", "/api/catalogue/items", admin, map[string]interface{}{"name": "Huge", "asset_tag": "RRC-999999999999"}); code != 400 {
		t.Errorf("an RRC number past the range: got %d %v, want 400", code, out)
	}
	big := "RRC-999999999999"
	lt.rawItem("From before the cap", func(it *Item) { it.AssetTag = &big })
	next := lt.createItem(admin, map[string]interface{}{"name": "Next"})
	if *next.AssetTag != "RRC-0001" {
		t.Errorf("next tag after an out-of-range one: %s, want RRC-0001", *next.AssetTag)
	}
	// The item with the old long tag can still be edited without retagging.
	var old Item
	lt.db.Where("asset_tag = ?", big).First(&old)
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", old.ID), admin, map[string]interface{}{"name": old.Name, "asset_tag": big, "category": "X"}); code != 200 {
		t.Errorf("edit an item keeping its out-of-range tag: %d %v", code, out)
	}
	last := formatAssetTag(maxAssetTagNumber)
	lt.rawItem("Last", func(it *Item) { it.AssetTag = &last })
	if code, out := lt.do("POST", "/api/catalogue/items", admin, map[string]interface{}{"name": "One too many"}); code != 400 || !strings.Contains(errText(out), "RRC-999999") {
		t.Errorf("out of tags: got %d %v, want a 400 saying so", code, out)
	}
}

func TestCheckNewAssetTag(t *testing.T) {
	for _, bad := range []string{"RRC-1000000", "LAB/7", "rrc0"} {
		if got, err := checkNewAssetTag(bad); err == nil {
			t.Errorf("checkNewAssetTag(%q) = %q, want an error", bad, got)
		}
	}
	if got, err := normaliseAssetTag("lab/7"); err != nil || got != "LAB/7" {
		t.Errorf("an existing tag with / must still be looked up: %q %v", got, err)
	}
	if got, err := checkNewAssetTag("rrc-999999"); err != nil || got != "RRC-999999" {
		t.Errorf("the last RRC number: %q %v", got, err)
	}
}

// I3: logged-out readers (and students) don't see cost, funding, serial,
// notes, purchase date, edit details or staff-only documents.
func TestDBCatalogueHidesPrivateFields(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	_, student := lt.user("asha", "Student")
	_, prof := lt.user("prof-rao", "Prof")
	it := lt.createItem(admin, map[string]interface{}{"name": "Spectrum analyser", "serial_number": "SN-SECRET-1",
		"notes": "kept-in-the-safe", "funding_source": "GRANT-XYZ", "purchase_cost_paise": 123456789, "purchase_date": "2024-03-18"})
	lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", it.ID), admin, map[string]interface{}{"serial_number": "SN-SECRET-2"})

	private := []string{"SN-SECRET", "kept-in-the-safe", "GRANT-XYZ", "123456789", "2024-03-18"}
	paths := []string{"/api/catalogue/items", "/api/items", fmt.Sprintf("/api/catalogue/items/%d", it.ID), fmt.Sprintf("/api/catalogue/items/%d/history", it.ID)}
	for _, token := range []string{"", student} {
		for _, p := range paths {
			code, raw, _ := lt.send("GET", p, token, "", nil)
			if code != 200 {
				t.Fatalf("GET %s: %d", p, code)
			}
			for _, s := range private {
				if strings.Contains(string(raw), s) {
					t.Errorf("GET %s (token %v) shows %q: %s", p, token != "", s, raw)
				}
			}
		}
	}
	// Searching by serial number would give it away too.
	if _, raw, _ := lt.send("GET", "/api/catalogue/items?q=SN-SECRET", "", "", nil); strings.Contains(string(raw), "Spectrum") {
		t.Errorf("a serial-number search finds the item for a logged-out reader")
	}
	// Purchase approvers see the money, not the serial number.
	_, raw, _ := lt.send("GET", fmt.Sprintf("/api/catalogue/items/%d", it.ID), prof, "", nil)
	if !strings.Contains(string(raw), "123456789") || !strings.Contains(string(raw), "GRANT-XYZ") || strings.Contains(string(raw), "SN-SECRET") {
		t.Errorf("purchase approver's view: %s", raw)
	}
	// Staff see everything.
	for _, p := range paths {
		_, raw, _ := lt.send("GET", p, admin, "", nil)
		if !strings.Contains(string(raw), "SN-SECRET") {
			t.Errorf("GET %s as staff misses the serial number: %s", p, raw)
		}
	}
}

// I4: the lab list never shrinks when locations are added, and a CSV import
// makes a new top-level place a lab only when it names one.
func TestDBKnownLabsNeverShrink(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	if code, out := lt.do("POST", "/api/catalogue/locations", admin, map[string]interface{}{"name": "Garage", "kind": "lab"}); code != 200 {
		t.Fatalf("add a lab: %d %v", code, out)
	}
	labs := knownLabs(lt.db)
	for _, want := range append(append([]string{}, defaultLabs...), "Garage") {
		if !containsString(labs, want) {
			t.Errorf("knownLabs %v is missing %s", labs, want)
		}
	}
	code, out := lt.csvImport(admin, "name,location\nVice,Basement > Shelf 1\nClamp,mech lab > Bench\n", true)
	if code != 200 || out["applied"] != true {
		t.Fatalf("import: %d %v", code, out)
	}
	var basement, mech Location
	lt.db.Where("name = ? AND parent_id IS NULL", "Basement").First(&basement)
	lt.db.Where("LOWER(name) = ? AND parent_id IS NULL", "mech lab").First(&mech)
	if basement.Kind == LocationLab || mech.Kind != LocationLab {
		t.Errorf("kinds from a CSV path: Basement %q, mech lab %q", basement.Kind, mech.Kind)
	}
	if labs := knownLabs(lt.db); containsString(labs, "Basement") || len(labs) != len(defaultLabs)+1 {
		t.Errorf("knownLabs after the import: %v", labs)
	}
}

// I5, X3: training and status are checked on every path an item reaches
// someone: borrowing, both hand-over paths (against the receiver) and
// approving a request (against the borrower).
func TestDBEveryPathChecksTheBorrowRules(t *testing.T) {
	lt := newLabTest(t)
	solder := lt.training("Soldering", 0)
	asha, ashaToken := lt.user("asha", "Student")
	_, bilalToken := lt.user("bilal7", "Student")
	_, admin := lt.user("meera", labAdminGroup)
	lt.trained(asha.ID, solder, time.Now())

	station := lt.rawItem("Hot air station", func(it *Item) { it.RequiresTrainingID = &solder.ID })
	f := form{"item_id": fmt.Sprint(station.ID), "quantity_borrowed": "1", "expected_return_date": lt.borrowForm("x", 1)["expected_return_date"]}
	if code, out := lt.do("POST", "/api/borrow", ashaToken, f); code != 200 {
		t.Fatalf("trained borrow: %d %v", code, out)
	}
	var loan Loan
	lt.db.Where("item_id = ?", station.ID).First(&loan)

	// The item page shows bilal the training block before he tries.
	_, detail := lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d", station.ID), bilalToken, nil)
	if b := detail["borrow"].(map[string]interface{}); !strings.Contains(fmt.Sprint(b["blocked"]), "Soldering") {
		t.Errorf("item page borrow check for an untrained person: %v", b)
	}
	// Asking for a hand-over is refused for the untrained receiver.
	if code, out := lt.do("POST", fmt.Sprintf("/api/loans/%d/handover", loan.ID), bilalToken, map[string]interface{}{"accept": true}); code != 400 || !strings.Contains(errText(out), "Soldering") {
		t.Errorf("untrained hand-over request: %d %v", code, out)
	}
	// A request made before the rule existed is refused when confirmed.
	lt.db.Create(&LoanHandover{LoanID: loan.ID, ToUserID: lt.userID("bilal7"), ToName: "bilal7", Quantity: 1, Status: HandoverPending})
	var req LoanHandover
	lt.db.Where("loan_id = ?", loan.ID).First(&req)
	if code, out := lt.do("POST", fmt.Sprintf("/api/handovers/%d/confirm", req.ID), ashaToken, nil); code != 400 || !strings.Contains(errText(out), "Soldering") {
		t.Errorf("confirming a hand-over to an untrained receiver: %d %v", code, out)
	}
	if lt.db.First(&loan, loan.ID); loan.Status != LoanActive || loan.UserID == nil || *loan.UserID != asha.ID {
		t.Errorf("the loan moved anyway: %+v", loan)
	}

	// Out of service: hand-overs are refused even for staff.
	lt.db.Model(&Item{}).Where("id = ?", station.ID).Update("status", ItemOutOfService)
	if code, out := lt.do("POST", fmt.Sprintf("/api/loans/%d/handover", loan.ID), admin, map[string]interface{}{"accept": true}); code != 400 || !strings.Contains(errText(out), "out of service") {
		t.Errorf("hand-over of an out-of-service item: %d %v", code, out)
	}

	// Approving a request re-checks the item and the borrower.
	lidar := lt.rawItem("Lidar", func(it *Item) { it.NeedsApproval = true })
	f["item_id"] = fmt.Sprint(lidar.ID)
	if code, out := lt.do("POST", "/api/borrow", bilalToken, f); code != 200 || out["pending"] != true {
		t.Fatalf("request: %d %v", code, out)
	}
	var pending Loan
	lt.db.Where("item_id = ?", lidar.ID).First(&pending)
	lt.db.Model(&Item{}).Where("id = ?", lidar.ID).Update("status", ItemRetired)
	if code, out := lt.do("POST", fmt.Sprintf("/api/loans/%d/approve", pending.ID), admin, nil); code != 409 || !strings.Contains(errText(out), "retired") {
		t.Errorf("approving a request for a retired item: %d %v", code, out)
	}
	lt.db.Model(&Item{}).Where("id = ?", lidar.ID).Updates(map[string]interface{}{"status": ItemWorking, "requires_training_id": solder.ID})
	if code, out := lt.do("POST", fmt.Sprintf("/api/loans/%d/approve", pending.ID), admin, nil); code != 409 || !strings.Contains(errText(out), "Soldering") {
		t.Errorf("approving a request from someone untrained: %d %v", code, out)
	}
}

func (lt *labTest) userID(name string) uint {
	lt.t.Helper()
	var u User
	if err := lt.db.Where("name = ?", name).First(&u).Error; err != nil {
		lt.t.Fatal(err)
	}
	return u.ID
}

// X2: borrowing a name that isn't in the catalogue makes a request a staff
// member checks, so a gated item can't be had under another name.
func TestDBFreeTextBorrowOfANewItemNeedsApproval(t *testing.T) {
	lt := newLabTest(t)
	_, student := lt.user("asha", "Student")
	_, admin := lt.user("meera", labAdminGroup)
	code, out := lt.do("POST", "/api/borrow", student, lt.borrowForm("Hot air station (blue)", 1))
	if code != 200 || out["pending"] != true {
		t.Fatalf("free-text borrow of a new item: %d %v", code, out)
	}
	var loan Loan
	lt.db.Where("item_name = ?", "Hot air station (blue)").First(&loan)
	if loan.Status != LoanPending {
		t.Errorf("loan status %q, want pending", loan.Status)
	}
	anon := lt.borrowForm("Heat gun", 1)
	anon["borrower_name"], anon["borrower_phone"] = "Ravi", "9123456780"
	if code, _ := lt.do("POST", "/api/borrow", "", anon); code != 403 {
		t.Errorf("anonymous free-text borrow of a new item: got %d, want 403", code)
	}
	if code, out := lt.do("POST", "/api/borrow", admin, lt.borrowForm("Bench vice", 1)); code != 200 || out["pending"] == true {
		t.Errorf("an inventory manager's free-text borrow: %d %v", code, out)
	}
}

// I6: a dry run never takes the asset tag lock, and the tags it predicts are
// the ones applying gives.
func TestDBImportDryRunTakesNoTagLock(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	lt.createItem(admin, map[string]interface{}{"name": "First"}) // RRC-0001

	held := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lt.db.Transaction(func(tx *gorm.DB) error {
			lockAssetTags(tx)
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	done := make(chan map[string]interface{})
	go func() {
		_, out := lt.csvImport(admin, "name\nSecond\nThird\n", false)
		done <- out
	}()
	var out map[string]interface{}
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		close(release)
		wg.Wait()
		t.Fatal("the dry run waited for the asset tag lock")
	}
	close(release)
	wg.Wait()
	rows := out["rows"].([]interface{})
	if len(rows) != 2 || rows[0].(map[string]interface{})["tag"] != "RRC-0002" || rows[1].(map[string]interface{})["tag"] != "RRC-0003" {
		t.Fatalf("predicted tags: %v", rows)
	}
	code, out := lt.csvImport(admin, "name,asset_tag\nSecond,\nOld label,RRC-0050\nThird,\n", true)
	if code != 200 || out["applied"] != true {
		t.Fatalf("apply: %d %v", code, out)
	}
	var tags []string
	lt.db.Model(&Item{}).Order("id").Pluck("asset_tag", &tags)
	if fmt.Sprint(tags) != "[RRC-0001 RRC-0051 RRC-0050 RRC-0052]" { // new rows get theirs after the typed ones
		t.Errorf("tags after the import: %v", tags)
	}
	var standIns int64
	lt.db.Model(&Item{}).Where("asset_tag LIKE ?", "~%").Count(&standIns)
	if standIns != 0 {
		t.Errorf("%d stand-in tags left behind", standIns)
	}
}

// I7: tags are looked up before IDs, a tag with "/" can be looked up with
// ?tag=, and links by ID still work with ?by=id.
func TestDBTagLookups(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	first := lt.createItem(admin, map[string]interface{}{"name": "First"})
	numeric := fmt.Sprint(first.ID)
	labelled := lt.rawItem("Old numbered label", func(it *Item) { it.AssetTag = &numeric })
	slash := "LAB/7"
	withSlash := lt.rawItem("Slashed label", func(it *Item) { it.AssetTag = &slash })

	name := func(path string) string {
		code, out := lt.do("GET", path, "", nil)
		if code != 200 {
			return fmt.Sprint(code)
		}
		return out["item"].(map[string]interface{})["name"].(string)
	}
	if got := name("/api/catalogue/items/" + numeric); got != labelled.Name {
		t.Errorf("a numeric tag opens %q, want %q", got, labelled.Name)
	}
	if got := name("/api/catalogue/items/" + numeric + "?by=id"); got != first.Name {
		t.Errorf("?by=id opens %q, want %q", got, first.Name)
	}
	if got := name("/api/catalogue/items/tag?tag=lab%2F7"); got != withSlash.Name {
		t.Errorf("?tag= with a slash opens %q", got)
	}
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", first.ID), admin, map[string]interface{}{"asset_tag": "MECH/2"}); code != 400 {
		t.Errorf("a new tag with /: got %d, want 400", code)
	}
}

// I8: a retired tag keeps opening its item and is never handed out again.
func TestDBRetiredTagsStayWithTheirItem(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	lt.createItem(admin, map[string]interface{}{"name": "A"})
	b := lt.createItem(admin, map[string]interface{}{"name": "B"}) // RRC-0002
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", b.ID), admin, map[string]interface{}{"asset_tag": "MECH-1"}); code != 200 {
		t.Fatalf("retag: %d %v", code, out)
	}
	c := lt.createItem(admin, map[string]interface{}{"name": "C"})
	if *c.AssetTag != "RRC-0003" {
		t.Errorf("the next tag after a retag: %s, want RRC-0003", *c.AssetTag)
	}
	if code, out := lt.do("GET", "/api/catalogue/items/RRC-0002", "", nil); code != 200 || out["item"].(map[string]interface{})["name"] != "B" {
		t.Errorf("B's old label: %d %v", code, out)
	}
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", c.ID), admin, map[string]interface{}{"asset_tag": "RRC-0002"}); code != 400 {
		t.Errorf("giving B's old tag to C: got %d, want 400", code)
	}
	// B can take its old tag back.
	if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", b.ID), admin, map[string]interface{}{"asset_tag": "RRC-0002"}); code != 200 {
		t.Errorf("B taking its old tag back: %d %v", code, out)
	}
}

// X1, I8, I13: merging refuses mixed kinds, adds up stock, carries the
// training rule, the condition, documents, maintenance, the photo and the
// tag; a CSV row with the merged name doesn't undo it.
func TestDBMergeCarriesEverything(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	solder := lt.training("Soldering", 0)

	boltsA := lt.createItem(admin, map[string]interface{}{"name": "M3 bolts", "kind": "consumable", "unit": "pcs", "stock_level": 10})
	boltsB := lt.createItem(admin, map[string]interface{}{"name": "M3 screws", "kind": "consumable", "unit": "pcs", "stock_level": 5})
	drill := lt.createItem(admin, map[string]interface{}{"name": "Drill"})
	if code, _ := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", drill.ID), admin, map[string]interface{}{"into_id": boltsA.ID}); code != 400 {
		t.Errorf("merging equipment into a consumable: got %d, want 400", code)
	}
	if code, out := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", boltsB.ID), admin, map[string]interface{}{"into_id": boltsA.ID}); code != 200 {
		t.Fatalf("merge consumables: %d %v", code, out)
	}
	if got := lt.item(boltsA.ID); got.StockLevel != 15 {
		t.Errorf("stock after the merge: %d, want 15", got.StockLevel)
	}
	evs := lt.events(boltsA.ID)
	if last := evs[len(evs)-1]; last.Kind != EventMerged || last.QuantityDelta != 5 {
		t.Errorf("merge event: %+v", last)
	}

	station := lt.createItem(admin, map[string]interface{}{"name": "Hot air station"})
	dup := lt.createItem(admin, map[string]interface{}{"name": "Hot air station (blue)", "status": "needs_repair"})
	lt.db.Model(&Item{}).Where("id = ?", dup.ID).Updates(map[string]interface{}{"requires_training_id": solder.ID, "photo_filename": "dup.jpg"})
	lt.db.Create(&ItemDocument{ItemID: dup.ID, Kind: DocLink, Title: "Manual", URL: "https://example.com"})
	lt.db.Create(&MaintenanceRecord{ItemID: &dup.ID, DoneOn: time.Now(), Kind: "repair"})
	lt.db.Create(&MaintenanceSchedule{ItemID: &dup.ID, Task: "Clean", Kind: "service", IntervalValue: 1, IntervalUnit: IntervalMonths, NextDueOn: time.Now()})
	if code, out := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", dup.ID), admin, map[string]interface{}{"into_id": station.ID}); code != 200 {
		t.Fatalf("merge: %d %v", code, out)
	}
	got := lt.item(station.ID)
	if got.RequiresTrainingID == nil || *got.RequiresTrainingID != solder.ID || got.Status != ItemNeedsRepair || got.PhotoFilename != "dup.jpg" {
		t.Errorf("survivor after the merge: %+v", got)
	}
	var docs, records, schedules int64
	lt.db.Model(&ItemDocument{}).Where("item_id = ?", station.ID).Count(&docs)
	lt.db.Model(&MaintenanceRecord{}).Where("item_id = ?", station.ID).Count(&records)
	lt.db.Model(&MaintenanceSchedule{}).Where("item_id = ?", station.ID).Count(&schedules)
	if docs != 1 || records != 1 || schedules != 1 {
		t.Errorf("moved: %d documents, %d maintenance records, %d schedules; want 1 each", docs, records, schedules)
	}
	if code, out := lt.do("GET", "/api/catalogue/items/"+*dup.AssetTag, "", nil); code != 200 || out["item"].(map[string]interface{})["name"] != "Hot air station" {
		t.Errorf("the merged item's label: %d %v", code, out)
	}

	// I13: a CSV row with the merged name updates the survivor but keeps
	// its name and the alias.
	code, out := lt.csvImport(admin, "name,category\nHot air station (blue),Tools\n", true)
	if code != 200 || out["applied"] != true {
		t.Fatalf("import: %d %v", code, out)
	}
	if got := lt.item(station.ID); got.Name != "Hot air station" || got.Category != "Tools" {
		t.Errorf("survivor after the CSV row: %+v", got)
	}
	var aliases int64
	lt.db.Model(&ItemAlias{}).Where("name_key = ?", itemKey("Hot air station (blue)")).Count(&aliases)
	if aliases != 1 {
		t.Errorf("the merged name's alias is gone")
	}
}

// I9, I10, I14, I15.
func TestDBLocationsRetireAndFree(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	_, student := lt.user("asha", "Student")

	// I9: no deleting a location while a stock-take of it is open.
	shelf := createLocationPath(t, lt, admin, "Main Lab", "Shelf Z")
	take := StockTake{LocationID: shelf, Status: StockTakeOpen}
	lt.db.Create(&take)
	if code, out := lt.do("DELETE", fmt.Sprintf("/api/catalogue/locations/%d", shelf), admin, nil); code != 400 || !strings.Contains(errText(out), "stock-take") {
		t.Errorf("delete during a stock-take: %d %v", code, out)
	}
	lt.db.Model(&take).Update("status", StockTakeCancelled)
	if code, out := lt.do("DELETE", fmt.Sprintf("/api/catalogue/locations/%d", shelf), admin, nil); code != 200 {
		t.Errorf("delete after the stock-take: %d %v", code, out)
	}

	// I14: two moves at once can't make a loop.
	a := createLocationPath(t, lt, admin, "Room A")
	b := createLocationPath(t, lt, admin, "Room B")
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, pair := range [][2]uint{{a, b}, {b, a}} {
		wg.Add(1)
		go func(i int, self, parent uint) {
			defer wg.Done()
			codes[i], _ = lt.do("PUT", fmt.Sprintf("/api/catalogue/locations/%d", self), admin, map[string]interface{}{"name": fmt.Sprintf("Room %d", self), "kind": "room", "parent_id": parent})
		}(i, pair[0], pair[1])
	}
	wg.Wait()
	if codes[0] == 200 && codes[1] == 200 {
		t.Errorf("both moves went through: a loop")
	}

	// I15: free counts subtract requests as well as loans.
	it := lt.createItem(admin, map[string]interface{}{"name": "Multimeter", "total_quantity": 3})
	lt.db.Create(&Loan{ItemID: &it.ID, ItemName: it.Name, BorrowerName: "x", QuantityBorrowed: 1, Status: LoanActive, ExpectedReturnDate: "2099-01-01"})
	lt.db.Create(&Loan{ItemID: &it.ID, ItemName: it.Name, BorrowerName: "y", QuantityBorrowed: 1, Status: LoanPending, ExpectedReturnDate: "2099-01-01"})
	_, detail := lt.do("GET", fmt.Sprintf("/api/catalogue/items/%d", it.ID), "", nil)
	if detail["free"] != float64(1) || detail["item"].(map[string]interface{})["free"] != float64(1) {
		t.Errorf("free: %v / %v, want 1", detail["free"], detail["item"].(map[string]interface{})["free"])
	}

	// I10: retiring through the edit form or CSV waits for the item too.
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", it.ID), admin, map[string]interface{}{"status": "retired"}); code != 400 {
		t.Errorf("PUT status=retired while out: got %d, want 400", code)
	}
	code, out := lt.csvImport(admin, "asset_tag,status\n"+*it.AssetTag+",retired\n", true)
	if code == 200 && out["applied"] == true {
		t.Errorf("CSV status=retired while out was applied: %v", out)
	}
	_ = student
}

// A CSV import that leaves a consumable low raises the stock alert, as the
// item form does, and deleting an item takes its maintenance schedules too.
func TestDBImportAlertsAndDeleteTidiesUp(t *testing.T) {
	lt := newLabTest(t)
	_, admin := lt.user("meera", labAdminGroup)
	alerts := func(name string) int64 {
		var n int64
		lt.db.Model(&StockAlert{}).Joins("JOIN items ON items.id = stock_alerts.item_id").Where("items.name = ?", name).Count(&n)
		return n
	}
	code, out := lt.csvImport(admin, "name,kind,unit,stock_level,reorder_level\nM3 screws,consumable,pcs,5,10\nZip ties,consumable,pcs,50,10\n", true)
	if code != 200 || out["applied"] != true {
		t.Fatalf("import: %d %v", code, out)
	}
	if alerts("M3 screws") != 1 || alerts("Zip ties") != 0 {
		t.Errorf("alerts after creating: screws %d, ties %d", alerts("M3 screws"), alerts("Zip ties"))
	}
	if code, out := lt.csvImport(admin, "name,reorder_level\nZip ties,60\n", true); code != 200 || out["applied"] != true {
		t.Fatalf("import update: %d %v", code, out)
	}
	if alerts("Zip ties") != 1 {
		t.Error("raising the reorder level by CSV raised no alert")
	}

	it := lt.rawItem("Lathe")
	lt.db.Create(&MaintenanceSchedule{ItemID: &it.ID, Task: "Oil the ways", Kind: "service", IntervalValue: 1, IntervalUnit: "months", NextDueOn: time.Now()})
	if code, out := lt.do("DELETE", fmt.Sprintf("/api/admin/items/%d", it.ID), admin, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	var left int64
	lt.db.Model(&MaintenanceSchedule{}).Where("item_id = ?", it.ID).Count(&left)
	if left != 0 {
		t.Errorf("%d maintenance schedules left on a deleted item", left)
	}
}
