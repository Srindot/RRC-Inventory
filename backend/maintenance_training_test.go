package main

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func modelID(id uint) gorm.Model { return gorm.Model{ID: id} }

func day(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestNextDue(t *testing.T) {
	from := day("2026-01-31")
	for _, tc := range []struct {
		value int
		unit  string
		want  string
	}{
		{10, IntervalDays, "2026-02-10"},
		{2, IntervalWeeks, "2026-02-14"},
		{6, IntervalMonths, "2026-07-31"},
		{12, IntervalMonths, "2027-01-31"},
		{1, IntervalMonths, "2026-02-28"}, // not 3 Mar
		{13, IntervalMonths, "2027-02-28"},
	} {
		if got := nextDue(from, tc.value, tc.unit).Format("2006-01-02"); got != tc.want {
			t.Errorf("%d %s from %s: got %s, want %s", tc.value, tc.unit, from.Format("2006-01-02"), got, tc.want)
		}
	}
}

func TestScheduleStatusAndNotices(t *testing.T) {
	s := MaintenanceSchedule{NextDueOn: day("2026-06-10")}
	for _, tc := range []struct {
		now    time.Time
		status string
		notice bool
	}{
		{day("2026-05-01"), "current", false},
		{day("2026-05-28"), "due", false},                   // within two weeks
		{day("2026-06-10").Add(9 * time.Hour), "due", true}, // the due day itself
		{day("2026-06-11").Add(time.Hour), "overdue", true},
	} {
		if got := scheduleStatus(s, tc.now); got != tc.status {
			t.Errorf("%s: status %s, want %s", tc.now, got, tc.status)
		}
		if got := scheduleNeedsNotice(s, tc.now); got != tc.notice {
			t.Errorf("%s: notice %v, want %v", tc.now, got, tc.notice)
		}
	}
	sent := day("2026-06-10").Add(9 * time.Hour)
	s.NotifiedAt = &sent
	if scheduleNeedsNotice(s, sent.Add(6*24*time.Hour)) {
		t.Error("noticed again within a week")
	}
	if !scheduleNeedsNotice(s, sent.Add(7*24*time.Hour)) {
		t.Error("no weekly repeat while overdue")
	}
}

func TestTrainingStatus(t *testing.T) {
	now := day("2026-06-01")
	at := func(s string) *time.Time { v := day(s); return &v }
	revoked := now
	for _, tc := range []struct {
		rec  *TrainingRecord
		want string
	}{
		{nil, TrainingNotDone},
		{&TrainingRecord{}, TrainingCurrent},
		{&TrainingRecord{ExpiresAt: at("2027-01-01")}, TrainingCurrent},
		{&TrainingRecord{ExpiresAt: at("2026-06-20")}, TrainingExpiring},
		{&TrainingRecord{ExpiresAt: at("2026-06-01")}, TrainingExpiring}, // the last valid day
		{&TrainingRecord{ExpiresAt: at("2026-05-31")}, TrainingExpired},
		{&TrainingRecord{RevokedAt: &revoked}, TrainingNotDone},
	} {
		if got := trainingStatus(tc.rec, now); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.rec, got, tc.want)
		}
	}

	old := TrainingRecord{Model: modelID(1), UserID: 1, TrainingID: 1, ExpiresAt: at("2026-01-01")}
	renewed := TrainingRecord{Model: modelID(2), UserID: 1, TrainingID: 1, ExpiresAt: at("2027-01-01")}
	forever := TrainingRecord{Model: modelID(3), UserID: 1, TrainingID: 1, RevokedAt: &revoked}
	best := bestRecords([]TrainingRecord{old, forever, renewed})
	if got := best[userTraining{1, 1}].ID; got != 2 {
		t.Errorf("best record: got %d, want the renewed one (2)", got)
	}
}

// "Valid until 8 Dec" means through 8 Dec; validity months never spill into
// the next month.
func TestTrainingExpiryIsTheLastValidDay(t *testing.T) {
	tr := Training{ValidityMonths: 6}
	exp := trainingExpiry(tr, day("2026-08-31"))
	if got := exp.Format("2006-01-02"); got != "2027-02-28" {
		t.Errorf("31 Aug + 6 months: got %s, want 2027-02-28", got)
	}
	if got := trainingExpiry(Training{ValidityMonths: 1}, day("2028-01-31")).Format("2006-01-02"); got != "2028-02-29" {
		t.Errorf("leap year: got %s", got)
	}
	r := TrainingRecord{ExpiresAt: exp}
	if !recordValid(r, day("2027-02-28").Add(23*time.Hour+59*time.Minute)) {
		t.Error("refused late on the last valid day")
	}
	if recordValid(r, day("2027-03-01")) {
		t.Error("still valid the day after")
	}
}

func TestTrainingErrorNamesTheTraining(t *testing.T) {
	err := &TrainingRequiredError{Training: "Robot safety"}
	if got := trainingMessage(err, "book this"); got != "You need the 'Robot safety' training to book this. Ask a staff member." {
		t.Errorf("message: %q", got)
	}
	exp := day("2026-03-03")
	err = &TrainingRequiredError{Training: "Robot safety", ExpiredOn: &exp}
	if got := err.For("book this"); !strings.Contains(got, "expired at the end of 3 Mar 2026") || !strings.Contains(got, "Robot safety") {
		t.Errorf("expired message: %q", got)
	}
}
