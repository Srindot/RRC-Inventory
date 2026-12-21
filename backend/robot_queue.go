package main

// Walk-in use and queue for Mech Lab robots: someone can start a session
// whenever the robot is free, join a queue while it is busy, and must start
// their booked time within a few minutes or the booking is released. It is
// switched on per robot (Resource.QueueEnabled); robots without it work as
// before. The rules are in robot_queue_rules.go; this file stores them.

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RobotSession is someone using a robot, from Start session until it
// stopped. The rows are also the robot's usage history. A partial unique
// index allows only one running session per robot.
type RobotSession struct {
	ID         uint      `json:"id"`
	ResourceID uint      `json:"resource_id" gorm:"not null;uniqueIndex:idx_robot_sessions_running,where:ended_at IS NULL"`
	UserID     uint      `json:"user_id" gorm:"index"`
	Name       string    `json:"name"` // as it was when they started
	ThreadID   *uint     `json:"thread_id" gorm:"index"`
	ThreadName string    `json:"thread_name"`
	BookingID  *uint     `json:"booking_id" gorm:"index"` // the booking it used; empty for a walk-in
	StartedAt  time.Time `json:"started_at" gorm:"index"`
	EstEnd     time.Time `json:"est_end"` // when they said they'd be done; for a booking, its end
	OutOfTurn  bool      `json:"out_of_turn"`
	// The rule fields of queueSession (robot_queue_rules.go).
	StopsAt       *time.Time `json:"stops_at"`
	StopsFor      *uint      `json:"-"` // the booking it stops for
	CheckedAt     time.Time  `json:"-"`
	AnswerBy      *time.Time `json:"answer_by"`
	HalfwayAsked  bool       `json:"-"`
	EndNoticeSent bool       `json:"-"`
	ExtendAskedOf *uint      `json:"-"`
	EndedAt       *time.Time `json:"ended_at"`
	EndReason     string     `json:"end_reason"`
}

// RobotQueueEntry is one person's place in a robot's queue. A partial
// unique index allows one place per person per robot.
type RobotQueueEntry struct {
	ID         uint       `json:"id"`
	ResourceID uint       `json:"resource_id" gorm:"not null;uniqueIndex:idx_robot_queue_entries_waiting,where:left_at IS NULL"`
	UserID     uint       `json:"user_id" gorm:"not null;uniqueIndex:idx_robot_queue_entries_waiting,where:left_at IS NULL"`
	Name       string     `json:"name"`
	ThreadID   *uint      `json:"thread_id"`
	ThreadName string     `json:"thread_name"`
	JoinedAt   time.Time  `json:"joined_at"`
	CalledAt   *time.Time `json:"called_at"`  // told the robot is free for them
	WaitingAt  *time.Time `json:"waiting_at"` // arrived while the robot was in use
	LeftAt     *time.Time `json:"left_at" gorm:"index"`
	LeftReason string     `json:"left_reason"`
}

// queueCheckEvery is how often the server applies the rules: reminders,
// releasing bookings nobody started, handovers and questions.
const queueCheckEvery = 30 * time.Second

// queueLoad is one robot's state as loaded, kept so that saving writes only
// what the rules changed.
type queueLoad struct {
	res      Resource
	st       *queueState
	session  *RobotSession    // the running session's row, if any
	bookings map[uint]Booking // the loaded bookings by id
	before   map[any]any      // each loaded rule struct as it was
	thread   *Thread          // the research thread of a new walk-in session
}

func queueSettingsOf(res Resource) queueSettings {
	return queueSettings{
		StartWithinMinutes: res.QueueStartWithinMinutes,
		HandoverMinutes:    res.QueueHandoverMinutes,
		OverrunMinutes:     res.QueueOverrunMinutes,
		CheckMinutes:       res.QueueCheckMinutes,
		AnswerMinutes:      res.QueueAnswerMinutes,
		MaxHours:           res.MaxHours,
	}
}

func idOf(p *uint) uint {
	if p == nil {
		return 0
	}
	return *p
}

func optID(id uint) *uint {
	if id == 0 {
		return nil
	}
	return &id
}

