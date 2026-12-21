package main

// The rules for using a robot on the spot and queueing for it, on robots with
// walk-in use and queue switched on. They are plain functions over
// plain structs with the time passed in, so they can be tested without a
// database. robot_queue.go loads a robot's state, applies them under the
// robot's booking lock and saves the result.
//
// In short:
//   - A free robot can be used straight away: Start session. A walk-in may
//     not run into someone else's booking.
//   - Whoever goes next - an approved booking whose time has come, then the
//     first person in the queue - taps Notify (the person using it) when they
//     arrive. That session then stops a few minutes later (the handover),
//     once its user is past the time they said they'd be done (at once if
//     they started out of turn, or if it is a booking's time).
//   - When the robot is free, whoever goes next has a few minutes to tap
//     Start session, or their booking is released or their turn passes on.
//   - Bookings come first: the same few minutes before someone else's
//     booking starts, the person using the robot is told, and their session
//     stops when the booking starts.
//
// Every rule in applyDueRules is safe to run any number of times: each one
// records that it has fired, so running it again changes nothing.

import (
	"errors"
	"fmt"
	"time"
)

// queueSettings are a robot's timings, set per robot by booking managers.
type queueSettings struct {
	StartWithinMinutes int // to start once it is your turn, before the turn passes on
	HandoverMinutes    int // once the next person is waiting, the session stops this much later
	OverrunMinutes     int // a booked session past its end time stops this much later
	CheckMinutes       int // how often a walk-in is asked "Still using it?"
	AnswerMinutes      int // to answer "Still using it?" before the session stops
	MaxHours           int // the robot's longest single booking, also the longest session; 0 means 12
}

func defaultQueueSettings() queueSettings {
	return queueSettings{StartWithinMinutes: 15, HandoverMinutes: 5, OverrunMinutes: 10, CheckMinutes: 60, AnswerMinutes: 15}
}

const (
	queueRemindBefore = 10 * time.Minute // a booking's reminder goes out this long before it starts
	queueEarlyStart   = time.Hour        // you may start your own booking this early if the robot is free
	queueExtendBy     = 15 * time.Minute
	queueMinSession   = 5 * time.Minute
	queueWarnBefore   = 15 * time.Minute // a walk-in ending this close to a booking is warned about it
	queueAskHalfway   = 2 * time.Hour    // bookings this long or longer are asked "Still using it?" halfway
	queueCarryOnWait  = 10 * time.Minute // to say you'll carry on when the handover is called off
	// The Mech Lab page asks a walk-in "How much longer?" this close to the
	// time they gave (SOON_MS in RobotStatus.svelte).
	queueAskLongerBefore = 5 * time.Minute
)

// Why a session ended.
const (
	QueueEndStopped     = "stopped"      // Stop session
	QueueEndHandedOver  = "handed_over"  // stopped for the next person after the handover time
	QueueEndNoAnswer    = "no_answer"    // nobody answered "Still using it?"
	QueueEndBookingOver = "booking_over" // a booked session ran past its end time
	QueueEndForBooking  = "for_booking"  // someone else's booking started
	QueueEndByStaff     = "ended_by_staff"
	QueueEndSwitchedOff = "switched_off"
)

// Why someone left the queue.
const (
	QueueLeftByThemselves = "left"
	QueueLeftMissedTurn   = "missed_turn"
	QueueLeftStarted      = "started"
	QueueLeftByStaff      = "removed_by_staff"
	QueueLeftSwitchedOff  = "switched_off"
)

// queueBooking is an approved booking of the robot, as the rules see it.
// A booking made on someone's behalf has no account (UserID 0): nobody can
// start a session for it, so it never goes next, but walk-ins still keep
// clear of its time.
type queueBooking struct {
	ID         uint
	UserID     uint
	Name       string
	Start, End time.Time
	WaitingAt  *time.Time // the owner arrived while the robot was in use
	CalledAt   *time.Time // the robot became free for the owner, who was waiting
	RemindedAt *time.Time
	NoticeAt   *time.Time // told at the start time that it has started
	ReleasedAt *time.Time // nobody started it in time
	Used       bool       // a session was started from it
}

type queueEntry struct {
	ID         uint
	UserID     uint
	Name       string
	JoinedAt   time.Time
	CalledAt   *time.Time // told the robot is free for them
	WaitingAt  *time.Time // arrived while the robot was in use
	LeftAt     *time.Time
	LeftReason string
}

