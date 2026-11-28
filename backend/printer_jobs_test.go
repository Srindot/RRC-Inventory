package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// trackingPrinter is a printer whose print-log events can be inspected
// without a database: trackJobLocked only queues them.
func trackingPrinter() *printer {
	return &printer{cfg: PrinterConfig{ID: "printer-1", Name: "Printer 1"}, jobs: &gorm.DB{}, reconciled: true}
}

// report sets what a status report would and runs the state machine.
func (p *printer) report(state, file string, printError int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous := p.state
	p.state, p.fileName, p.printError = state, file, printError
	p.trackJobLocked(previous)
}

func (p *printer) takeEvents() []jobEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	events := p.jobEvents
	p.jobEvents = nil
	return events
}

func TestFirstReportAfterStartReconciles(t *testing.T) {
	p := trackingPrinter()
	p.reconciled = false
	p.report("RUNNING", "asha_bracket", 0)

	events := p.takeEvents()
	if len(events) != 1 || events[0].kind != jobReconcile || events[0].fileName != "asha_bracket" || events[0].state != "RUNNING" {
		t.Fatalf("expected one reconcile event for the running file, got %+v", events)
	}
	if p.currentJob == nil || p.currentJob.FileName != "asha_bracket" {
		t.Fatalf("the running job is not being tracked: %+v", p.currentJob)
	}

	// Later reports carry on normally: no second open for the same file
	p.report("RUNNING", "asha_bracket", 0)
	if events := p.takeEvents(); len(events) != 0 {
		t.Errorf("same job re-opened after reconcile: %+v", events)
	}
}

func TestCancelFromThePrinterIsAStopNotAFailure(t *testing.T) {
	p := trackingPrinter()
	p.report("RUNNING", "part", 0)
	p.takeEvents()

	p.report("FAILED", "part", bambuPrintCancelled)
	events := p.takeEvents()
	if len(events) != 1 || events[0].result != "stopped" || events[0].stoppedBy == "" {
		t.Fatalf("a cancelled job should close as stopped with who/where, got %+v", events)
	}
}

func TestStopFromTheSiteIsCreditedEvenWhenThePrinterSaysFailed(t *testing.T) {
	p := trackingPrinter()
	p.report("RUNNING", "part", 0)
	p.takeEvents()

	p.recordAction("stop", "Srinath")
	// A later, unrelated action must not hide who stopped it
	p.recordAction("light", "Someone Else")
	p.report("FAILED", "part", 0)

	events := p.takeEvents()
	if len(events) != 1 || events[0].result != "stopped" || events[0].stoppedBy != "Srinath" {
		t.Fatalf("expected stopped by Srinath, got %+v", events)
	}
}

func TestGenuineFailureStaysAFailure(t *testing.T) {
	p := trackingPrinter()
	p.report("RUNNING", "part", 0)
	p.takeEvents()

	p.report("FAILED", "part", 0x0C003000)
	events := p.takeEvents()
	if len(events) != 1 || events[0].result != "failed" || events[0].stoppedBy != "" {
		t.Fatalf("expected a plain failure, got %+v", events)
	}
}

func TestOldStopIsNotCreditedForALaterFailure(t *testing.T) {
	p := trackingPrinter()
	p.recordAction("stop", "Srinath")
	p.mu.Lock()
	p.lastStopAt = time.Now().Add(-time.Hour)
	p.mu.Unlock()

	p.report("RUNNING", "part", 0)
	p.takeEvents()
	p.report("FAILED", "part", 0)
	if events := p.takeEvents(); len(events) != 1 || events[0].result != "failed" {
		t.Fatalf("an hour-old stop was credited: %+v", events)
	}
}

// --- with a database ------------------------------------------------------

func testJobsDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&PrintJob{}, &PrintUpload{}, &PrinterAction{}, &PrinterCredential{}, &Notification{},
		&User{}, &Group{}, &GroupPermission{}, &UserPermission{}); err != nil {
		t.Fatal(err)
	}
	db.Exec("TRUNCATE print_jobs, print_uploads, printer_actions, printer_credentials, notifications, users, groups, group_permissions, user_permissions RESTART IDENTITY CASCADE")
	return db
}

func dbPrinter(db *gorm.DB) *printer {
	return &printer{cfg: PrinterConfig{ID: "printer-1", Name: "Printer 1"}, jobs: db}
}

func jobsByFile(t *testing.T, db *gorm.DB) map[string]PrintJob {
	t.Helper()
	var jobs []PrintJob
	db.Order("id").Find(&jobs)
	out := map[string]PrintJob{}
	for _, j := range jobs {
		out[j.FileName] = j
	}
	return out
}

