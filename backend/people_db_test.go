package main

// Database tests for purchase requests, announcements and Who's In, through
// the real routes. They need TEST_DATABASE_URL (see loans_db_test.go).

import (
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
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

	// Others can't see or move it; to approvers a draft isn't there yet.
	if code, _ := lt.do("GET", fmt.Sprintf("/api/purchases/%d", id), bToken, nil); code != 404 {
		t.Fatalf("another student reading it: got %d, want 404", code)
	}
	if code, _ := lt.do("POST", path("approve"), mToken, nil); code != 404 {
		t.Fatalf("approving a draft: got %d, want 404", code)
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
	lt.db.Model(&Item{}).Where("name LIKE ?", "Oscilloscope%").Count(&count)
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
	lt.db.Where("name LIKE ?", "Oscilloscope%").Order("id").Find(&scopes)
	if len(scopes) != 2 || scopes[0].AssetTag == nil || *scopes[0].AssetTag == *scopes[1].AssetTag ||
		scopes[0].PurchaseCostPaise != 3000000 || scopes[0].FundingSource != "Lab budget" || scopes[0].PurchaseDate == nil {
		t.Fatalf("new equipment: %+v", scopes)
	}
	// Two of the same: each is named after its own tag, so both can be edited.
	for _, s := range scopes {
		if s.Name != "Oscilloscope ("+*s.AssetTag+")" {
			t.Fatalf("unit name %q for %s", s.Name, *s.AssetTag)
		}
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
	lt.user("bilal", "Student")
	lt.user("nobody", "Student") // the fake server refuses nobody@…
	f := newFakeSMTP(t)
	m := f.mailer()
	lt.db.Create(&Announcement{Title: "Power cut", Body: "Save your work.", Severity: SeverityWarning, StartsAt: time.Now(), AuthorID: maya.ID, AuthorName: "maya"})
	now := time.Now()
	deliverAnnouncements(lt.db, m, now)
	deliverAnnouncements(lt.db, m, now) // a second run queues nothing more
	var queued int64
	lt.db.Model(&OutboxEmail{}).Count(&queued)
	if queued != 4 || len(f.got()) != 0 {
		t.Fatalf("queued %d, sent %d before the outbox ran; want 4 queued, none sent", queued, len(f.got()))
	}
	// A message cut off by a restart while sending may have gone out: it is
	// given up, never sent twice.
	var cut OutboxEmail
	lt.db.Where("\"to\" LIKE ?", "bilal@%").First(&cut)
	lt.db.Model(&cut).Update("sending_at", now)

	if n := drainOutbox(lt.db, m, now); n != 2 {
		t.Fatalf("drain sent %d, want 2", n)
	}
	got := f.got()
	if len(got) != 2 || f.connections() != 1 {
		t.Fatalf("want 2 emails over 1 connection, got %d over %d", len(got), f.connections())
	}
	for _, g := range got {
		if !g.tls || !strings.Contains(g.data, "Subject: [RRC] Power cut") || !strings.Contains(g.data, "Save your work.") {
			t.Fatalf("email: %+v", g)
		}
	}
	lt.db.First(&cut, cut.ID)
	if cut.SentAt != nil || cut.FailedAt == nil {
		t.Fatalf("interrupted message: %+v", cut)
	}
	var refused OutboxEmail
	lt.db.Where("\"to\" LIKE ?", "nobody@%").First(&refused)
	if refused.FailedAt == nil || !strings.Contains(refused.LastError, "550") {
		t.Fatalf("refused recipient: %+v", refused)
	}
	// Nothing is sent twice.
	if n := drainOutbox(lt.db, m, now.Add(time.Hour)); n != 0 || len(f.got()) != 2 {
		t.Fatalf("second drain sent %d", n)
	}
}

// A hung mail server: the run stops after a few failed connections instead
// of waiting on every recipient, keeps the messages, pauses, and sends them
// once the server is back.
func TestDBOutboxHungServerBacksOff(t *testing.T) {
	lt := newPeopleTest(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	dials := 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // silent
		}
	}()
	old := mailGreetingTimeout
	mailGreetingTimeout = 100 * time.Millisecond
	defer func() { mailGreetingTimeout = old }()
	outboxPause.Lock()
	outboxPause.until, outboxPause.wait = time.Time{}, 0
	outboxPause.Unlock()
	defer func() {
		outboxPause.Lock()
		outboxPause.until, outboxPause.wait = time.Time{}, 0
		outboxPause.Unlock()
	}()

	hung := &mailer{host: "localhost", port: "25", from: "site@lab.in",
		dial: func(string) (net.Conn, error) {
			mu.Lock()
			dials++
			mu.Unlock()
			return net.Dial("tcp", ln.Addr().String())
		}}
	now := time.Now()
	to := []string{}
	for i := 0; i < 20; i++ {
		to = append(to, fmt.Sprintf("p%d@lab.in", i))
	}
	if err := queueEmails(lt.db, to, "Hi", "Hello", now); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if n := drainOutbox(lt.db, hung, now); n != 0 {
		t.Fatalf("sent %d through a hung server", n)
	}
	if d := time.Since(start); d > 5*time.Second || dials != maxMailConnFailures {
		t.Fatalf("took %s and %d connections, want under 5s and %d", d, dials, maxMailConnFailures)
	}
	// Paused: the next minute's run doesn't try again.
	if drainOutbox(lt.db, hung, now.Add(30*time.Second)); dials != maxMailConnFailures {
		t.Fatalf("tried again during the pause: %d connections", dials)
	}
	var waiting int64
	lt.db.Model(&OutboxEmail{}).Where("sent_at IS NULL AND failed_at IS NULL").Count(&waiting)
	if waiting != 20 {
		t.Fatalf("%d messages still waiting, want 20", waiting)
	}
	// The server is back: after the pause everything goes, on one connection.
	f := newFakeSMTP(t)
	if n := drainOutbox(lt.db, f.mailer(), now.Add(2*time.Minute)); n != 20 || f.connections() != 1 {
		t.Fatalf("after the pause: sent %d over %d connections", n, f.connections())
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

	// Logged out: lab names only, no names or counts. Logged in: names.
	// Staff: emergency contacts.
	lt.db.Create(&UserEmergencyContact{UserID: asha.ID, Name: "Amma", Phone: "98765 43210"})
	code, out := lt.do("GET", "/api/presence", "", nil)
	if code != 200 || strings.Contains(fmt.Sprint(out), "asha") || strings.Contains(fmt.Sprint(out), "Amma") ||
		strings.Contains(fmt.Sprint(out), "count") || len(out["labs"].([]interface{})) != 0 ||
		!strings.Contains(fmt.Sprint(out["lab_names"]), "Mech Lab") {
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

	// With PRESENCE_SIGN_OUT_AT 23:59, someone who signed in at 22:30 is
	// still in at midnight; a daytime session ends at 23:59.
	cfg.signOutAt = 23*60 + 59
	at2230 := time.Date(2026, 12, 9, 22, 30, 0, 0, time.Local)
	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: "Main Lab", Alone: true}, at2230); err != nil {
		t.Fatal(err)
	}
	if _, _, err := signIn(lt.db, cfg, bilal, signInInput{Lab: "Main Lab"}, at2230.Add(-10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := autoSignOut(lt.db, cfg, at2230.Add(2*time.Hour)); n != 1 {
		t.Fatalf("at 00:30 signed out %d, want 1 (the daytime session)", n)
	}
	var stillIn int64
	lt.db.Model(&PresenceSession{}).Where("user_id = ? AND signed_out_at IS NULL", asha.ID).Count(&stillIn)
	if stillIn != 1 {
		t.Fatal("the after-hours session was ended at 23:59")
	}
}

func TestDBPresenceSignInRateLimit(t *testing.T) {
	lt := newPeopleTest(t)
	asha, _ := lt.user("asha", "Student")
	cfg := presenceConfig{maxStay: 14 * time.Hour, signOutAt: -1}
	noon := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	labs := []string{"Main Lab", "Mech Lab"}
	for i := 0; i < maxSignInsPerHour; i++ {
		if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: labs[i%2]}, noon.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("sign-in %d: %v", i+1, err)
		}
	}
	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: labs[maxSignInsPerHour%2]}, noon.Add(time.Minute)); err != errSignInLimit {
		t.Fatalf("sign-in over the limit: %v", err)
	}
	if _, _, err := signIn(lt.db, cfg, asha, signInInput{Lab: labs[maxSignInsPerHour%2]}, noon.Add(61*time.Minute)); err != nil {
		t.Fatalf("an hour later: %v", err)
	}
}

