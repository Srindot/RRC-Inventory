package main

// Database-backed tests of the lab workflows, run through the real routes.
// They need a scratch Postgres database, which they wipe:
//
//	TEST_DATABASE_URL=postgresql://... go test -run TestDB

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// form is a multipart form body, as the borrow page sends; any other body is
// sent as JSON.
type form map[string]string

type labTest struct {
	t        *testing.T
	db       *gorm.DB
	router   *gin.Engine
	sessions *sessionStore
	groups   map[string]uint
}

// newLabTest gives each test an empty database with the app's schema.
func newLabTest(t *testing.T) *labTest {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	// Each test gets its own pool; close it afterwards, or the suite runs
	// Postgres out of connections ("too many clients") part way through.
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(20)
		t.Cleanup(func() { sqlDB.Close() })
	}
	if err := db.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&Item{}, &Loan{}, &Admin{}, &Booking{}, &PrinterCredential{}, &PrintJob{}, &PrintUpload{},
		&User{}, &Group{}, &GroupPermission{}, &UserPermission{}, &Session{},
		&Resource{}, &Notification{}, &Thread{}, &ThreadMember{}, &ThreadResource{}, &PermRollout{}, &Location{}, &ItemEvent{}, &RobotSession{}, &RobotQueueEntry{}); err != nil {
		t.Fatal(err)
	}
	if err := migrateMaintenanceAndTraining(db); err != nil {
		t.Fatal(err)
	}
	if err := setupInventory(db); err != nil {
		t.Fatal(err)
	}
	if err := setupResources(db); err != nil {
		t.Fatal(err)
	}
	if err := setupStock(db); err != nil {
		t.Fatal(err)
	}
	if err := setupCatalogue(db); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	sessions := newSessionStore(db)
	lt := &labTest{t: t, db: db, sessions: sessions, groups: map[string]uint{},
		router: newRouter(db, nil, sessions, newLoginLimiter())}
	for _, g := range defaultGroups {
		group := Group{Name: g.Name}
		db.Create(&group)
		for _, p := range g.Perms {
			db.Create(&GroupPermission{GroupID: group.ID, Perm: p})
		}
		lt.groups[g.Name] = group.ID
	}
	return lt
}

// user creates an active account in group and returns it with a session token.
func (lt *labTest) user(name, group string) (User, string) {
	lt.t.Helper()
	u := User{Name: name, Email: name + "@lab", Phone: fmt.Sprintf("98765%05d", len(name)*7919%100000), GroupID: lt.groups[group], Status: UserActive}
	if err := lt.db.Create(&u).Error; err != nil {
		lt.t.Fatal(err)
	}
	token, err := lt.sessions.create(u.ID)
	if err != nil {
		lt.t.Fatal(err)
	}
	return u, token
}

func (lt *labTest) do(method, path, token string, body interface{}) (int, map[string]interface{}) {
	lt.t.Helper()
	var reader *bytes.Reader
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case form:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for k, v := range b {
			w.WriteField(k, v)
		}
		w.Close()
		reader = bytes.NewReader(buf.Bytes())
		contentType = w.FormDataContentType()
	default:
		raw, _ := json.Marshal(b)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, req)
	out := map[string]interface{}{}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (lt *labTest) borrowForm(name string, qty int) form {
	return form{
		"item_name": name, "lab_location": "Main Lab", "quantity_borrowed": fmt.Sprint(qty),
		"expected_return_date": time.Now().AddDate(0, 0, 3).Format("2006-01-02"), "accept": "true",
	}
}

func (lt *labTest) notes(userID uint) []string {
	var notes []Notification
	lt.db.Where("user_id = ?", userID).Order("id").Find(&notes)
	out := []string{}
	for _, n := range notes {
		out = append(out, n.Text)
	}
	return out
}