func TestReconcileAdoptsTheRunningJob(t *testing.T) {
	db := testJobsDB(t)
	started := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "old_orphan", StartedAt: started.Add(-24 * time.Hour), Result: "running"})
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "wing", StartedAt: started, Result: "running"})

	p := dbPrinter(db)
	p.report("RUNNING", "wing", 0)
	p.flushJobEvents()

	var n int64
	db.Model(&PrintJob{}).Count(&n)
	if n != 2 {
		t.Fatalf("a restart opened a duplicate row: %d rows", n)
	}
	jobs := jobsByFile(t, db)
	if jobs["wing"].Result != "running" || !jobs["wing"].StartedAt.Equal(started) {
		t.Errorf("running job not adopted with its start time: %+v", jobs["wing"])
	}
	if jobs["old_orphan"].Result != "interrupted" || jobs["old_orphan"].EndedAt == nil {
		t.Errorf("orphan row not closed as interrupted: %+v", jobs["old_orphan"])
	}

	// The adopted row is the one that gets closed when the print ends
	p.report("FINISH", "wing", 0)
	p.flushJobEvents()
	if got := jobsByFile(t, db)["wing"]; got.Result != "finished" || got.EndedAt == nil {
		t.Errorf("adopted job not closed on finish: %+v", got)
	}
}

func TestReconcileClosesAJobThatEndedWhileTheSiteWasDown(t *testing.T) {
	db := testJobsDB(t)
	students := Group{Name: "Student"}
	db.Create(&students)
	sender := User{Name: "Asha", Email: "asha@x", Status: UserActive, GroupID: students.ID}
	db.Create(&sender)
	recordPrintUpload(db, "printer-1", "wing.gcode.3mf", sender.ID)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "wing", StartedAt: time.Now().Add(-time.Hour), Result: "running"})

	p := dbPrinter(db)
	p.report("FINISH", "wing", 0)
	p.flushJobEvents()

	if got := jobsByFile(t, db)["wing"]; got.Result != "finished" {
		t.Errorf("job that finished during the restart recorded as %q", got.Result)
	}
	var n int64
	db.Model(&Notification{}).Where("user_id = ?", sender.ID).Count(&n)
	if n != 1 {
		t.Errorf("sender got %d notifications, want 1", n)
	}
}

func TestReconcileMarksAnUnknownEndInterrupted(t *testing.T) {
	db := testJobsDB(t)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "wing", StartedAt: time.Now().Add(-time.Hour), Result: "running"})

	p := dbPrinter(db)
	p.report("IDLE", "", 0)
	p.flushJobEvents()
	if got := jobsByFile(t, db)["wing"]; got.Result != "interrupted" || got.EndedAt == nil {
		t.Errorf("expected interrupted, got %+v", got)
	}
}

func TestPrintLogRetriesWhenTheDatabaseFails(t *testing.T) {
	db := testJobsDB(t)
	p := dbPrinter(db)
	p.reconciled = true

	// Every write fails while the table "is missing"
	p.jobs = db.Table("no_such_table")
	p.report("RUNNING", "wing", 0)
	p.flushJobEvents()
	p.report("FINISH", "wing", 0)
	p.flushJobEvents()
	if len(p.jobBacklog) != 2 {
		t.Fatalf("expected the open and close kept for retry, backlog = %+v", p.jobBacklog)
	}

	// The database comes back: the next report writes both, in order
	p.jobs = db
	p.flushJobEvents()
	if len(p.jobBacklog) != 0 {
		t.Fatalf("backlog not cleared: %+v", p.jobBacklog)
	}
	if got := jobsByFile(t, db)["wing"]; got.Result != "finished" || got.EndedAt == nil {
		t.Errorf("job lost across the database outage: %+v", got)
	}
}

func TestJobRecordsWhoSentTheFile(t *testing.T) {
	db := testJobsDB(t)
	students := Group{Name: "Student"}
	db.Create(&students)
	sender := User{Name: "Asha", Email: "asha@x", Status: UserActive, GroupID: students.ID}
	db.Create(&sender)
	recordPrintUpload(db, "printer-1", "Wing.gcode.3mf", sender.ID)

	p := dbPrinter(db)
	p.reconciled = true
	p.lastReport = time.Now()
	p.report("RUNNING", "wing", 0)
	p.flushJobEvents()

	got := jobsByFile(t, db)["wing"]
	if got.SentByID == nil || *got.SentByID != sender.ID || got.SentBy != "Asha" {
		t.Errorf("sender not recorded on the job: %+v", got)
	}
	if status := p.status(); status.SentBy == nil || *status.SentBy != "Asha" {
		t.Errorf("status card does not show the sender: %+v", status.SentBy)
	}
}

