package main

// Tests for the use-and-queue rules in robot_queue_rules.go. No database: a
// queueWorld holds one robot's state and a clock the test moves on.

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	asha   uint = 1
	bala   uint = 2
	chitra uint = 3
	dev    uint = 4
)

var queueNames = map[uint]string{asha: "Asha", bala: "Bala", chitra: "Chitra", dev: "Dev"}

type queueWorld struct {
	t   *testing.T
	st  *queueState
	now time.Time
}

func newQueueWorld(t *testing.T) *queueWorld {
	return &queueWorld{
		t:   t,
		st:  &queueState{Robot: "Jen 6 station", Settings: defaultQueueSettings()},
		now: time.Date(2026, 12, 17, 11, 0, 0, 0, time.Local),
	}
}

// wait moves the clock on by m minutes, applying the rules every 30 seconds
// as the server's loop does.
func (w *queueWorld) wait(m int) {
	end := w.now.Add(minutes(m))
	for w.now.Before(end) {
		w.now = w.now.Add(30 * time.Second)
		w.st.applyDueRules(w.now)
	}
}

// book adds an approved booking starting in so many minutes.
func (w *queueWorld) book(user uint, in, length int) *queueBooking {
	b := &queueBooking{ID: uint(len(w.st.Bookings) + 1), UserID: user, Name: queueNames[user],
		Start: w.now.Add(minutes(in)), End: w.now.Add(minutes(in + length))}
	w.st.Bookings = append(w.st.Bookings, b)
	return b
}

// start is user tapping Start session and picking a length.
func (w *queueWorld) start(user uint, m int) (string, error) {
	return w.st.start(user, queueNames[user], m, nil, w.now)
}

// arrive is user tapping Notify while the robot is in use.
func (w *queueWorld) arrive(user uint) (string, error) {
	return w.st.notifyArrival(user, w.now)
}

func (w *queueWorld) join(user uint) (string, error) {
	return w.st.join(user, queueNames[user], w.now)
}

// must fails the test if an action that should work was refused.
func (w *queueWorld) must(msg string, err error) string {
	w.t.Helper()
	if err != nil {
		w.t.Fatalf("unexpected refusal: %v", err)
	}
	return msg
}

// last is the latest notification to user, or "".
func (w *queueWorld) last(user uint) string {
	for i := len(w.st.Notices) - 1; i >= 0; i-- {
		if w.st.Notices[i].UserID == user {
			return w.st.Notices[i].Text
		}
	}
	return ""
}

func (w *queueWorld) using() uint {
	if w.st.Session == nil {
		return 0
	}
	return w.st.Session.UserID
}

func TestQueueStartAndStop(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	if w.using() != asha {
		t.Fatal("Asha should be using the robot")
	}
	if _, err := w.start(bala, 30); err == nil {
		t.Error("nobody starts while Asha is using it")
	}
	if _, err := w.arrive(bala); err == nil {
		t.Error("Bala isn't next, so can't notify Asha")
	}
	if _, err := w.st.stop(bala, w.now); err == nil {
		t.Error("only the person using it can stop the session")
	}
	w.must(w.st.stop(asha, w.now))
	if w.using() != 0 || len(w.st.Ended) != 1 || w.st.Ended[0].EndReason != QueueEndStopped {
		t.Error("Stop session should end the session and keep it for history")
	}
}

func TestQueueRejectsBadLengths(t *testing.T) {
	w := newQueueWorld(t)
	if _, err := w.start(asha, 2); err == nil {
		t.Error("2 minutes is too short")
	}
	w.st.Settings.MaxHours = 4
	if _, err := w.start(asha, 5*60); err == nil {
		t.Error("longer than the robot's longest booking")
	}
	w.must(w.start(asha, 4*60))
}

func TestQueueWalkInStaysClearOfBookings(t *testing.T) {
	w := newQueueWorld(t)
	w.book(chitra, 45, 60)
	if _, err := w.start(asha, 60); err == nil || !strings.Contains(err.Error(), "up to 45 min") {
		t.Fatalf("Chitra has booked from 11:45, got %v", err)
	}
	msg := w.must(w.start(asha, 40))
	if !strings.Contains(msg, "Chitra has booked it from 11:45") {
		t.Errorf("Asha should be warned about Chitra's booking, got %q", msg)
	}

	w = newQueueWorld(t)
	w.book(chitra, 3, 60)
	if _, err := w.start(asha, 5); err == nil {
		t.Error("too close to Chitra's booking for even 5 min")
	}

	w = newQueueWorld(t)
	w.book(chitra, 120, 60)
	if msg := w.must(w.start(asha, 30)); strings.Contains(msg, "Chitra") {
		t.Errorf("no warning when the booking is far off, got %q", msg)
	}

	w = newQueueWorld(t)
	visitor := &queueBooking{ID: 9, Name: "Visitor (via Lab Admin)", Start: w.now.Add(30 * time.Minute), End: w.now.Add(90 * time.Minute)}
	w.st.Bookings = append(w.st.Bookings, visitor)
	if _, err := w.start(asha, 60); err == nil {
		t.Error("a booking made on someone's behalf still holds its time")
	}
}