// queueSession is someone using the robot.
type queueSession struct {
	ID                       uint
	UserID                   uint
	Name                     string
	BookingID                uint // the booking it is using; 0 for a walk-in
	BookingStart, BookingEnd time.Time
	StartedAt                time.Time
	EstEnd                   time.Time  // when they said they'd be done; for a booking, its end
	OutOfTurn                bool       // started while someone else went next
	StopsAt                  *time.Time // the next person is waiting, or a booking starts: the session stops then
	StopsFor                 uint       // the booking StopsAt is for; 0 when it is for the next person
	CheckedAt                time.Time  // a walk-in is next asked "Still using it?" CheckMinutes after this
	AnswerBy                 *time.Time // asked whether they are still using it: the session stops then without an answer
	HalfwayAsked             bool       // a long booking is asked once, halfway through
	EndNoticeSent            bool       // told their booked time is over
	ExtendAskedOf            uint       // the next person was asked to give 15 more minutes
	EndedAt                  *time.Time
	EndReason                string
}

type queueNotice struct {
	UserID uint
	Text   string
}

// queueState is one robot: who is using it, who is waiting, and its approved
// bookings that are running or start within its longest session. Ended
// sessions and entries that left stay in Ended and Left for the caller to
// save.
type queueState struct {
	Robot    string
	Settings queueSettings
	Session  *queueSession
	Queue    []*queueEntry
	Bookings []*queueBooking
	Ended    []*queueSession
	Left     []*queueEntry
	Notices  []queueNotice
}

// queueTurn is whoever goes next.
type queueTurn struct {
	UserID  uint
	Name    string
	Booking *queueBooking
	Entry   *queueEntry
}

// waiting reports whether they have arrived and are waiting for the robot.
func (t *queueTurn) waiting() bool {
	if t.Booking != nil {
		return t.Booking.WaitingAt != nil
	}
	return t.Entry.WaitingAt != nil
}

// startBy is when the turn passes on if they haven't started.
func (t *queueTurn) startBy(s queueSettings, now time.Time) time.Time {
	if t.Booking != nil {
		return t.Booking.startBy(s)
	}
	if t.Entry.CalledAt != nil {
		return t.Entry.CalledAt.Add(minutes(s.StartWithinMinutes))
	}
	return now.Add(minutes(s.StartWithinMinutes))
}

// startBy is when the booking is released if nobody has started it: some
// minutes after its start, or after the robot became free for its owner.
func (b *queueBooking) startBy(s queueSettings) time.Time {
	from := b.Start
	if b.CalledAt != nil {
		from = later(from, *b.CalledAt)
	}
	return from.Add(minutes(s.StartWithinMinutes))
}

func minutes(n int) time.Duration { return time.Duration(n) * time.Minute }

// clock is how the site writes a time of day.
func clock(t time.Time) string { return t.Local().Format("15:04") }

func (st *queueState) notify(userID uint, format string, args ...any) {
	if userID != 0 {
		st.Notices = append(st.Notices, queueNotice{UserID: userID, Text: fmt.Sprintf(format, args...)})
	}
}

// next is whoever goes next: the earliest approved booking whose time has
// come and not ended, then the first person in the queue.
func (st *queueState) next(now time.Time) *queueTurn {
	var first *queueBooking
	for _, b := range st.Bookings {
		if b.UserID == 0 || b.ReleasedAt != nil || b.Used || b.Start.After(now) || !b.End.After(now) {
			continue
		}
		if first == nil || b.Start.Before(first.Start) {
			first = b
		}
	}
	if first != nil {
		return &queueTurn{UserID: first.UserID, Name: first.Name, Booking: first}
	}
	if len(st.Queue) > 0 {
		e := st.Queue[0]
		return &queueTurn{UserID: e.UserID, Name: e.Name, Entry: e}
	}
	return nil
}

// nextBookingOf is the earliest booking by someone other than userID that
// hasn't started yet: a walk-in must not run into it.
func (st *queueState) nextBookingOf(userID uint, now time.Time) *queueBooking {
	var first *queueBooking
	for _, b := range st.Bookings {
		if (b.UserID == userID && userID != 0) || b.ReleasedAt != nil || b.Used || !b.Start.After(now) {
			continue
		}
		if first == nil || b.Start.Before(first.Start) {
			first = b
		}
	}
	return first
}

// booking is the loaded booking with this id, or nil.
func (st *queueState) booking(id uint) *queueBooking {
	for _, b := range st.Bookings {
		if b.ID == id {
			return b
		}
	}
	return nil
}

func (st *queueState) queuePosition(userID uint) int {
	for i, e := range st.Queue {
		if e.UserID == userID {
			return i + 1
		}
	}
	return 0
}

