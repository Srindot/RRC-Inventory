package main

// Database tests for maintenance.go and training.go, through the real
// routes. Like loans_db_test.go they need TEST_DATABASE_URL.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (lt *labTest) training(name string, months int) Training {
	lt.t.Helper()
	tr := Training{Name: name, ValidityMonths: months}
	if err := lt.db.Create(&tr).Error; err != nil {
		lt.t.Fatal(err)
	}
	return tr
}

func (lt *labTest) trained(userID uint, tr Training, completed time.Time) TrainingRecord {
	lt.t.Helper()
	r := TrainingRecord{UserID: userID, TrainingID: tr.ID, CompletedOn: completed, ExpiresAt: trainingExpiry(tr, completed)}
	if err := lt.db.Create(&r).Error; err != nil {
		lt.t.Fatal(err)
	}
	return r
}

func errText(body map[string]interface{}) string {
	s, _ := body["error"].(string)
	return s
}

func TestDBStatusChangeIsLoggedAndGuarded(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("meera", labAdminGroup)
	_, student := lt.user("asha", "Student")
	item := Item{Name: "UR5 gripper", NameKey: itemKey("UR5 gripper"), Issue: "Jaw slips", IssueReportedBy: "asha"}
	lt.db.Create(&item)
	path := fmt.Sprintf("/api/maintenance/items/%d/status", item.ID)

	if code, _ := lt.do("POST", path, student, map[string]interface{}{"status": ItemNeedsRepair, "reason": "x"}); code != http.StatusForbidden {
		t.Fatalf("a student changing status: got %d, want 403", code)
	}
	if code, _ := lt.do("POST", path, staff, map[string]interface{}{"status": ItemOutOfService}); code != 400 {
		t.Fatalf("no reason: got %d, want 400", code)
	}
	if code, body := lt.do("POST", path, staff, map[string]interface{}{"status": ItemNeedsRepair, "from_issue": true}); code != 200 {
		t.Fatalf("from the reported issue: %d %v", code, body)
	}
	lt.db.First(&item, item.ID)
	if item.Status != ItemNeedsRepair {
		t.Fatalf("status %s", item.Status)
	}
	evs := lt.events(item.ID)
	last := evs[len(evs)-1]
	if last.Kind != EventStatusChanged || !strings.Contains(last.Detail, "Jaw slips") || !strings.Contains(last.Detail, "Needs repair") {
		t.Fatalf("status event: %+v", last)
	}

	// A repair puts it back to working and clears the problem.
	code, body := lt.do("POST", "/api/maintenance/records", staff, map[string]interface{}{
		"item_id": item.ID, "kind": MaintRepair, "notes": "New jaw pads", "cost_paise": 45000, "set_working": true})
	if code != 200 {
		t.Fatalf("repair record: %d %v", code, body)
	}
	lt.db.First(&item, item.ID)
	if item.Status != ItemWorking || item.Issue != "" {
		t.Fatalf("after the repair: status %s, issue %q", item.Status, item.Issue)
	}
	kinds := eventKinds(lt.events(item.ID))
	want := []string{EventStatusChanged, EventRepaired, EventStatusChanged, EventIssueCleared}
	if got := kinds[len(kinds)-4:]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("history: got %v, want ...%v", kinds, want)
	}
}