// Borrowing works with or without an account. Without one, a name and a
// 10-digit phone are needed, the loan has no account, and it is returned with
// that phone. Items that need approval need an account.
func TestDBBorrowWithAndWithoutAnAccount(t *testing.T) {
	lt := newLabTest(t)
	if code, _ := lt.do("POST", "/api/borrow", "", lt.borrowForm("Drill", 1)); code != http.StatusBadRequest {
		t.Fatalf("borrowing without an account and without name/phone: got %d, want 400", code)
	}
	lt.db.Create(&Item{Name: "Soldering iron", NameKey: itemKey("Soldering iron")})
	lt.db.Create(&Item{Name: "Drill", NameKey: itemKey("Drill")})
	anon := lt.borrowForm("Soldering iron", 1)
	anon["borrower_name"], anon["borrower_phone"] = "Ravi", "9123456780"
	if code, body := lt.do("POST", "/api/borrow", "", anon); code != 200 {
		t.Fatalf("borrowing without an account: got %d %v", code, body)
	}
	var anonLoan Loan
	lt.db.Where("borrower_name = ?", "Ravi").First(&anonLoan)
	if anonLoan.UserID != nil || anonLoan.BorrowerPhone != "9123456780" {
		t.Fatalf("anonymous loan: %+v", anonLoan)
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/return/%d", anonLoan.ID), "", map[string]string{"phone": "91234 56780"}); code != 200 {
		t.Fatalf("returning an anonymous loan by phone: got %d %v", code, body)
	}
	lt.db.Create(&Item{Name: "Lidar", NameKey: itemKey("Lidar"), NeedsApproval: true})
	approval := lt.borrowForm("Lidar", 1)
	approval["borrower_name"], approval["borrower_phone"] = "Ravi", "9123456780"
	if code, _ := lt.do("POST", "/api/borrow", "", approval); code != http.StatusForbidden {
		t.Fatalf("an approval item without an account: got %d, want 403", code)
	}

	_, token := lt.user("asha", "Student")
	if code, body := lt.do("POST", "/api/borrow", token, lt.borrowForm("Drill", 1)); code != 200 {
		t.Fatalf("borrowing with an account: got %d %v", code, body)
	}
	var loan Loan
	lt.db.Where("borrower_name = ?", "asha").First(&loan)
	if loan.UserID == nil || loan.BorrowerName != "asha" {
		t.Fatalf("loan not on the account: %+v", loan)
	}

	// Loans from before accounts can still be returned with their phone.
	legacy := Loan{ItemName: "Old scope", BorrowerName: "Ravi", BorrowerPhone: "9123456780", QuantityBorrowed: 1,
		ExpectedReturnDate: "2026-01-01", Status: LoanActive}
	lt.db.Create(&legacy)
	if code, body := lt.do("POST", fmt.Sprintf("/api/return/%d", legacy.ID), "", map[string]string{"phone": "91234 56780"}); code != 200 {
		t.Fatalf("returning a legacy loan by phone: got %d %v", code, body)
	}
}

func TestDBWithdrawnRequestIsNotReturned(t *testing.T) {
	lt := newLabTest(t)
	lt.db.Create(&Item{Name: "Lidar", NameKey: itemKey("Lidar"), NeedsApproval: true})
	_, token := lt.user("asha", "Student")
	if code, body := lt.do("POST", "/api/borrow", token, lt.borrowForm("Lidar", 1)); code != 200 {
		t.Fatalf("request: %d %v", code, body)
	}
	var loan Loan
	lt.db.First(&loan)
	if loan.Status != LoanPending {
		t.Fatalf("want a pending request, got %s", loan.Status)
	}
	code, body := lt.do("POST", fmt.Sprintf("/api/return/%d", loan.ID), token, struct{}{})
	lt.db.First(&loan, loan.ID)
	if code != 200 || loan.Status != LoanWithdrawn || loan.ReturnedAt != nil {
		t.Fatalf("withdrawing: %d %v, status %s, returned_at %v", code, body, loan.Status, loan.ReturnedAt)
	}
}