func (st *queueState) removeFromQueue(e *queueEntry, reason string, now time.Time) {
	for i, x := range st.Queue {
		if x == e {
			st.Queue = append(st.Queue[:i], st.Queue[i+1:]...)
			e.LeftAt, e.LeftReason = &now, reason
			st.Left = append(st.Left, e)
			return
		}
	}
}

func (st *queueState) call(e *queueEntry, now time.Time) {
	e.CalledAt = &now
	st.notify(e.UserID, "Your turn: %s is free. Tap Start session by %s, or your turn passes to the next person.",
		st.Robot, clock(now.Add(minutes(st.Settings.StartWithinMinutes))))
}

// useBooking makes s the session of booking b: it runs until the booking
// ends, whatever the person guessed when they walked in.
func (s *queueSession) useBooking(b *queueBooking) {
	b.Used = true
	s.BookingID, s.BookingStart, s.BookingEnd, s.EstEnd = b.ID, b.Start, b.End, b.End
	s.HalfwayAsked, s.EndNoticeSent, s.OutOfTurn = false, false, false
	if s.StopsFor == 0 {
		s.StopsAt = nil // a handover for the next person doesn't cut into the booking
	}
}

// earlyBooking is userID's own booking starting within the next hour, with
// nobody else's booking before it.
func (st *queueState) earlyBooking(userID uint, now time.Time) *queueBooking {
	for _, b := range st.Bookings {
		if b.UserID == userID && b.ReleasedAt == nil && !b.Used && b.Start.After(now) && b.Start.Sub(now) <= queueEarlyStart {
			if nb := st.nextBookingOf(userID, now); nb != nil && nb.Start.Before(b.Start) {
				return nil
			}
			return b
		}
	}
	return nil
}

// endSession stops the session and tells whoever goes next that the robot
// is free. Someone who was already waiting gets their minutes to start from
// now; nobody else may start ahead of them meanwhile.
func (st *queueState) endSession(reason string, now time.Time) {
	s := st.Session
	if s == nil {
		return
	}
	s.EndedAt, s.EndReason = &now, reason
	st.Ended = append(st.Ended, s)
	st.Session = nil
	// Started early and stopped before the booking began: the booking
	// stays as it was, to be started at its time.
	if b := st.booking(s.BookingID); b != nil && now.Before(b.Start) {
		b.Used = false
		s.BookingID = 0
	}

	turn := st.next(now)
	switch {
	case turn == nil:
	case turn.waiting():
		if turn.Booking != nil {
			turn.Booking.CalledAt = &now
		} else {
			turn.Entry.CalledAt = &now
		}
		st.notify(turn.UserID, "%s is free. Tap Start session by %s.", st.Robot, clock(turn.startBy(st.Settings, now)))
	case turn.Entry != nil && turn.Entry.CalledAt == nil:
		st.call(turn.Entry, now)
	case turn.Booking != nil:
		st.notify(turn.UserID, "%s is free. Tap Start session by %s, or your booking is released.", st.Robot, clock(turn.startBy(st.Settings, now)))
	default:
		st.notify(turn.UserID, "%s is free. Tap Start session by %s, or your turn passes to the next person.", st.Robot, clock(turn.startBy(st.Settings, now)))
	}
	for _, b := range st.Bookings {
		if b.UserID != 0 && b.ReleasedAt == nil && !b.Used && b.Start.After(now) && b.Start.Sub(now) <= queueEarlyStart && (turn == nil || turn.UserID != b.UserID) {
			st.notify(b.UserID, "%s is free now. Your booking starts at %s, and you can start early.", st.Robot, clock(b.Start))
		}
	}
}

// ask asks whether they are still using the robot; without an answer by
// then the session stops.
func (st *queueState) ask(s *queueSession, wait time.Duration, question string, now time.Time) {
	by := now.Add(wait)
	s.AnswerBy = &by
	st.notify(s.UserID, "%s Answer by %s, or your session stops.", question, clock(by))
}

