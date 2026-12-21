package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func robotForm(r Resource, extra map[string]interface{}) map[string]interface{} {
	body := map[string]interface{}{"name": r.Name, "lab": r.Lab, "max_hours": 4, "max_future_bookings": 3}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func TestDBQueueSwitchSaved(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("maya", "Lab Admin")
	robot := lt.mechRobot("jen6", false)
	path := fmt.Sprintf("/api/admin/resources/%d", robot.ID)

	if code, body := lt.do("PUT", path, staff, robotForm(robot, map[string]interface{}{
		"queue_enabled": true, "queue_start_within_minutes": 20, "queue_handover_minutes": 3,
		"queue_overrun_minutes": 8, "queue_check_minutes": 45, "queue_answer_minutes": 10,
	})); code != 200 {
		t.Fatalf("switching on: %d %v", code, body)
	}
	var got Resource
	lt.db.First(&got, robot.ID)
	if !got.QueueEnabled || got.QueueStartWithinMinutes != 20 || got.QueueHandoverMinutes != 3 ||
		got.QueueOverrunMinutes != 8 || got.QueueCheckMinutes != 45 || got.QueueAnswerMinutes != 10 {
		t.Fatalf("saved %+v", got)
	}

	// A form that doesn't know about the switch (an older page) leaves it alone.
	if code, body := lt.do("PUT", path, staff, robotForm(robot, nil)); code != 200 {
		t.Fatalf("plain edit: %d %v", code, body)
	}
	lt.db.First(&got, robot.ID)
	if !got.QueueEnabled || got.QueueStartWithinMinutes != 20 || got.QueueAnswerMinutes != 10 {
		t.Fatalf("a plain edit changed the switch or timings: %+v", got)
	}

	if code, _ := lt.do("PUT", path, staff, robotForm(robot, map[string]interface{}{"queue_enabled": false})); code != 200 {
		t.Fatal("switching off refused")
	}
	lt.db.First(&got, robot.ID)
	if got.QueueEnabled || got.QueueStartWithinMinutes != 20 {
		t.Fatalf("switching off: %+v", got)
	}
}

func TestDBQueueSwitchRefused(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("maya", "Lab Admin")
	_, student := lt.user("asha", "Student")
	robot := lt.mechRobot("jen6", false)
	path := fmt.Sprintf("/api/admin/resources/%d", robot.ID)

	if code, _ := lt.do("PUT", path, student, robotForm(robot, map[string]interface{}{"queue_enabled": true})); code != 403 {
		t.Fatalf("a student switched it on: %d", code)
	}
	for _, bad := range []interface{}{0, -5, 1441} {
		code, body := lt.do("PUT", path, staff, robotForm(robot, map[string]interface{}{"queue_handover_minutes": bad}))
		if code != 400 || body["error"] != "Each walk-in and queue time must be between 1 and 1440 minutes." {
			t.Fatalf("handover %v: %d %v", bad, code, body)
		}
	}
	var mocap Resource
	lt.db.First(&mocap, "slug = ?", LabMocap)
	code, body := lt.do("PUT", fmt.Sprintf("/api/admin/resources/%d", mocap.ID), staff, robotForm(mocap, map[string]interface{}{"queue_enabled": true}))
	if code != 400 || body["error"] != "Walk-in use and queue is only for Mech Lab robots." {
		t.Fatalf("Mocap Lab: %d %v", code, body)
	}
	// Moving a robot with the switch on to the Mocap Lab is refused too.
	lt.do("PUT", path, staff, robotForm(robot, map[string]interface{}{"queue_enabled": true}))
	if code, _ := lt.do("PUT", path, staff, map[string]interface{}{"name": robot.Name, "lab": LabMocap}); code != 400 {
		t.Fatalf("moved to the Mocap Lab with the switch on: %d", code)
	}
	var got Resource
	lt.db.First(&got, robot.ID)
	if got.Lab != LabMech || got.QueueHandoverMinutes != 5 {
		t.Fatalf("a refused save changed the robot: %+v", got)
	}
}

func TestDBQueueDefaults(t *testing.T) {
	lt := newLabTest(t)
	_, staff := lt.user("maya", "Lab Admin")

	// A robot saved before the columns existed gets the switch off and the
	// default timings.
	if err := lt.db.Exec("INSERT INTO resources (slug, name, lab, active) VALUES ('old', 'Old', 'mech', true)").Error; err != nil {
		t.Fatal(err)
	}
	var old Resource
	lt.db.First(&old, "slug = ?", "old")
	d := defaultQueueSettings()
	want := [5]int{d.StartWithinMinutes, d.HandoverMinutes, d.OverrunMinutes, d.CheckMinutes, d.AnswerMinutes}
	if old.QueueEnabled || [5]int{old.QueueStartWithinMinutes, old.QueueHandoverMinutes, old.QueueOverrunMinutes,
		old.QueueCheckMinutes, old.QueueAnswerMinutes} != want {
		t.Fatalf("old robot: %+v", old)
	}

	code, body := lt.do("POST", "/api/admin/resources", staff, map[string]interface{}{"slug": "new", "name": "New", "lab": LabMech})
	if code != 200 {
		t.Fatalf("new robot: %d %v", code, body)
	}
	var created Resource
	lt.db.First(&created, "slug = ?", "new")
	if created.QueueEnabled || [5]int{created.QueueStartWithinMinutes, created.QueueHandoverMinutes, created.QueueOverrunMinutes,
		created.QueueCheckMinutes, created.QueueAnswerMinutes} != want {
		t.Fatalf("new robot: %+v", created)
	}
}

func TestDBQueueOneSessionAndOnePlacePerRobot(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.mechRobot("jen6", false)
	other := lt.mechRobot("ur5", false)
	asha, _ := lt.user("asha", "Student")
	bala, _ := lt.user("bala", "Student")
	now := time.Now()

	if err := lt.db.Create(&RobotSession{ResourceID: robot.ID, UserID: asha.ID, StartedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := lt.db.Create(&RobotSession{ResourceID: robot.ID, UserID: bala.ID, StartedAt: now}).Error; err == nil {
		t.Fatal("a second running session on the same robot was saved")
	}
	if err := lt.db.Create(&RobotSession{ResourceID: other.ID, UserID: bala.ID, StartedAt: now}).Error; err != nil {
		t.Fatalf("a session on another robot: %v", err)
	}
	// Once the first one has ended, a new one can start.
	lt.db.Model(&RobotSession{}).Where("resource_id = ? AND user_id = ?", robot.ID, asha.ID).Update("ended_at", now)
	if err := lt.db.Create(&RobotSession{ResourceID: robot.ID, UserID: bala.ID, StartedAt: now}).Error; err != nil {
		t.Fatalf("a session after the last one ended: %v", err)
	}

	if err := lt.db.Create(&RobotQueueEntry{ResourceID: robot.ID, UserID: asha.ID, JoinedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := lt.db.Create(&RobotQueueEntry{ResourceID: robot.ID, UserID: asha.ID, JoinedAt: now}).Error; err == nil {
		t.Fatal("a second place in the same queue was saved")
	}
	if err := lt.db.Create(&RobotQueueEntry{ResourceID: robot.ID, UserID: bala.ID, JoinedAt: now}).Error; err != nil {
		t.Fatalf("someone else joining: %v", err)
	}
	lt.db.Model(&RobotQueueEntry{}).Where("resource_id = ? AND user_id = ?", robot.ID, asha.ID).Update("left_at", now)
	if err := lt.db.Create(&RobotQueueEntry{ResourceID: robot.ID, UserID: asha.ID, JoinedAt: now}).Error; err != nil {
		t.Fatalf("joining again after leaving: %v", err)
	}
}

// queueRobot makes a Mech Lab robot with walk-in use and queue switched on.
func (lt *labTest) queueRobot(slug string, approval bool) Resource {
	res := lt.mechRobot(slug, approval)
	lt.db.Model(&res).Update("queue_enabled", true)
	res.QueueEnabled = true
	return res
}

// approvedBooking puts an approved booking of res by u straight in the table.
func (lt *labTest) approvedBooking(res Resource, u User, start time.Time, length time.Duration) Booking {
	id := u.ID
	b := Booking{ResourceID: res.ID, UserID: &id, BookedBy: u.Name, Purpose: "Booking", StartTime: start, EndTime: start.Add(length), Status: BookingApproved}
	if err := lt.db.Create(&b).Error; err != nil {
		lt.t.Fatal(err)
	}
	return b
}

// sameTime compares a time read back from Postgres, which keeps microseconds.
func sameTime(a, b time.Time) bool {
	return a.Sub(b).Abs() < time.Millisecond
}

func sessionPath(res Resource, action string) string {
	return fmt.Sprintf("/api/resources/%s/session/%s", res.Slug, action)
}

func TestDBQueueStartAndStop(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	asha, ashaTok := lt.user("asha", "Student")
	_, balaTok := lt.user("bala", "Student")

	if code, body := lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 60}); code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	// Anyone, logged in or not, sees who is using it.
	code, status := lt.do("GET", "/api/resources/jen6/status", "", nil)
	session, _ := status["session"].(map[string]interface{})
	if code != 200 || session == nil || session["name"] != "asha" {
		t.Fatalf("status: %d %v", code, status)
	}
	if code, body := lt.do("POST", sessionPath(robot, "start"), balaTok, map[string]interface{}{"minutes": 30}); code != 409 || body["error"] != "asha is using jen6." {
		t.Fatalf("second start: %d %v", code, body)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "stop"), balaTok, nil); code != 409 {
		t.Fatal("bala stopped asha's session")
	}
	if code, body := lt.do("POST", sessionPath(robot, "stop"), ashaTok, nil); code != 200 {
		t.Fatalf("stop: %d %v", code, body)
	}
	var row RobotSession
	lt.db.First(&row)
	if row.UserID != asha.ID || row.EndedAt == nil || row.EndReason != QueueEndStopped || row.BookingID != nil {
		t.Fatalf("session row: %+v", row)
	}
	if _, status := lt.do("GET", "/api/resources/jen6/status", "", nil); status["session"] != nil {
		t.Fatalf("still in use after stopping: %v", status)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "start"), "", map[string]interface{}{"minutes": 30}); code != 401 {
		t.Fatalf("started without logging in: %d", code)
	}
}

func TestDBQueueOnlyWithTheSwitchOn(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.mechRobot("ur5", false)
	_, tok := lt.user("asha", "Student")
	if code, _ := lt.do("GET", "/api/resources/ur5/status", "", nil); code != 404 {
		t.Fatalf("status of a robot without the switch: %d", code)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "start"), tok, map[string]interface{}{"minutes": 30}); code != 404 {
		t.Fatalf("started a robot without the switch: %d", code)
	}
}