func TestAuditRecordsPrinterActions(t *testing.T) {
	db := testJobsDB(t)
	m := &PrinterManager{byID: map[string]*printer{"printer-1": dbPrinter(db)}, db: db}
	m.Audit("printer-1", 7, "Srinath", "stop", "")
	m.Audit("printer-1", 7, "Srinath", "clear-files", "3 file(s) deleted")

	var actions []PrinterAction
	db.Order("id").Find(&actions)
	if len(actions) != 2 || actions[0].Action != "stop" || actions[0].PrinterName != "Printer 1" || actions[1].Detail != "3 file(s) deleted" {
		t.Errorf("unexpected audit rows: %+v", actions)
	}
}

func TestSavedAccessCodeYieldsToAnEditedEnv(t *testing.T) {
	db := testJobsDB(t)
	db.Create(&PrinterCredential{PrinterID: "printer-1", AccessCode: "fromui11", EnvCode: "envold11"})

	// PRINTERS unchanged since the UI save: the UI code wins
	m := NewPrinterManager([]PrinterConfig{{ID: "printer-1", Name: "Printer 1", Host: "127.0.0.1", Serial: "S", AccessCode: "envold11"}}, db)
	if code := m.byID["printer-1"].accessCode(); code != "fromui11" {
		t.Errorf("saved code not used: %q", code)
	}
	m.Close()

	// Someone has edited PRINTERS since: theirs wins, and the saved code goes
	m = NewPrinterManager([]PrinterConfig{{ID: "printer-1", Name: "Printer 1", Host: "127.0.0.1", Serial: "S", AccessCode: "envnew22"}}, db)
	defer m.Close()
	if code := m.byID["printer-1"].accessCode(); code != "envnew22" {
		t.Errorf("edited PRINTERS ignored: %q", code)
	}
	var n int64
	db.Model(&PrinterCredential{}).Count(&n)
	if n != 0 {
		t.Errorf("stale saved code kept")
	}
}

func TestLegacySavedAccessCodeGetsABaseline(t *testing.T) {
	db := testJobsDB(t)
	db.Create(&PrinterCredential{PrinterID: "printer-1", AccessCode: "fromui11"})

	m := NewPrinterManager([]PrinterConfig{{ID: "printer-1", Name: "Printer 1", Host: "127.0.0.1", Serial: "S", AccessCode: "envcode1"}}, db)
	defer m.Close()
	if code := m.byID["printer-1"].accessCode(); code != "fromui11" {
		t.Errorf("a code saved before this change stopped being used: %q", code)
	}
	var saved PrinterCredential
	db.First(&saved)
	if saved.EnvCode != "envcode1" {
		t.Errorf("baseline not recorded: %+v", saved)
	}
}

// Leftover "running" rows from restarts before reconciliation existed are
// closed without messaging their senders; only a recent one is announced.
func TestReconcileOnlyAnnouncesARecentInterruptedJob(t *testing.T) {
	db := testJobsDB(t)
	sender := User{Name: "Asha", Email: "asha@x.in", Status: UserActive}
	db.Create(&sender)
	for _, f := range []string{"old_part", "recent_part"} {
		db.Create(&PrintUpload{PrinterID: "printer-1", UserID: sender.ID, FileName: f + ".3mf", NameKey: printNameKey(f)})
	}
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "old_part", StartedAt: time.Now().Add(-10 * 24 * time.Hour), Result: "running"})
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "recent_part", StartedAt: time.Now().Add(-time.Hour), Result: "running"})

	p := dbPrinter(db)
	p.report("IDLE", "", 0)
	p.flushJobEvents()

	jobs := jobsByFile(t, db)
	for _, f := range []string{"old_part", "recent_part"} {
		if jobs[f].Result != "interrupted" {
			t.Errorf("%s: expected interrupted, got %q", f, jobs[f].Result)
		}
	}
	var texts []string
	db.Model(&Notification{}).Where("user_id = ?", sender.ID).Pluck("text", &texts)
	if len(texts) != 1 || !strings.Contains(texts[0], "recent_part") {
		t.Errorf("expected one message about recent_part, got %q", texts)
	}
}