func TestQueueWalkInLimit(t *testing.T) {
	w := newQueueWorld(t)
	if limit, nb := w.st.walkInLimit(asha, w.now); limit != 12*time.Hour || nb != nil {
		t.Errorf("no bookings: the robot's longest session, got %v", limit)
	}
	w.book(chitra, 45, 60)
	w.book(asha, 20, 10) // Asha's own booking doesn't limit Asha
	if limit, nb := w.st.walkInLimit(asha, w.now); limit != 45*time.Minute || nb == nil || nb.UserID != chitra {
		t.Errorf("until Chitra's booking, got %v", limit)
	}
}

func TestQueueCallsFirstPersonWhenFree(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	w.must(w.join(bala))
	if w.st.Queue[0].CalledAt != nil {
		t.Error("nobody is called while the robot is in use")
	}
	w.must(w.st.stop(asha, w.now))
	if w.st.Queue[0].CalledAt == nil || !strings.Contains(w.last(bala), "Your turn") {
		t.Error("Bala should be called when Asha stops")
	}
	w.must(w.start(bala, 30))
	if w.using() != bala || len(w.st.Queue) != 0 {
		t.Error("Bala starts and leaves the queue")
	}
}

func TestQueueTurnPassesOn(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	w.must(w.join(bala))
	w.must(w.join(chitra))
	w.must(w.st.stop(asha, w.now))
	w.wait(14)
	if len(w.st.Queue) != 2 {
		t.Fatal("Bala still has time to start")
	}
	w.wait(2)
	if len(w.st.Queue) != 1 || w.st.Queue[0].UserID != chitra || w.st.Queue[0].CalledAt == nil {
		t.Fatal("Bala's turn should pass to Chitra, who is called")
	}
	if !strings.Contains(w.last(bala), "passed") || w.st.Left[0].LeftReason != QueueLeftMissedTurn {
		t.Error("Bala should be told the turn passed")
	}
}

func TestQueueHandover(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.wait(45) // past Asha's estimate, but Bala isn't here: Asha carries on
	if w.st.Session.StopsAt != nil {
		t.Fatal("nobody is waiting yet, so no handover")
	}
	w.must(w.arrive(bala))
	if w.st.Session.StopsAt == nil || !w.st.Session.StopsAt.Equal(w.now.Add(5*time.Minute)) {
		t.Fatal("Asha's session should stop 5 min after Bala arrives")
	}
	if !strings.Contains(w.last(asha), "Your session stops at") || !strings.Contains(w.last(bala), "Then tap Start session") {
		t.Error("both should be told")
	}
	if _, err := w.arrive(bala); err == nil {
		t.Error("Asha already knows")
	}
	w.wait(4)
	if w.using() != asha {
		t.Fatal("Asha keeps the robot for the 5 min")
	}
	w.wait(1)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndHandedOver {
		t.Fatal("after 5 min Asha's session stops")
	}
	if !strings.Contains(w.last(asha), "stopped because Bala is waiting") || !strings.Contains(w.last(bala), "is free. Tap Start session by 12:05") {
		t.Errorf("both should be told, got %q", w.last(bala))
	}
	if _, err := w.start(dev, 30); err == nil {
		t.Error("Bala is waiting at the robot: Dev must not start ahead")
	}
	w.must(w.start(bala, 60))
	if w.using() != bala || len(w.st.Queue) != 0 {
		t.Error("Bala starts, and leaves the queue")
	}
}

func TestQueueWaitingPersonMustStartInTime(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.join(chitra))
	w.wait(30)
	w.must(w.arrive(bala))
	w.wait(5) // Asha's session stops; Bala walked away meanwhile
	w.wait(15)
	if w.st.queuePosition(bala) != 0 || w.st.Queue[0].UserID != chitra || w.st.Queue[0].CalledAt == nil {
		t.Error("Bala's turn passes to Chitra 15 min after the robot was free")
	}
}

