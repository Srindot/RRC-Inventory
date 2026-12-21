package main

// The Robot Use part of the reports: how the Mech Lab robots with walk-in use
// and queue were used, from their sessions (robot_sessions). A robot has a
// handful of sessions a day, so they are read and added up here rather than
// in SQL: a session's time is split by hour, so a session over midnight
// counts on both days.

import (
	"sort"
	"time"

	"gorm.io/gorm"
)

type RobotHoursRow struct {
	Name  string  `json:"name"`
	Hours float64 `json:"hours"`
}

// RobotPeriod is one bar of the chart: a day, or a week (from Monday) for
// ranges longer than two months.
type RobotPeriod struct {
	Start       string  `json:"start"` // YYYY-MM-DD
	BookedHours float64 `json:"booked_hours"`
	WalkInHours float64 `json:"walk_in_hours"`
}

type RobotUsage struct {
	Name           string          `json:"name"`
	Hours          float64         `json:"hours"` // used: sessions, booked or not
	WalkInHours    float64         `json:"walk_in_hours"`
	Sessions       int             `json:"sessions"`
	People         int             `json:"people"`
	AvgWaitMinutes int             `json:"avg_wait_minutes"` // from joining the queue to starting; 0 if nobody did
	UnusedHours    float64         `json:"unused_hours"`     // booked, but released or reported as a no-show
	Period         string          `json:"period"`           // "day" or "week"
	Periods        []RobotPeriod   `json:"periods"`
	Busy           [7][24]float64  `json:"busy"` // hours used by weekday (0 is Monday) and hour of the day
	ByPerson       []RobotHoursRow `json:"by_person"`
	ByThread       []RobotHoursRow `json:"by_thread"`
}

// robotWeeklyAfter is the longest range shown day by day.
const robotWeeklyAfter = 62 * 24 * time.Hour

