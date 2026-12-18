package main

import (
	"fmt"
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
