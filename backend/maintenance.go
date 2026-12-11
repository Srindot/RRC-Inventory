package main

// Equipment status and maintenance.
//
// Staff with manage_maintenance set an item's status (working, needs repair,
// out of service, retired) with a reason, log maintenance (repairs,
// servicing, calibration, inspections) and keep recurring schedules
// ("calibrate every 6 months"). A record logged against a schedule moves its
// next due date on; deleting that record puts the dates back. A background
// job tells the maintenance staff (and the item's custodian, if they still
// have an active account) once when a task falls due and again every week
// while it stays overdue. Schedules of deleted items and of printers no
// longer configured are skipped; staff can delete them from the overview.
//
// The 3D printers are not catalogue items: records and schedules point at
// either an item (ItemID) or a printer (PrinterID, the printer's config id).

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// --- MODELS ---

const (
	MaintRepair      = "repair"
	MaintService     = "service"
	MaintCalibration = "calibration"
	MaintInspection  = "inspection"
)

var maintKinds = []string{MaintRepair, MaintService, MaintCalibration, MaintInspection}

const (
	IntervalDays   = "days"
	IntervalWeeks  = "weeks"
	IntervalMonths = "months"
)

var intervalUnits = []string{IntervalDays, IntervalWeeks, IntervalMonths}

// MaintenanceRecord is one piece of work done on an item or a printer.
type MaintenanceRecord struct {
	gorm.Model
	ItemID       *uint     `json:"item_id" gorm:"index"`
	PrinterID    *string   `json:"printer_id" gorm:"index"`
	ScheduleID   *uint     `json:"schedule_id" gorm:"index"`
	DoneOn       time.Time `json:"done_on" gorm:"index"`
	Kind         string    `json:"kind"`
	Notes        string    `json:"notes"`
	CostPaise    int64     `json:"cost_paise" gorm:"not null;default:0"`
	DoneBy       string    `json:"done_by"` // who did the work: a person, a vendor
	RecordedByID *uint     `json:"recorded_by_id"`
	RecordedBy   string    `json:"recorded_by"`
	// The schedule's dates before this record moved them on, so deleting
	// the record can put them back. Nil when it did not move them.
	PrevLastDoneOn *time.Time `json:"-"`
	PrevNextDueOn  *time.Time `json:"-"`
}

// MaintenanceSchedule is a recurring task on an item or a printer.
type MaintenanceSchedule struct {
	gorm.Model
	ItemID        *uint      `json:"item_id" gorm:"index"`
	PrinterID     *string    `json:"printer_id" gorm:"index"`
	Task          string     `json:"task"` // "Calibrate the force sensor"
	Kind          string     `json:"kind"`
	IntervalValue int        `json:"interval_value"`
	IntervalUnit  string     `json:"interval_unit"` // days, weeks, months
	LastDoneOn    *time.Time `json:"last_done_on"`
	NextDueOn     time.Time  `json:"next_due_on" gorm:"index"`
	Notes         string     `json:"notes"`
	// NotifiedAt is when the last due or overdue notice went out for the
	// current due date; nil until the first one. Cleared when it is done.
	NotifiedAt *time.Time `json:"-"`
}

const (
	maintDueSoon      = 14 * 24 * time.Hour // shown as "Due soon" this far ahead
	maintRemindEvery  = 7 * 24 * time.Hour  // overdue notices repeat this often
	maxMaintNotes     = 2000
	maxMaintCostPaise = 1_000_000_000_00 // 1 billion rupees: a typo guard
)

// --- RULES ---

// nextDue is the due date one interval after from. Months stay in the month
// they land in: monthly from 31 Jan is 28 Feb, not 3 Mar.
func nextDue(from time.Time, value int, unit string) time.Time {
	switch unit {
	case IntervalDays:
		return from.AddDate(0, 0, value)
	case IntervalWeeks:
		return from.AddDate(0, 0, 7*value)
	default:
		return addMonths(from, value)
	}
}