func TestDBPartialHandoverNeedsTheHolder(t *testing.T) {
	lt := newLabTest(t)
	holder, holderToken := lt.user("asha", "Student")
	taker, takerToken := lt.user("bilal", "Student")
	lt.db.Create(&Item{Name: "LiPo battery", NameKey: itemKey("LiPo battery")})
	if code, body := lt.do("POST", "/api/borrow", holderToken, lt.borrowForm("LiPo battery", 4)); code != 200 {
		t.Fatalf("borrow: %d %v", code, body)
	}
	var loan Loan
	lt.db.First(&loan)

	// Knowing the holder's phone is not enough any more: it asks them.
	code, body := lt.do("POST", fmt.Sprintf("/api/loans/%d/handover", loan.ID), takerToken,
		map[string]interface{}{"quantity": 1, "accept": true, "phone": holder.Phone})
	if code != 202 {
		t.Fatalf("hand-over request: got %d %v, want 202", code, body)
	}
	lt.db.First(&loan, loan.ID)
	if loan.Status != LoanActive || loan.QuantityBorrowed != 4 {
		t.Fatalf("loan moved before the holder confirmed: %+v", loan)
	}
	// Asking for more than they have is refused.
	if code, _ := lt.do("POST", fmt.Sprintf("/api/loans/%d/handover", loan.ID), takerToken, map[string]interface{}{"quantity": 5}); code != 400 {
		t.Fatalf("asking for 5 of 4: got %d, want 400", code)
	}

	var waiting []LoanHandover
	lt.db.Where("status = ?", HandoverPending).Find(&waiting)
	if len(waiting) != 1 {
		t.Fatalf("want 1 pending hand-over, got %d", len(waiting))
	}
	// Only the holder can confirm.
	if code, _ := lt.do("POST", fmt.Sprintf("/api/handovers/%d/confirm", waiting[0].ID), takerToken, nil); code != 403 {
		t.Fatalf("taker confirming their own request: got %d, want 403", code)
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/handovers/%d/confirm", waiting[0].ID), holderToken, nil); code != 200 {
		t.Fatalf("holder confirming: %d %v", code, body)
	}
	lt.db.First(&loan, loan.ID)
	if loan.Status != LoanActive || loan.QuantityBorrowed != 3 {
		t.Fatalf("holder should keep 3 on an open loan, got %+v", loan)
	}
	var taken Loan
	lt.db.Where("user_id = ?", taker.ID).First(&taken)
	if taken.QuantityBorrowed != 1 || taken.Status != LoanActive {
		t.Fatalf("taker should have 1, got %+v", taken)
	}
	// Confirming again does nothing.
	if code, _ := lt.do("POST", fmt.Sprintf("/api/handovers/%d/confirm", waiting[0].ID), holderToken, nil); code != 400 {
		t.Fatalf("second confirm: got %d, want 400", code)
	}

	// Handing over the rest closes the holder's loan.
	lt.do("POST", fmt.Sprintf("/api/loans/%d/handover", loan.ID), takerToken, map[string]interface{}{"accept": true})
	lt.db.Where("status = ?", HandoverPending).Find(&waiting)
	lt.do("POST", fmt.Sprintf("/api/handovers/%d/confirm", waiting[0].ID), holderToken, nil)
	lt.db.First(&loan, loan.ID)
	if loan.Status != LoanReturned {
		t.Fatalf("handing over the rest should close the loan, got %s", loan.Status)
	}
}

func TestDBMergeKeepsTheOldName(t *testing.T) {
	lt := newLabTest(t)
	_, staffToken := lt.user("maya", "Lab Admin")
	dup := Item{Name: "D435", NameKey: itemKey("D435"), LabOnly: true, TotalQuantity: 1}
	real := Item{Name: "RealSense D435i", NameKey: itemKey("RealSense D435i"), TotalQuantity: 2}
	lt.db.Create(&dup)
	lt.db.Create(&real)
	if code, body := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", dup.ID), staffToken, map[string]interface{}{"into_id": real.ID}); code != 200 {
		t.Fatalf("merge: %d %v", code, body)
	}
	lt.db.First(&real, real.ID)
	if !real.LabOnly || real.TotalQuantity != 3 {
		t.Fatalf("merged settings not carried over: %+v", real)
	}
	_, token := lt.user("asha", "Student")
	if code, body := lt.do("POST", "/api/borrow", token, lt.borrowForm("d-435", 1)); code != 200 {
		t.Fatalf("borrowing by the old name: %d %v", code, body)
	}
	var items int64
	lt.db.Model(&Item{}).Count(&items)
	var loan Loan
	lt.db.First(&loan)
	if items != 1 || loan.ItemID == nil || *loan.ItemID != real.ID {
		t.Fatalf("old name made a new item (%d items) or the loan is on %v, want %d", items, loan.ItemID, real.ID)
	}
}

// mechRobot makes a Mech Lab robot.
func (lt *labTest) mechRobot(slug string, approval bool) Resource {
	res := Resource{Slug: slug, Name: slug, Lab: LabMech, RequiresApproval: approval, Active: true}
	lt.db.Create(&res)
	return res
}

func slot(start time.Time, hours int) map[string]interface{} {
	return map[string]interface{}{"start_time": start.Format(time.RFC3339), "end_time": start.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)}
}

