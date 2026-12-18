package main

// Walk-in use and queue for Mech Lab robots: someone can start a session
// whenever the robot is free, join a queue while it is busy, and must start
// their booked time within a few minutes or the booking is released. It is
// switched on per robot (Resource.QueueEnabled); robots without it work as
// before. The rules are in robot_queue_rules.go; this file stores them.

import "time"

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