func TestDBScheduleMovesOnAndRemindsOnce(t *testing.T) {
	lt := newLabTest(t)
	custodian, _ := lt.user("ravi", "Student")
	staffUser, staff := lt.user("meera", labAdminGroup)
	cid := custodian.ID
	item := Item{Name: "Force sensor", NameKey: itemKey("Force sensor"), CustodianID: &cid}
	lt.db.Create(&item)

	code, body := lt.do("POST", "/api/maintenance/schedules", staff, map[string]interface{}{
		"item_id": item.ID, "task": "Calibrate", "kind": MaintCalibration, "interval_value": 6, "interval_unit": IntervalMonths,
		"next_due_on": time.Now().AddDate(0, 0, -1).Format("2006-01-02")})
	if code != 200 {
		t.Fatalf("schedule: %d %v", code, body)
	}
	var s MaintenanceSchedule
	lt.db.First(&s)

	now := time.Now()
	sendMaintenanceReminders(lt.db, now, nil)
	sendMaintenanceReminders(lt.db, now.Add(time.Hour), nil)
	if n := lt.notes(custodian.ID); len(n) != 1 || !strings.Contains(n[0], "Calibrate") {
		t.Fatalf("custodian notices after two runs: %v", n)
	}
	if n := lt.notes(staffUser.ID); len(n) != 0 {
		t.Fatalf("staff told although there is a custodian: %v", n)
	}
	sendMaintenanceReminders(lt.db, now.Add(8*24*time.Hour), nil)
	if n := lt.notes(custodian.ID); len(n) != 2 || !strings.Contains(n[1], "overdue") {
		t.Fatalf("weekly overdue notice: %v", n)
	}

	// Doing it moves the due date on by the interval and resets the notices.
	if code, body := lt.do("POST", "/api/maintenance/records", staff, map[string]interface{}{
		"item_id": item.ID, "schedule_id": s.ID, "kind": MaintCalibration}); code != 200 {
		t.Fatalf("record: %d %v", code, body)
	}
	lt.db.First(&s, s.ID)
	today, _ := parseDayOrToday("")
	if !s.NextDueOn.Equal(today.AddDate(0, 6, 0)) || s.NotifiedAt != nil {
		t.Fatalf("after doing it: next due %s, notified %v", s.NextDueOn, s.NotifiedAt)
	}
	if code, body := lt.do("GET", "/api/maintenance/overview", staff, nil); code != 200 || body["schedules"] == nil {
		t.Fatalf("overview: %d %v", code, body)
	}

	// Printer schedules (no custodian) go to the maintenance staff.
	if code, body := lt.do("POST", "/api/maintenance/schedules", staff, map[string]interface{}{
		"printer_id": "p1s-1", "task": "Clean the nozzle", "kind": MaintService, "interval_value": 2, "interval_unit": IntervalWeeks,
		"next_due_on": time.Now().Format("2006-01-02")}); code != 200 {
		t.Fatalf("printer schedule: %d %v", code, body)
	}
	sendMaintenanceReminders(lt.db, time.Now(), nil)
	if n := lt.notes(staffUser.ID); len(n) != 1 || !strings.Contains(n[0], "Clean the nozzle") {
		t.Fatalf("printer notice to staff: %v", n)
	}
}

func TestDBBookingNeedsTraining(t *testing.T) {
	lt := newLabTest(t)
	safety := lt.training("Robot safety", 12)
	robot := Resource{Slug: "ur5", Name: "UR5", Lab: LabMech, Active: true, RequiredTrainingID: &safety.ID}
	lt.db.Create(&robot)
	asha, student := lt.user("asha", "Student")
	_, staff := lt.user("meera", labAdminGroup)
	start := time.Now().Add(48 * time.Hour).Truncate(time.Hour)
	book := func(token string, offset int) (int, map[string]interface{}) {
		s := start.Add(time.Duration(offset) * time.Hour)
		return lt.do("POST", "/api/bookings", token, map[string]interface{}{"resource": "ur5",
			"start_time": s.Format(time.RFC3339), "end_time": s.Add(time.Hour).Format(time.RFC3339)})
	}

	code, body := book(student, 0)
	if code != http.StatusForbidden || errText(body) != "You need the 'Robot safety' training to book this. Ask a staff member." {
		t.Fatalf("untrained: %d %v", code, body)
	}
	// Expired training is refused, and says so.
	lt.trained(asha.ID, safety, time.Now().AddDate(-2, 0, 0))
	if code, body := book(student, 0); code != http.StatusForbidden || !strings.Contains(errText(body), "expired") {
		t.Fatalf("expired: %d %v", code, body)
	}
	rec := lt.trained(asha.ID, safety, time.Now().AddDate(0, -1, 0))
	if code, body := book(student, 0); code != 200 {
		t.Fatalf("trained: %d %v", code, body)
	}
	// Revoking takes it away again.
	if code, body := lt.do("POST", fmt.Sprintf("/api/training/records/%d/revoke", rec.ID), staff, map[string]string{"reason": "Unsafe"}); code != 200 {
		t.Fatalf("revoke: %d %v", code, body)
	}
	if code, _ := book(student, 2); code != http.StatusForbidden {
		t.Fatalf("after revoking: got %d, want 403", code)
	}
	// Staff who manage bookings are not gated.
	if code, body := book(staff, 4); code != 200 {
		t.Fatalf("staff bypass: %d %v", code, body)
	}
}