func TestQueueHandoverCalledOffAsksToCarryOn(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.wait(31)
	w.must(w.arrive(bala))
	w.must(w.st.leave(bala, w.now))
	if w.st.Session.StopsAt != nil || w.st.Session.AnswerBy == nil || !strings.Contains(w.last(asha), "carry on") {
		t.Fatal("nobody waits any more: Asha is asked whether to carry on")
	}
	w.wait(9)
	if w.using() != asha {
		t.Fatal("Asha has 10 min to answer")
	}
	w.must(w.st.stillUsing(asha, w.now))
	w.wait(30)
	if w.using() != asha {
		t.Error("Asha said yes, so carries on")
	}

	w = newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.wait(31)
	w.must(w.arrive(bala))
	w.must(w.st.leave(bala, w.now))
	w.wait(10)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndNoAnswer {
		t.Error("no answer in 10 min stops the session")
	}
}

func TestQueueNoCuttingShortBeforeTheEstimate(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	w.must(w.join(bala))
	if msg := w.must(w.arrive(bala)); !strings.Contains(msg, "session stops at 12:05") {
		t.Errorf("Bala should be told when, got %q", msg)
	}
	if !strings.Contains(w.last(asha), "your session stops at 12:05") {
		t.Errorf("Asha should be told, got %q", w.last(asha))
	}
	w.wait(20)
	if w.st.Session.StopsAt != nil {
		t.Fatal("someone from the queue waits for Asha's estimate")
	}
	w.wait(40)
	if w.st.Session.StopsAt == nil || !w.st.Session.StopsAt.Equal(w.now.Add(5*time.Minute)) {
		t.Error("at Asha's estimate the handover starts")
	}
}

func TestQueueBookingTimeBeatsTheEstimate(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(chitra, 0, 60) // started, but Chitra isn't here
	w.must(w.start(asha, 60))  // out of turn
	w.wait(10)
	w.must(w.arrive(chitra))
	if w.st.Session.StopsAt == nil || !w.st.Session.StopsAt.Equal(w.now.Add(5*time.Minute)) {
		t.Fatal("a booking's time comes before Asha's estimate")
	}
	w.wait(5)
	w.must(w.start(chitra, 0))
	if w.using() != chitra || w.st.Session.BookingID != b.ID || !w.st.Session.EstEnd.Equal(b.End) {
		t.Error("Chitra's session runs to the end of the booking")
	}
}

func TestQueueBookingStopsTheSession(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(chitra, 30, 60) // 11:30
	w.must(w.start(asha, 20))
	w.wait(24)
	if w.st.Session.StopsAt != nil {
		t.Fatal("11:24: too early to wrap up")
	}
	w.wait(1)
	s := w.st.Session
	if s.StopsAt == nil || !s.StopsAt.Equal(b.Start) || s.StopsFor != b.ID ||
		w.last(asha) != "Chitra's booking of Jen 6 station starts at 11:30. Your session stops then." {
		t.Fatalf("11:25: Asha wraps up: %v, %q", s.StopsAt, w.last(asha))
	}
	if _, err := w.st.extend(asha, w.now); err == nil {
		t.Error("no more time into Chitra's booking")
	}
	w.wait(4)
	if w.using() != asha {
		t.Fatal("not before 11:30")
	}
	w.wait(1)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndForBooking ||
		w.last(asha) != "Your session on Jen 6 station stopped because Chitra's booking started." {
		t.Fatalf("11:30: Asha's session stops: %q", w.last(asha))
	}
	if !strings.Contains(w.last(chitra), "is free. Tap Start session by 11:45") {
		t.Errorf("Chitra is told the robot is free: %q", w.last(chitra))
	}
	for _, n := range w.st.Notices {
		if n.UserID == chitra && strings.Contains(n.Text, "Notify") {
			t.Errorf("Chitra needn't tap Notify: %q", n.Text)
		}
	}
	w.must(w.start(chitra, 0))
	if w.st.Session.BookingID != b.ID {
		t.Error("Chitra starts her booking")
	}
}

func TestQueueBookingStopsABookedSession(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 0, 60)
	w.book(chitra, 60, 60) // straight after Bala's
	w.must(w.start(bala, 0))
	w.wait(55)
	if w.st.Session.StopsFor == 0 {
		t.Fatal("11:55: Bala wraps up")
	}
	w.wait(5)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndForBooking {
		t.Error("12:00: Bala's session stops, without the usual 10 min overrun")
	}
}