func TestDBQueueWalkInChecks(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", true)
	asha, ashaTok := lt.user("asha", "Student")
	_, profTok := lt.user("pria", "Prof")
	_, internTok := lt.user("ivan", "Intern")

	code, body := lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 30})
	if code != 409 || body["error"] != "jen6 needs approval, so you can only use it in your own approved booking." {
		t.Fatalf("student walking in on a robot that needs approval: %d %v", code, body)
	}
	// Her own approved booking is fine, from up to an hour before it.
	own := lt.approvedBooking(robot, asha, time.Now().Add(30*time.Minute), time.Hour)
	if code, body := lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{}); code != 200 {
		t.Fatalf("own booking: %d %v", code, body)
	}
	lt.do("POST", sessionPath(robot, "stop"), ashaTok, nil)
	lt.db.Delete(&own) // stopped before it began, so it is still hers; out of the way of the checks below

	// A prof's bookings are approved at once, so they may walk in.
	lt.db.Model(&robot).Update("requires_approval", false)
	if code, body := lt.do("POST", sessionPath(robot, "start"), profTok, map[string]interface{}{"minutes": 20}); code != 200 {
		t.Fatalf("prof: %d %v", code, body)
	}
	lt.do("POST", sessionPath(robot, "stop"), profTok, nil)

	// Robots booked through research threads need one with access.
	lt.db.Model(&robot).Update("requires_thread", true)
	code, body = lt.do("POST", sessionPath(robot, "start"), internTok, map[string]interface{}{"minutes": 20})
	if code != 409 || body["error"] != "Pick the research thread this session is for." {
		t.Fatalf("no thread: %d %v", code, body)
	}
	lt.db.Model(&robot).Update("requires_thread", false)

	// Two no-shows in 30 days pause walking in, as they pause booking.
	for i := 1; i <= 2; i++ {
		b := lt.approvedBooking(robot, asha, time.Now().Add(-time.Duration(48*i)*time.Hour), time.Hour)
		lt.db.Model(&b).Update("no_show", true)
	}
	code, body = lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 20})
	if code != 409 || !strings.Contains(fmt.Sprint(body["error"]), "missed 2 bookings") {
		t.Fatalf("paused student: %d %v", code, body)
	}
}