func TestDBBorrowNeedsTraining(t *testing.T) {
	lt := newLabTest(t)
	solder := lt.training("Soldering", 0)
	item := Item{Name: "Hot air station", NameKey: itemKey("Hot air station"), RequiresTrainingID: &solder.ID}
	lt.db.Create(&item)
	asha, student := lt.user("asha", "Student")
	_, staff := lt.user("meera", labAdminGroup)

	if code, body := lt.do("POST", "/api/borrow", student, lt.borrowForm("Hot air station", 1)); code != http.StatusForbidden ||
		!strings.Contains(errText(body), "'Soldering'") {
		t.Fatalf("untrained borrow: %d %v", code, body)
	}
	anon := lt.borrowForm("Hot air station", 1)
	anon["borrower_name"], anon["borrower_phone"] = "Ravi", "9123456780"
	if code, body := lt.do("POST", "/api/borrow", "", anon); code != http.StatusForbidden || !strings.Contains(errText(body), "Log in") {
		t.Fatalf("anonymous borrow: %d %v", code, body)
	}
	if code, body := lt.do("POST", "/api/borrow", staff, lt.borrowForm("Hot air station", 1)); code != 200 {
		t.Fatalf("inventory manager bypass: %d %v", code, body)
	}
	lt.trained(asha.ID, solder, time.Now().AddDate(-5, 0, 0)) // never expires
	if code, body := lt.do("POST", "/api/borrow", student, lt.borrowForm("Hot air station", 1)); code != 200 {
		t.Fatalf("trained borrow: %d %v", code, body)
	}
	if err := checkTrainingFor(lt.db, asha.ID, solder.ID); err != nil {
		t.Fatalf("checkTrainingFor: %v", err)
	}

	// Setting the requirement through the API logs it on the item.
	plain := Item{Name: "Multimeter", NameKey: itemKey("Multimeter")}
	lt.db.Create(&plain)
	path := fmt.Sprintf("/api/training/requirements/items/%d", plain.ID)
	if code, _ := lt.do("PUT", path, student, map[string]interface{}{"training_id": solder.ID}); code != http.StatusForbidden {
		t.Fatalf("student setting a requirement: got %d", code)
	}
	if code, body := lt.do("PUT", path, staff, map[string]interface{}{"training_id": solder.ID}); code != 200 {
		t.Fatalf("set requirement: %d %v", code, body)
	}
	lt.db.First(&plain, plain.ID)
	evs := lt.events(plain.ID)
	if plain.RequiresTrainingID == nil || len(evs) == 0 || !strings.Contains(evs[len(evs)-1].Detail, "Soldering") {
		t.Fatalf("requirement not set or logged: %+v %+v", plain, evs)
	}
}