func TestQueueBookingStopOff(t *testing.T) {
	// The booking is cancelled before it starts.
	w := newQueueWorld(t)
	w.book(chitra, 30, 60)
	w.must(w.start(asha, 20))
	w.wait(26)
	w.st.Bookings = nil
	w.wait(1)
	s := w.st.Session
	if s == nil || s.StopsAt != nil || s.StopsFor != 0 || !strings.Contains(w.last(asha), "cancelled or moved, so you can carry on") {
		t.Fatalf("Asha carries on: %q", w.last(asha))
	}
	w.wait(10)
	if w.using() != asha {
		t.Error("nothing stops Asha now")
	}

	// It is moved an hour later: Asha is told again in time for it.
	w = newQueueWorld(t)
	b := w.book(chitra, 30, 60)
	w.must(w.start(asha, 20))
	w.wait(26)
	b.Start, b.End = b.Start.Add(time.Hour), b.End.Add(time.Hour)
	w.wait(1)
	if w.st.Session.StopsAt != nil {
		t.Fatal("moved: Asha carries on")
	}
	w.wait(33) // 12:00: the hourly "Still using it?"
	w.must(w.st.stillUsing(asha, w.now))
	w.wait(25) // 12:25
	if w.st.Session.StopsFor != b.ID {
		t.Error("5 min before the new time, Asha wraps up again")
	}

	// It is moved 2 min later, still within the handover time: Asha stops
	// at the new time.
	w = newQueueWorld(t)
	b = w.book(chitra, 30, 60)
	w.must(w.start(asha, 20))
	w.wait(28)
	b.Start, b.End = b.Start.Add(2*time.Minute), b.End.Add(2*time.Minute)
	w.wait(2) // 11:30
	if w.using() != asha || !w.st.Session.StopsAt.Equal(b.Start) {
		t.Fatal("Asha carries on until 11:32")
	}
	w.wait(2)
	if w.using() != 0 {
		t.Error("11:32: Asha's session stops for Chitra's booking")
	}
}

func TestQueueBookingStopForSomeoneWithoutAnAccount(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(chitra, 30, 60)
	b.UserID, b.Name = 0, "A visitor"
	w.must(w.start(asha, 20))
	w.wait(30)
	if w.using() != 0 || w.last(asha) != "Your session on Jen 6 station stopped because A visitor's booking started." {
		t.Errorf("a booking made on someone's behalf comes first too: %q", w.last(asha))
	}
}

func TestQueueGivenTimeStopsAtBooking(t *testing.T) {
	w := newQueueWorld(t)
	w.book(chitra, 40, 60) // 11:40
	w.must(w.start(asha, 25))
	w.must(w.join(bala))
	w.must(w.arrive(bala))
	w.wait(25) // 11:25: Asha's session stops at 11:30
	w.must(w.st.extend(asha, w.now))
	msg := w.must(w.st.answerExtend(bala, true, w.now))
	s := w.st.Session
	if !s.EstEnd.Equal(w.now.Add(15*time.Minute)) || !s.StopsAt.Equal(w.now.Add(15*time.Minute)) || msg != "Thanks. Asha has until 11:40." {
		t.Errorf("15 more minutes from 11:30 would run into Chitra's booking: %v %v %q", s.EstEnd, s.StopsAt, msg)
	}
	w.wait(15)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndForBooking {
		t.Errorf("11:40: Asha's session stops for Chitra's booking, not carry on into it: %q", w.last(asha))
	}
}

func TestQueueWaitingBookingKeptUntilFree(t *testing.T) {
	w := newQueueWorld(t)
	w.st.Settings.HandoverMinutes = 20 // longer than the 15 min a booking is normally kept
	b := w.book(chitra, 0, 60)
	w.must(w.start(asha, 60)) // out of turn
	w.must(w.arrive(chitra))  // 11:00: Asha's session stops at 11:20
	w.wait(19)
	if b.ReleasedAt != nil || w.using() != asha {
		t.Fatal("Chitra is waiting, so the booking is kept past 11:15")
	}
	w.wait(1)
	if w.using() != 0 || b.ReleasedAt != nil {
		t.Fatal("at 11:20 the robot is free for Chitra")
	}
	w.wait(14)
	if b.ReleasedAt != nil {
		t.Fatal("Chitra has until 11:35 to start")
	}
	w.wait(1)
	if b.ReleasedAt == nil {
		t.Error("15 min after the robot was free for Chitra, the booking is released")
	}
}

func TestQueueOutOfTurnHandsOverAtOnce(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.st.stop(asha, w.now)) // Bala is called
	if msg := w.must(w.start(dev, 120)); !strings.Contains(msg, "Bala goes next") {
		t.Errorf("Dev should be warned, got %q", msg)
	}
	if !w.st.Session.OutOfTurn {
		t.Fatal("Dev started while Bala went next")
	}
	w.must(w.arrive(bala))
	if w.st.Session.StopsAt == nil {
		t.Error("the handover starts as soon as Bala arrives")
	}
}