// An idle printer keeps showing its last print's state and file. A weeks-old
// orphan row with that name is a leftover, not that print: it closes as
// interrupted with no duration, and nobody is told.
func TestReconcileIgnoresAStaleOrphanWithTheSameFile(t *testing.T) {
	for _, state := range []string{"FINISH", "FAILED"} {
		t.Run(state, func(t *testing.T) {
			db := testJobsDB(t)
			g := Group{Name: "Lab Admin"}
			db.Create(&g)
			db.Create(&GroupPermission{GroupID: g.ID, Perm: PermManagePrinters})
			db.Create(&User{Name: "Manager", Email: "m@x", Status: UserActive, GroupID: g.ID})
			sender := User{Name: "Asha", Email: "asha@x", Status: UserActive, GroupID: g.ID}
			db.Create(&sender)
			recordPrintUpload(db, "printer-1", "part.gcode.3mf", sender.ID)

			old := time.Now().Add(-20 * 24 * time.Hour).Truncate(time.Second)
			db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "part", StartedAt: old, Result: "running"})

			p := dbPrinter(db)
			p.report(state, "part", 0)
			p.flushJobEvents()

			got := jobsByFile(t, db)["part"]
			if got.Result != "interrupted" || got.EndedAt == nil || !got.EndedAt.Equal(old) {
				t.Errorf("stale orphan should close as interrupted with no duration, got %+v", got)
			}
			var n int64
			db.Model(&Notification{}).Count(&n)
			if n != 0 {
				t.Errorf("%d notifications about a print from 20 days ago, want 0", n)
			}
		})
	}
}

// An orphan older than the printer's newest finished row is not the print it
// is reporting on, however recent it is.
func TestReconcileIgnoresAnOrphanOlderThanTheLastClosedJob(t *testing.T) {
	db := testJobsDB(t)
	orphanStart := time.Now().Add(-5 * time.Hour)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "part", StartedAt: orphanStart, Result: "running"})
	ended := time.Now().Add(-time.Hour)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "other", StartedAt: orphanStart.Add(time.Hour), EndedAt: &ended, Result: "finished"})

	p := dbPrinter(db)
	p.report("FINISH", "part", 0)
	p.flushJobEvents()

	if got := jobsByFile(t, db)["part"]; got.Result != "interrupted" {
		t.Errorf("orphan older than the last closed job recorded as %q", got.Result)
	}
	var n int64
	db.Model(&Notification{}).Count(&n)
	if n != 0 {
		t.Errorf("%d notifications, want 0", n)
	}
}

// A printer running a file with the same name as a weeks-old orphan starts a
// new row instead of inheriting the orphan's start time.
func TestReconcileDoesNotAdoptAStaleOrphan(t *testing.T) {
	db := testJobsDB(t)
	old := time.Now().Add(-10 * 24 * time.Hour)
	db.Create(&PrintJob{PrinterID: "printer-1", PrinterName: "Printer 1", FileName: "part", StartedAt: old, Result: "running"})

	p := dbPrinter(db)
	p.report("RUNNING", "part", 0)
	p.flushJobEvents()

	var rows []PrintJob
	db.Order("started_at").Find(&rows)
	if len(rows) != 2 || rows[0].Result != "interrupted" || rows[1].Result != "running" || time.Since(rows[1].StartedAt) > time.Minute {
		t.Fatalf("expected the old row closed and a new running row, got %+v", rows)
	}
}

// A printer moving to a different file mid-run (no restart) closes the old
// job quietly: telling its sender the site was restarting would be false.
func TestFileSwitchMidRunIsQuiet(t *testing.T) {
	p := trackingPrinter()
	p.report("RUNNING", "first", 0)
	p.takeEvents()

	p.report("RUNNING", "second", 0)
	events := p.takeEvents()
	if len(events) != 2 || events[0].kind != jobClose || events[0].result != "interrupted" || !events[0].quiet || events[1].kind != jobOpen {
		t.Fatalf("expected a quiet close then an open, got %+v", events)
	}
}

// The cancel code left over from the last job must not turn the next job's
// genuine failure into a "stopped".
func TestStaleCancelCodeDoesNotCarryOver(t *testing.T) {
	p := trackingPrinter()
	p.report("RUNNING", "first", 0)
	p.report("FAILED", "first", bambuPrintCancelled)
	p.takeEvents()

	// The printer does not resend print_error, so the old code stays put
	keepError := func(state, file string) {
		p.mu.Lock()
		defer p.mu.Unlock()
		previous := p.state
		p.state, p.fileName = state, file
		p.trackJobLocked(previous)
	}
	keepError("RUNNING", "second")
	keepError("FAILED", "second")
	events := p.takeEvents()
	last := events[len(events)-1]
	if last.kind != jobClose || last.result != "failed" {
		t.Fatalf("a genuine failure after a cancel recorded as %+v", last)
	}
}
