package main

import (
	"fmt"
	"testing"
	"time"
)

func TestDBRobotReport(t *testing.T) {
	lt := newLabTest(t)
	robot := lt.queueRobot("jen6", false)
	lt.mechRobot("ur5", false) // switch off, never used: left out
	asha, ashaTok := lt.user("asha", "Student")
	bala, _ := lt.user("bala", "Student")

	// Three days ago, a Monday or not: times are local.
	day := midnight(time.Now()).AddDate(0, 0, -3)
	at := func(d, h, m int) time.Time {
		return day.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	}
	ptr := func(t time.Time) *time.Time { return &t }
	b := lt.approvedBooking(robot, bala, at(0, 14, 0), 2*time.Hour)
	sessions := []RobotSession{
		// A walk-in 10:00-11:30 for a thread
		{ResourceID: robot.ID, UserID: asha.ID, Name: "asha", ThreadName: "Grasping", StartedAt: at(0, 10, 0), EndedAt: ptr(at(0, 11, 30))},
		// Bala's booking, used 14:00-16:00
		{ResourceID: robot.ID, UserID: bala.ID, Name: "bala", BookingID: &b.ID, StartedAt: at(0, 14, 0), EndedAt: ptr(at(0, 16, 0))},
		// A walk-in over midnight, 23:00-01:00
		{ResourceID: robot.ID, UserID: asha.ID, Name: "asha", StartedAt: at(0, 23, 0), EndedAt: ptr(at(1, 1, 0))},
	}
	for i := range sessions {
		if err := lt.db.Create(&sessions[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Bala waited 20 min in the queue before starting.
	lt.db.Create(&RobotQueueEntry{ResourceID: robot.ID, UserID: bala.ID, Name: "bala", JoinedAt: at(1, 9, 0), LeftAt: ptr(at(1, 9, 20)), LeftReason: QueueLeftStarted})
	// A booking released after nobody started it: 1 h booked.
	released := lt.approvedBooking(robot, bala, at(1, 12, 0), time.Hour)
	lt.db.Model(&released).Updates(map[string]interface{}{"released_at": at(1, 12, 15), "end_time": at(1, 12, 15), "booked_end_time": at(1, 13, 0)})

	// The last 90 days, as the Reports page opens: week by week.
	now := time.Now()
	robots, err := robotReport(lt.db, midnight(now).AddDate(0, 0, -90), midnight(now).AddDate(0, 0, 1), now)
	if err != nil || len(robots) != 1 {
		t.Fatalf("robots: %v %+v", err, robots)
	}
	u := robots[0]
	if u.Name != "jen6" || u.Hours != 5.5 || u.WalkInHours != 3.5 || u.Sessions != 3 || u.People != 2 ||
		u.AvgWaitMinutes != 20 || u.UnusedHours != 1 || u.Period != "week" {
		t.Errorf("totals: %+v", u)
	}
	wd := func(d int) int { return (int(at(d, 0, 0).Weekday()) + 6) % 7 }
	if u.Busy[wd(0)][10] != 1 || u.Busy[wd(0)][11] != 0.5 || u.Busy[wd(1)][0] != 1 {
		t.Errorf("busy times: %v %v", u.Busy[wd(0)], u.Busy[wd(1)])
	}
	if fmt.Sprint(u.ByPerson) != "[{asha 3.5} {bala 2}]" || fmt.Sprint(u.ByThread) != "[{Grasping 1.5}]" {
		t.Errorf("by person %v, by thread %v", u.ByPerson, u.ByThread)
	}

	// The last two weeks, day by day: the hours land on the right days.
	robots, _ = robotReport(lt.db, day.AddDate(0, 0, -10), midnight(now).AddDate(0, 0, 1), now)
	u = robots[0]
	if u.Period != "day" || len(u.Periods) != 14 {
		t.Fatalf("periods: %v %d", u.Period, len(u.Periods))
	}
	if p := u.Periods[10]; p.Start != day.Format("2006-01-02") || p.BookedHours != 2 || p.WalkInHours != 2.5 {
		t.Errorf("first day: %+v", p)
	}
	if p := u.Periods[11]; p.WalkInHours != 1 {
		t.Errorf("the next day: %+v", p)
	}
	rows, _ := reportCSV(Report{Robots: robots}, "robots")
	if len(rows) != 15 || fmt.Sprint(rows[11]) != fmt.Sprintf("[jen6 %s 2.0 2.5]", day.Format("2006-01-02")) {
		t.Errorf("csv: %v", rows[11])
	}

	// Only staff with view_reports see reports.
	if code, _ := lt.do("GET", "/api/reports", ashaTok, nil); code != 403 {
		t.Errorf("a student read the reports: %d", code)
	}
}