func TestQueueStartOnYourTurnKeepsYourTime(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.st.stop(asha, w.now)) // Bala is called
	if msg := w.must(w.start(bala, 30)); strings.Contains(msg, "goes next") {
		t.Errorf("Bala started on her own turn, got %q", msg)
	}
	if w.st.Session.OutOfTurn {
		t.Fatal("starting on your own turn isn't out of turn")
	}
	w.must(w.join(chitra))
	if msg := w.must(w.arrive(chitra)); msg != "Bala has been told. They said they'd be done at 11:30, so their session stops at 11:35." {
		t.Errorf("Chitra's Notify should keep Bala's time, got %q", msg)
	}
	w.wait(33)
	if w.using() != bala {
		t.Fatal("Bala keeps the robot until 11:35")
	}
	w.wait(2)
	if w.using() != 0 {
		t.Error("at 11:35 Bala's session stops for Chitra")
	}
}

func TestQueueHowMuchLonger(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.wait(35) // 11:35, past the time Asha gave
	if msg := w.must(w.st.estimate(asha, 60, w.now)); msg != "You have until about 12:35." {
		t.Errorf("got %q", msg)
	}
	w.book(chitra, 40, 30) // 12:15
	if _, err := w.st.estimate(asha, 60, w.now); err == nil || err.Error() != "Chitra has booked Jen 6 station from 12:15. Pick a length up to 40 min." {
		t.Errorf("not into Chitra's booking: %v", err)
	}
	if msg := w.must(w.st.estimate(asha, 30, w.now)); !strings.HasSuffix(msg, "Chitra has booked it from 12:15, so plan to finish by then.") {
		t.Errorf("got %q", msg)
	}
	if _, err := w.st.estimate(bala, 30, w.now); err == nil {
		t.Error("only the person using it gives its time")
	}
	w.must(w.join(bala))
	if _, err := w.st.estimate(asha, 30, w.now); err == nil {
		t.Error("Bala goes next, so only 15 more minutes")
	}
}

func TestQueueExtend(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	est := w.st.Session.EstEnd
	w.must(w.st.extend(asha, w.now))
	if !w.st.Session.EstEnd.Equal(est.Add(15 * time.Minute)) {
		t.Fatal("nobody waiting: +15 at once")
	}
	w.must(w.join(bala))
	if msg := w.must(w.st.extend(asha, w.now)); !strings.Contains(msg, "isn't here yet") {
		t.Errorf("Bala isn't here: +15 at once, got %q", msg)
	}
	w.must(w.arrive(bala))
	w.must(w.st.extend(asha, w.now))
	if w.st.Session.ExtendAskedOf != bala || !strings.Contains(w.last(bala), "15 more minutes") {
		t.Fatal("Bala is waiting, so Bala should be asked")
	}
	if _, err := w.st.extend(asha, w.now); err == nil {
		t.Error("one request at a time")
	}
	w.wait(60) // Asha's estimate: the handover has started
	stopsAt := *w.st.Session.StopsAt
	w.must(w.st.answerExtend(bala, true, w.now))
	if !w.st.Session.StopsAt.Equal(stopsAt.Add(15 * time.Minute)) {
		t.Error("yes moves the handover 15 min later")
	}
	if _, err := w.st.answerExtend(bala, true, w.now); err == nil {
		t.Error("the request was answered already")
	}
}

// 15 more minutes never runs into someone else's booking.
func TestQueueExtendStopsAtNextBooking(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 40, 60) // 11:40
	w.must(w.start(asha, 30))
	msg := w.must(w.st.extend(asha, w.now))
	if !w.st.Session.EstEnd.Equal(w.now.Add(40*time.Minute)) || !strings.Contains(msg, "until about 11:40, when Bala's booking starts") {
		t.Fatalf("only up to Bala's booking: %v, %q", w.st.Session.EstEnd, msg)
	}
	if _, err := w.st.extend(asha, w.now); err == nil || err.Error() != "Bala has booked Jen 6 station from 11:40." {
		t.Fatalf("nothing left before Bala's booking: %v", err)
	}
	// Her own booking right after isn't in the way.
	w2 := newQueueWorld(t)
	w2.book(asha, 70, 60) // 12:10, too far off to start it early
	w2.must(w2.start(asha, 60))
	w2.must(w2.st.extend(asha, w2.now))
	if !w2.st.Session.EstEnd.Equal(w2.now.Add(75 * time.Minute)) {
		t.Errorf("Asha's own booking: +15, got %v", w2.st.Session.EstEnd)
	}
}

func TestQueueExtendRefused(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.arrive(bala))
	w.must(w.st.extend(asha, w.now))
	est := w.st.Session.EstEnd
	w.must(w.st.answerExtend(bala, false, w.now))
	if !strings.Contains(w.last(asha), "don't get 15 more minutes") || !w.st.Session.EstEnd.Equal(est) {
		t.Error("no: Asha is told and gets no more time")
	}
}