func TestDBQueueOneStartAtATime(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	var tokens []string
	for i := 0; i < 6; i++ {
		_, tok := lt.user(fmt.Sprintf("user%d", i), "Student")
		tokens = append(tokens, tok)
	}
	codes := make([]int, len(tokens))
	var wg sync.WaitGroup
	for i, tok := range tokens {
		wg.Add(1)
		go func(i int, tok string) {
			defer wg.Done()
			codes[i], _ = lt.do("POST", sessionPath(robot, "start"), tok, map[string]interface{}{"minutes": 30})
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
	var running int64
	lt.db.Model(&RobotSession{}).Where("ended_at IS NULL").Count(&running)
	if ok != 1 || running != 1 {
		t.Fatalf("%d starts went through and %d sessions are running, want 1 (%v)", ok, running, codes)
	}
}

func TestDBQueueReleasesBookingNobodyStarted(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	bala, _ := lt.user("bala", "Student")
	_, chitraTok := lt.user("chitra", "Student")
	_, staff := lt.user("maya", "Lab Admin")
	b := lt.approvedBooking(robot, bala, time.Now().Add(-20*time.Minute), 2*time.Hour)

	applyQueueRules(lt.db)
	applyQueueRules(lt.db) // twice changes nothing more
	var got Booking
	lt.db.First(&got, b.ID)
	if got.ReleasedAt == nil || got.BookedEndTime == nil || !sameTime(*got.BookedEndTime, b.EndTime) ||
		got.EndTime.After(time.Now()) || got.Status != BookingApproved {
		t.Fatalf("not released: %+v", got)
	}
	if notes := lt.notes(bala.ID); len(notes) != 1 || !strings.Contains(notes[0], "was released because you didn't start your session within 15 min") {
		t.Fatalf("bala's notifications: %v", notes)
	}

	// The rest of the slot is free to book.
	body := slot(time.Now().Add(30*time.Minute).Truncate(time.Minute), 1)
	body["resource"] = robot.Slug
	if code, out := lt.do("POST", "/api/bookings", chitraTok, body); code != 200 {
		t.Fatalf("booking the freed time: %d %v", code, out)
	}
	// The calendar shows it was released, and the no-show can still be
	// reported until the end it was booked with.
	lt.db.First(&got, b.ID)
	if pb := toPublicBookings([]Booking{got})[0]; pb.ReleasedAt == nil || pb.BookedEndTime == nil {
		t.Errorf("calendar entry: %+v", pb)
	}
	if code, out := lt.do("POST", fmt.Sprintf("/api/bookings/%d/no-show", b.ID), staff, nil); code != 200 {
		t.Fatalf("reporting the no-show: %d %v", code, out)
	}
}

func TestDBQueueReminderOnce(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	bala, _ := lt.user("bala", "Student")
	lt.approvedBooking(robot, bala, time.Now().Add(5*time.Minute), time.Hour)
	applyQueueRules(lt.db)
	applyQueueRules(lt.db)
	if notes := lt.notes(bala.ID); len(notes) != 1 || !strings.HasPrefix(notes[0], "Reminder: your booking of jen6 starts at") {
		t.Fatalf("bala's notifications: %v", notes)
	}
	var n Notification
	lt.db.First(&n)
	if n.Link != "/mechlab?robot=jen6" {
		t.Errorf("link %q", n.Link)
	}
}

func TestDBQueueStopFreesRestOfBooking(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	asha, tok := lt.user("asha", "Student")
	b := lt.approvedBooking(robot, asha, time.Now().Add(-5*time.Minute), time.Hour)

	if code, body := lt.do("POST", sessionPath(robot, "start"), tok, map[string]interface{}{}); code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	var row RobotSession
	lt.db.First(&row)
	var got Booking
	lt.db.First(&got, b.ID)
	if row.BookingID == nil || *row.BookingID != b.ID || got.SessionID == nil || *got.SessionID != row.ID || !sameTime(row.EstEnd, b.EndTime) {
		t.Fatalf("session %+v, booking %+v", row, got)
	}
	if code, body := lt.do("POST", sessionPath(robot, "stop"), tok, nil); code != 200 {
		t.Fatalf("stop: %d %v", code, body)
	}
	lt.db.First(&got, b.ID)
	if got.BookedEndTime == nil || !sameTime(*got.BookedEndTime, b.EndTime) || got.EndTime.After(time.Now()) || got.ReleasedAt != nil {
		t.Fatalf("booking after stopping early: %+v", got)
	}
	if canReportNoShow(got, time.Now().Add(20*time.Minute)) {
		t.Error("a booking that was used and stopped early can't be reported as a no-show")
	}
}

func TestDBQueueSwitchOffStopsWalkIn(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	asha, tok := lt.user("asha", "Student")
	_, staff := lt.user("maya", "Lab Admin")
	lt.do("POST", sessionPath(robot, "start"), tok, map[string]interface{}{"minutes": 60})

	if code, body := lt.do("PUT", fmt.Sprintf("/api/admin/resources/%d", robot.ID), staff, robotForm(robot, map[string]interface{}{"queue_enabled": false})); code != 200 {
		t.Fatalf("switching off: %d %v", code, body)
	}
	var row RobotSession
	lt.db.First(&row)
	if row.EndedAt == nil || row.EndReason != QueueEndSwitchedOff {
		t.Fatalf("session after switching off: %+v", row)
	}
	if notes := lt.notes(asha.ID); len(notes) != 1 || !strings.Contains(notes[0], "was switched off") {
		t.Fatalf("asha's notifications: %v", notes)
	}
}

func queuePath(res Resource, action string) string {
	return fmt.Sprintf("/api/resources/%s/queue/%s", res.Slug, action)
}

func TestDBQueueJoinAndLeave(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, ashaTok := lt.user("asha", "Student")
	bala, balaTok := lt.user("bala", "Student")
	_, chitraTok := lt.user("chitra", "Student")

	if code, body := lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{}); code != 409 || body["error"] != "jen6 is free. Tap Start session." {
		t.Fatalf("joining while free: %d %v", code, body)
	}
	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 60})
	if code, body := lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{}); code != 200 ||
		!strings.Contains(fmt.Sprint(body["message"]), "number 1") {
		t.Fatalf("join: %d %v", code, body)
	}
	if code, _ := lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{}); code != 409 {
		t.Fatal("joined twice")
	}
	lt.do("POST", queuePath(robot, "join"), chitraTok, map[string]interface{}{})
	_, status := lt.do("GET", "/api/resources/jen6/status", "", nil)
	queue, _ := status["queue"].([]interface{})
	next, _ := status["next"].(map[string]interface{})
	if len(queue) != 2 || next == nil || next["name"] != "bala" || next["waiting"] != false {
		t.Fatalf("status: %v", status)
	}
	if code, _ := lt.do("POST", queuePath(robot, "leave"), balaTok, nil); code != 200 {
		t.Fatal("leave")
	}
	var e RobotQueueEntry
	lt.db.Where("user_id = ?", bala.ID).First(&e)
	if e.LeftAt == nil || e.LeftReason != QueueLeftByThemselves {
		t.Fatalf("bala's entry: %+v", e)
	}
	if code, _ := lt.do("POST", queuePath(robot, "leave"), balaTok, nil); code != 409 {
		t.Fatal("left twice")
	}
	// Joining again after leaving is fine.
	if code, _ := lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{}); code != 200 {
		t.Fatal("joining again")
	}
}

