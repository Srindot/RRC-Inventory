package main

// Database tests for purchase requests, announcements and Who's In, through
// the real routes. They need TEST_DATABASE_URL (see loans_db_test.go).

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newPeopleTest(t *testing.T) *labTest {
	t.Helper()
	lt := newLabTest(t)
	if err := setupLabPeople(lt.db); err != nil {
		t.Fatal(err)
	}
	return lt
}

func (lt *labTest) purchase(token string, body map[string]interface{}) uint {
	lt.t.Helper()
	code, out := lt.do("POST", "/api/purchases", token, body)
	if code != 200 {
		lt.t.Fatalf("create purchase: %d %v", code, out)
	}
	return uint(out["id"].(float64))
}

func (lt *labTest) purchaseStatus(id uint) string {
	var r PurchaseRequest
	lt.db.First(&r, id)
	return r.Status
}

func TestDBPurchaseWorkflowAndPerms(t *testing.T) {
	lt := newPeopleTest(t)
	asha, aToken := lt.user("asha", "Student")
	_, bToken := lt.user("bilal", "Student")
	maya, mToken := lt.user("maya", "Lab Admin")
	_, kToken := lt.user("kiran", "Lab Admin")
	thread := Thread{Name: "Grasping", LeadID: asha.ID, Active: true}
	lt.db.Create(&thread)
	lt.db.Create(&ThreadMember{ThreadID: thread.ID, UserID: asha.ID})
	other := Thread{Name: "Walking", LeadID: maya.ID, Active: true}
	lt.db.Create(&other)

	body := map[string]interface{}{"reason": "Gripper", "thread_id": thread.ID, "funding_source": "DST grant", "urgency": "urgent",
		"lines": []map[string]interface{}{{"description": "Servo", "quantity": 4, "unit_cost_paise": 250000}}}
	// A thread you are not in is refused.
	bad := map[string]interface{}{"reason": "x", "thread_id": other.ID, "lines": body["lines"]}
	if code, _ := lt.do("POST", "/api/purchases", aToken, bad); code != 400 {
		t.Fatalf("someone else's thread: got %d, want 400", code)
	}
	id := lt.purchase(aToken, body)
	if s := lt.purchaseStatus(id); s != PurchaseDraft {
		t.Fatalf("new request is %s, want draft", s)
	}
	path := func(action string) string { return fmt.Sprintf("/api/purchases/%d/%s", id, action) }

	// Others can't see or move it; approvers can't approve a draft.
	if code, _ := lt.do("GET", fmt.Sprintf("/api/purchases/%d", id), bToken, nil); code != 404 {
		t.Fatalf("another student reading it: got %d, want 404", code)
	}
	if code, _ := lt.do("POST", path("approve"), mToken, nil); code != 409 {
		t.Fatalf("approving a draft: got %d, want 409", code)
	}
	if code, _ := lt.do("POST", path("submit"), aToken, nil); code != 200 {
		t.Fatalf("submit: %d", code)
	}
	if n := lt.notes(maya.ID); len(n) != 1 || !strings.Contains(n[0], "Urgent") {
		t.Fatalf("approvers not told: %v", n)
	}
	if code, _ := lt.do("POST", path("approve"), aToken, nil); code != 403 {
		t.Fatalf("requester approving: got %d, want 403", code)
	}
	if code, _ := lt.do("POST", path("reject"), mToken, map[string]string{}); code != 400 {
		t.Fatalf("declining without a reason: got %d, want 400", code)
	}
	if code, _ := lt.do("POST", path("order"), mToken, nil); code != 409 {
		t.Fatalf("ordering before approval: got %d, want 409", code)
	}
	if code, out := lt.do("POST", path("approve"), mToken, map[string]string{"comment": "Go ahead"}); code != 200 {
		t.Fatalf("approve: %d %v", code, out)
	}
	if code, _ := lt.do("POST", path("approve"), kToken, nil); code != 409 {
		t.Fatalf("approving twice: got %d, want 409", code)
	}
	if code, _ := lt.do("POST", path("withdraw"), aToken, nil); code != 409 {
		t.Fatalf("withdrawing after approval: got %d, want 409", code)
	}
	if code, out := lt.do("POST", path("order"), mToken, map[string]interface{}{"order_ref": "PO-7", "vendor": "Robu", "actual_cost_paise": 980000}); code != 200 {
		t.Fatalf("order: %d %v", code, out)
	}
	notes := lt.notes(asha.ID)
	if len(notes) != 2 || !strings.Contains(notes[0], "approved") || !strings.Contains(notes[1], "ordered") {
		t.Fatalf("requester notifications: %v", notes)
	}
	var events []PurchaseEvent
	lt.db.Where("request_id = ?", id).Order("id").Find(&events)
	if len(events) != 4 || events[2].Actor != "maya" || events[2].To != PurchaseApproved || events[2].Comment != "Go ahead" {
		t.Fatalf("events: %+v", events)
	}

	// The lists.
	if code, _ := lt.do("GET", "/api/purchases?scope=approvals", aToken, nil); code != 403 {
		t.Fatalf("a student's approvals queue: got %d, want 403", code)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", fmt.Sprintf("/api/purchases/export.csv?thread_id=%d", thread.ID), nil)
	req.Header.Set("Authorization", "Bearer "+mToken)
	lt.router.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Servo") || !strings.Contains(rec.Body.String(), "PO-7") {
		t.Fatalf("CSV: %d %s", rec.Code, rec.Body.String())
	}

	// Spending: the actual cost once known.
	s, err := purchaseSpending(lt.db, time.Time{}, time.Time{})
	if err != nil || len(s.ByThread) != 1 || s.ByThread[0].Name != "Grasping" || s.ByThread[0].SpentPaise != 980000 ||
		len(s.ByFunding) != 1 || s.ByFunding[0].Name != "DST grant" || s.ApprovedPaise != 980000 {
		t.Fatalf("spending: %+v %v", s, err)
	}
	if s, _ := purchaseSpending(lt.db, time.Now().Add(time.Hour), time.Time{}); len(s.ByThread) != 0 {
		t.Fatalf("spending after now should be empty: %+v", s)
	}

	// A second request, withdrawn while waiting.
	body["submit"] = true
	id2 := lt.purchase(aToken, body)
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/withdraw", id2), bToken, nil); code != 404 {
		t.Fatalf("someone else withdrawing: got %d, want 404", code)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/withdraw", id2), aToken, nil); code != 200 || lt.purchaseStatus(id2) != PurchaseWithdrawn {
		t.Fatalf("withdraw: %d %s", code, lt.purchaseStatus(id2))
	}
	// A guest with no purchase permission is shut out.
	_, gToken := lt.user("guest", "Student")
	lt.db.Exec("DELETE FROM group_permissions WHERE perm = ? AND group_id = ?", PermRequestPurchases, lt.groups["Student"])
	if code, _ := lt.do("GET", "/api/purchases", gToken, nil); code != 403 {
		t.Fatalf("no purchase permission: got %d, want 403", code)
	}
}