func TestDBBookingOverlapUnderLoad(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", false)
	start := time.Now().Add(48 * time.Hour).Truncate(time.Hour)
	tokens := []string{}
	for i := 0; i < 6; i++ {
		_, tok := lt.user(fmt.Sprintf("user%d", i), "Student")
		tokens = append(tokens, tok)
	}
	var wg sync.WaitGroup
	codes := make([]int, len(tokens))
	for i, tok := range tokens {
		wg.Add(1)
		go func(i int, tok string) {
			defer wg.Done()
			body := slot(start, 2)
			body["resource"] = res.Slug
			codes[i], _ = lt.do("POST", "/api/bookings", tok, body)
		}(i, tok)
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		} else if c != 409 {
			t.Errorf("unexpected status %d", c)
		}
	}
	if ok != 1 {
		t.Fatalf("%d of %d overlapping bookings went through, want exactly 1 (%v)", ok, len(codes), codes)
	}
}

func TestDBApprovalDeclinesOthersAndFreesTheSlot(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", true)
	_, approverToken := lt.user("maya", "Lab Admin")
	a, aToken := lt.user("asha", "Student")
	b, bToken := lt.user("bilal", "Student")
	start := time.Now().Add(48 * time.Hour).Truncate(time.Hour)
	req := slot(start, 2)
	req["resource"] = res.Slug
	lt.do("POST", "/api/bookings", aToken, req)
	lt.do("POST", "/api/bookings", bToken, req)
	var aBooking, bBooking Booking
	lt.db.Where("user_id = ?", a.ID).First(&aBooking)
	lt.db.Where("user_id = ?", b.ID).First(&bBooking)
	if aBooking.Status != BookingPending || bBooking.Status != BookingPending {
		t.Fatalf("both should be requests: %s, %s", aBooking.Status, bBooking.Status)
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/bookings/%d/approve", aBooking.ID), approverToken, nil); code != 200 {
		t.Fatalf("approve: %d %v", code, body)
	}
	lt.db.First(&bBooking, bBooking.ID)
	if bBooking.Status != BookingRejected || bBooking.DeclinedFor == nil || *bBooking.DeclinedFor != aBooking.ID {
		t.Fatalf("overlapping request should be declined for %d: %+v", aBooking.ID, bBooking)
	}
	// Cancelling the winner tells the declined requester the slot is free.
	if code, body := lt.do("POST", fmt.Sprintf("/api/bookings/%d/cancel", aBooking.ID), aToken, nil); code != 200 {
		t.Fatalf("cancel: %d %v", code, body)
	}
	notes := lt.notes(b.ID)
	if len(notes) == 0 || !bytes.Contains([]byte(notes[len(notes)-1]), []byte("free again")) {
		t.Fatalf("declined requester not told the slot is free: %v", notes)
	}
}

func TestDBAutoApprovedBookingDeclinesRequests(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", true)
	student, sToken := lt.user("asha", "Student")
	_, profToken := lt.user("prof", "Prof") // auto_approve
	start := time.Now().Add(48 * time.Hour).Truncate(time.Hour)
	req := slot(start, 2)
	req["resource"] = res.Slug
	lt.do("POST", "/api/bookings", sToken, req)
	if code, body := lt.do("POST", "/api/bookings", profToken, req); code != 200 {
		t.Fatalf("prof booking: %d %v", code, body)
	}
	var request Booking
	lt.db.Where("user_id = ?", student.ID).First(&request)
	if request.Status != BookingRejected {
		t.Fatalf("the student's overlapping request should be declined, is %s", request.Status)
	}
	if notes := lt.notes(student.ID); len(notes) == 0 {
		t.Fatal("student not told their request was declined")
	}
}

func TestDBApproveRechecksThePerson(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", true)
	_, approverToken := lt.user("maya", "Lab Admin")
	asha, aToken := lt.user("asha", "Student")
	req := slot(time.Now().Add(48*time.Hour).Truncate(time.Hour), 2)
	req["resource"] = res.Slug
	lt.do("POST", "/api/bookings", aToken, req)
	// Asha's loan goes 10 days overdue while the request waits.
	uid := asha.ID
	lt.db.Create(&Loan{UserID: &uid, ItemName: "Drill", QuantityBorrowed: 1, Status: LoanActive,
		ExpectedReturnDate: time.Now().AddDate(0, 0, -10).Format("2006-01-02")})
	var b Booking
	lt.db.Where("user_id = ?", asha.ID).First(&b)
	if code, body := lt.do("POST", fmt.Sprintf("/api/bookings/%d/approve", b.ID), approverToken, nil); code != 409 {
		t.Fatalf("approving a paused person's request: got %d %v, want 409", code, body)
	}
}