func TestDBQueueJoinChecks(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", true)
	_, profTok := lt.user("pria", "Prof")
	_, ashaTok := lt.user("asha", "Student")
	lt.do("POST", sessionPath(robot, "start"), profTok, map[string]interface{}{"minutes": 60})
	code, body := lt.do("POST", queuePath(robot, "join"), ashaTok, map[string]interface{}{})
	if code != 409 || body["error"] != "jen6 needs approval, so you can only use it in your own approved booking." {
		t.Fatalf("student joining a robot that needs approval: %d %v", code, body)
	}
	if code, _ := lt.do("POST", queuePath(robot, "join"), "", map[string]interface{}{}); code != 401 {
		t.Fatal("joined without logging in")
	}
}

// The queue end to end: Bala is called when the robot frees, starts, and the
// next person who doesn't start in time loses the turn.
func TestDBQueueCalledThenMissedTurn(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, ashaTok := lt.user("asha", "Student")
	bala, balaTok := lt.user("bala", "Student")
	chitra, chitraTok := lt.user("chitra", "Student")

	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 60})
	lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{})
	lt.do("POST", queuePath(robot, "join"), chitraTok, map[string]interface{}{})
	lt.do("POST", sessionPath(robot, "stop"), ashaTok, nil)
	if notes := lt.notes(bala.ID); len(notes) != 1 || !strings.HasPrefix(notes[0], "Your turn: jen6 is free.") {
		t.Fatalf("bala's notifications: %v", notes)
	}
	if code, body := lt.do("POST", sessionPath(robot, "start"), balaTok, map[string]interface{}{"minutes": 30}); code != 200 {
		t.Fatalf("bala starts: %d %v", code, body)
	}
	var e RobotQueueEntry
	lt.db.Where("user_id = ?", bala.ID).First(&e)
	if e.LeftReason != QueueLeftStarted {
		t.Fatalf("bala's entry: %+v", e)
	}
	lt.do("POST", sessionPath(robot, "stop"), balaTok, nil)

	// Chitra is called now; 20 minutes pass without her starting.
	lt.db.Model(&RobotQueueEntry{}).Where("user_id = ? AND left_at IS NULL", chitra.ID).Update("called_at", time.Now().Add(-20*time.Minute))
	applyQueueRules(lt.db)
	var ce RobotQueueEntry
	lt.db.Where("user_id = ?", chitra.ID).First(&ce)
	if ce.LeftAt == nil || ce.LeftReason != QueueLeftMissedTurn {
		t.Fatalf("chitra's entry: %+v", ce)
	}
	if notes := lt.notes(chitra.ID); !strings.Contains(notes[len(notes)-1], "Your turn on jen6 passed") {
		t.Fatalf("chitra's notifications: %v", notes)
	}
}