func TestDBPurchaseReceiptRestocksAndCreatesItems(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	solder := Item{Name: "Solder wire", NameKey: itemKey("Solder wire"), Kind: ItemKindConsumable, StockLevel: 5, Unit: "rolls"}
	lt.db.Create(&solder)
	id := lt.purchase(aToken, map[string]interface{}{"reason": "Stock", "funding_source": "Lab budget", "submit": true,
		"lines": []map[string]interface{}{
			{"description": "Solder wire", "quantity": 10, "unit_cost_paise": 50000, "item_id": solder.ID},
			{"description": "Oscilloscope", "quantity": 2, "unit_cost_paise": 3000000, "into": "equipment"},
			{"description": "M3 screws", "quantity": 100, "unit_cost_paise": 200, "into": "consumable"},
		}})
	lt.do("POST", fmt.Sprintf("/api/purchases/%d/approve", id), mToken, nil)
	lt.do("POST", fmt.Sprintf("/api/purchases/%d/order", id), mToken, map[string]interface{}{"order_ref": "PO-1"})
	var lines []PurchaseLine
	lt.db.Where("request_id = ?", id).Order("id").Find(&lines)
	recv := func(token string, qty ...int) (int, map[string]interface{}) {
		got := []map[string]interface{}{}
		for i, q := range qty {
			got = append(got, map[string]interface{}{"line_id": lines[i].ID, "quantity": q})
		}
		return lt.do("POST", fmt.Sprintf("/api/purchases/%d/receive", id), token, map[string]interface{}{"lines": got})
	}
	if code, _ := recv(aToken, 1); code != 403 {
		t.Fatalf("requester receiving: got %d, want 403", code)
	}

	// Two people receive 4 rolls each at once: both fit (8 of 10).
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) { defer wg.Done(); codes[i], _ = recv(mToken, 4) }(i)
	}
	wg.Wait()
	if codes[0] != 200 || codes[1] != 200 {
		t.Fatalf("concurrent receipts: %v", codes)
	}
	lt.db.First(&solder, solder.ID)
	if solder.StockLevel != 13 || lt.purchaseStatus(id) != PurchasePartiallyReceived {
		t.Fatalf("after 8 rolls: stock %d, status %s", solder.StockLevel, lt.purchaseStatus(id))
	}
	// 3 more would pass the 10 ordered: refused, and nothing changes.
	if code, _ := recv(mToken, 3, 1); code != 409 {
		t.Fatalf("over-receiving: got %d, want 409", code)
	}
	lt.db.First(&solder, solder.ID)
	var count int64
	lt.db.Model(&Item{}).Where("name = ?", "Oscilloscope").Count(&count)
	if solder.StockLevel != 13 || count != 0 {
		t.Fatalf("a refused receipt changed things: stock %d, %d scopes", solder.StockLevel, count)
	}
	evs := lt.events(solder.ID)
	if len(evs) != 2 || evs[0].Kind != EventRestocked || evs[0].QuantityDelta != 4 || !strings.Contains(evs[0].Detail, fmt.Sprintf("#%d", id)) {
		t.Fatalf("restock history: %+v", evs)
	}

	// The rest arrives: 2 rolls, 2 scopes (one item each), 60 then 40 screws.
	code, out := recv(mToken, 2, 2, 60)
	if code != 200 || len(out["created_items"].([]interface{})) != 3 {
		t.Fatalf("receive: %d %v", code, out)
	}
	var scopes []Item
	lt.db.Where("name = ?", "Oscilloscope").Order("id").Find(&scopes)
	if len(scopes) != 2 || scopes[0].AssetTag == nil || *scopes[0].AssetTag == *scopes[1].AssetTag ||
		scopes[0].PurchaseCostPaise != 3000000 || scopes[0].FundingSource != "Lab budget" || scopes[0].PurchaseDate == nil {
		t.Fatalf("new equipment: %+v", scopes)
	}
	if evs := lt.events(scopes[0].ID); len(evs) != 1 || evs[0].Kind != EventCreated || evs[0].Detail != fmt.Sprintf("Received from purchase request #%d", id) {
		t.Fatalf("new item history: %+v", evs)
	}
	var screws Item
	lt.db.Where("name = ?", "M3 screws").First(&screws)
	if screws.Kind != ItemKindConsumable || screws.StockLevel != 60 {
		t.Fatalf("new consumable: %+v", screws)
	}
	if lt.purchaseStatus(id) != PurchasePartiallyReceived {
		t.Fatal("should still be waiting for 40 screws")
	}
	// The rest of the screws restock the item made by the first receipt.
	got := []map[string]interface{}{{"line_id": lines[2].ID, "quantity": 40}}
	if code, out := lt.do("POST", fmt.Sprintf("/api/purchases/%d/receive", id), mToken, map[string]interface{}{"lines": got}); code != 200 {
		t.Fatalf("last receipt: %d %v", code, out)
	}
	lt.db.First(&screws, screws.ID)
	lt.db.Model(&Item{}).Where("name = ?", "M3 screws").Count(&count)
	if screws.StockLevel != 100 || count != 1 || lt.purchaseStatus(id) != PurchaseReceived {
		t.Fatalf("after all: %d screws in %d items, status %s", screws.StockLevel, count, lt.purchaseStatus(id))
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/close", id), mToken, nil); code != 200 || lt.purchaseStatus(id) != PurchaseClosed {
		t.Fatalf("close: %d", code)
	}
}