// stopForBooking puts bookings first. The handover time before someone
// else's booking starts, the person using the robot is told that their
// session stops when it starts, and it does. If the booking is cancelled,
// released or moved later meanwhile, they carry on.
func (st *queueState) stopForBooking(now time.Time) {
	s := st.Session
	if s == nil {
		return
	}
	handover := minutes(st.Settings.HandoverMinutes)
	if s.StopsFor != 0 {
		b := st.booking(s.StopsFor)
		if b == nil || b.ReleasedAt != nil || now.Before(b.Start.Add(-handover)) {
			s.StopsFor, s.StopsAt = 0, nil
			more := ""
			if s.BookingID == 0 && len(st.Queue) == 0 && st.next(now) == nil && !s.EstEnd.After(now.Add(queueAskLongerBefore)) {
				more = " Say how much longer on the Mech Lab page."
			}
			st.notify(s.UserID, "The next booking of %s was cancelled or moved, so you can carry on.%s", st.Robot, more)
			return
		}
		at := b.Start // it may have moved a little
		s.StopsAt = &at
		if !now.Before(*s.StopsAt) {
			st.notify(s.UserID, "Your session on %s stopped because %s's booking started.", st.Robot, b.Name)
			if b.NoticeAt == nil {
				b.NoticeAt = &now // endSession tells them the robot is free
			}
			st.endSession(QueueEndForBooking, now)
		}
		return
	}
	// Already stopping earlier for the person waiting: that stands.
	b := st.nextBookingOf(s.UserID, now)
	if b == nil || !s.StartedAt.Before(b.Start) || now.Before(b.Start.Add(-handover)) ||
		(s.StopsAt != nil && s.StopsAt.Before(b.Start)) {
		return
	}
	at := b.Start
	s.StopsFor, s.StopsAt, s.AnswerBy = b.ID, &at, nil
	st.notify(s.UserID, "%s's booking of %s starts at %s. Your session stops then.", b.Name, st.Robot, clock(b.Start))
}