// Notify, then the handover: the session stops a few minutes later and the
// waiting person is told the robot is free.
func TestDBQueueHandover(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	asha, ashaTok := lt.user("asha", "Student")
	bala, balaTok := lt.user("bala", "Student")

	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 30})
	lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{})
	// Asha is past the time she gave.
	lt.db.Model(&RobotSession{}).Where("ended_at IS NULL").Update("est_end", time.Now().Add(-time.Minute))
	if code, body := lt.do("POST", sessionPath(robot, "notify"), balaTok, nil); code != 200 {
		t.Fatalf("notify: %d %v", code, body)
	}
	var s RobotSession
	lt.db.First(&s)
	if s.StopsAt == nil || s.StopsAt.Sub(time.Now()) > 5*time.Minute || s.StopsAt.Sub(time.Now()) < 4*time.Minute {
		t.Fatalf("session stops at %v", s.StopsAt)
	}
	if notes := lt.notes(asha.ID); !strings.Contains(notes[len(notes)-1], "bala is waiting for jen6. Your session stops at") {
		t.Fatalf("asha's notifications: %v", notes)
	}

	// Asha asks for 15 more minutes; Bala, who is waiting, is asked and says yes.
	if code, body := lt.do("POST", sessionPath(robot, "extend"), ashaTok, nil); code != 200 || body["message"] != "Asked bala for 15 more minutes." {
		t.Fatalf("extend: %d %v", code, body)
	}
	_, status := lt.do("GET", "/api/resources/jen6/status", "", nil)
	if session, _ := status["session"].(map[string]interface{}); session["extend_asked_of"] != float64(bala.ID) {
		t.Fatalf("status: %v", status)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "answer-extend"), ashaTok, map[string]interface{}{"yes": true}); code != 409 {
		t.Fatal("asha answered her own request")
	}
	if code, body := lt.do("POST", sessionPath(robot, "answer-extend"), balaTok, map[string]interface{}{"yes": true}); code != 200 {
		t.Fatalf("answer: %d %v", code, body)
	}
	before := *s.StopsAt
	lt.db.First(&s)
	if s.StopsAt == nil || !sameTime(*s.StopsAt, before.Add(15*time.Minute)) || s.ExtendAskedOf != nil {
		t.Fatalf("after yes: %+v", s)
	}

	// The handover time passes: Asha's session stops and Bala is told.
	lt.db.Model(&RobotSession{}).Where("id = ?", s.ID).Update("stops_at", time.Now().Add(-time.Second))
	applyQueueRules(lt.db)
	lt.db.First(&s)
	if s.EndedAt == nil || s.EndReason != QueueEndHandedOver {
		t.Fatalf("session after the handover: %+v", s)
	}
	if notes := lt.notes(bala.ID); !strings.Contains(notes[len(notes)-1], "jen6 is free. Tap Start session by") {
		t.Fatalf("bala's notifications: %v", notes)
	}
	if code, body := lt.do("POST", sessionPath(robot, "start"), balaTok, map[string]interface{}{"minutes": 30}); code != 200 {
		t.Fatalf("bala starts: %d %v", code, body)
	}
}