func midnight(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// robotReport covers Mech Lab robots with walk-in use and queue switched on,
// and any other robot with sessions in [from, to); zero means open.
func robotReport(db *gorm.DB, from, to, now time.Time) ([]RobotUsage, error) {
	if to.IsZero() || to.After(now) {
		to = now
	}
	var robots []Resource
	if err := db.Where("lab = ? AND (queue_enabled = ? OR id IN (?))", LabMech, true,
		inRange(db.Model(&RobotSession{}).Select("resource_id"), "started_at", from, to)).
		Order("name").Find(&robots).Error; err != nil {
		return nil, err
	}
	out := []RobotUsage{}
	for _, res := range robots {
		u, err := robotUsage(db, res, from, to, now)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

func robotUsage(db *gorm.DB, res Resource, from, to, now time.Time) (RobotUsage, error) {
	u := RobotUsage{Name: res.Name, Period: "day", Periods: []RobotPeriod{}, ByPerson: []RobotHoursRow{}, ByThread: []RobotHoursRow{}}

	// Sessions that overlap the range; only the part inside it counts.
	q := db.Where("resource_id = ? AND started_at < ? AND (ended_at IS NULL OR ended_at > ?)", res.ID, to, from)
	var sessions []RobotSession
	if err := q.Order("started_at").Find(&sessions).Error; err != nil {
		return u, err
	}
	// The chart's bars, from the first day of the range (or the first
	// session, if the range is open) to today.
	first := midnight(to)
	if !from.IsZero() {
		first = midnight(from)
	} else if len(sessions) > 0 {
		first = midnight(sessions[0].StartedAt)
	}
	step := func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }
	if to.Sub(first) > robotWeeklyAfter {
		u.Period = "week"
		first = first.AddDate(0, 0, -((int(first.Weekday()) + 6) % 7))
		step = func(t time.Time) time.Time { return t.AddDate(0, 0, 7) }
	}
	index := map[string]int{}
	for t := first; t.Before(to); t = step(t) {
		index[t.Format("2006-01-02")] = len(u.Periods)
		u.Periods = append(u.Periods, RobotPeriod{Start: t.Format("2006-01-02")})
	}
	periodOf := func(t time.Time) *RobotPeriod {
		d := midnight(t)
		if u.Period == "week" {
			d = d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
		}
		if i, ok := index[d.Format("2006-01-02")]; ok {
			return &u.Periods[i]
		}
		return nil
	}

	people := map[uint]bool{}
	byPerson := map[uint]*RobotHoursRow{}
	byThread := map[string]*RobotHoursRow{}
	for _, s := range sessions {
		start, end := s.StartedAt, now
		if s.EndedAt != nil {
			end = *s.EndedAt
		}
		start, end = later(start, from), earlier(end, to)
		if !end.After(start) {
			continue
		}
		if !s.StartedAt.Before(from) {
			u.Sessions++
		}
		people[s.UserID] = true
		hours := end.Sub(start).Hours()
		u.Hours += hours
		if s.BookingID == nil {
			u.WalkInHours += hours
		}
		if byPerson[s.UserID] == nil {
			byPerson[s.UserID] = &RobotHoursRow{}
		}
		byPerson[s.UserID].Name = s.Name // the latest name
		byPerson[s.UserID].Hours += hours
		if s.ThreadName != "" {
			if byThread[s.ThreadName] == nil {
				byThread[s.ThreadName] = &RobotHoursRow{Name: s.ThreadName}
			}
			byThread[s.ThreadName].Hours += hours
		}
		// Hour by hour, for the chart and the busy times.
		for t := start; t.Before(end); {
			lt := t.Local()
			next := earlier(time.Date(lt.Year(), lt.Month(), lt.Day(), lt.Hour(), 0, 0, 0, time.Local).Add(time.Hour), end)
			if !next.After(t) {
				next = earlier(t.Add(time.Hour), end) // a clock change; not in Asia/Kolkata
			}
			h := next.Sub(t).Hours()
			u.Busy[(int(lt.Weekday())+6)%7][lt.Hour()] += h
			if p := periodOf(t); p != nil {
				if s.BookingID == nil {
					p.WalkInHours += h
				} else {
					p.BookedHours += h
				}
			}
			t = next
		}
	}
	u.People = len(people)

	// Waiting: people who started from the queue.
	var wait struct{ Minutes float64 }
	if err := inRange(db.Model(&RobotQueueEntry{}).Where("resource_id = ? AND left_reason = ?", res.ID, QueueLeftStarted),
		"joined_at", from, to).Select("COALESCE(AVG(EXTRACT(EPOCH FROM left_at - joined_at)) / 60, 0) AS minutes").
		Scan(&wait).Error; err != nil {
		return u, err
	}
	u.AvgWaitMinutes = int(wait.Minutes + 0.5)

	// Booked time nobody used: released, or reported as a no-show. A
	// released booking keeps the end it was booked with.
	if err := inRange(db.Model(&Booking{}).Where("resource_id = ? AND status = ? AND (released_at IS NOT NULL OR no_show)",
		res.ID, BookingApproved), "start_time", from, to).
		Select("COALESCE(SUM(EXTRACT(EPOCH FROM COALESCE(booked_end_time, end_time) - start_time)) / 3600, 0)").
		Scan(&u.UnusedHours).Error; err != nil {
		return u, err
	}

	u.ByPerson = topHours(byPerson)
	u.ByThread = topHours(byThread)
	u.Hours, u.WalkInHours, u.UnusedHours = round1(u.Hours), round1(u.WalkInHours), round1(u.UnusedHours)
	for i := range u.Periods {
		p := &u.Periods[i]
		p.BookedHours, p.WalkInHours = round1(p.BookedHours), round1(p.WalkInHours)
	}
	for d := range u.Busy {
		for h := range u.Busy[d] {
			u.Busy[d][h] = round1(u.Busy[d][h])
		}
	}
	return u, nil
}

// topHours is the 5 rows with the most hours.
func topHours[K comparable](rows map[K]*RobotHoursRow) []RobotHoursRow {
	out := []RobotHoursRow{}
	for _, r := range rows {
		out = append(out, RobotHoursRow{Name: r.Name, Hours: round1(r.Hours)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hours != out[j].Hours {
			return out[i].Hours > out[j].Hours
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