// loadQueue reads res's running session, its queue and the approved bookings
// the rules need: those running now or starting within the longest session
// plus the hour a booking may be started early.
func loadQueue(tx *gorm.DB, res Resource, now time.Time) (*queueLoad, error) {
	q := &queueLoad{res: res, st: &queueState{Robot: res.Name, Settings: queueSettingsOf(res)},
		bookings: map[uint]Booking{}, before: map[any]any{}}

	// Find, not First: no running session is the usual case, and First
	// would log it as an error every time.
	var rows []RobotSession
	if err := tx.Where("resource_id = ? AND ended_at IS NULL", res.ID).Limit(1).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 1 {
		row := rows[0]
		q.session = &row
		s := &queueSession{ID: row.ID, UserID: row.UserID, Name: row.Name, BookingID: idOf(row.BookingID),
			StartedAt: row.StartedAt, EstEnd: row.EstEnd, OutOfTurn: row.OutOfTurn, StopsAt: row.StopsAt,
			StopsFor: idOf(row.StopsFor), CheckedAt: row.CheckedAt, AnswerBy: row.AnswerBy, HalfwayAsked: row.HalfwayAsked,
			EndNoticeSent: row.EndNoticeSent, ExtendAskedOf: idOf(row.ExtendAskedOf)}
		if s.BookingID != 0 {
			var b Booking
			if tx.Unscoped().First(&b, "id = ?", s.BookingID).Error == nil {
				s.BookingStart, s.BookingEnd = b.StartTime, b.EndTime
			}
		}
		q.st.Session = s
		q.before[s] = *s
	}

	var entries []RobotQueueEntry
	if err := tx.Where("resource_id = ? AND left_at IS NULL", res.ID).Order("joined_at, id").Find(&entries).Error; err != nil {
		return nil, err
	}
	for _, e := range entries {
		qe := &queueEntry{ID: e.ID, UserID: e.UserID, Name: e.Name, JoinedAt: e.JoinedAt, CalledAt: e.CalledAt, WaitingAt: e.WaitingAt}
		q.st.Queue = append(q.st.Queue, qe)
		q.before[qe] = *qe
	}

	maxHours := res.MaxHours
	if maxHours <= 0 {
		maxHours = defaultMaxBookingHours
	}
	var bookings []Booking
	if err := tx.Where("resource_id = ? AND status = ? AND end_time > ? AND start_time < ?",
		res.ID, BookingApproved, now, now.Add(time.Duration(maxHours)*time.Hour+queueEarlyStart)).
		Order("start_time").Find(&bookings).Error; err != nil {
		return nil, err
	}
	for _, b := range bookings {
		q.bookings[b.ID] = b
		qb := &queueBooking{ID: b.ID, UserID: idOf(b.UserID), Name: b.BookedBy, Start: b.StartTime, End: b.EndTime,
			WaitingAt: b.QueueWaitingAt, CalledAt: b.QueueCalledAt, RemindedAt: b.QueueRemindedAt,
			NoticeAt: b.QueueNoticeAt, ReleasedAt: b.ReleasedAt, Used: b.SessionID != nil}
		q.st.Bookings = append(q.st.Bookings, qb)
		q.before[qb] = *qb
	}
	return q, nil
}