// applyDueRules applies every rule that is due at now.
func (st *queueState) applyDueRules(now time.Time) {
	set := st.Settings
	startWithin := minutes(set.StartWithinMinutes)

	st.stopForBooking(now)

	for _, b := range st.Bookings {
		if b.UserID == 0 || b.ReleasedAt != nil || b.Used {
			continue
		}
		started := !now.Before(b.Start)
		// Someone using the robot when their own booking starts carries on
		// into it, rather than having it released under them.
		if s := st.Session; s != nil && s.UserID == b.UserID && started && now.Before(b.End) {
			if len(st.Queue) > 0 && st.Queue[0].WaitingAt != nil {
				st.notify(st.Queue[0].UserID, "%s's booking of %s has started, so you go next when it ends at %s.", s.Name, st.Robot, clock(b.End))
			}
			s.useBooking(b)
			continue
		}
		if b.RemindedAt == nil && !started && !now.Before(b.Start.Add(-queueRemindBefore)) {
			b.RemindedAt = &now
			st.notify(b.UserID, "Reminder: your booking of %s starts at %s.", st.Robot, clock(b.Start))
		}
		if b.NoticeAt == nil && b.WaitingAt == nil && started && now.Before(b.Start.Add(startWithin)) {
			b.NoticeAt = &now
			if s := st.Session; s != nil {
				st.notify(b.UserID, "Your booking of %s has started. %s is using it: when you arrive, tap Notify %s on the Mech Lab page, and %s's session stops %d min later.",
					st.Robot, s.Name, s.Name, s.Name, set.HandoverMinutes)
				st.notify(s.UserID, "%s's booking of %s has started. When %s arrives, your session stops %d min later.",
					b.Name, st.Robot, b.Name, set.HandoverMinutes)
			} else {
				st.notify(b.UserID, "Your booking of %s has started and it is free. Tap Start session by %s, or your booking is released.",
					st.Robot, clock(b.startBy(set)))
			}
		}
		// Someone waiting for a handover keeps their booking until the robot is free.
		if !(st.Session != nil && b.WaitingAt != nil) && !now.Before(b.startBy(set)) {
			b.ReleasedAt = &now
			st.notify(b.UserID, "Your booking of %s at %s was released because you didn't start your session within %d min.",
				st.Robot, b.Start.Local().Format("Mon 2 Jan 15:04"), set.StartWithinMinutes)
		}
	}

	// A called person who doesn't start loses their turn (not while they
	// wait for a handover). A booking whose time comes first goes ahead of
	// them; they keep their place and are called again once the robot is free.
	if len(st.Queue) > 0 {
		e := st.Queue[0]
		if e.CalledAt != nil && !(st.Session != nil && e.WaitingAt != nil) {
			if turn := st.next(now); turn != nil && turn.Booking != nil {
				e.CalledAt, e.WaitingAt = nil, nil
			} else if !now.Before(e.CalledAt.Add(startWithin)) {
				st.removeFromQueue(e, QueueLeftMissedTurn, now)
				st.notify(e.UserID, "Your turn on %s passed because you didn't start your session within %d min. You can join the queue again.",
					st.Robot, set.StartWithinMinutes)
			}
		}
	}

	s := st.Session
	turn := st.next(now)
	if s != nil && s.ExtendAskedOf != 0 && (turn == nil || turn.UserID != s.ExtendAskedOf || !turn.waiting()) {
		s.ExtendAskedOf = 0 // the person asked no longer goes next; they can ask again
	}
	if s == nil {
		if turn != nil && turn.Entry != nil && turn.Entry.CalledAt == nil {
			st.call(turn.Entry, now)
		}
		return
	}

	// The handover: the next person is waiting, so the session stops a few
	// minutes from now.
	if turn != nil && turn.UserID != s.UserID && turn.waiting() && s.StopsAt == nil &&
		(!now.Before(s.EstEnd) || s.OutOfTurn || turn.Booking != nil) {
		at := now.Add(minutes(set.HandoverMinutes))
		s.StopsAt, s.AnswerBy = &at, nil
		st.notify(s.UserID, "%s is waiting for %s. Your session stops at %s.", turn.Name, st.Robot, clock(at))
		st.notify(turn.UserID, "%s's session on %s stops at %s. Then tap Start session.", s.Name, st.Robot, clock(at))
	}
	// The person waiting left the queue, or a booking's time came first and
	// they no longer go next: the handover is off, and the person using the
	// robot says whether they carry on.
	if s.StopsAt != nil && s.StopsFor == 0 && (turn == nil || turn.UserID == s.UserID || !turn.waiting()) {
		s.StopsAt = nil
		st.ask(s, queueCarryOnWait, fmt.Sprintf("The person waiting for %s no longer goes next. Do you want to carry on?", st.Robot), now)
	}
	if s.StopsAt != nil && s.StopsFor == 0 && !now.Before(*s.StopsAt) {
		st.notify(s.UserID, "Your session on %s stopped because %s is waiting.", st.Robot, turn.Name)
		st.endSession(QueueEndHandedOver, now)
		return
	}

	if s.StopsAt == nil && s.AnswerBy == nil {
		if s.BookingID != 0 {
			// A long booking is asked once, halfway through.
			half := s.BookingStart.Add(s.BookingEnd.Sub(s.BookingStart) / 2)
			if !s.HalfwayAsked && s.BookingEnd.Sub(s.BookingStart) >= queueAskHalfway &&
				s.StartedAt.Before(half) && !now.Before(half) && now.Before(s.EstEnd) {
				s.HalfwayAsked = true
				st.ask(s, minutes(set.AnswerMinutes), fmt.Sprintf("Are you still using %s?", st.Robot), now)
			}
		} else if turn == nil && !now.Before(s.CheckedAt.Add(minutes(set.CheckMinutes))) {
			// A walk-in is asked every so often while nobody is waiting;
			// someone waiting would see to a forgotten session anyway.
			st.ask(s, minutes(set.AnswerMinutes), fmt.Sprintf("Are you still using %s?", st.Robot), now)
		}
	}
	if s.AnswerBy != nil && !now.Before(*s.AnswerBy) {
		st.notify(s.UserID, "Your session on %s stopped because you didn't answer.", st.Robot)
		st.endSession(QueueEndNoAnswer, now)
		return
	}

	if s.BookingID != 0 {
		stopAt := s.EstEnd.Add(minutes(set.OverrunMinutes))
		if !s.EndNoticeSent && !now.Before(s.EstEnd) {
			s.EndNoticeSent = true
			st.notify(s.UserID, "Your booked time on %s ended at %s. Tap Stop session, or ask for 15 more minutes. Otherwise your session stops at %s.",
				st.Robot, clock(s.EstEnd), clock(stopAt))
		}
		if !now.Before(stopAt) {
			st.notify(s.UserID, "Your session on %s stopped %d min after your booked time.", st.Robot, set.OverrunMinutes)
			st.endSession(QueueEndBookingOver, now)
		}
	}
}

// run applies the due rules, then the action, then the rules again, so the
// action's effect (someone arriving) applies at once.
func (st *queueState) run(now time.Time, action func() (string, error)) (string, error) {
	st.applyDueRules(now)
	msg, err := action()
	st.applyDueRules(now)
	return msg, err
}