func TestDBLapsedRequestsDoNotCount(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", true)
	asha, aToken := lt.user("asha", "Student")
	thread := Thread{Name: "Grasping", LeadID: asha.ID, Active: true}
	lt.db.Create(&thread)
	lt.db.Create(&ThreadMember{ThreadID: thread.ID, UserID: asha.ID})
	lt.db.Create(&ThreadResource{ThreadID: thread.ID, ResourceID: res.ID, Status: AccessApproved, HoursPerWeek: 10})

	// A 6-hour request nobody approved, which started a minute ago.
	start := time.Now().Add(-time.Minute)
	uid, tid := asha.ID, thread.ID
	lapsedReq := Booking{ResourceID: res.ID, UserID: &uid, ThreadID: &tid, ThreadName: thread.Name, BookedBy: "asha",
		StartTime: start, EndTime: start.Add(6 * time.Hour), Status: BookingPending}
	lt.db.Create(&lapsedReq)
	if h := threadHoursInWeek(lt.db, thread.ID, res.ID, start); h != 0 {
		t.Fatalf("a lapsed request counts %.1f hours toward the allowance, want 0", h)
	}
	// The same booking approved does count.
	approved := lapsedReq
	approved.ID, approved.Status = 0, BookingApproved
	lt.db.Create(&approved)
	if h := threadHoursInWeek(lt.db, thread.ID, res.ID, start); h < 5.9 || h > 6.1 {
		t.Fatalf("an approved booking counts %.1f hours, want 6", h)
	}
	lt.db.Delete(&approved)

	// Not on the calendar, and its owner can remove it.
	var shown []PublicBooking
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/bookings?resource=ur5", nil))
	json.Unmarshal(rec.Body.Bytes(), &shown)
	for _, b := range shown {
		if b.ID == lapsedReq.ID {
			t.Fatal("lapsed request is still on the calendar")
		}
	}
	if code, body := lt.do("POST", fmt.Sprintf("/api/bookings/%d/cancel", lapsedReq.ID), aToken, nil); code != 200 {
		t.Fatalf("owner removing a lapsed request: %d %v", code, body)
	}
}

func TestDBNoShowReporterMustHaveBookedFirst(t *testing.T) {
	lt := newLabTest(t)
	res := lt.mechRobot("ur5", false)
	asha, _ := lt.user("asha", "Student")
	bilal, bToken := lt.user("bilal", "Student")
	now := time.Now()
	aid, bid := asha.ID, bilal.ID
	reported := Booking{ResourceID: res.ID, UserID: &aid, BookedBy: "asha", StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Status: BookingApproved}
	lt.db.Create(&reported)
	// Bilal books a slot later that day only after Asha's started.
	own := Booking{ResourceID: res.ID, UserID: &bid, BookedBy: "bilal", StartTime: now.Add(2 * time.Hour), EndTime: now.Add(3 * time.Hour), Status: BookingApproved}
	lt.db.Create(&own)
	if code, _ := lt.do("POST", fmt.Sprintf("/api/bookings/%d/no-show", reported.ID), bToken, nil); code != 403 {
		t.Fatalf("reporter who booked after the start: got %d, want 403", code)
	}
	// Had it been booked beforehand, the report goes through.
	lt.db.Model(&own).Update("created_at", now.Add(-2*time.Hour))
	if code, body := lt.do("POST", fmt.Sprintf("/api/bookings/%d/no-show", reported.ID), bToken, nil); code != 200 {
		t.Fatalf("reporter who booked first: %d %v", code, body)
	}
}

func TestDBNotificationsReadOnlyWhatWasShown(t *testing.T) {
	lt := newLabTest(t)
	asha, token := lt.user("asha", "Student")
	notify(lt.db, []uint{asha.ID}, "first", "/")
	notify(lt.db, []uint{asha.ID}, "second", "/")
	var notes []Notification
	lt.db.Order("id").Find(&notes)
	if code, _ := lt.do("POST", "/api/notifications/read", token, map[string]interface{}{"ids": []uint{notes[0].ID}}); code != 200 {
		t.Fatalf("mark read: %d", code)
	}
	lt.db.Order("id").Find(&notes)
	if notes[0].ReadAt == nil || notes[1].ReadAt != nil {
		t.Fatalf("only the shown notification should be read: %+v", notes)
	}
	// Old read ones are pruned; unread ones stay.
	lt.db.Model(&Notification{}).Where("1 = 1").Update("created_at", time.Now().Add(-100*24*time.Hour))
	pruneNotifications(lt.db, time.Now())
	var left int64
	lt.db.Model(&Notification{}).Count(&left)
	if left != 1 {
		t.Fatalf("want the unread notification kept, %d left", left)
	}
}