// 15 more minutes stops at someone else's booking.
func TestDBQueueExtendStopsAtBooking(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, profTok := lt.user("pria", "Prof")
	asha, _ := lt.user("asha", "Student")
	b := lt.approvedBooking(robot, asha, time.Now().Add(40*time.Minute).Truncate(time.Minute), time.Hour)
	if code, body := lt.do("POST", sessionPath(robot, "start"), profTok, map[string]interface{}{"minutes": 30}); code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	code, body := lt.do("POST", sessionPath(robot, "extend"), profTok, nil)
	if code != 200 || !strings.Contains(fmt.Sprint(body["message"]), "when asha's booking starts") {
		t.Fatalf("extend: %d %v", code, body)
	}
	var s RobotSession
	lt.db.First(&s)
	if !sameTime(s.EstEnd, b.StartTime) {
		t.Fatalf("est end %v, booking at %v", s.EstEnd, b.StartTime)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "extend"), profTok, nil); code != 409 {
		t.Fatal("extended into asha's booking")
	}
}

// A booking comes first: the session gets the handover time to wrap up and
// stops when the booking starts.
func TestDBQueueBookingStopsSession(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	lt.db.Model(&robot).Update("queue_handover_minutes", 10)
	pria, profTok := lt.user("pria", "Prof")
	asha, _ := lt.user("asha", "Student")
	b := lt.approvedBooking(robot, asha, time.Now().Add(8*time.Minute).Truncate(time.Second), time.Hour)
	if code, body := lt.do("POST", sessionPath(robot, "start"), profTok, map[string]interface{}{"minutes": 5}); code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	var s RobotSession
	lt.db.First(&s)
	if s.StopsFor == nil || *s.StopsFor != b.ID || s.StopsAt == nil || !sameTime(*s.StopsAt, b.StartTime) {
		t.Fatalf("within 10 min of asha's booking pria wraps up: %+v", s)
	}
	if notes := lt.notes(pria.ID); len(notes) != 1 || !strings.Contains(notes[0], "asha's booking of jen6 starts at") {
		t.Fatalf("pria's notifications: %v", notes)
	}
	_, status := lt.do("GET", fmt.Sprintf("/api/resources/%s/status", robot.Slug), "", nil)
	if session, _ := status["session"].(map[string]interface{}); session["stops_for"] != "asha" {
		t.Errorf("status: %v", status["session"])
	}

	// Asha's booking starts.
	lt.db.Model(&Booking{}).Where("id = ?", b.ID).Update("start_time", time.Now().Add(-time.Second))
	applyQueueRules(lt.db)
	lt.db.First(&s, s.ID)
	if s.EndedAt == nil || s.EndReason != QueueEndForBooking {
		t.Fatalf("pria's session stops: %+v", s)
	}
	if notes := lt.notes(asha.ID); len(notes) == 0 || !strings.Contains(notes[len(notes)-1], "jen6 is free. Tap Start session by") {
		t.Errorf("asha's notifications: %v", notes)
	}
}

