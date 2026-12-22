package main

// Reports for staff with view_reports: one JSON document of usage totals for
// a date range, and a CSV of any one section. Everything is added up in SQL
// (GROUP BY); only the few loans still out are read, to judge "overdue".

import (
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type countRow struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type LoanReport struct {
	Started    int        `json:"started"`
	Returned   int        `json:"returned"`
	OutNow     int        `json:"out_now"`
	OverdueNow int        `json:"overdue_now"`
	TopItems   []countRow `json:"top_items"`
	ByLab      []countRow `json:"by_lab"`
}

type BookingRow struct {
	Name    string  `json:"name"`
	Hours   float64 `json:"hours"`
	Count   int     `json:"count"`
	NoShows int     `json:"no_shows"`
}

type BookingReport struct {
	ByResource []BookingRow `json:"by_resource"`
	Hours      float64      `json:"hours"`
	NoShows    int          `json:"no_shows"`
}

type PrintRow struct {
	Printer string  `json:"printer"`
	Jobs    int     `json:"jobs"`
	Hours   float64 `json:"hours"`
}

type PrintReport struct {
	Jobs      int        `json:"jobs"`
	Hours     float64    `json:"hours"` // only jobs with a recorded end
	ByPrinter []PrintRow `json:"by_printer"`
	ByResult  []countRow `json:"by_result"`
}

type PaperUserRow struct {
	Name   string `json:"name"`
	Jobs   int    `json:"jobs"`
	Sheets int    `json:"sheets"`
}

type PaperReport struct {
	Jobs     int            `json:"jobs"`
	Sheets   int            `json:"sheets"`
	TopUsers []PaperUserRow `json:"top_users"`
}

type LowStockRow struct {
	Name         string `json:"name"`
	StockLevel   int    `json:"stock_level"`
	ReorderLevel int    `json:"reorder_level"`
}

type ConsumableReport struct {
	LowNow     int           `json:"low_now"`
	LowItems   []LowStockRow `json:"low_items"`
	TakenTotal int           `json:"taken_total"`
	TopTaken   []countRow    `json:"top_taken"`
}

type PresenceRow struct {
	Lab        string  `json:"lab"`
	Sessions   int     `json:"sessions"`
	Hours      float64 `json:"person_hours"`
	AfterHours int     `json:"after_hours"`
}

type PresenceReport struct {
	Sessions   int           `json:"sessions"`
	Hours      float64       `json:"person_hours"`
	AfterHours int           `json:"after_hours"`
	ByLab      []PresenceRow `json:"by_lab"`
}

type Report struct {
	From        string           `json:"from"` // YYYY-MM-DD, "" = open
	To          string           `json:"to"`
	Loans       LoanReport       `json:"loans"`
	Bookings    BookingReport    `json:"bookings"`
	Printing    PrintReport      `json:"printing"`
	Paper       PaperReport      `json:"paper"`
	Spending    PurchaseSpending `json:"spending"`
	Consumables ConsumableReport `json:"consumables"`
	Presence    PresenceReport   `json:"presence"`
	Robots      []RobotUsage     `json:"robots"` // robot_report.go
}

// inRange limits q to rows whose column falls in [from, to); zero = open.
func inRange(q *gorm.DB, col string, from, to time.Time) *gorm.DB {
	if !from.IsZero() {
		q = q.Where(col+" >= ?", from)
	}
	if !to.IsZero() {
		q = q.Where(col+" < ?", to)
	}
	return q
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func buildReport(db *gorm.DB, from, to, now time.Time) (Report, error) {
	r := Report{}
	var err error
	step := func(e error) {
		if err == nil {
			err = e
		}
	}

	// Loans
	started := []string{LoanActive, LoanReturned, "not_found"}
	loans := func() *gorm.DB {
		return inRange(db.Model(&Loan{}).Where("status IN ?", started), "created_at", from, to)
	}
	var n int64
	step(loans().Count(&n).Error)
	r.Loans.Started = int(n)
	step(inRange(db.Model(&Loan{}).Where("status = ?", LoanReturned), "returned_at", from, to).Count(&n).Error)
	r.Loans.Returned = int(n)
	var open []Loan
	step(db.Select("id, status, expected_return_date, returned_at").Where("status = ?", LoanActive).Find(&open).Error)
	r.Loans.OutNow = len(open)
	for _, l := range open {
		if over, _ := loanOverdue(l, now); over {
			r.Loans.OverdueNow++
		}
	}
	r.Loans.TopItems = []countRow{}
	step(loans().Select("item_name AS name, COUNT(*) AS count").Group("item_name").
		Order("count DESC, item_name").Limit(10).Scan(&r.Loans.TopItems).Error)
	r.Loans.ByLab = []countRow{}
	step(loans().Select("lab_location AS name, COUNT(*) AS count").Group("lab_location").
		Order("count DESC, lab_location").Scan(&r.Loans.ByLab).Error)

	// Bookings: approved ones by start time, hours from start to end.
	r.Bookings.ByResource = []BookingRow{}
	step(inRange(db.Model(&Booking{}).Joins("JOIN resources ON resources.id = bookings.resource_id").
		Where("bookings.status = ?", BookingApproved), "bookings.start_time", from, to).
		Select(`resources.name AS name, COUNT(*) AS count,
			COALESCE(SUM(EXTRACT(EPOCH FROM bookings.end_time - bookings.start_time)) / 3600, 0) AS hours,
			COALESCE(SUM(CASE WHEN bookings.no_show THEN 1 ELSE 0 END), 0) AS no_shows`).
		Group("resources.name").Order("hours DESC, resources.name").Scan(&r.Bookings.ByResource).Error)
	for i := range r.Bookings.ByResource {
		b := &r.Bookings.ByResource[i]
		b.Hours = round1(b.Hours)
		r.Bookings.Hours += b.Hours
		r.Bookings.NoShows += b.NoShows
	}

	// 3D printing
	r.Printing.ByPrinter = []PrintRow{}
	r.Printing.ByResult = []countRow{}
	jobs := func() *gorm.DB { return inRange(db.Model(&PrintJob{}), "started_at", from, to) }
	step(jobs().Select(`printer_name AS printer, COUNT(*) AS jobs,
		COALESCE(SUM(EXTRACT(EPOCH FROM ended_at - started_at)) / 3600, 0) AS hours`).
		Group("printer_name").Order("jobs DESC, printer_name").Scan(&r.Printing.ByPrinter).Error)
	for i := range r.Printing.ByPrinter {
		p := &r.Printing.ByPrinter[i]
		p.Hours = round1(p.Hours)
		r.Printing.Jobs += p.Jobs
		r.Printing.Hours += p.Hours
	}
	step(jobs().Select("result AS name, COUNT(*) AS count").Group("result").
		Order("count DESC, result").Scan(&r.Printing.ByResult).Error)

	// Paper printing
	r.Paper.TopUsers = []PaperUserRow{}
	paper := func() *gorm.DB { return inRange(db.Model(&PaperJob{}), "created_at", from, to) }
	var tot PaperUserRow
	step(paper().Select("COUNT(*) AS jobs, COALESCE(SUM(sheets), 0) AS sheets").Scan(&tot).Error)
	r.Paper.Jobs, r.Paper.Sheets = tot.Jobs, tot.Sheets
	step(paper().Select("MAX(user_name) AS name, COUNT(*) AS jobs, COALESCE(SUM(sheets), 0) AS sheets").
		Group("user_id").Order("sheets DESC, name").Limit(10).Scan(&r.Paper.TopUsers).Error)

	// Spending
	spend, spendErr := purchaseSpending(db, from, to)
	step(spendErr)
	r.Spending = spend

	// Consumables
	low, lowErr := lowStockItems(db)
	step(lowErr)
	r.Consumables.LowItems = []LowStockRow{}
	for _, it := range low {
		r.Consumables.LowItems = append(r.Consumables.LowItems, LowStockRow{it.Name, it.StockLevel, it.ReorderLevel})
	}
	r.Consumables.LowNow = len(low)
	r.Consumables.TopTaken = []countRow{}
	step(inRange(db.Model(&ItemEvent{}).Joins("JOIN items ON items.id = item_events.item_id").
		Where("item_events.kind = ? AND item_events.quantity_delta < 0", EventTaken), "item_events.created_at", from, to).
		Select("items.name AS name, COALESCE(SUM(-item_events.quantity_delta), 0) AS count").
		Group("items.id, items.name").Order("count DESC, items.name").Limit(10).Scan(&r.Consumables.TopTaken).Error)
	step(inRange(db.Model(&ItemEvent{}).Where("kind = ? AND quantity_delta < 0", EventTaken), "created_at", from, to).
		Select("COALESCE(SUM(-quantity_delta), 0)").Scan(&r.Consumables.TakenTotal).Error)

	// Lab presence
	r.Presence.ByLab = []PresenceRow{}
	step(inRange(db.Model(&PresenceSession{}), "signed_in_at", from, to).
		Select(`lab, COUNT(*) AS sessions,
			COALESCE(SUM(EXTRACT(EPOCH FROM COALESCE(signed_out_at, ?::timestamptz) - signed_in_at)) / 3600, 0) AS hours,
			COALESCE(SUM(CASE WHEN after_hours THEN 1 ELSE 0 END), 0) AS after_hours`, now).
		Group("lab").Order("sessions DESC, lab").Scan(&r.Presence.ByLab).Error)
	for i := range r.Presence.ByLab {
		p := &r.Presence.ByLab[i]
		p.Hours = round1(p.Hours)
		r.Presence.Sessions += p.Sessions
		r.Presence.Hours += p.Hours
		r.Presence.AfterHours += p.AfterHours
	}

	// Mech Lab robots
	robots, robotErr := robotReport(db, from, to, now)
	step(robotErr)
	r.Robots = robots
	return r, err
}

func itoa(n int) string   { return strconv.Itoa(n) }
func f1(h float64) string { return strconv.FormatFloat(h, 'f', 1, 64) }
func rupeeText(p int64) string {
	return fmt.Sprintf("%d.%02d", p/100, p%100)
}

// reportCSV is one section as rows, header first. ok is false for an
// unknown section name.
func reportCSV(r Report, section string) (rows [][]string, ok bool) {
	switch section {
	case "loans":
		rows = [][]string{{"Part", "Name", "Count"},
			{"Summary", "Started", itoa(r.Loans.Started)}, {"Summary", "Returned", itoa(r.Loans.Returned)},
			{"Summary", "Out now", itoa(r.Loans.OutNow)}, {"Summary", "Overdue now", itoa(r.Loans.OverdueNow)}}
		for _, x := range r.Loans.TopItems {
			rows = append(rows, []string{"Most borrowed item", x.Name, itoa(x.Count)})
		}
		for _, x := range r.Loans.ByLab {
			rows = append(rows, []string{"Lab", x.Name, itoa(x.Count)})
		}
	case "bookings":
		rows = [][]string{{"Resource", "Bookings", "Hours", "No-shows"}}
		for _, x := range r.Bookings.ByResource {
			rows = append(rows, []string{x.Name, itoa(x.Count), f1(x.Hours), itoa(x.NoShows)})
		}
	case "printing":
		rows = [][]string{{"Part", "Name", "Jobs", "Hours"}}
		for _, x := range r.Printing.ByPrinter {
			rows = append(rows, []string{"Printer", x.Printer, itoa(x.Jobs), f1(x.Hours)})
		}
		for _, x := range r.Printing.ByResult {
			rows = append(rows, []string{"Result", x.Name, itoa(x.Count), ""})
		}
	case "paper":
		rows = [][]string{{"User", "Jobs", "Sheets"}}
		for _, x := range r.Paper.TopUsers {
			rows = append(rows, []string{x.Name, itoa(x.Jobs), itoa(x.Sheets)})
		}
	case "spending":
		rows = [][]string{{"Part", "Name", "Requests", "Approved (₹)", "Spent (₹)"}}
		for _, x := range r.Spending.ByThread {
			rows = append(rows, []string{"Research thread", x.Name, itoa(x.Requests), rupeeText(x.ApprovedPaise), rupeeText(x.SpentPaise)})
		}
		for _, x := range r.Spending.ByFunding {
			rows = append(rows, []string{"Funding source", x.Name, itoa(x.Requests), rupeeText(x.ApprovedPaise), rupeeText(x.SpentPaise)})
		}
	case "consumables":
		rows = [][]string{{"Part", "Name", "Quantity", "Reorder level"}}
		for _, x := range r.Consumables.TopTaken {
			rows = append(rows, []string{"Taken", x.Name, itoa(x.Count), ""})
		}
		for _, x := range r.Consumables.LowItems {
			rows = append(rows, []string{"Low now", x.Name, itoa(x.StockLevel), itoa(x.ReorderLevel)})
		}
	case "presence":
		rows = [][]string{{"Lab", "Sessions", "Person-hours", "After-hours sessions"}}
		for _, x := range r.Presence.ByLab {
			rows = append(rows, []string{x.Lab, itoa(x.Sessions), f1(x.Hours), itoa(x.AfterHours)})
		}
	case "robots":
		rows = [][]string{{"Robot", "Period from", "Booked hours", "Walk-in hours"}}
		for _, x := range r.Robots {
			for _, p := range x.Periods {
				rows = append(rows, []string{x.Name, p.Start, f1(p.BookedHours), f1(p.WalkInHours)})
			}
		}
	default:
		return nil, false
	}
	return rows, true
}

func registerReportRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	// load reads the range. "to" is a whole day, so the query ends at the
	// next midnight. With neither date given it is the last 90 days.
	load := func(c *gin.Context) (Report, bool) {
		from, err1 := parseDay(c.Query("from"))
		to, err2 := parseDay(c.Query("to"))
		if err1 != nil || err2 != nil {
			c.JSON(400, gin.H{"error": "Dates must look like 2026-12-31."})
			return Report{}, false
		}
		now := time.Now()
		if c.Query("from") == "" && c.Query("to") == "" {
			y, m, d := now.Date()
			to = time.Date(y, m, d, 0, 0, 0, 0, time.Local) // today, inclusive
			from = to.AddDate(0, 0, -90)
		}
		if !to.IsZero() {
			to = to.AddDate(0, 0, 1)
		}
		if !from.IsZero() && !to.IsZero() && !to.After(from) {
			c.JSON(400, gin.H{"error": "The end date must not be before the start date."})
			return Report{}, false
		}
		r, err := buildReport(db, from, to, now)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not build the report."})
			return Report{}, false
		}
		if !from.IsZero() {
			r.From = from.Format("2006-01-02")
		}
		if !to.IsZero() {
			r.To = to.AddDate(0, 0, -1).Format("2006-01-02")
		}
		return r, true
	}
	g := api.Group("", requireLogin, requirePerm(PermViewReports))
	g.GET("/reports", func(c *gin.Context) {
		if r, ok := load(c); ok {
			c.JSON(200, r)
		}
	})
	g.GET("/reports.csv", func(c *gin.Context) {
		section := c.Query("section")
		if _, ok := reportCSV(Report{}, section); !ok {
			c.JSON(400, gin.H{"error": "Unknown report section."})
			return
		}
		r, ok := load(c)
		if !ok {
			return
		}
		rows, _ := reportCSV(r, section)
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="report-%s.csv"`, section))
		w := newSafeCSVWriter(c.Writer)
		for _, row := range rows {
			w.Write(row)
		}
		w.Flush()
	})
}