// walkInLimit is how long a walk-in by userID may last from now: up to the
// robot's longest session, and not into someone else's booking (which is
// returned too).
func (st *queueState) walkInLimit(userID uint, now time.Time) (time.Duration, *queueBooking) {
	maxHours := st.Settings.MaxHours
	if maxHours <= 0 {
		maxHours = defaultMaxBookingHours
	}
	limit := time.Duration(maxHours) * time.Hour
	nb := st.nextBookingOf(userID, now)
	if nb != nil && nb.Start.Sub(now) < limit {
		limit = nb.Start.Sub(now)
	}
	return limit, nb
}

// start is Start session, on a free robot. walkIn, if given, says whether the
// person may use the robot without a booking (permission, training, approval,
// thread); it is asked only when they aren't starting their own booking.
func (st *queueState) start(userID uint, name string, mins int, walkIn func() error, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		if s := st.Session; s != nil {
			if s.UserID == userID {
				return "", fmt.Errorf("You're already using %s.", st.Robot)
			}
			return "", fmt.Errorf("%s is using %s.", s.Name, st.Robot)
		}
		return st.begin(userID, name, mins, walkIn, now)
	})
}

func (st *queueState) begin(userID uint, name string, mins int, walkIn func() error, now time.Time) (string, error) {
	turn := st.next(now)
	var booking *queueBooking
	var entry *queueEntry
	switch {
	case turn != nil && turn.UserID == userID:
		booking, entry = turn.Booking, turn.Entry
	case turn != nil && turn.waiting():
		// They are standing at the robot.
		return "", fmt.Errorf("%s is waiting and goes next.", turn.Name)
	case turn == nil:
		booking = st.earlyBooking(userID, now)
	}
	if booking == nil && walkIn != nil {
		if err := walkIn(); err != nil {
			return "", err
		}
	}
	var nb *queueBooking
	if booking == nil {
		var err error
		if nb, err = st.walkInLength(userID, mins, now); err != nil {
			return "", err
		}
	}

	s := &queueSession{UserID: userID, Name: name, StartedAt: now, CheckedAt: now, EstEnd: now.Add(minutes(mins))}
	if booking != nil {
		s.useBooking(booking)
	} else {
		s.OutOfTurn = turn != nil && turn.UserID != userID
	}
	if entry == nil {
		for _, e := range st.Queue {
			if e.UserID == userID {
				entry = e
			}
		}
	}
	if entry != nil {
		st.removeFromQueue(entry, QueueLeftStarted, now)
	}
	st.Session = s
	msg := fmt.Sprintf("You're using %s until about %s. Tap Stop session when you finish.", st.Robot, clock(s.EstEnd))
	if s.OutOfTurn {
		msg = fmt.Sprintf("You're using %s until about %s. %s goes next: when they arrive, your session stops %d min later.",
			st.Robot, clock(s.EstEnd), turn.Name, st.Settings.HandoverMinutes)
	}
	return msg + finishBy(nb, s.EstEnd), nil
}

// walkInLength checks a walk-in length picked now: at least a few minutes,
// and not into someone else's booking or past the robot's longest session.
// It returns that booking, if any.
func (st *queueState) walkInLength(userID uint, mins int, now time.Time) (*queueBooking, error) {
	limit, nb := st.walkInLimit(userID, now)
	length := minutes(mins)
	switch {
	case limit < queueMinSession:
		return nil, fmt.Errorf("%s has booked %s from %s.", nb.Name, st.Robot, clock(nb.Start))
	case length < queueMinSession:
		return nil, errors.New("Pick a length of at least 5 min.")
	case length > limit && nb != nil && nb.Start.Sub(now) == limit:
		return nil, fmt.Errorf("%s has booked %s from %s. Pick a length up to %d min.", nb.Name, st.Robot, clock(nb.Start), int(limit/time.Minute))
	case length > limit:
		return nil, fmt.Errorf("Pick a length up to %d hours.", int(limit/time.Hour))
	}
	return nb, nil
}

// finishBy warns about someone's booking soon after a walk-in's end.
func finishBy(nb *queueBooking, end time.Time) string {
	if nb != nil && nb.Start.Sub(end) <= queueWarnBefore {
		return fmt.Sprintf(" %s has booked it from %s, so plan to finish by then.", nb.Name, clock(nb.Start))
	}
	return ""
}