func TestQueueBookingRemindedThenReleased(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(bala, 60, 60)
	w.wait(49)
	if w.last(bala) != "" {
		t.Error("too early for a reminder")
	}
	w.wait(1)
	if !strings.Contains(w.last(bala), "Reminder") {
		t.Error("reminded 10 min before")
	}
	w.wait(10)
	if !strings.Contains(w.last(bala), "Tap Start session by 12:15") {
		t.Errorf("told at the start time, got %q", w.last(bala))
	}
	w.wait(14)
	if b.ReleasedAt != nil {
		t.Fatal("Bala still has time to start")
	}
	w.wait(1)
	if b.ReleasedAt == nil || !strings.Contains(w.last(bala), "released") {
		t.Error("released 15 min after the start")
	}
	if _, err := w.start(bala, 30); err != nil {
		t.Errorf("Bala can still walk in like anyone else: %v", err)
	}
}

func TestQueueStartEarly(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(bala, 40, 60)
	w.must(w.start(bala, 30))
	s := w.st.Session
	if !b.Used || s.BookingID != b.ID || !s.EstEnd.Equal(b.End) {
		t.Error("within an hour of the booking, starting uses it and runs to its end")
	}
}

func TestQueueBookingTurnEndsWithTheBooking(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(bala, -30, 20) // ended 10 min ago
	b.WaitingAt = &b.Start
	if turn := w.st.next(w.now); turn != nil {
		t.Fatal("Bala's priority ends when Bala's booking does")
	}
	b.End = w.now.Add(time.Minute)
	if turn := w.st.next(w.now); turn == nil || turn.Booking != b {
		t.Error("until then Bala goes next")
	}
}

func TestQueueOwnBookingCarriesOn(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(asha, 90, 60)
	w.must(w.start(asha, 180))
	w.wait(60)
	w.must(w.st.stillUsing(asha, w.now)) // the hourly question
	w.wait(31)
	s := w.st.Session
	if !b.Used || s.BookingID != b.ID || !s.EstEnd.Equal(b.End) {
		t.Fatal("Asha's session should carry on into the booking, and end with it")
	}
	w.wait(20)
	if b.ReleasedAt != nil || strings.Contains(w.last(asha), "released") {
		t.Error("the booking must not be released while Asha uses it")
	}
}

func TestQueueBookedSessionStopsAfterItsTime(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 0, 60)
	w.must(w.start(bala, 0))
	w.wait(60)
	if !strings.Contains(w.last(bala), "ended at 12:00") {
		t.Errorf("told the booked time is over, got %q", w.last(bala))
	}
	w.wait(9)
	if w.using() != bala {
		t.Fatal("10 min after the end, not before")
	}
	w.wait(1)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndBookingOver {
		t.Error("stopped 10 min after the booking")
	}
}

func TestQueueBookedSessionExtended(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 0, 60)
	w.must(w.start(bala, 0))
	w.wait(55)
	w.must(w.st.extend(bala, w.now)) // at 11:55, nobody waiting: until 12:15
	w.wait(29)
	if w.using() != bala {
		t.Fatal("extended to 12:15, so it runs until 12:25")
	}
	w.wait(1)
	if w.using() != 0 {
		t.Error("stopped 10 min after the extended end")
	}
}

func TestQueueBookedAskedOnceHalfwayFromTwoHours(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 0, 90)
	w.must(w.start(bala, 0))
	w.wait(80)
	if w.st.Session.AnswerBy != nil {
		t.Fatal("a booking under 2 hours is never asked")
	}

	w = newQueueWorld(t)
	w.book(bala, 0, 120)
	w.must(w.start(bala, 0))
	w.wait(59)
	if w.st.Session.AnswerBy != nil {
		t.Fatal("not before halfway")
	}
	w.wait(1)
	if w.st.Session.AnswerBy == nil || !strings.Contains(w.last(bala), "still using") {
		t.Fatal("asked halfway through")
	}
	w.must(w.st.stillUsing(bala, w.now))
	w.wait(55)
	if w.st.Session.AnswerBy != nil {
		t.Error("asked only once")
	}
}

func TestQueueBookedNoAnswerStops(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 0, 120)
	w.must(w.start(bala, 0))
	w.wait(74)
	if w.using() != bala {
		t.Fatal("15 min to answer")
	}
	w.wait(1)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndNoAnswer {
		t.Error("no answer stops the session")
	}
}