// --- Purchase review fixes ---

// orderedPurchase makes a request with lines, approved and ordered (with
// orderBody), and returns it with its lines.
func (lt *labTest) orderedPurchase(aToken, mToken string, orderBody map[string]interface{}, lines ...map[string]interface{}) (uint, []PurchaseLine) {
	lt.t.Helper()
	id := lt.purchase(aToken, map[string]interface{}{"reason": "Needed", "funding_source": "Grant A", "submit": true, "lines": lines})
	if code, out := lt.do("POST", fmt.Sprintf("/api/purchases/%d/approve", id), mToken, nil); code != 200 {
		lt.t.Fatalf("approve: %d %v", code, out)
	}
	if code, out := lt.do("POST", fmt.Sprintf("/api/purchases/%d/order", id), mToken, orderBody); code != 200 {
		lt.t.Fatalf("order: %d %v", code, out)
	}
	var ls []PurchaseLine
	lt.db.Where("request_id = ?", id).Order("id").Find(&ls)
	return id, ls
}

func (lt *labTest) receive(token string, id uint, got ...map[string]interface{}) (int, map[string]interface{}) {
	return lt.do("POST", fmt.Sprintf("/api/purchases/%d/receive", id), token, map[string]interface{}{"lines": got})
}

// Received items, and the item they were more of, can be edited in both
// item editors (the catalogue's and the old admin one).
func TestDBPurchaseReceivedItemsAreEditable(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	scope := Item{Name: "Oscilloscope", NameKey: itemKey("Oscilloscope"), Kind: ItemKindEquipment, TotalQuantity: 1, Category: "Test gear"}
	lt.db.Create(&scope)
	lt.db.Create(&Item{Name: "Drill", NameKey: itemKey("Drill"), Kind: ItemKindEquipment})
	id, lines := lt.orderedPurchase(aToken, mToken, map[string]interface{}{"order_ref": "PO-2"},
		map[string]interface{}{"description": "Oscilloscope", "quantity": 2, "unit_cost_paise": 100, "item_id": scope.ID},
		map[string]interface{}{"description": "Drill", "quantity": 1, "unit_cost_paise": 100, "into": "equipment"},
		map[string]interface{}{"description": "Hot glue", "quantity": 1, "unit_cost_paise": 100, "into": "equipment"})
	code, out := lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 2},
		map[string]interface{}{"line_id": lines[1].ID, "quantity": 1}, map[string]interface{}{"line_id": lines[2].ID, "quantity": 1})
	if code != 200 {
		t.Fatalf("receive: %d %v", code, out)
	}
	var made []Item
	lt.db.Where("notes LIKE ?", "From purchase request%").Order("id").Find(&made)
	if len(made) != 4 {
		t.Fatalf("made %d items, want 4", len(made))
	}
	names := map[string]bool{}
	for _, it := range made {
		names[it.Name] = true
	}
	if !names["Hot glue"] || names["Drill"] || names["Oscilloscope"] || made[0].Category != "Test gear" {
		t.Fatalf("names: %v", names)
	}
	for _, it := range append(made, scope) {
		if code, out := lt.do("PUT", fmt.Sprintf("/api/catalogue/items/%d", it.ID), mToken, map[string]interface{}{"name": it.Name, "notes": "checked"}); code != 200 {
			t.Fatalf("catalogue edit of %q: %d %v", it.Name, code, out)
		}
		if code, out := lt.do("PUT", fmt.Sprintf("/api/admin/items/%d", it.ID), mToken, map[string]interface{}{"name": it.Name, "notes": "checked again"}); code != 200 {
			t.Fatalf("admin edit of %q: %d %v", it.Name, code, out)
		}
	}
	// The links on the page go to each item.
	for _, c := range out["created_items"].([]interface{}) {
		if c.(map[string]interface{})["id"].(float64) == 0 {
			t.Fatalf("created item without an id: %v", c)
		}
	}
}