// estimate is the answer to "How much longer?": a walk-in says when it will
// be done, so others see it. Not while someone goes next, who would wait on
// the new time: 15 more minutes is the way then.
func (st *queueState) estimate(userID uint, mins int, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil || s.UserID != userID {
			return "", errors.New("You aren't using this robot.")
		}
		if s.BookingID != 0 || s.StopsAt != nil || len(st.Queue) > 0 || st.next(now) != nil {
			return "", errors.New("Someone goes next, so ask for 15 more minutes instead.")
		}
		nb, err := st.walkInLength(userID, mins, now)
		if err != nil {
			return "", err
		}
		s.EstEnd = now.Add(minutes(mins))
		s.AnswerBy, s.CheckedAt = nil, now
		return fmt.Sprintf("You have until about %s.", clock(s.EstEnd)) + finishBy(nb, s.EstEnd), nil
	})
}

// notifyArrival is the Notify button: whoever goes next has arrived while
// the robot is in use. The session stops after the handover time, or after
// its estimate if that is later.
func (st *queueState) notifyArrival(userID uint, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil {
			return "", fmt.Errorf("%s is free. Tap Start session.", st.Robot)
		}
		turn := st.next(now)
		if turn == nil || turn.UserID != userID || s.UserID == userID {
			return "", errors.New("It isn't your turn yet.")
		}
		if turn.waiting() {
			return "", fmt.Errorf("%s already knows you're waiting.", s.Name)
		}
		if turn.Booking != nil {
			turn.Booking.WaitingAt = &now
		} else {
			turn.Entry.WaitingAt = &now
		}
		if s.StopsAt != nil || !now.Before(s.EstEnd) || s.OutOfTurn || turn.Booking != nil {
			return fmt.Sprintf("%s has been told. Their session stops in %d min.", s.Name, st.Settings.HandoverMinutes), nil
		}
		at := s.EstEnd.Add(minutes(st.Settings.HandoverMinutes))
		st.notify(s.UserID, "%s is waiting for %s. You said you'd be done at %s, so your session stops at %s.",
			turn.Name, st.Robot, clock(s.EstEnd), clock(at))
		return fmt.Sprintf("%s has been told. They said they'd be done at %s, so their session stops at %s.", s.Name, clock(s.EstEnd), clock(at)), nil
	})
}

// stop is Stop session.
func (st *queueState) stop(userID uint, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		if s := st.Session; s == nil || s.UserID != userID {
			return "", errors.New("You aren't using this robot.")
		}
		st.endSession(QueueEndStopped, now)
		return "Session stopped.", nil
	})
}

// extend asks for 15 more minutes. It is granted at once unless the next
// person is already waiting, who is then asked. It never runs into someone
// else's booking: it stops at its start, and is refused when less than 5
// minutes are left before it.
func (st *queueState) extend(userID uint, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil || s.UserID != userID {
			return "", errors.New("You aren't using this robot.")
		}
		if s.ExtendAskedOf != 0 {
			return "", errors.New("You've already asked. Wait for their answer.")
		}
		if b := st.booking(s.StopsFor); s.StopsFor != 0 && b != nil {
			return "", fmt.Errorf("%s has booked %s from %s.", b.Name, st.Robot, clock(b.Start))
		}
		from := later(s.EstEnd, now)
		until := from.Add(queueExtendBy)
		if nb := st.nextBookingOf(userID, now); nb != nil && until.After(nb.Start) {
			if nb.Start.Sub(from) < queueMinSession {
				return "", fmt.Errorf("%s has booked %s from %s.", nb.Name, st.Robot, clock(nb.Start))
			}
			until = nb.Start
		}
		turn := st.next(now)
		if turn != nil && turn.UserID != userID && turn.waiting() {
			s.ExtendAskedOf = turn.UserID
			st.notify(turn.UserID, "%s asks for 15 more minutes on %s. Answer on the Mech Lab page.", s.Name, st.Robot)
			return fmt.Sprintf("Asked %s for 15 more minutes.", turn.Name), nil
		}
		s.EstEnd = until
		s.AnswerBy, s.CheckedAt, s.EndNoticeSent = nil, now, false
		if nb := st.nextBookingOf(userID, now); nb != nil && !until.Before(nb.Start) {
			return fmt.Sprintf("You have until about %s, when %s's booking starts.", clock(s.EstEnd), nb.Name), nil
		}
		if turn != nil && turn.UserID != userID {
			return fmt.Sprintf("You have until about %s, since %s isn't here yet.", clock(s.EstEnd), turn.Name), nil
		}
		return fmt.Sprintf("You have until about %s.", clock(s.EstEnd)), nil
	})
}