func TestQueueWalkInAskedHourly(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.wait(59)
	if w.st.Session.AnswerBy != nil {
		t.Fatal("not before an hour")
	}
	w.wait(1)
	if w.st.Session.AnswerBy == nil {
		t.Fatal("asked after an hour")
	}
	w.must(w.st.stillUsing(asha, w.now))
	w.wait(59)
	if w.st.Session.AnswerBy != nil {
		t.Fatal("next question an hour after the answer")
	}
	w.wait(1)
	if w.st.Session.AnswerBy == nil {
		t.Fatal("asked again")
	}
	w.wait(15)
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndNoAnswer {
		t.Error("no answer in 15 min stops the session")
	}
}

func TestQueueWalkInNotAskedWhileSomeoneWaits(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.wait(120)
	if w.st.Session.AnswerBy != nil {
		t.Error("someone in the queue will see to a forgotten session")
	}
}

func TestQueueNeedsApproval(t *testing.T) {
	w := newQueueWorld(t)
	refuse := func() error { return errors.New("Jen 6 station needs approval.") }
	if _, err := w.st.start(asha, "Asha", 60, refuse, w.now); err == nil || err.Error() != "Jen 6 station needs approval." {
		t.Fatalf("no walking in on a robot that needs approval: %v", err)
	}
	w.book(asha, 30, 60)
	w.must(w.st.start(asha, "Asha", 0, refuse, w.now))
	if w.st.Session.BookingID == 0 {
		t.Error("Asha's own approved booking is fine")
	}
}

func TestQueueBookingGoesAheadOfCalledPerson(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 5))
	w.must(w.join(bala))
	w.book(chitra, 10, 30)
	w.must(w.st.stop(asha, w.now)) // Bala is called
	w.wait(10)
	if len(w.st.Queue) != 1 || w.st.Queue[0].CalledAt != nil {
		t.Fatal("Chitra's booking goes first; Bala keeps the place")
	}
	w.must(w.start(chitra, 0))
	w.must(w.st.stop(chitra, w.now))
	if w.st.Queue[0].CalledAt == nil {
		t.Error("Bala is called again once the robot is free")
	}
}

func TestQueueIgnoresBookingsWithoutAccount(t *testing.T) {
	w := newQueueWorld(t)
	b := &queueBooking{ID: 1, Name: "Visitor (via Lab Admin)", Start: w.now, End: w.now.Add(time.Hour)}
	w.st.Bookings = append(w.st.Bookings, b)
	w.must(w.start(asha, 60))
	w.wait(20)
	if w.st.Session.OutOfTurn || b.ReleasedAt != nil || len(w.st.Notices) != 0 {
		t.Error("a booking made on someone's behalf never goes next and is never released")
	}
}

func TestQueueJoinAndLeave(t *testing.T) {
	w := newQueueWorld(t)
	if _, err := w.join(bala); err == nil || !strings.Contains(err.Error(), "is free. Tap Start session.") {
		t.Errorf("no queue for a free robot, got %v", err)
	}
	w.must(w.start(asha, 60))
	if _, err := w.join(asha); err == nil {
		t.Error("no queueing for a robot you're using")
	}
	w.must(w.join(bala))
	if _, err := w.join(bala); err == nil {
		t.Error("one place per person")
	}
	if msg := w.must(w.join(chitra)); !strings.Contains(msg, "number 2") {
		t.Errorf("got %q", msg)
	}
	if _, err := w.arrive(chitra); err == nil || !strings.Contains(err.Error(), "isn't your turn") {
		t.Errorf("Chitra is second, got %v", err)
	}
	w.must(w.st.leave(bala, w.now))
	if _, err := w.st.leave(bala, w.now); err == nil {
		t.Error("not in the queue any more")
	}
	if w.st.queuePosition(chitra) != 1 {
		t.Error("Chitra moves up")
	}
}

func TestQueueStaffActions(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	w.must(w.join(bala))
	w.st.Queue[0].ID = 7
	w.must(w.st.staffRemove(7, "Lab Admin", w.now))
	if len(w.st.Queue) != 0 || !strings.Contains(w.last(bala), "took you out") {
		t.Error("Bala should be out of the queue and told")
	}
	w.must(w.st.staffEnd("Lab Admin", w.now))
	if w.using() != 0 || w.st.Ended[0].EndReason != QueueEndByStaff || !strings.Contains(w.last(asha), "stopped your session") {
		t.Error("Asha's session should stop and Asha should be told")
	}
	if _, err := w.st.staffEnd("Lab Admin", w.now); err == nil {
		t.Error("nothing to stop")
	}
}