// More of pooled equipment raises its count; more of per-unit equipment has
// the 100-a-line cap, checked when the request is made; a receipt makes at
// most maxItemsPerReceipt new items.
func TestDBPurchaseEquipmentCapsAndPools(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	pool := Item{Name: "Jumper wire kit", NameKey: itemKey("Jumper wire kit"), Kind: ItemKindEquipment, TotalQuantity: 10}
	single := Item{Name: "UR5", NameKey: itemKey("UR5"), Kind: ItemKindEquipment, TotalQuantity: 1}
	lt.db.Create(&pool)
	lt.db.Create(&single)
	tooMany := map[string]interface{}{"reason": "x", "lines": []map[string]interface{}{{"description": "UR5", "quantity": 3000, "item_id": single.ID}}}
	if code, out := lt.do("POST", "/api/purchases", aToken, tooMany); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "at most 100") {
		t.Fatalf("3000 more of per-unit equipment: %d %v", code, out)
	}
	id, lines := lt.orderedPurchase(aToken, mToken, map[string]interface{}{},
		map[string]interface{}{"description": "Jumper wire kit", "quantity": 3000, "item_id": pool.ID})
	if code, out := lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 3000}); code != 200 || len(out["created_items"].([]interface{})) != 0 {
		t.Fatalf("receiving a pool: %d %v", code, out)
	}
	var items int64
	lt.db.Model(&Item{}).Count(&items)
	lt.db.First(&pool, pool.ID)
	if items != 2 || pool.TotalQuantity != 3010 {
		t.Fatalf("%d items, pool of %d; want 2 items and 3010", items, pool.TotalQuantity)
	}
	if evs := lt.events(pool.ID); len(evs) != 1 || evs[0].QuantityDelta != 3000 {
		t.Fatalf("pool history: %+v", evs)
	}

	// 3 lines of 100 new units: one receipt of all 300 is refused, whole.
	big := map[string]interface{}{"description": "Servo", "quantity": 100, "into": "equipment"}
	id, lines = lt.orderedPurchase(aToken, mToken, map[string]interface{}{}, big, big, big)
	all := []map[string]interface{}{}
	for _, l := range lines {
		all = append(all, map[string]interface{}{"line_id": l.ID, "quantity": 100})
	}
	if code, out := lt.receive(mToken, id, all...); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "at most") {
		t.Fatalf("300 new items in one receipt: %d %v", code, out)
	}
	if code, out := lt.receive(mToken, id, all[:2]...); code != 200 || len(out["created_items"].([]interface{})) != 200 {
		t.Fatalf("200 in one receipt: %d", code)
	}
	var tags []string
	lt.db.Model(&Item{}).Where("name LIKE ?", "Servo (%").Order("asset_tag").Pluck("asset_tag", &tags)
	seen := map[string]bool{}
	for _, tag := range tags {
		seen[tag] = true
	}
	if len(tags) != 200 || len(seen) != 200 {
		t.Fatalf("%d servos with %d distinct tags", len(tags), len(seen))
	}
	// The next item anyone adds still gets a fresh tag.
	var next Item
	lt.db.Transaction(func(tx *gorm.DB) error { return tx.Create(&Item{Name: "After", NameKey: "after"}).Error })
	lt.db.Where("name = ?", "After").First(&next)
	if seen[*next.AssetTag] {
		t.Fatalf("tag %s handed out twice", *next.AssetTag)
	}
}