func TestDBAnnouncementsVisibilityAndDismissal(t *testing.T) {
	lt := newPeopleTest(t)
	asha, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	if code, _ := lt.do("POST", "/api/announcements", aToken, map[string]interface{}{"title": "Hi"}); code != 403 {
		t.Fatalf("a student posting: got %d, want 403", code)
	}
	now := time.Now()
	post := func(body map[string]interface{}) uint {
		code, out := lt.do("POST", "/api/announcements", mToken, body)
		if code != 200 {
			t.Fatalf("post: %d %v", code, out)
		}
		return uint(out["id"].(float64))
	}
	info := post(map[string]interface{}{"title": "Pizza on Friday", "body": "<b>Free</b>\nfor all"})
	urgent := post(map[string]interface{}{"title": "Fire drill", "severity": "urgent"})
	future := post(map[string]interface{}{"title": "Lab closed", "starts_at": now.Add(time.Hour).Format(time.RFC3339)})
	post(map[string]interface{}{"title": "Old news", "starts_at": now.Add(-2 * time.Hour).Format(time.RFC3339), "ends_at": now.Add(-time.Hour).Format(time.RFC3339)})
	if code, _ := lt.do("POST", "/api/announcements", mToken, map[string]interface{}{"title": "Bad", "lab": "Moon Lab"}); code != 400 {
		t.Fatalf("an unknown lab: got %d, want 400", code)
	}

	banner := func() []Announcement {
		out, err := bannerAnnouncements(lt.db, asha.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	b := banner()
	if len(b) != 2 || b[0].ID != urgent || b[1].ID != info || b[1].Body != "<b>Free</b>\nfor all" {
		t.Fatalf("banner: %+v", b)
	}
	// Started ones notified everyone once; the future one waits.
	notes := lt.notes(asha.ID)
	if len(notes) != 2 {
		t.Fatalf("notifications: %v", notes)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/announcements/%d/dismiss", urgent), aToken, nil); code != 409 {
		t.Fatalf("dismissing an urgent one: got %d, want 409", code)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/announcements/%d/dismiss", info), aToken, nil); code != 200 {
		t.Fatalf("dismiss: %d", code)
	}
	if b := banner(); len(b) != 1 || b[0].ID != urgent {
		t.Fatalf("after dismissing: %+v", b)
	}
	// The future one starts: delivered once by the loop, shown in the banner.
	deliverAnnouncements(lt.db, nil, now.Add(2*time.Hour))
	deliverAnnouncements(lt.db, nil, now.Add(2*time.Hour))
	if notes := lt.notes(asha.ID); len(notes) != 3 || !strings.Contains(notes[2], "Lab closed") {
		t.Fatalf("future announcement notifications: %v", notes)
	}
	if out, _ := bannerAnnouncements(lt.db, asha.ID, now.Add(2*time.Hour)); len(out) != 2 || out[1].ID != future {
		t.Fatalf("banner later: %+v", out)
	}
	// Ending the urgent one takes it down.
	if code, _ := lt.do("POST", fmt.Sprintf("/api/announcements/%d/end", urgent), mToken, nil); code != 200 {
		t.Fatalf("end: %d", code)
	}
	if b := banner(); len(b) != 0 {
		t.Fatalf("banner after ending: %+v", b)
	}
	// Students don't see the upcoming list; posters do.
	_, out := lt.do("GET", "/api/announcements", aToken, nil)
	if n := len(out["announcements"].([]interface{})); n != 3 {
		t.Fatalf("a student sees %d announcements, want 3 (not the future one)", n)
	}
}

func TestDBAnnouncementEmailsThroughFakeSMTP(t *testing.T) {
	lt := newPeopleTest(t)
	lt.user("asha", "Student")
	maya, _ := lt.user("maya", "Lab Admin")
	f := newFakeSMTP(t)
	m := f.mailer()
	lt.db.Create(&Announcement{Title: "Power cut", Body: "Save your work.", Severity: SeverityWarning, StartsAt: time.Now(), AuthorID: maya.ID, AuthorName: "maya"})
	deliverAnnouncements(lt.db, m, time.Now())
	mailWG.Wait()
	got := f.got()
	if len(got) != 2 {
		t.Fatalf("want 2 emails, got %d", len(got))
	}
	for _, g := range got {
		if !g.tls || !strings.Contains(g.data, "Subject: [RRC] Power cut") || !strings.Contains(g.data, "Save your work.") {
			t.Fatalf("email: %+v", g)
		}
	}
}

func TestDBPresenceSignInOut(t *testing.T) {
	lt := newPeopleTest(t)
	asha, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	cfg := presenceConfig{maxStay: 14 * time.Hour, signOutAt: -1, afterStart: 22 * 60, afterEnd: 7 * 60}
	noon := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)

	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Moon Lab"}, noon); err != errUnknownLab {
		t.Fatalf("unknown lab: %v", err)
	}
	if _, changed, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Main Lab"}, noon); err != nil || !changed {
		t.Fatal(err)
	}
	if _, changed, _ := signIn(lt.db, cfg, asha, signInInput{Lab: "Main Lab"}, noon.Add(time.Minute)); changed {
		t.Fatal("signing in again to the same lab opened a second session")
	}
	// Moving labs closes the first session.
	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Mech Lab"}, noon.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var open int64
	lt.db.Model(&PresenceSession{}).Where("user_id = ? AND signed_out_at IS NULL", asha.ID).Count(&open)
	if open != 1 {
		t.Fatalf("%d open sessions, want 1", open)
	}
	// The database refuses a second open session outright.
	if err := lt.db.Create(&PresenceSession{UserID: asha.ID, Lab: "Main Lab", SignedInAt: noon}).Error; err == nil {
		t.Fatal("a second open session was saved")
	}

	// Logged out: counts only. Logged in: names. Staff: emergency contacts.
	lt.db.Create(&UserEmergencyContact{UserID: asha.ID, Name: "Amma", Phone: "98765 43210"})
	code, out := lt.do("GET", "/api/presence", "", nil)
	if code != 200 || strings.Contains(fmt.Sprint(out), "asha") || strings.Contains(fmt.Sprint(out), "Amma") {
		t.Fatalf("anonymous view: %d %v", code, out)
	}
	_, out = lt.do("GET", "/api/presence", aToken, nil)
	if !strings.Contains(fmt.Sprint(out), "asha") || strings.Contains(fmt.Sprint(out), "Amma") {
		t.Fatalf("student view: %v", out)
	}
	_, out = lt.do("GET", "/api/presence", mToken, nil)
	if !strings.Contains(fmt.Sprint(out), "Amma") {
		t.Fatalf("staff view lacks the emergency contact: %v", out)
	}
	if code, _ := lt.do("GET", "/api/presence/history", aToken, nil); code != 403 {
		t.Fatalf("a student reading history: got %d, want 403", code)
	}

	// Through the routes: sign out, then again.
	if code, out := lt.do("POST", "/api/presence/sign-out", aToken, nil); code != 200 {
		t.Fatalf("sign out: %d %v", code, out)
	}
	if code, _ := lt.do("POST", "/api/presence/sign-out", aToken, nil); code != 409 {
		t.Fatalf("signing out twice: got %d, want 409", code)
	}
	if code, out := lt.do("POST", "/api/presence/sign-in", aToken, map[string]string{"lab": "Main Lab"}); code != 200 && code != 400 {
		t.Fatalf("sign in: %d %v", code, out) // 400 only if the test runs after hours
	}
}