func TestQueueSwitchOff(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 60))
	w.must(w.join(bala))
	w.must(w.join(chitra))
	w.st.switchOff(w.now)
	if w.using() != 0 || len(w.st.Queue) != 0 || len(w.st.Left) != 2 || w.st.Ended[0].EndReason != QueueEndSwitchedOff {
		t.Fatal("the walk-in stops and the queue is cleared")
	}
	for _, u := range []uint{asha, bala, chitra} {
		if w.last(u) == "" {
			t.Errorf("%s should be told", queueNames[u])
		}
	}

	w = newQueueWorld(t)
	w.book(bala, 0, 60)
	w.must(w.start(bala, 0))
	before := len(w.st.Notices)
	w.st.switchOff(w.now)
	if w.using() != 0 || len(w.st.Notices) != before {
		t.Error("a booked session's record ends quietly: the booking carries on")
	}
}

// Every rule must be safe to run again at the same moment: the server's loop
// and each request both apply them.
func TestQueueRulesRunTwiceChangeNothing(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.join(dev))
	w.book(chitra, 50, 60)
	for i := 0; i < 240; i++ {
		w.wait(1)
		switch i {
		case 40:
			w.arrive(bala)
		case 55:
			w.arrive(chitra)
		case 65:
			w.start(chitra, 0)
		}
		notices, queued, ended := len(w.st.Notices), len(w.st.Queue), len(w.st.Ended)
		var stopsAt, answerBy *time.Time
		if w.st.Session != nil {
			stopsAt, answerBy = w.st.Session.StopsAt, w.st.Session.AnswerBy
		}
		w.st.applyDueRules(w.now)
		if len(w.st.Notices) != notices || len(w.st.Queue) != queued || len(w.st.Ended) != ended ||
			(w.st.Session != nil && (w.st.Session.StopsAt != stopsAt || w.st.Session.AnswerBy != answerBy)) {
			t.Fatalf("minute %d: running the rules again changed something", i+1)
		}
	}
}

// Your booking can't be started early past someone else's booking: it would
// stop for theirs and the early start would use your booking up.
func TestQueueEarlyStartNotPastAnotherBooking(t *testing.T) {
	w := newQueueWorld(t)
	w.book(bala, 20, 30) // 11:20
	w.book(asha, 50, 60) // 11:50
	if _, err := w.start(asha, 60); err == nil || !strings.Contains(err.Error(), "Bala has booked") {
		t.Fatalf("an hour runs into Bala's booking: %v", err)
	}
	w.must(w.start(asha, 15))
	if w.st.Session.BookingID != 0 {
		t.Error("a walk-in until Bala's booking, not Asha's booking")
	}
}

// Started early, stopped before the booking began: the booking stays.
func TestQueueEarlyStartStoppedBeforeBooking(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(asha, 30, 60)
	w.must(w.start(asha, 0))
	if w.st.Session.BookingID != b.ID {
		t.Fatal("Asha starts her booking early")
	}
	w.wait(10)
	w.must(w.st.stop(asha, w.now))
	if b.Used || w.st.Ended[0].BookingID != 0 {
		t.Fatal("stopped before 11:30: the booking is still hers to start")
	}
	w.wait(20)
	if turn := w.st.next(w.now); turn == nil || turn.Booking != b {
		t.Error("at 11:30 Asha's booking goes next")
	}
}

// A walk-in carried into your own booking isn't handed over during it.
func TestQueueWalkInIntoOwnBookingKeepsIt(t *testing.T) {
	w := newQueueWorld(t)
	b := w.book(asha, 90, 60) // 12:30, too far off to start early
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.wait(60) // 12:00
	w.must(w.st.stillUsing(asha, w.now))
	w.wait(27)
	w.must(w.arrive(bala))
	w.wait(1)
	if w.st.Session.StopsAt == nil {
		t.Fatal("12:28: Asha's session stops for Bala at 12:33")
	}
	w.wait(2) // 12:30
	s := w.st.Session
	if s.BookingID != b.ID || s.StopsAt != nil || s.OutOfTurn || !strings.Contains(w.last(bala), "you go next when it ends at 13:30") {
		t.Fatalf("12:30: Asha's booking: %+v, %q", s, w.last(bala))
	}
	w.wait(10)
	if w.using() != asha {
		t.Error("Bala doesn't get the robot in Asha's booking")
	}
}

// A request for more time lapses when the person asked stops waiting.
func TestQueueExtendRequestLapses(t *testing.T) {
	w := newQueueWorld(t)
	w.must(w.start(asha, 30))
	w.must(w.join(bala))
	w.must(w.arrive(bala))
	w.wait(30)
	w.must(w.st.extend(asha, w.now)) // asks Bala
	w.must(w.st.leave(bala, w.now))
	if w.st.Session.ExtendAskedOf != 0 {
		t.Fatal("Bala left: the request lapses")
	}
	if _, err := w.st.answerExtend(bala, true, w.now); err == nil {
		t.Error("Bala can't answer after leaving")
	}
	w.must(w.st.extend(asha, w.now))
}