func TestDBOverdueRemindersRepeatAndExtensionsAreCapped(t *testing.T) {
	lt := newLabTest(t)
	asha, token := lt.user("asha", "Student")
	uid := asha.ID
	loan := Loan{UserID: &uid, ItemName: "Drill", QuantityBorrowed: 1, Status: LoanActive,
		ExpectedReturnDate: time.Now().AddDate(0, 0, -3).Format("2006-01-02")}
	lt.db.Create(&loan)
	now := time.Now()
	sendReminders(lt.db, now)
	sendReminders(lt.db, now.Add(time.Hour))
	if n := len(lt.notes(asha.ID)); n != 1 {
		t.Fatalf("want 1 overdue reminder, got %d", n)
	}
	sendReminders(lt.db, now.Add(overdueRepeat+time.Hour))
	if n := len(lt.notes(asha.ID)); n != 2 {
		t.Fatalf("want the reminder repeated after a week, got %d", n)
	}

	for i := 0; i < maxSelfExtends; i++ {
		lt.db.Model(&loan).Update("expected_return_date", time.Now().AddDate(0, 0, -2).Format("2006-01-02"))
		if code, body := lt.do("POST", fmt.Sprintf("/api/loans/%d/overdue-answer", loan.ID), token, map[string]string{"answer": "extend"}); code != 200 {
			t.Fatalf("extension %d: %d %v", i+1, code, body)
		}
	}
	lt.db.Model(&loan).Update("expected_return_date", time.Now().AddDate(0, 0, -2).Format("2006-01-02"))
	if code, _ := lt.do("POST", fmt.Sprintf("/api/loans/%d/overdue-answer", loan.ID), token, map[string]string{"answer": "extend"}); code != 403 {
		t.Fatalf("extension beyond %d: got %d, want 403", maxSelfExtends, code)
	}
}

func TestDBCustodianCheck(t *testing.T) {
	lt := newLabTest(t)
	_, _ = lt.user("maya", "Lab Admin")
	keeper, token := lt.user("kiran", "Student")
	kid := keeper.ID
	tracked := Item{Name: "Spot", NameKey: "spot", Tracked: true, CustodianID: &kid}
	untracked := Item{Name: "Cable", NameKey: "cable", CustodianID: &kid}
	lt.db.Create(&tracked)
	lt.db.Create(&untracked)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/items/custodian", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	lt.router.ServeHTTP(rec, req)
	var mine []Item
	json.Unmarshal(rec.Body.Bytes(), &mine)
	if len(mine) != 1 || mine[0].ID != tracked.ID {
		t.Fatalf("only the tracked item should be listed, got %d items", len(mine))
	}

	managers := usersWithPerm(lt.db, PermManageInventory)
	before := len(lt.notes(managers[0]))
	lt.do("POST", fmt.Sprintf("/api/items/%d/verify", tracked.ID), token, map[string]string{"answer": "no"})
	lt.do("POST", fmt.Sprintf("/api/items/%d/verify", tracked.ID), token, map[string]string{"answer": "no"})
	if got := len(lt.notes(managers[0])) - before; got != 1 {
		t.Fatalf("two \"can't find it\" answers sent %d notifications, want 1", got)
	}
}

// When the database can't be reached, a logged-in request gets 503 ("try
// again"), not 401: the browser forgets the login on a 401.
func TestDBAuthDatabaseErrorIsNotALogout(t *testing.T) {
	lt := newLabTest(t)
	_, token := lt.user("asha", "Student")
	if code, _ := lt.do("GET", "/api/loans/mine", token, nil); code != 200 {
		t.Fatalf("before: %d", code)
	}
	sqlDB, err := lt.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.Close()
	if code, out := lt.do("GET", "/api/loans/mine", token, nil); code != 503 {
		t.Fatalf("with the database gone: %d %v, want 503", code, out)
	}
}
