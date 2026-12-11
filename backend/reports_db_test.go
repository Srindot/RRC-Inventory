package main

import (
	"strings"
	"testing"
	"time"
)

func TestDBReports(t *testing.T) {
	lt := newLabTest(t)
	if err := lt.db.AutoMigrate(&PaperJob{}, &PresenceSession{}, &PurchaseRequest{}); err != nil {
		t.Fatal(err)
	}
	_, student := lt.user("Stu", "Student")
	admin, adminTok := lt.user("Ada", "Lab Admin")

	if code, _ := lt.do("GET", "/api/reports", "", nil); code != 401 {
		t.Fatalf("logged out: %d", code)
	}
	if code, _ := lt.do("GET", "/api/reports", student, nil); code != 403 {
		t.Fatalf("student: %d", code)
	}

	now := time.Now()
	past := now.AddDate(0, 0, -400)
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	// Loans: two active (one overdue), one returned, one old (outside range).
	ret := now
	for _, l := range []Loan{
		{ItemName: "Oscilloscope", LabLocation: "Main Lab", Status: LoanActive, ExpectedReturnDate: yesterday},
		{ItemName: "Oscilloscope", LabLocation: "Main Lab", Status: LoanActive, ExpectedReturnDate: now.AddDate(0, 0, 5).Format("2006-01-02")},
		{ItemName: "=Drill", LabLocation: "Mech Lab", Status: LoanReturned, ReturnedAt: &ret},
	} {
		lt.db.Create(&l)
	}
	old := Loan{ItemName: "Old", LabLocation: "Main Lab", Status: LoanReturned}
	lt.db.Create(&old)
	lt.db.Model(&old).Update("created_at", past)

	// Bookings: 2 h and 3 h, one a no-show.
	res := lt.mechRobot("ur5", false)
	start := now.Add(-48 * time.Hour)
	lt.db.Create(&Booking{ResourceID: res.ID, BookedBy: "x", StartTime: start, EndTime: start.Add(2 * time.Hour), Status: BookingApproved})
	lt.db.Create(&Booking{ResourceID: res.ID, BookedBy: "y", StartTime: start.Add(5 * time.Hour), EndTime: start.Add(8 * time.Hour), Status: BookingApproved, NoShow: true})

	// Paper: 3 + 4 sheets from Stu, 10 from Ada.
	for _, j := range []PaperJob{{UserID: 1, UserName: "Stu", Sheets: 3}, {UserID: 1, UserName: "Stu", Sheets: 4}, {UserID: admin.ID, UserName: "Ada", Sheets: 10}} {
		lt.db.Create(&j)
	}

	// Consumables: 7 taken in total, and one item below its reorder level.
	c := lt.consumable("Solder", 1, 5, nil)
	lt.db.Create(&ItemEvent{ItemID: c.ID, Kind: EventTaken, QuantityDelta: -3})
	lt.db.Create(&ItemEvent{ItemID: c.ID, Kind: EventTaken, QuantityDelta: -4})

	// Presence: one 2 h session, after hours.
	out2 := now.Add(-time.Hour)
	lt.db.Create(&PresenceSession{UserID: 1, UserName: "Stu", Lab: "mocap", SignedInAt: now.Add(-3 * time.Hour), SignedOutAt: &out2, AfterHours: true})

	code, out := lt.do("GET", "/api/reports", adminTok, nil)
	if code != 200 {
		t.Fatalf("admin: %d", code)
	}
	num := func(m map[string]interface{}, path ...string) float64 {
		var cur interface{} = m
		for _, p := range path {
			cur = cur.(map[string]interface{})[p]
		}
		return cur.(float64)
	}
	checks := []struct {
		path []string
		want float64
	}{
		{[]string{"loans", "started"}, 3}, {[]string{"loans", "returned"}, 1},
		{[]string{"loans", "out_now"}, 2}, {[]string{"loans", "overdue_now"}, 1},
		{[]string{"bookings", "hours"}, 5}, {[]string{"bookings", "no_shows"}, 1},
		{[]string{"paper", "jobs"}, 3}, {[]string{"paper", "sheets"}, 17},
		{[]string{"consumables", "low_now"}, 1}, {[]string{"consumables", "taken_total"}, 7},
		{[]string{"presence", "sessions"}, 1}, {[]string{"presence", "person_hours"}, 2}, {[]string{"presence", "after_hours"}, 1},
	}
	for _, ch := range checks {
		if got := num(out, ch.path...); got != ch.want {
			t.Errorf("%v = %v, want %v", ch.path, got, ch.want)
		}
	}
	top := out["paper"].(map[string]interface{})["top_users"].([]interface{})
	if len(top) != 2 || top[0].(map[string]interface{})["name"] != "Ada" {
		t.Errorf("top paper users: %v", top)
	}

	// A wide range includes the old loan.
	_, wide := lt.do("GET", "/api/reports?from="+past.Format("2006-01-02")+"&to="+now.Format("2006-01-02"), adminTok, nil)
	if got := num(wide, "loans", "started"); got != 4 {
		t.Errorf("wide loans started = %v", got)
	}
	if code, _ := lt.do("GET", "/api/reports?from=nope", adminTok, nil); code != 400 {
		t.Errorf("bad date: %d", code)
	}

	// CSV
	code, body, _ := lt.send("GET", "/api/reports.csv?section=loans", adminTok, "", nil)
	if code != 200 || !strings.Contains(string(body), "Oscilloscope") {
		t.Fatalf("csv: %d %s", code, body)
	}
	if !strings.Contains(string(body), "'=Drill") || strings.Contains(string(body), ",=Drill") {
		t.Errorf("formula not neutralised: %s", body)
	}
	if code, _, _ := lt.send("GET", "/api/reports.csv?section=bogus", adminTok, "", nil); code != 400 {
		t.Errorf("bogus section: %d", code)
	}
	if code, _, _ := lt.send("GET", "/api/reports.csv?section=loans", student, "", nil); code != 403 {
		t.Errorf("student csv: %d", code)
	}
}