// answerExtend is the next person's answer to a request for 15 more minutes.
func (st *queueState) answerExtend(userID uint, yes bool, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil || s.ExtendAskedOf != userID {
			return "", errors.New("That request is no longer open.")
		}
		s.ExtendAskedOf = 0
		if !yes {
			st.notify(s.UserID, "The next person needs %s now, so you don't get 15 more minutes.", st.Robot)
			return "Answered. They don't get more time.", nil
		}
		s.EstEnd = later(s.EstEnd, now).Add(queueExtendBy)
		s.EndNoticeSent = false
		if s.StopsAt != nil {
			at := later(*s.StopsAt, now).Add(queueExtendBy)
			s.StopsAt = &at
		}
		// Not into someone else's booking, which may have come closer since they asked.
		if nb := st.nextBookingOf(s.UserID, now); nb != nil && (s.EstEnd.After(nb.Start) || s.StopsAt != nil && s.StopsAt.After(nb.Start)) {
			at := nb.Start
			if s.EstEnd.After(at) {
				s.EstEnd = at
			}
			if s.StopsAt != nil && s.StopsAt.After(at) {
				s.StopsAt = &at
			}
			st.notify(s.UserID, "You were given more time on %s, until %s's booking starts at %s.", st.Robot, nb.Name, clock(at))
			return fmt.Sprintf("Thanks. %s has until %s.", s.Name, clock(at)), nil
		}
		st.notify(s.UserID, "You were given 15 more minutes on %s.", st.Robot)
		return fmt.Sprintf("Thanks. %s has 15 more minutes.", s.Name), nil
	})
}

// stillUsing is the answer "yes" to "Still using it?" or "Do you want to
// carry on?".
func (st *queueState) stillUsing(userID uint, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil || s.UserID != userID {
			return "", errors.New("You aren't using this robot.")
		}
		s.AnswerBy, s.CheckedAt = nil, now
		return "Thanks.", nil
	})
}

// join puts userID at the end of the queue.
func (st *queueState) join(userID uint, name string, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		if s := st.Session; s != nil && s.UserID == userID {
			return "", fmt.Errorf("You're using %s.", st.Robot)
		}
		if n := st.queuePosition(userID); n > 0 {
			return "", fmt.Errorf("You're already number %d in the queue.", n)
		}
		if st.Session == nil && st.next(now) == nil {
			return "", fmt.Errorf("%s is free. Tap Start session.", st.Robot)
		}
		st.Queue = append(st.Queue, &queueEntry{UserID: userID, Name: name, JoinedAt: now})
		return fmt.Sprintf("You're number %d in the queue. You'll get a notification when it's your turn.", len(st.Queue)), nil
	})
}

func (st *queueState) leave(userID uint, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		n := st.queuePosition(userID)
		if n == 0 {
			return "", errors.New("You aren't in the queue.")
		}
		st.removeFromQueue(st.Queue[n-1], QueueLeftByThemselves, now)
		return "You've left the queue.", nil
	})
}

// staffEnd is a booking manager stopping whoever's session is running.
func (st *queueState) staffEnd(by string, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		s := st.Session
		if s == nil {
			return "", fmt.Errorf("Nobody is using %s.", st.Robot)
		}
		st.notify(s.UserID, "%s stopped your session on %s.", by, st.Robot)
		st.endSession(QueueEndByStaff, now)
		return fmt.Sprintf("Stopped %s's session.", s.Name), nil
	})
}

// staffRemove is a booking manager taking someone out of the queue.
func (st *queueState) staffRemove(entryID uint, by string, now time.Time) (string, error) {
	return st.run(now, func() (string, error) {
		for _, e := range st.Queue {
			if e.ID == entryID {
				st.removeFromQueue(e, QueueLeftByStaff, now)
				st.notify(e.UserID, "%s took you out of the queue for %s.", by, st.Robot)
				return fmt.Sprintf("Took %s out of the queue.", e.Name), nil
			}
		}
		return "", errors.New("They aren't in the queue any more.")
	})
}

// switchOff is walk-in use and queue being switched off: a walk-in
// session stops at once and the queue is cleared. A booked session's record
// ends quietly; the booking itself carries on as an ordinary booking.
func (st *queueState) switchOff(now time.Time) {
	if s := st.Session; s != nil {
		if s.BookingID == 0 {
			st.notify(s.UserID, "Your session on %s stopped: using it without a booking was switched off.", st.Robot)
		}
		s.EndedAt, s.EndReason = &now, QueueEndSwitchedOff
		st.Ended = append(st.Ended, s)
		st.Session = nil
	}
	for len(st.Queue) > 0 {
		e := st.Queue[0]
		st.removeFromQueue(e, QueueLeftSwitchedOff, now)
		st.notify(e.UserID, "The queue for %s was cleared: it was switched off.", st.Robot)
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