// A linked item merged into another is followed; one deleted for good is
// replaced by a new item, so the request can still be received and closed.
func TestDBPurchaseLinkedItemMergedOrDeleted(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	dup := Item{Name: "Solder", NameKey: itemKey("Solder"), Kind: ItemKindConsumable, StockLevel: 1}
	real := Item{Name: "Solder wire", NameKey: itemKey("Solder wire"), Kind: ItemKindConsumable, StockLevel: 5}
	gone := Item{Name: "Flux pen", NameKey: itemKey("Flux pen"), Kind: ItemKindConsumable, StockLevel: 2, Unit: "pens"}
	for _, it := range []*Item{&dup, &real, &gone} {
		lt.db.Create(it)
	}
	id, lines := lt.orderedPurchase(aToken, mToken, map[string]interface{}{},
		map[string]interface{}{"description": "Solder", "quantity": 4, "item_id": dup.ID},
		map[string]interface{}{"description": "Flux pen", "quantity": 3, "item_id": gone.ID})
	if code, out := lt.do("POST", fmt.Sprintf("/api/admin/items/%d/merge", dup.ID), mToken, map[string]interface{}{"into_id": real.ID}); code != 200 {
		t.Fatalf("merge: %d %v", code, out)
	}
	if code, out := lt.do("DELETE", fmt.Sprintf("/api/admin/items/%d", gone.ID), mToken, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	code, out := lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 4}, map[string]interface{}{"line_id": lines[1].ID, "quantity": 3})
	if code != 200 {
		t.Fatalf("receive after merge and delete: %d %v", code, out)
	}
	lt.db.First(&real, real.ID)
	// 5 of its own + 1 carried over by the merge + 4 received.
	if real.StockLevel != 10 {
		t.Fatalf("merged-into item has %d, want 10", real.StockLevel)
	}
	var again Item
	if err := lt.db.Where("name = ? AND id <> ?", "Flux pen", gone.ID).First(&again).Error; err != nil || again.StockLevel != 3 || again.Kind != ItemKindConsumable || again.Unit != "pens" {
		t.Fatalf("replacement for the deleted item: %+v %v", again, err)
	}
	lt.db.Where("request_id = ?", id).Order("id").Find(&lines)
	if *lines[0].ItemID != real.ID || *lines[1].ItemID != again.ID {
		t.Fatalf("lines not re-linked: %v %v", *lines[0].ItemID, *lines[1].ItemID)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/close", id), mToken, nil); code != 200 {
		t.Fatalf("close: %d", code)
	}
}