func TestDBPresenceAfterHoursAndAutoSignOut(t *testing.T) {
	lt := newPeopleTest(t)
	asha, _ := lt.user("asha", "Student")
	bilal, _ := lt.user("bilal", "Student")
	maya, _ := lt.user("maya", "Lab Admin")
	cfg := presenceConfig{maxStay: 14 * time.Hour, signOutAt: -1, afterStart: 22 * 60, afterEnd: 7 * 60}
	late := time.Date(2026, 12, 8, 23, 0, 0, 0, time.Local)

	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Main Lab"}, late); err != errNeedBuddy {
		t.Fatalf("after hours without a buddy: %v", err)
	}
	s, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Main Lab", Buddy: "Bilal"}, late)
	if err != nil || !s.AfterHours || s.BuddyName != "Bilal" || s.WorkingAlone {
		t.Fatalf("with a buddy: %+v %v", s, err)
	}
	s, _, err = signIn(lt.db, cfg, bilal, signInInput{Lab: "Mech Lab", Alone: true}, late)
	if err != nil || !s.AfterHours || !s.WorkingAlone {
		t.Fatalf("alone: %+v %v", s, err)
	}
	// Working alone is recorded, but staff are not notified about it.
	if n := lt.notes(maya.ID); len(n) != 0 {
		t.Fatalf("staff should not be notified about someone working alone: %v", n)
	}

	// Nobody is signed out before the deadline; at it both are, once.
	if n := autoSignOut(lt.db, cfg, late.Add(13*time.Hour)); n != 0 {
		t.Fatalf("signed out %d early", n)
	}
	if n := autoSignOut(lt.db, cfg, late.Add(15*time.Hour)); n != 2 {
		t.Fatalf("auto sign-out: %d, want 2", n)
	}
	if n := autoSignOut(lt.db, cfg, late.Add(16*time.Hour)); n != 0 {
		t.Fatalf("second run signed out %d", n)
	}
	var done PresenceSession
	lt.db.Where("user_id = ?", asha.ID).First(&done)
	if !done.Auto || done.SignedOutAt == nil || !done.SignedOutAt.Equal(late.Add(14*time.Hour)) {
		t.Fatalf("auto session: %+v", done)
	}
	if n := lt.notes(asha.ID); len(n) != 1 {
		t.Fatalf("person not told about the auto sign-out: %v", n)
	}
}