// save writes back what the rules changed and sends their notifications.
func (q *queueLoad) save(tx *gorm.DB) error {
	sessions := q.st.Ended
	if q.st.Session != nil {
		sessions = append(sessions, q.st.Session)
	}
	sessionOf := map[uint]uint{} // booking id -> the session that used it
	for _, s := range sessions {
		fields := map[string]interface{}{
			"booking_id": optID(s.BookingID), "est_end": s.EstEnd, "out_of_turn": s.OutOfTurn, "stops_at": s.StopsAt,
			"stops_for": optID(s.StopsFor), "checked_at": s.CheckedAt, "answer_by": s.AnswerBy, "halfway_asked": s.HalfwayAsked,
			"end_notice_sent": s.EndNoticeSent, "extend_asked_of": optID(s.ExtendAskedOf),
			"ended_at": s.EndedAt, "end_reason": s.EndReason,
		}
		before, loaded := q.before[s].(queueSession)
		switch {
		case s.ID == 0:
			row := RobotSession{ResourceID: q.res.ID, UserID: s.UserID, Name: s.Name, BookingID: optID(s.BookingID),
				StartedAt: s.StartedAt, EstEnd: s.EstEnd, OutOfTurn: s.OutOfTurn, StopsAt: s.StopsAt, StopsFor: optID(s.StopsFor),
				CheckedAt: s.CheckedAt, AnswerBy: s.AnswerBy, HalfwayAsked: s.HalfwayAsked, EndNoticeSent: s.EndNoticeSent,
				ExtendAskedOf: optID(s.ExtendAskedOf), EndedAt: s.EndedAt, EndReason: s.EndReason}
			// A session for a booking is for the booking's thread.
			if b, ok := q.bookings[s.BookingID]; ok {
				row.ThreadID, row.ThreadName = b.ThreadID, b.ThreadName
			} else if q.thread != nil {
				row.ThreadID, row.ThreadName = optID(q.thread.ID), q.thread.Name
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			s.ID = row.ID
		case !loaded || before != *s:
			if err := tx.Model(&RobotSession{}).Where("id = ?", s.ID).Updates(fields).Error; err != nil {
				return err
			}
		}
		if s.BookingID != 0 {
			sessionOf[s.BookingID] = s.ID
		}
		// A booked session stopped before the booking's end frees the rest
		// of it, so others can book or use that time. The end it was booked
		// with is kept. Switching the setting off leaves the booking whole.
		if s.EndedAt != nil && before.EndedAt == nil && s.BookingID != 0 && s.EndReason != QueueEndSwitchedOff &&
			s.EndedAt.Before(s.BookingEnd) {
			cut := later(*s.EndedAt, s.BookingStart)
			if err := tx.Model(&Booking{}).Where("id = ? AND end_time > ?", s.BookingID, cut).
				Updates(map[string]interface{}{"end_time": cut, "booked_end_time": gorm.Expr("COALESCE(booked_end_time, end_time)")}).Error; err != nil {
				return err
			}
		}
	}

	for _, e := range append(q.st.Queue, q.st.Left...) {
		if e.ID == 0 {
			row := RobotQueueEntry{ResourceID: q.res.ID, UserID: e.UserID, Name: e.Name, JoinedAt: e.JoinedAt,
				CalledAt: e.CalledAt, WaitingAt: e.WaitingAt, LeftAt: e.LeftAt, LeftReason: e.LeftReason}
			if q.thread != nil {
				row.ThreadID, row.ThreadName = optID(q.thread.ID), q.thread.Name
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			e.ID = row.ID
		} else if before, ok := q.before[e].(queueEntry); !ok || before != *e {
			if err := tx.Model(&RobotQueueEntry{}).Where("id = ?", e.ID).Updates(map[string]interface{}{
				"called_at": e.CalledAt, "waiting_at": e.WaitingAt, "left_at": e.LeftAt, "left_reason": e.LeftReason,
			}).Error; err != nil {
				return err
			}
		}
	}

	for _, b := range q.st.Bookings {
		before := q.before[b].(queueBooking)
		if before == *b {
			continue
		}
		fields := map[string]interface{}{
			"queue_waiting_at": b.WaitingAt, "queue_called_at": b.CalledAt, "queue_reminded_at": b.RemindedAt,
			"queue_notice_at": b.NoticeAt, "released_at": b.ReleasedAt,
		}
		if b.Used && !before.Used {
			fields["session_id"] = optID(sessionOf[b.ID])
		} else if !b.Used && before.Used {
			fields["session_id"] = nil // started early, stopped before it began
		}
		// A released booking frees the rest of its time; the end it was
		// booked with is kept, and a no-show can still be reported until then.
		if b.ReleasedAt != nil && before.ReleasedAt == nil && b.ReleasedAt.Before(b.End) {
			fields["end_time"] = later(*b.ReleasedAt, b.Start)
			fields["booked_end_time"] = b.End
		}
		if err := tx.Model(&Booking{}).Where("id = ?", b.ID).Updates(fields).Error; err != nil {
			return err
		}
	}

	for _, n := range q.st.Notices {
		if err := tx.Create(&Notification{UserID: n.UserID, Text: n.Text, Link: labPage(q.res)}).Error; err != nil {
			return err
		}
	}
	return nil
}

// runQueue loads res's state under its booking lock, so it never races a
// booking being made, runs act on it and saves the result. A refusal from
// act (refused) is still saved: the rules applied before it stand.
func runQueue(db *gorm.DB, res Resource, act func(q *queueLoad, now time.Time) (string, error)) (msg string, refused, err error) {
	return runQueueLocked(db, res, true, act)
}

// runQueueLocked is runQueue; with needOn it first checks, under the lock,
// that the switch is still on, so nothing starts on a robot being switched off.
func runQueueLocked(db *gorm.DB, res Resource, needOn bool, act func(q *queueLoad, now time.Time) (string, error)) (msg string, refused, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?::int, ?::int)", bookingLockKey, res.ID).Error; err != nil {
			return err
		}
		if needOn {
			var n int64
			if err := tx.Model(&Resource{}).Where("id = ? AND queue_enabled = ? AND active = ? AND lab = ?", res.ID, true, true, LabMech).
				Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				refused = errors.New("This robot has no walk-in use.")
				return nil
			}
		}
		now := time.Now()
		q, err := loadQueue(tx, res, now)
		if err != nil {
			return err
		}
		msg, refused = act(q, now)
		return q.save(tx)
	})
	return msg, refused, err
}