func TestDBPrintingNeedsTraining(t *testing.T) {
	lt := newLabTest(t)
	lt.router = newRouter(lt.db, &PrinterManager{byID: map[string]*printer{}}, lt.sessions, newLoginLimiter())
	printing := lt.training("3D printing", 12)
	asha, student := lt.user("asha", "Student")
	_, staff := lt.user("meera", labAdminGroup)
	upload := "/api/printers/p1s-1/files"

	// No requirement: the upload gets past the gate (and fails later on the
	// missing file, which is fine here).
	if code, body := lt.do("POST", upload, student, form{}); code == http.StatusForbidden {
		t.Fatalf("no requirement set: %d %v", code, body)
	}
	if code, _ := lt.do("PUT", "/api/training/requirements/printing", student, map[string]interface{}{"training_id": printing.ID}); code != http.StatusForbidden {
		t.Fatalf("student changing the setting: got %d", code)
	}
	if code, body := lt.do("PUT", "/api/training/requirements/printing", staff, map[string]interface{}{"training_id": printing.ID}); code != 200 {
		t.Fatalf("setting: %d %v", code, body)
	}
	if code, body := lt.do("POST", upload, student, form{}); code != http.StatusForbidden || !strings.Contains(errText(body), "'3D printing'") {
		t.Fatalf("untrained upload: %d %v", code, body)
	}
	if code, body := lt.do("POST", upload, "", form{}); code != http.StatusForbidden || !strings.Contains(errText(body), "Log in") {
		t.Fatalf("anonymous upload: %d %v", code, body)
	}
	if code, body := lt.do("POST", "/api/admin/printers/p1s-1/print", staff, map[string]interface{}{}); code == http.StatusForbidden {
		t.Fatalf("printer manager start: %d %v", code, body)
	}
	if code, _ := lt.do("POST", "/api/admin/printers/p1s-1/print", student, map[string]interface{}{}); code != http.StatusForbidden {
		t.Fatalf("student start: got %d", code)
	}
	lt.trained(asha.ID, printing, time.Now())
	if code, body := lt.do("POST", upload, student, form{}); code == http.StatusForbidden {
		t.Fatalf("trained upload: %d %v", code, body)
	}
	// Clearing the setting lifts it.
	lt.do("PUT", "/api/training/requirements/printing", staff, map[string]interface{}{"training_id": nil})
	if id, err := printTrainingID(lt.db); err != nil || id != nil {
		t.Fatalf("cleared setting: %v %v", id, err)
	}
}

func TestDBTrainingRecordsAndReminders(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("meera", labAdminGroup)
	asha, student := lt.user("asha", "Student")
	bilal, _ := lt.user("bilal", "Student")

	code, body := lt.do("POST", "/api/trainings", staff, map[string]interface{}{"name": "Laser cutter", "validity_months": 12})
	if code != 200 {
		t.Fatalf("add training: %d %v", code, body)
	}
	if code, _ := lt.do("POST", "/api/trainings", student, map[string]interface{}{"name": "X"}); code != http.StatusForbidden {
		t.Fatalf("student adding a training: %d", code)
	}
	var laser Training
	lt.db.First(&laser)
	completed := time.Now().AddDate(-1, 0, 7).Format("2006-01-02") // expires in about a week
	code, body = lt.do("POST", "/api/training/records", staff, map[string]interface{}{
		"training_id": laser.ID, "user_ids": []uint{asha.ID, bilal.ID}, "completed_on": completed})
	if code != 200 {
		t.Fatalf("record for two: %d %v", code, body)
	}
	var n int64
	lt.db.Model(&TrainingRecord{}).Count(&n)
	if n != 2 {
		t.Fatalf("records: %d", n)
	}
	before := len(lt.notes(asha.ID))
	sendTrainingReminders(lt.db, time.Now())
	sendTrainingReminders(lt.db, time.Now().Add(time.Hour))
	after := lt.notes(asha.ID)
	if len(after) != before+1 || !strings.Contains(after[len(after)-1], "expires on") {
		t.Fatalf("expiry reminder once: %v", after)
	}

	code, body = lt.do("GET", "/api/training/mine", student, nil)
	if code != 200 {
		t.Fatalf("mine: %d %v", code, body)
	}
	list := body["trainings"].([]interface{})
	if len(list) != 1 || list[0].(map[string]interface{})["status"] != TrainingExpiring {
		t.Fatalf("mine: %v", list)
	}
	if code, _ := lt.do("GET", "/api/training/records", student, nil); code != http.StatusForbidden {
		t.Fatalf("student listing records: %d", code)
	}
	if code, _ := lt.do("GET", "/api/training/export.csv", staff, nil); code != 200 {
		t.Fatalf("csv: %d", code)
	}
	if code, body := lt.do("DELETE", fmt.Sprintf("/api/trainings/%d", laser.ID), staff, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, body)
	}
}