// dayStart is midnight at the start of t's day, in the lab's timezone.
func dayStart(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// scheduleStatus: "overdue" once the due day has passed, "due" on the day
// and in the two weeks before it, else "current".
func scheduleStatus(s MaintenanceSchedule, now time.Time) string {
	due := dayStart(s.NextDueOn)
	switch {
	case !now.Before(due.AddDate(0, 0, 1)):
		return "overdue"
	case !now.Before(due.Add(-maintDueSoon)):
		return "due"
	}
	return "current"
}

// scheduleNeedsNotice reports whether a schedule's due or overdue notice
// should go out now: once when its due day arrives, then weekly.
func scheduleNeedsNotice(s MaintenanceSchedule, now time.Time) bool {
	if now.Before(dayStart(s.NextDueOn)) {
		return false
	}
	return s.NotifiedAt == nil || now.Sub(*s.NotifiedAt) >= maintRemindEvery
}

var itemStatusLabels = map[string]string{
	ItemWorking: "Working", ItemNeedsRepair: "Needs repair", ItemOutOfService: "Out of service", ItemRetired: "Retired",
}

// setItemStatus changes an item's status and logs it, in tx.
func setItemStatus(tx *gorm.DB, item *Item, actor eventActor, status, reason string) error {
	if item.Status == status {
		return nil
	}
	detail := fmt.Sprintf("%s → %s", itemStatusLabels[item.Status], itemStatusLabels[status])
	if item.Status == "" {
		detail = itemStatusLabels[status]
	}
	if reason != "" {
		detail += ": " + reason
	}
	if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("status", status).Error; err != nil {
		return err
	}
	item.Status = status
	return logItemEvent(tx, item.ID, actor, EventStatusChanged, detail, 0)
}

// --- PRINTERS ---

var printerIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// printerNames maps configured printer ids to their names.
func printerNames(m *PrinterManager) map[string]string {
	out := map[string]string{}
	if m == nil {
		return out
	}
	for _, p := range m.printers {
		out[p.cfg.ID] = p.cfg.Name
	}
	return out
}

// knownPrinter: a configured printer, or (with no manager, in tests) any
// well-formed id.
func knownPrinter(m *PrinterManager, id string) bool {
	if !printerIDPattern.MatchString(id) {
		return false
	}
	if m == nil {
		return true
	}
	return m.Has(id)
}

// --- REMINDERS ---

// sendMaintenanceReminders notifies about schedules that have come due: the
// maintenance staff always (they can open /maintenance), and the item's
// custodian too while their account is active, with a link to the item's
// page, which they can open. Schedules of deleted or retired items and of
// printers that are no longer configured are skipped.
func sendMaintenanceReminders(db *gorm.DB, now time.Time, printers *PrinterManager) {
	var due []MaintenanceSchedule
	db.Where("next_due_on < ?", dayStart(now).AddDate(0, 0, 1)).Find(&due)
	names := printerNames(printers)
	var staff []uint
	for _, s := range due {
		if !scheduleNeedsNotice(s, now) {
			continue
		}
		var custodian *uint
		what, itemLink := "", ""
		if s.ItemID != nil {
			var item Item
			if db.First(&item, "id = ?", *s.ItemID).Error != nil || item.Status == ItemRetired {
				continue
			}
			what, itemLink = item.Name, fmt.Sprintf("/items/%d", item.ID)
			if item.CustodianID != nil {
				var u User
				if db.First(&u, "id = ? AND status = ?", *item.CustodianID, UserActive).Error == nil {
					custodian = &u.ID
				}
			}
		} else if s.PrinterID != nil {
			if printers != nil && !printers.Has(*s.PrinterID) {
				continue
			}
			what = names[*s.PrinterID]
			if what == "" {
				what = "printer " + *s.PrinterID
			}
		} else {
			continue
		}
		if staff == nil {
			staff = usersWithPerm(db, PermManageMaintenance)
		}
		var text string
		if s.NotifiedAt == nil {
			text = fmt.Sprintf("Maintenance due: %s on %s (due %s).", s.Task, what, s.NextDueOn.Local().Format("2 Jan 2006"))
		} else {
			days := int(now.Sub(dayStart(s.NextDueOn)).Hours() / 24)
			text = fmt.Sprintf("Maintenance overdue: %s on %s, %s late.", s.Task, what, plural(int64(days), "day"))
		}
		notify(db, staff, text, "/maintenance")
		if custodian != nil && !slices.Contains(staff, *custodian) {
			notify(db, []uint{*custodian}, text, itemLink)
		}
		db.Model(&MaintenanceSchedule{}).Where("id = ?", s.ID).Update("notified_at", now)
	}
}

// moveMaintenanceToItem moves an item's maintenance records and schedules to
// another item, for merging duplicate items. Run it in the merge's
// transaction.
func moveMaintenanceToItem(tx *gorm.DB, from, into uint) error {
	if from == into {
		return nil
	}
	if err := tx.Model(&MaintenanceRecord{}).Where("item_id = ?", from).Update("item_id", into).Error; err != nil {
		return err
	}
	return tx.Model(&MaintenanceSchedule{}).Where("item_id = ?", from).Update("item_id", into).Error
}

// restoreScheduleAfterDelete puts a schedule's dates back after rec, logged
// against it, was deleted: from the latest record still logged against it,
// or else to the dates it had before rec moved them on. A schedule whose
// dates rec did not set (an older record, or edited since) is left alone.
func restoreScheduleAfterDelete(tx *gorm.DB, rec MaintenanceRecord) error {
	if rec.ScheduleID == nil {
		return nil
	}
	var s MaintenanceSchedule
	if err := tx.First(&s, "id = ?", *rec.ScheduleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if s.LastDoneOn == nil || !dayStart(*s.LastDoneOn).Equal(dayStart(rec.DoneOn)) {
		return nil
	}
	var latest MaintenanceRecord
	err := tx.Where("schedule_id = ? AND id <> ?", s.ID, rec.ID).Order("done_on DESC, id DESC").First(&latest).Error
	updates := map[string]interface{}{"notified_at": nil}
	switch {
	case err == nil:
		if dayStart(latest.DoneOn).Equal(dayStart(rec.DoneOn)) {
			return nil // another record of the same day keeps the dates
		}
		updates["last_done_on"] = latest.DoneOn
		updates["next_due_on"] = nextDue(latest.DoneOn, s.IntervalValue, s.IntervalUnit)
	case errors.Is(err, gorm.ErrRecordNotFound):
		if rec.PrevNextDueOn == nil {
			return nil // logged before the dates were stored: nothing to go back to
		}
		if rec.PrevLastDoneOn != nil {
			updates["last_done_on"] = *rec.PrevLastDoneOn
		} else {
			updates["last_done_on"] = gorm.Expr("NULL")
		}
		updates["next_due_on"] = *rec.PrevNextDueOn
	default:
		return err
	}
	return tx.Model(&MaintenanceSchedule{}).Where("id = ?", s.ID).Updates(updates).Error
}

// runLabCareReminders checks every hour for maintenance falling due and
// trainings about to expire. Each notice goes out once (overdue maintenance
// weekly), so running it often only makes the notices timely.
func runLabCareReminders(db *gorm.DB, printers *PrinterManager) {
	for {
		now := time.Now()
		sendMaintenanceReminders(db, now, printers)
		sendTrainingReminders(db, now)
		time.Sleep(time.Hour)
	}
}

// migrateMaintenanceAndTraining creates the tables for maintenance.go and
// training.go.
func migrateMaintenanceAndTraining(db *gorm.DB) error {
	return db.AutoMigrate(&MaintenanceRecord{}, &MaintenanceSchedule{}, &Training{}, &TrainingRecord{}, &TrainingSetting{})
}

// startMaintenanceAndTraining is main's one call: tables, then reminders.
func startMaintenanceAndTraining(db *gorm.DB, printers *PrinterManager) {
	if err := migrateMaintenanceAndTraining(db); err != nil {
		log.Fatalf("maintenance and training migration failed: %v", err)
	}
	go runLabCareReminders(db, printers)
}

// --- ROUTES ---

type scheduleView struct {
	MaintenanceSchedule
	Status      string `json:"status"`
	ItemName    string `json:"item_name,omitempty"`
	AssetTag    string `json:"asset_tag,omitempty"`
	PrinterName string `json:"printer_name,omitempty"`
	// Gone: the item was deleted or the printer is no longer configured.
	// Nobody is reminded about it; staff can delete it.
	Gone bool `json:"gone,omitempty"`
}

type maintRecordView struct {
	MaintenanceRecord
	ItemName    string `json:"item_name,omitempty"`
	AssetTag    string `json:"asset_tag,omitempty"`
	PrinterName string `json:"printer_name,omitempty"`
	Task        string `json:"task,omitempty"`
}

// maintTarget is what a record or schedule request is about.
type maintTarget struct {
	ItemID    *uint   `json:"item_id"`
	PrinterID *string `json:"printer_id"`
}

func (t *maintTarget) check(db *gorm.DB, printers *PrinterManager) (*Item, error) {
	if t.ItemID != nil && *t.ItemID == 0 {
		t.ItemID = nil
	}
	if t.PrinterID != nil && strings.TrimSpace(*t.PrinterID) == "" {
		t.PrinterID = nil
	}
	if (t.ItemID == nil) == (t.PrinterID == nil) {
		return nil, errors.New("Pick an item or a printer")
	}
	if t.ItemID != nil {
		var item Item
		if err := db.First(&item, "id = ?", *t.ItemID).Error; err != nil {
			return nil, errors.New("That item doesn't exist")
		}
		return &item, nil
	}
	if !knownPrinter(printers, *t.PrinterID) {
		return nil, errors.New("That printer doesn't exist")
	}
	return nil, nil
}

func registerMaintenanceRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc, printers *PrinterManager) {
	staff := api.Group("/maintenance", limitBody(defaultBodyLimit), requireLogin, requirePerm(PermManageMaintenance))

	views := func(schedules []MaintenanceSchedule, records []MaintenanceRecord) ([]scheduleView, []maintRecordView) {
		ids := []uint{}
		for _, s := range schedules {
			if s.ItemID != nil {
				ids = append(ids, *s.ItemID)
			}
		}
		for _, r := range records {
			if r.ItemID != nil {
				ids = append(ids, *r.ItemID)
			}
		}
		items := map[uint]Item{}
		if len(ids) > 0 {
			var list []Item
			db.Unscoped().Where("id IN ?", uniqueUints(ids)).Find(&list)
			for _, it := range list {
				items[it.ID] = it
			}
		}
		names := printerNames(printers)
		tag := func(it Item) string {
			if it.AssetTag == nil {
				return ""
			}
			return *it.AssetTag
		}
		now := time.Now()
		tasks := map[uint]string{}
		sv := make([]scheduleView, 0, len(schedules))
		for _, s := range schedules {
			v := scheduleView{MaintenanceSchedule: s, Status: scheduleStatus(s, now)}
			if s.ItemID != nil {
				it, ok := items[*s.ItemID]
				v.ItemName, v.AssetTag = it.Name, tag(it)
				v.Gone = !ok || it.DeletedAt.Valid
			} else if s.PrinterID != nil {
				v.PrinterName = names[*s.PrinterID]
				v.Gone = printers != nil && !printers.Has(*s.PrinterID)
			}
			tasks[s.ID] = s.Task
			sv = append(sv, v)
		}
		var missing []uint
		for _, r := range records {
			if r.ScheduleID != nil {
				if _, ok := tasks[*r.ScheduleID]; !ok {
					missing = append(missing, *r.ScheduleID)
				}
			}
		}
		if len(missing) > 0 {
			var more []MaintenanceSchedule
			db.Unscoped().Where("id IN ?", uniqueUints(missing)).Find(&more)
			for _, s := range more {
				tasks[s.ID] = s.Task
			}
		}
		rv := make([]maintRecordView, 0, len(records))
		for _, r := range records {
			v := maintRecordView{MaintenanceRecord: r}
			if r.ItemID != nil {
				v.ItemName, v.AssetTag = items[*r.ItemID].Name, tag(items[*r.ItemID])
			} else if r.PrinterID != nil {
				v.PrinterName = names[*r.PrinterID]
			}
			if r.ScheduleID != nil {
				v.Task = tasks[*r.ScheduleID]
			}
			rv = append(rv, v)
		}
		return sv, rv
	}

	// The /maintenance page: what is broken, what is due, what was done.
	staff.GET("/overview", func(c *gin.Context) {
		var broken, issues []Item
		db.Where("status IN ?", []string{ItemNeedsRepair, ItemOutOfService}).Order("status, name").Find(&broken)
		db.Where("status = ? AND issue <> ''", ItemWorking).Order("name").Find(&issues)
		var schedules []MaintenanceSchedule
		db.Where("next_due_on < ?", dayStart(time.Now()).Add(maintDueSoon).AddDate(0, 0, 1)).Order("next_due_on").Find(&schedules)
		// Retired items need no upkeep.
		kept := schedules[:0]
		retired := map[uint]bool{}
		var retiredIDs []uint
		db.Model(&Item{}).Where("status = ?", ItemRetired).Pluck("id", &retiredIDs)
		for _, id := range retiredIDs {
			retired[id] = true
		}
		for _, s := range schedules {
			if s.ItemID == nil || !retired[*s.ItemID] {
				kept = append(kept, s)
			}
		}
		var records []MaintenanceRecord
		db.Order("done_on DESC, id DESC").Limit(30).Find(&records)
		sv, rv := views(kept, records)
		var printerSchedules []MaintenanceSchedule
		db.Where("printer_id IS NOT NULL").Order("next_due_on").Find(&printerSchedules)
		psv, _ := views(printerSchedules, nil)
		printerList := []gin.H{}
		for id, name := range printerNames(printers) {
			printerList = append(printerList, gin.H{"id": id, "name": name})
		}
		slices.SortFunc(printerList, func(a, b gin.H) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
		c.JSON(200, gin.H{"broken": broken, "issues": issues, "schedules": sv, "records": rv,
			"printers": printerList, "printer_schedules": psv})
	})

	// One item's status, schedules and records, for the item page's panel.
	staff.GET("/items/:id", func(c *gin.Context) {
		var item Item
		if err := db.First(&item, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Item not found"})
			return
		}
		var schedules []MaintenanceSchedule
		var records []MaintenanceRecord
		db.Where("item_id = ?", item.ID).Order("next_due_on").Find(&schedules)
		db.Where("item_id = ?", item.ID).Order("done_on DESC, id DESC").Find(&records)
		sv, rv := views(schedules, records)
		var events []ItemEvent
		db.Where("item_id = ? AND kind IN ?", item.ID, []string{EventStatusChanged, EventRepaired, EventIssueReported, EventIssueCleared}).
			Order("id DESC").Limit(20).Find(&events)
		c.JSON(200, gin.H{"item": item, "schedules": sv, "records": rv, "status_history": events})
	})

	// One printer's schedules and records.
	staff.GET("/printers/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !knownPrinter(printers, id) {
			c.JSON(404, gin.H{"error": "Printer not found"})
			return
		}
		var schedules []MaintenanceSchedule
		var records []MaintenanceRecord
		db.Where("printer_id = ?", id).Order("next_due_on").Find(&schedules)
		db.Where("printer_id = ?", id).Order("done_on DESC, id DESC").Find(&records)
		sv, rv := views(schedules, records)
		c.JSON(200, gin.H{"printer": gin.H{"id": id, "name": printerNames(printers)[id]}, "schedules": sv, "records": rv})
	})

	// Change an item's status, with a reason. from_issue uses the reported
	// problem as the reason (the one-click "Mark as needs repair").
	staff.POST("/items/:id/status", func(c *gin.Context) {
		var req struct {
			Status    string `json:"status"`
			Reason    string `json:"reason"`
			FromIssue bool   `json:"from_issue"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || !slices.Contains(itemStatuses, req.Status) {
			c.JSON(400, gin.H{"error": "Pick working, needs repair, out of service or retired."})
			return
		}
		reason := strings.TrimSpace(req.Reason)
		if len(reason) > 300 {
			c.JSON(400, gin.H{"error": "Keep the reason under 300 characters."})
			return
		}
		me := currentUser(c)
		var item Item
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.First(&item, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			if req.FromIssue && reason == "" && item.Issue != "" {
				reason = "Reported problem: " + item.Issue
				if item.IssueReportedBy != "" {
					reason += " (" + item.IssueReportedBy + ")"
				}
			}
			if reason == "" && req.Status != ItemWorking {
				return httpError{400, "Say why, so the next person knows.", nil}
			}
			if item.Status == req.Status {
				return httpError{400, "It already has that status.", nil}
			}
			return setItemStatus(tx, &item, actorFor(me), req.Status, reason)
		})
		var he httpError
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.JSON(404, gin.H{"error": "Item not found"})
		case errors.As(err, &he):
			c.JSON(he.code, gin.H{"error": he.msg})
		case err != nil:
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
		default:
			if req.Status == ItemNeedsRepair || req.Status == ItemOutOfService {
				if others := withoutUser(usersWithPerm(db, PermManageMaintenance), me.ID); len(others) > 0 {
					notify(db, others, fmt.Sprintf("%s marked %s as %s.", me.Name, item.Name, strings.ToLower(itemStatusLabels[req.Status])), "/maintenance")
				}
			}
			c.JSON(200, gin.H{"message": "Status changed", "item": item})
		}
	})

	// Log maintenance. Against a schedule it moves the next due date on.
	// A repair with set_working puts a broken item back to working (and
	// clears its reported problem).
	staff.POST("/records", func(c *gin.Context) {
		var req struct {
			maintTarget
			ScheduleID *uint  `json:"schedule_id"`
			DoneOn     string `json:"done_on"`
			Kind       string `json:"kind"`
			Notes      string `json:"notes"`
			CostPaise  int64  `json:"cost_paise"`
			DoneBy     string `json:"done_by"`
			SetWorking bool   `json:"set_working"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		item, err := req.check(db, printers)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		done, err := parseDayOrToday(req.DoneOn)
		if err != nil || done.After(time.Now()) {
			c.JSON(400, gin.H{"error": "Give the date the work was done, today or earlier."})
			return
		}
		req.Notes, req.DoneBy = strings.TrimSpace(req.Notes), strings.TrimSpace(req.DoneBy)
		switch {
		case !slices.Contains(maintKinds, req.Kind):
			c.JSON(400, gin.H{"error": "Pick repair, service, calibration or inspection."})
			return
		case len(req.Notes) > maxMaintNotes:
			c.JSON(400, gin.H{"error": "Keep the notes under 2000 characters."})
			return
		case len(req.DoneBy) > 100:
			c.JSON(400, gin.H{"error": "Keep who did it under 100 characters."})
			return
		case req.CostPaise < 0 || req.CostPaise > maxMaintCostPaise:
			c.JSON(400, gin.H{"error": "The cost doesn't look right."})
			return
		}
		me := currentUser(c)
		if req.DoneBy == "" {
			req.DoneBy = me.Name
		}
		by := me.ID
		rec := MaintenanceRecord{ItemID: req.ItemID, PrinterID: req.PrinterID, DoneOn: done, Kind: req.Kind,
			Notes: req.Notes, CostPaise: req.CostPaise, DoneBy: req.DoneBy, RecordedByID: &by, RecordedBy: me.Name}
		err = db.Transaction(func(tx *gorm.DB) error {
			if req.ScheduleID != nil && *req.ScheduleID != 0 {
				var s MaintenanceSchedule
				if err := tx.First(&s, "id = ?", *req.ScheduleID).Error; err != nil {
					return httpError{400, "That schedule doesn't exist.", nil}
				}
				if !sameUintPtr(s.ItemID, req.ItemID) || (s.PrinterID == nil) != (req.PrinterID == nil) ||
					(s.PrinterID != nil && *s.PrinterID != *req.PrinterID) {
					return httpError{400, "That schedule is for something else.", nil}
				}
				rec.ScheduleID = &s.ID
				// An older record logged late doesn't pull the due date back.
				if s.LastDoneOn == nil || !done.Before(*s.LastDoneOn) {
					prevDue := s.NextDueOn
					rec.PrevLastDoneOn, rec.PrevNextDueOn = s.LastDoneOn, &prevDue
					if err := tx.Model(&MaintenanceSchedule{}).Where("id = ?", s.ID).Updates(map[string]interface{}{
						"last_done_on": done, "next_due_on": nextDue(done, s.IntervalValue, s.IntervalUnit), "notified_at": nil,
					}).Error; err != nil {
						return err
					}
				}
			}
			if err := tx.Create(&rec).Error; err != nil {
				return err
			}
			if item == nil {
				return nil
			}
			detail := fmt.Sprintf("%s by %s", strings.ToUpper(req.Kind[:1])+req.Kind[1:], req.DoneBy)
			if req.Notes != "" {
				detail += ": " + req.Notes
			}
			kind := EventServiced
			if req.Kind == MaintRepair {
				kind = EventRepaired
			}
			if err := logItemEvent(tx, item.ID, actorFor(me), kind, detail, 0); err != nil {
				return err
			}
			if req.Kind == MaintRepair && req.SetWorking && (item.Status == ItemNeedsRepair || item.Status == ItemOutOfService) {
				if err := setItemStatus(tx, item, actorFor(me), ItemWorking, "repaired"); err != nil {
					return err
				}
				if item.Issue != "" {
					if err := tx.Model(&Item{}).Where("id = ?", item.ID).Updates(map[string]interface{}{"issue": "", "issue_reported_by": ""}).Error; err != nil {
						return err
					}
					return logItemEvent(tx, item.ID, actorFor(me), EventIssueCleared, "Repaired", 0)
				}
			}
			return nil
		})
		var he httpError
		if errors.As(err, &he) {
			c.JSON(he.code, gin.H{"error": he.msg})
			return
		}
		if err != nil {
			log.Printf("maintenance record: %v", err)
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved", "record": rec})
	})

	// A record entered by mistake. Its item history line stays. If it moved
	// a schedule on, the schedule's dates go back.
	staff.DELETE("/records/:id", func(c *gin.Context) {
		err := db.Transaction(func(tx *gorm.DB) error {
			var rec MaintenanceRecord
			if err := tx.First(&rec, "id = ?", c.Param("id")).Error; err != nil {
				return err
			}
			res := tx.Where("id = ?", rec.ID).Delete(&MaintenanceRecord{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			return restoreScheduleAfterDelete(tx, rec)
		})
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Record not found"})
			return
		}
		if err != nil {
			log.Printf("delete maintenance record: %v", err)
			c.JSON(500, gin.H{"error": "Could not delete. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Record deleted"})
	})

	type scheduleRequest struct {
		maintTarget
		Task          string `json:"task"`
		Kind          string `json:"kind"`
		IntervalValue int    `json:"interval_value"`
		IntervalUnit  string `json:"interval_unit"`
		NextDueOn     string `json:"next_due_on"` // "" = one interval from today
		Notes         string `json:"notes"`
	}
	checkSchedule := func(req *scheduleRequest) (time.Time, error) {
		req.Task, req.Notes = strings.TrimSpace(req.Task), strings.TrimSpace(req.Notes)
		switch {
		case req.Task == "" || len(req.Task) > 200:
			return time.Time{}, errors.New("Say what the task is, in under 200 characters.")
		case !slices.Contains(maintKinds, req.Kind):
			return time.Time{}, errors.New("Pick repair, service, calibration or inspection.")
		case !slices.Contains(intervalUnits, req.IntervalUnit) || req.IntervalValue < 1 ||
			(req.IntervalUnit == IntervalDays && req.IntervalValue > 3650) ||
			(req.IntervalUnit == IntervalWeeks && req.IntervalValue > 520) ||
			(req.IntervalUnit == IntervalMonths && req.IntervalValue > 120):
			return time.Time{}, errors.New("Give how often, in days, weeks or months (up to 10 years).")
		case len(req.Notes) > maxMaintNotes:
			return time.Time{}, errors.New("Keep the notes under 2000 characters.")
		}
		if strings.TrimSpace(req.NextDueOn) == "" {
			today, _ := parseDayOrToday("")
			return nextDue(today, req.IntervalValue, req.IntervalUnit), nil
		}
		due, err := parseDayOrToday(req.NextDueOn)
		if err != nil {
			return time.Time{}, errors.New("Give the next due date as a date.")
		}
		return due, nil
	}

	staff.POST("/schedules", func(c *gin.Context) {
		var req scheduleRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		if _, err := req.check(db, printers); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		due, err := checkSchedule(&req)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		s := MaintenanceSchedule{ItemID: req.ItemID, PrinterID: req.PrinterID, Task: req.Task, Kind: req.Kind,
			IntervalValue: req.IntervalValue, IntervalUnit: req.IntervalUnit, NextDueOn: due, Notes: req.Notes}
		if err := db.Create(&s).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Schedule added", "schedule": s})
	})

	// Edit a schedule's task, interval or next due date (not what it is for).
	staff.PUT("/schedules/:id", func(c *gin.Context) {
		var s MaintenanceSchedule
		if err := db.First(&s, "id = ?", c.Param("id")).Error; err != nil {
			c.JSON(404, gin.H{"error": "Schedule not found"})
			return
		}
		var req scheduleRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Invalid data"})
			return
		}
		due, err := checkSchedule(&req)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		updates := map[string]interface{}{"task": req.Task, "kind": req.Kind, "interval_value": req.IntervalValue,
			"interval_unit": req.IntervalUnit, "notes": req.Notes}
		if strings.TrimSpace(req.NextDueOn) != "" || req.IntervalValue != s.IntervalValue || req.IntervalUnit != s.IntervalUnit {
			if strings.TrimSpace(req.NextDueOn) == "" && s.LastDoneOn != nil {
				due = nextDue(*s.LastDoneOn, req.IntervalValue, req.IntervalUnit)
			}
			if !due.Equal(s.NextDueOn) {
				updates["next_due_on"], updates["notified_at"] = due, nil
			}
		}
		if err := db.Model(&MaintenanceSchedule{}).Where("id = ?", s.ID).Updates(updates).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not save. Please try again."})
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	staff.DELETE("/schedules/:id", func(c *gin.Context) {
		res := db.Where("id = ?", c.Param("id")).Delete(&MaintenanceSchedule{})
		if res.Error != nil {
			c.JSON(500, gin.H{"error": "Could not delete. Please try again."})
			return
		}
		if res.RowsAffected == 0 {
			c.JSON(404, gin.H{"error": "Schedule not found"})
			return
		}
		c.JSON(200, gin.H{"message": "Schedule deleted"})
	})
}

func withoutUser(ids []uint, id uint) []uint {
	out := ids[:0:0]
	for _, x := range ids {
		if x != id {
			out = append(out, x)
		}
	}
	return out
}