// applyQueueRules applies the due rules on every robot with walk-in use and
// queue switched on.
func applyQueueRules(db *gorm.DB) {
	var robots []Resource
	if err := db.Where("queue_enabled = ? AND active = ? AND lab = ?", true, true, LabMech).Find(&robots).Error; err != nil {
		log.Printf("robot queue: %v", err)
		return
	}
	for _, res := range robots {
		if _, _, err := runQueue(db, res, func(q *queueLoad, now time.Time) (string, error) {
			q.st.applyDueRules(now)
			return "", nil
		}); err != nil {
			log.Printf("robot queue %s: %v", res.Slug, err)
		}
	}
}

func runRobotQueueLoop(db *gorm.DB) {
	for {
		applyQueueRules(db)
		time.Sleep(queueCheckEvery)
	}
}

// switchOffQueue ends a walk-in session and clears the queue when walk-in use
// and queue is switched off on res.
func switchOffQueue(db *gorm.DB, res Resource) error {
	_, _, err := runQueueLocked(db, res, false, func(q *queueLoad, now time.Time) (string, error) {
		q.st.switchOff(now)
		return "", nil
	})
	return err
}

// walkInCheck says whether me may use res without a booking: the same checks
// as booking it, and on a robot that needs approval only people whose
// bookings are approved at once. Thread hours are not counted for walk-ins.
// It returns the research thread the session is for, if any.
func walkInCheck(db *gorm.DB, res Resource, me authUser, threadID uint, now time.Time) (*Thread, error) {
	if !me.can(PermBookMech) {
		return nil, errors.New("Your account can't book this. Ask a staff member.")
	}
	if reason := userBlock(db, me.ID, now); reason != "" {
		return nil, errors.New(reason)
	}
	if err := trainingGate(db, me, res.RequiredTrainingID, PermManageBookings); err != nil {
		return nil, errors.New(trainingMessage(err, "use this"))
	}
	if res.RequiresApproval && !me.can(PermAutoApprove) {
		return nil, fmt.Errorf("%s needs approval, so you can only use it in your own approved booking.", res.Name)
	}
	if !res.RequiresThread && threadID == 0 {
		return nil, nil
	}
	if threadID == 0 {
		return nil, errors.New("Pick the research thread this session is for.")
	}
	var thread Thread
	if db.Where("active = ?", true).First(&thread, threadID).Error != nil {
		return nil, errors.New("No such research thread.")
	}
	if !isThreadMember(db, thread.ID, me.ID) {
		return nil, fmt.Errorf("You're not a member of %s. Ask its lead to add you.", thread.Name)
	}
	if res.RequiresThread {
		var n int64
		db.Model(&ThreadResource{}).Where("thread_id = ? AND resource_id = ? AND status = ?", thread.ID, res.ID, AccessApproved).Count(&n)
		if n == 0 {
			return nil, fmt.Errorf("%s doesn't have access to %s yet. The thread lead can request it; a staff member signs it off.", thread.Name, res.Name)
		}
	}
	return &thread, nil
}

func registerRobotQueueRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	api = api.Group("", limitBody(defaultBodyLimit))

	// queueRobot is the Mech Lab robot named in the path, with walk-in use
	// and queue switched on.
	queueRobot := func(c *gin.Context) (Resource, bool) {
		var res Resource
		if err := db.Where("slug = ? AND lab = ? AND active = ? AND queue_enabled = ?", c.Param("slug"), LabMech, true, true).
			First(&res).Error; err != nil {
			c.JSON(404, gin.H{"error": "This robot has no walk-in use."})
			return res, false
		}
		return res, true
	}

	// Who is using the robot, who goes next and its bookings coming up. Open
	// to everyone, like the booking calendar; the page polls it.
	api.GET("/resources/:slug/status", func(c *gin.Context) {
		res, ok := queueRobot(c)
		if !ok {
			return
		}
		now := time.Now()
		q, err := loadQueue(db, res, now)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the robot's status. Please try again."})
			return
		}
		st := q.st
		out := gin.H{"now": now, "start_within_minutes": st.Settings.StartWithinMinutes,
			"handover_minutes": st.Settings.HandoverMinutes, "overrun_minutes": st.Settings.OverrunMinutes, "session": nil, "next": nil}
		if s := st.Session; s != nil {
			stopsFor := "" // whose booking the session stops for
			if b := st.booking(s.StopsFor); b != nil {
				stopsFor = b.Name
			}
			out["session"] = gin.H{"user_id": s.UserID, "name": s.Name, "thread_name": q.session.ThreadName,
				"booking_id": s.BookingID, "started_at": s.StartedAt, "est_end": s.EstEnd, "stops_at": s.StopsAt,
				"stops_for": stopsFor, "answer_by": s.AnswerBy, "out_of_turn": s.OutOfTurn, "extend_asked_of": s.ExtendAskedOf}
		}
		if t := st.next(now); t != nil {
			next := gin.H{"user_id": t.UserID, "name": t.Name, "waiting": t.waiting(), "booking_id": 0}
			if t.Booking != nil {
				next["booking_id"] = t.Booking.ID
			}
			// A booking is released at its start_by even while someone else
			// uses the robot, unless its owner is waiting.
			if st.Session == nil || t.waiting() || t.Booking != nil {
				next["start_by"] = t.startBy(st.Settings, now)
			}
			out["next"] = next
		}
		queue := []gin.H{}
		for _, e := range st.Queue {
			queue = append(queue, gin.H{"id": e.ID, "user_id": e.UserID, "name": e.Name, "joined_at": e.JoinedAt,
				"called_at": e.CalledAt, "waiting_at": e.WaitingAt})
		}
		out["queue"] = queue
		upcoming := []gin.H{}
		for _, b := range st.Bookings {
			if b.ReleasedAt == nil && !b.Used {
				upcoming = append(upcoming, gin.H{"id": b.ID, "user_id": b.UserID, "name": b.Name,
					"start_time": b.Start, "end_time": b.End})
			}
		}
		out["bookings"] = upcoming
		maxHours := res.MaxHours
		if maxHours <= 0 {
			maxHours = defaultMaxBookingHours
		}
		out["max_minutes"] = maxHours * 60
		c.JSON(200, out)
	})

	// mechRobot is the Mech Lab robot named in the path, whether or not
	// walk-in use is on now: its past sessions stay on the calendar.
	mechRobot := func(c *gin.Context) (Resource, bool) {
		var res Resource
		if err := db.Where("slug = ? AND lab = ?", c.Param("slug"), LabMech).First(&res).Error; err != nil {
			c.JSON(404, gin.H{"error": "No such lab or robot"})
			return res, false
		}
		return res, true
	}

	// Walk-in sessions in a range (?from=&to=, as for bookings), for the
	// calendar. Time in someone's booking shows as the booking itself, so a
	// session that ran into its user's booking, or started it early, shows
	// only its part before the booking. A running session is shown until the
	// time its user gave, or now if later.
	api.GET("/resources/:slug/sessions", func(c *gin.Context) {
		res, ok := mechRobot(c)
		if !ok {
			return
		}
		from, to := parseRange(c)
		var rows []RobotSession
		if err := db.Where("resource_id = ? AND started_at < ? AND (ended_at IS NULL OR ended_at > ?)", res.ID, to, from).
			Where("booking_id IS NULL OR started_at < (SELECT start_time FROM bookings WHERE bookings.id = robot_sessions.booking_id)").
			Order("started_at").Find(&rows).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the sessions. Please try again."})
			return
		}
		now := time.Now()
		out := []gin.H{}
		for _, s := range rows {
			end := later(s.EstEnd, now)
			if s.EndedAt != nil {
				end = *s.EndedAt
			}
			running := s.EndedAt == nil
			if s.BookingID != nil {
				var b Booking
				// Shown up to the booking, which shows the rest; still running
				// while it hasn't started.
				if db.Unscoped().Select("start_time").First(&b, "id = ?", *s.BookingID).Error == nil && b.StartTime.Before(end) {
					end, running = b.StartTime, running && now.Before(b.StartTime)
				}
			}
			out = append(out, gin.H{"id": s.ID, "user_id": s.UserID, "name": s.Name, "thread_id": idOf(s.ThreadID),
				"thread_name": s.ThreadName, "start_time": s.StartedAt, "end_time": end, "running": running,
				"before_booking": s.BookingID != nil})
		}
		c.JSON(200, out)
	})

	// How a session ended, for its calendar details: only for the person
	// and for staff.
	api.GET("/robot-sessions/:id", requireLogin, func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		var s RobotSession
		if err != nil || db.Where("id = ?", id).Limit(1).Find(&s).Error != nil || s.ID == 0 {
			c.JSON(404, gin.H{"error": "No such session"})
			return
		}
		me := currentUser(c)
		if s.UserID != me.ID && !me.can(PermManageBookings) && !me.can(PermApproveMechBookings) {
			c.JSON(403, gin.H{"error": "You don't have permission to do this"})
			return
		}
		c.JSON(200, gin.H{"id": s.ID, "end_reason": s.EndReason})
	})

	user := api.Group("/resources/:slug/session", requireLogin)

	// respond runs an action and answers with its message or refusal.
	respond := func(c *gin.Context, res Resource, act func(q *queueLoad, now time.Time) (string, error)) {
		msg, refused, err := runQueue(db, res, act)
		switch {
		case err != nil:
			log.Printf("robot queue %s: %v", res.Slug, err)
			c.JSON(500, gin.H{"error": "Something went wrong. Please try again."})
		case refused != nil:
			c.JSON(409, gin.H{"error": refused.Error()})
		default:
			c.JSON(200, gin.H{"message": msg})
		}
	}

	// Start session: a walk-in for so many minutes, or the person's own
	// booking (the minutes are then ignored).
	user.POST("/start", func(c *gin.Context) {
		var req struct {
			Minutes  int  `json:"minutes"`
			ThreadID uint `json:"thread_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		res, ok := queueRobot(c)
		if !ok {
			return
		}
		me := currentUser(c)
		thread, walkInErr := walkInCheck(db, res, me, req.ThreadID, time.Now())
		respond(c, res, func(q *queueLoad, now time.Time) (string, error) {
			q.thread = thread
			return q.st.start(me.ID, me.Name, req.Minutes, func() error { return walkInErr }, now)
		})
	})

	user.POST("/stop", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.stop(me.ID, now) })
		}
	})

	// Notify: whoever goes next has arrived while the robot is in use.
	user.POST("/notify", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.notifyArrival(me.ID, now) })
		}
	})

	user.POST("/extend", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.extend(me.ID, now) })
		}
	})

	// "How much longer?": a walk-in past its time gives a new one.
	user.POST("/estimate", func(c *gin.Context) {
		var req struct {
			Minutes int `json:"minutes"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.estimate(me.ID, req.Minutes, now) })
		}
	})

	// The answer "yes" to "Are you still using it?"
	user.POST("/still-using", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.stillUsing(me.ID, now) })
		}
	})

	// The next person's answer when the person using the robot asks them
	// for 15 more minutes.
	user.POST("/answer-extend", func(c *gin.Context) {
		var req struct {
			Yes bool `json:"yes"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.answerExtend(me.ID, req.Yes, now) })
		}
	})

	queue := api.Group("/resources/:slug/queue", requireLogin)

	// Join the queue while the robot is busy. Joining is for using it
	// without a booking, so the walk-in checks apply.
	queue.POST("/join", func(c *gin.Context) {
		var req struct {
			ThreadID uint `json:"thread_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		res, ok := queueRobot(c)
		if !ok {
			return
		}
		me := currentUser(c)
		thread, err := walkInCheck(db, res, me, req.ThreadID, time.Now())
		if err != nil {
			c.JSON(409, gin.H{"error": err.Error()})
			return
		}
		respond(c, res, func(q *queueLoad, now time.Time) (string, error) {
			q.thread = thread
			return q.st.join(me.ID, me.Name, now)
		})
	})

	queue.POST("/leave", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.leave(me.ID, now) })
		}
	})

	// Staff stop a session left running or take someone out of the queue:
	// the same people who can report anyone's no-show.
	staff := api.Group("/resources/:slug", requireLogin, requireAnyPerm(PermManageBookings, PermApproveMechBookings))

	staff.POST("/session/end", func(c *gin.Context) {
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.staffEnd(me.Name, now) })
		}
	})

	staff.POST("/queue/remove", func(c *gin.Context) {
		var req struct {
			ID uint `json:"id"` // the place in the queue
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if res, ok := queueRobot(c); ok {
			me := currentUser(c)
			respond(c, res, func(q *queueLoad, now time.Time) (string, error) { return q.st.staffRemove(req.ID, me.Name, now) })
		}
	})
}