// Staff can stop a session and take someone out of the queue; nobody else can.
func TestDBQueueStaffControls(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, staffTok := lt.user("maya", "Lab Admin")
	asha, ashaTok := lt.user("asha", "Student")
	bala, balaTok := lt.user("bala", "Student")
	_, profTok := lt.user("pria", "Prof")
	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 60})
	lt.do("POST", queuePath(robot, "join"), balaTok, map[string]interface{}{})
	var entry RobotQueueEntry
	lt.db.First(&entry)

	for _, tok := range []string{balaTok, profTok} {
		if code, _ := lt.do("POST", sessionPath(robot, "end"), tok, nil); code != 403 {
			t.Fatalf("ending someone's session without being staff: %d", code)
		}
		if code, _ := lt.do("POST", queuePath(robot, "remove"), tok, map[string]interface{}{"id": entry.ID}); code != 403 {
			t.Fatalf("removing someone without being staff: %d", code)
		}
	}

	if code, body := lt.do("POST", queuePath(robot, "remove"), staffTok, map[string]interface{}{"id": entry.ID}); code != 200 || body["message"] != "Took bala out of the queue." {
		t.Fatalf("remove: %d %v", code, body)
	}
	lt.db.First(&entry, entry.ID)
	if entry.LeftAt == nil || entry.LeftReason != QueueLeftByStaff {
		t.Errorf("entry %+v", entry)
	}
	if notes := lt.notes(bala.ID); len(notes) == 0 || notes[len(notes)-1] != "maya took you out of the queue for jen6." {
		t.Errorf("bala's notifications: %v", notes)
	}
	if code, _ := lt.do("POST", queuePath(robot, "remove"), staffTok, map[string]interface{}{"id": entry.ID}); code != 409 {
		t.Error("removed twice")
	}

	if code, body := lt.do("POST", sessionPath(robot, "end"), staffTok, nil); code != 200 || body["message"] != "Stopped asha's session." {
		t.Fatalf("end: %d %v", code, body)
	}
	var s RobotSession
	lt.db.First(&s)
	if s.EndedAt == nil || s.EndReason != QueueEndByStaff {
		t.Errorf("session %+v", s)
	}
	if notes := lt.notes(asha.ID); len(notes) == 0 || notes[len(notes)-1] != "maya stopped your session on jen6." {
		t.Errorf("asha's notifications: %v", notes)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "end"), staffTok, nil); code != 409 {
		t.Error("ended a session that isn't running")
	}
}

// The calendar lists walk-in sessions, not sessions in a booking.
func TestDBQueueSessionsForCalendar(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	asha, ashaTok := lt.user("asha", "Student")
	bala, _ := lt.user("bala", "Student")
	b := lt.approvedBooking(robot, bala, time.Now().Add(-3*time.Hour), time.Hour)
	ended := time.Now().Add(-90 * time.Minute)
	lt.db.Create(&RobotSession{ResourceID: robot.ID, UserID: bala.ID, Name: "bala", BookingID: &b.ID, StartedAt: b.StartTime, EndedAt: &ended})
	// Started 20 min before its booking: that part shows.
	b2 := lt.approvedBooking(robot, bala, time.Now().Add(-6*time.Hour), time.Hour)
	ended2 := b2.EndTime
	lt.db.Create(&RobotSession{ResourceID: robot.ID, UserID: bala.ID, Name: "bala", BookingID: &b2.ID, StartedAt: b2.StartTime.Add(-20 * time.Minute), EndedAt: &ended2})
	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 60})

	from := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	to := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/resources/jen6/sessions?from=%s&to=%s", from, to), nil))
	var list []map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list) != 2 || list[1]["name"] != "asha" || list[1]["running"] != true || list[1]["user_id"] != float64(asha.ID) {
		t.Fatalf("sessions: %d %v", rec.Code, list)
	}
	if end, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(list[0]["end_time"])); list[0]["name"] != "bala" || list[0]["running"] != false || !sameTime(end, b2.StartTime) {
		t.Errorf("bala's early part ends when the booking starts: %v", list[0])
	}
}