// Cancel after approval: approvers only, with a reason; the requester is
// told; it leaves the queue and the spending.
func TestDBPurchaseCancel(t *testing.T) {
	lt := newPeopleTest(t)
	asha, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	id, _ := lt.orderedPurchase(aToken, mToken, map[string]interface{}{"actual_cost_paise": 5000},
		map[string]interface{}{"description": "Lidar", "quantity": 1, "unit_cost_paise": 5000})
	path := fmt.Sprintf("/api/purchases/%d/cancel", id)
	if code, _ := lt.do("POST", path, aToken, map[string]string{"comment": "no"}); code != 403 {
		t.Fatalf("requester cancelling: %d", code)
	}
	if code, _ := lt.do("POST", path, mToken, nil); code != 400 {
		t.Fatalf("cancel without a reason: %d", code)
	}
	_, detail := lt.do("GET", fmt.Sprintf("/api/purchases/%d", id), mToken, nil)
	if !strings.Contains(fmt.Sprint(detail["actions"]), "cancel") {
		t.Fatalf("cancel not offered: %v", detail["actions"])
	}
	if code, out := lt.do("POST", path, mToken, map[string]string{"comment": "Vendor out of stock"}); code != 200 || lt.purchaseStatus(id) != PurchaseCancelled {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if n := lt.notes(asha.ID); !strings.Contains(n[len(n)-1], "cancelled") || !strings.Contains(n[len(n)-1], "Vendor out of stock") {
		t.Fatalf("requester notes: %v", n)
	}
	if s, _ := purchaseSpending(lt.db, time.Time{}, time.Time{}); s.ApprovedPaise != 0 || s.SpentPaise != 0 {
		t.Fatalf("cancelled request counted in spending: %+v", s)
	}
	if code, raw, _ := lt.send("GET", "/api/purchases?scope=approvals", mToken, "", nil); code != 200 || strings.Contains(string(raw), "Lidar") {
		t.Fatalf("cancelled request still in the approvals queue: %d %s", code, raw)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/receive", id), mToken, map[string]interface{}{"lines": []interface{}{}}); code != 409 {
		t.Fatalf("receiving a cancelled request: %d", code)
	}
}

// Actual unit costs from receipts add up to the request's actual cost when
// no order total was given; a typed-in order total wins.
func TestDBPurchaseActualCostFromReceipts(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	line := func() map[string]interface{} {
		return map[string]interface{}{"description": "Motor", "quantity": 4, "unit_cost_paise": 1000}
	}
	id, lines := lt.orderedPurchase(aToken, mToken, map[string]interface{}{}, line(), line())
	lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 2, "actual_unit_cost_paise": 1200})
	var r PurchaseRequest
	lt.db.First(&r, id)
	if r.ActualCostPaise != 2400 || !r.CostFromReceipts {
		t.Fatalf("after 2 at ₹12: %d %v", r.ActualCostPaise, r.CostFromReceipts)
	}
	lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 2}, map[string]interface{}{"line_id": lines[1].ID, "quantity": 4, "actual_unit_cost_paise": 900})
	lt.db.First(&r, id)
	if r.ActualCostPaise != 4800+3600 {
		t.Fatalf("after all: %d", r.ActualCostPaise)
	}
	if s, _ := purchaseSpending(lt.db, time.Time{}, time.Time{}); s.SpentPaise != 8400 {
		t.Fatalf("spending: %+v", s)
	}

	// With an order total, receipts don't change it.
	id, lines = lt.orderedPurchase(aToken, mToken, map[string]interface{}{"actual_cost_paise": 5000}, line())
	lt.receive(mToken, id, map[string]interface{}{"line_id": lines[0].ID, "quantity": 4, "actual_unit_cost_paise": 1500})
	r = PurchaseRequest{}
	lt.db.First(&r, id)
	if r.ActualCostPaise != 5000 || r.CostFromReceipts {
		t.Fatalf("order total overwritten: %d", r.ActualCostPaise)
	}
}