// What the panel and calendar need: the overrun time, a started booking's
// deadline while someone else uses the robot, "How much longer?", how a
// session ended (for the person and staff), and past walk-ins once the
// switch is off.
func TestDBQueuePanelDetails(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, staffTok := lt.user("maya", "Lab Admin")
	_, ashaTok := lt.user("asha", "Student")
	bala, balaTok := lt.user("bala", "Student")
	b := lt.approvedBooking(robot, bala, time.Now().Add(-time.Minute), time.Hour)
	if code, body := lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 30}); code != 200 {
		t.Fatalf("start: %d %v", code, body)
	}
	_, status := lt.do("GET", "/api/resources/jen6/status", "", nil)
	next, _ := status["next"].(map[string]interface{})
	if status["overrun_minutes"] != float64(10) || next == nil {
		t.Fatalf("status: %v", status)
	}
	if by, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(next["start_by"])); !sameTime(by, b.StartTime.Add(15*time.Minute)) {
		t.Errorf("bala's booking is released at %v, not %v", next["start_by"], by)
	}
	if code, _ := lt.do("POST", sessionPath(robot, "estimate"), ashaTok, map[string]interface{}{"minutes": 60}); code != 409 {
		t.Error("bala's booking goes next, so no new time")
	}

	lt.do("POST", sessionPath(robot, "stop"), ashaTok, nil)
	var s RobotSession
	lt.db.First(&s)
	path := fmt.Sprintf("/api/robot-sessions/%d", s.ID)
	for _, tok := range []string{ashaTok, staffTok} {
		if code, body := lt.do("GET", path, tok, nil); code != 200 || body["end_reason"] != QueueEndStopped {
			t.Errorf("how it ended: %d %v", code, body)
		}
	}
	if code, _ := lt.do("GET", path, balaTok, nil); code != 403 {
		t.Errorf("someone else's session: %d", code)
	}

	lt.db.Delete(&b)
	lt.do("POST", sessionPath(robot, "start"), ashaTok, map[string]interface{}{"minutes": 30})
	if code, body := lt.do("POST", sessionPath(robot, "estimate"), ashaTok, map[string]interface{}{"minutes": 60}); code != 200 || !strings.HasPrefix(fmt.Sprint(body["message"]), "You have until about") {
		t.Fatalf("estimate: %d %v", code, body)
	}
	var s2 RobotSession
	lt.db.Where("ended_at IS NULL").First(&s2)
	if d := time.Until(s2.EstEnd); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("new end %v", s2.EstEnd)
	}

	lt.db.Model(&Resource{}).Where("id = ?", robot.ID).Update("queue_enabled", false)
	if code, _ := lt.do("GET", "/api/resources/jen6/status", "", nil); code != 404 {
		t.Errorf("status of a robot switched off: %d", code)
	}
	from := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	to := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	rec := httptest.NewRecorder()
	lt.router.ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/resources/jen6/sessions?from=%s&to=%s", from, to), nil))
	var list []map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list) != 2 {
		t.Errorf("past walk-ins stay on the calendar: %d %v", rec.Code, list)
	}
}

// Making a robot inactive stops its walk-in session, like switching off.
func TestDBQueueInactiveStopsWalkIn(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	_, staff := lt.user("maya", "Lab Admin")
	_, tok := lt.user("asha", "Student")
	lt.do("POST", sessionPath(robot, "start"), tok, map[string]interface{}{"minutes": 60})
	if code, _ := lt.do("PUT", fmt.Sprintf("/api/admin/resources/%d", robot.ID), staff, robotForm(robot, map[string]interface{}{"active": false})); code != 200 {
		t.Fatal("making it inactive")
	}
	var s RobotSession
	lt.db.First(&s)
	if s.EndedAt == nil || s.EndReason != QueueEndSwitchedOff {
		t.Errorf("session %+v", s)
	}
	// A start that got past the first check is refused under the lock.
	lt.db.Model(&Resource{}).Where("id = ?", robot.ID).Update("active", true)
	lt.db.Model(&Resource{}).Where("id = ?", robot.ID).Update("queue_enabled", false)
	_, refused, err := runQueue(lt.db, robot, func(q *queueLoad, now time.Time) (string, error) {
		t.Error("ran on a robot switched off")
		return "", nil
	})
	if err != nil || refused == nil {
		t.Errorf("refused %v, err %v", refused, err)
	}
}