// Approve and Decline aren't offered on your own request (unless you are
// the only approver); other people's drafts are not found; requests per
// day are capped.
func TestDBPurchaseOwnRequestDraftsAndRateLimit(t *testing.T) {
	lt := newPeopleTest(t)
	_, aToken := lt.user("asha", "Student")
	_, mToken := lt.user("maya", "Lab Admin")
	lt.user("kiran", "Lab Admin")
	body := func(submit bool) map[string]interface{} {
		return map[string]interface{}{"reason": "x", "submit": submit, "lines": []map[string]interface{}{{"description": "Cable", "quantity": 1}}}
	}
	own := lt.purchase(mToken, body(true))
	_, out := lt.do("GET", fmt.Sprintf("/api/purchases/%d", own), mToken, nil)
	if acts := fmt.Sprint(out["actions"]); strings.Contains(acts, "approve") || strings.Contains(acts, "reject") {
		t.Fatalf("own request offers %s", acts)
	}
	if code, _ := lt.do("POST", fmt.Sprintf("/api/purchases/%d/approve", own), mToken, nil); code != 403 {
		t.Fatalf("approving own: %d", code)
	}

	draft := lt.purchase(aToken, body(false))
	if code, _ := lt.do("GET", fmt.Sprintf("/api/purchases/%d", draft), mToken, nil); code != 404 {
		t.Fatalf("an approver reading someone's draft: %d", code)
	}
	if code, _ := lt.do("GET", fmt.Sprintf("/api/purchases/%d", draft), aToken, nil); code != 200 {
		t.Fatalf("the requester reading their draft: %d", code)
	}

	for i := 1; i < maxPurchasesPerDay; i++ { // one already made
		lt.purchase(aToken, body(false))
	}
	if code, out := lt.do("POST", "/api/purchases", aToken, body(false)); code != 429 || !strings.Contains(fmt.Sprint(out["error"]), "Try again tomorrow") {
		t.Fatalf("request %d of the day: %d %v", maxPurchasesPerDay+1, code, out)
	}
}
