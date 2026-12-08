package main

// Purchase requests: someone asks the lab to buy something, a staff member
// approves or declines it, orders it and receives it into the inventory.
//
//	draft → submitted → approved → ordered → partially_received → received → closed
//	                  ↘ rejected
//	draft, submitted → withdrawn (by the requester)
//
// Every step is written to PurchaseEvent with who did it and when, and the
// requester is told about each one; approvers are told about new requests.
//
// Reuse hooks for other features:
//   - purchaseSpending(db, from, to) sums what was approved and spent per
//     research thread and per funding source (the reports page).
//   - createItemsFromPurchase makes the catalogue item(s) for a received
//     line; the receive response carries their ids so the page can open the
//     item's edit form.

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// --- MODELS ---

const (
	PurchaseDraft             = "draft"
	PurchaseSubmitted         = "submitted"
	PurchaseApproved          = "approved"
	PurchaseRejected          = "rejected"
	PurchaseOrdered           = "ordered"
	PurchasePartiallyReceived = "partially_received"
	PurchaseReceived          = "received"
	PurchaseClosed            = "closed"
	PurchaseWithdrawn         = "withdrawn"
)

var purchaseStatuses = []string{PurchaseDraft, PurchaseSubmitted, PurchaseApproved, PurchaseRejected, PurchaseOrdered,
	PurchasePartiallyReceived, PurchaseReceived, PurchaseClosed, PurchaseWithdrawn}

// Statuses whose money counts as committed (approved and not undone).
var purchaseCommitted = []string{PurchaseApproved, PurchaseOrdered, PurchasePartiallyReceived, PurchaseReceived, PurchaseClosed}

const (
	UrgencyLow    = "low"
	UrgencyNormal = "normal"
	UrgencyUrgent = "urgent"
)

// What a received line becomes in the inventory.
const (
	LineIntoNothing    = ""           // not catalogued (a service, a part used at once)
	LineIntoEquipment  = "equipment"  // new equipment, one item per unit
	LineIntoConsumable = "consumable" // a new consumable, stocked with what arrives
)

type PurchaseRequest struct {
	ID            uint      `json:"id"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	RequesterID   uint      `json:"requester_id" gorm:"index;not null"`
	RequesterName string    `json:"requester_name"`
	Reason        string    `json:"reason"`
	ThreadID      *uint     `json:"thread_id" gorm:"index"`
	ThreadName    string    `json:"thread_name"`
	FundingSource string    `json:"funding_source" gorm:"index"`
	Urgency       string    `json:"urgency" gorm:"not null;default:'normal'"`
	Status        string    `json:"status" gorm:"index;not null"`
	// Estimated is the sum of the lines' quantity × estimated unit cost.
	EstimatedPaise int64 `json:"estimated_paise" gorm:"not null;default:0"`
	// Set when it is ordered (and may be corrected on receipt). 0 = unknown.
	ActualCostPaise int64      `json:"actual_cost_paise" gorm:"not null;default:0"`
	OrderRef        string     `json:"order_ref"`
	Vendor          string     `json:"vendor"`
	SubmittedAt     *time.Time `json:"submitted_at"`
	DecidedAt       *time.Time `json:"decided_at" gorm:"index"`
	DecidedBy       string     `json:"decided_by"`
	DecisionComment string     `json:"decision_comment"`
	OrderedAt       *time.Time `json:"ordered_at"`
	ReceivedAt      *time.Time `json:"received_at"`
	ClosedAt        *time.Time `json:"closed_at"`

	Lines  []PurchaseLine  `json:"lines" gorm:"foreignKey:RequestID"`
	Events []PurchaseEvent `json:"events,omitempty" gorm:"foreignKey:RequestID"`
}

type PurchaseLine struct {
	ID          uint   `json:"id"`
	RequestID   uint   `json:"request_id" gorm:"index;not null"`
	Description string `json:"description"`
	Link        string `json:"link"`   // a product page, http(s) only
	Vendor      string `json:"vendor"` // where to buy it, if not the link
	Quantity    int    `json:"quantity"`
	// Estimated, as asked for; ActualUnitCostPaise is filled in on receipt.
	UnitCostPaise       int64 `json:"unit_cost_paise"`
	ActualUnitCostPaise int64 `json:"actual_unit_cost_paise" gorm:"not null;default:0"`
	// ItemID is an existing catalogue item to restock (a consumable) or to
	// add more of (equipment). Without it, Into says what to create.
	ItemID           *uint  `json:"item_id" gorm:"index"`
	Into             string `json:"into"`
	QuantityReceived int    `json:"quantity_received" gorm:"not null;default:0"`
}

// PurchaseEvent is one step in a request's life.
type PurchaseEvent struct {
	ID        uint      `json:"id"`
	RequestID uint      `json:"request_id" gorm:"index;not null"`
	UserID    *uint     `json:"user_id"`
	Actor     string    `json:"actor"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Comment   string    `json:"comment"`
	CreatedAt time.Time `json:"created_at"`
}

// setupPurchases creates the purchase tables.
func setupPurchases(db *gorm.DB) error {
	return db.AutoMigrate(&PurchaseRequest{}, &PurchaseLine{}, &PurchaseEvent{})
}

// --- RULES ---

// purchaseMoves lists who may move a request from one status to another.
// "requester" is the person who asked; "approver" holds approve_purchases.
type purchaseMove struct {
	from []string
	to   string
	who  string
}

var purchaseMoveRules = map[string]purchaseMove{
	"submit":   {[]string{PurchaseDraft}, PurchaseSubmitted, "requester"},
	"withdraw": {[]string{PurchaseDraft, PurchaseSubmitted}, PurchaseWithdrawn, "requester"},
	"approve":  {[]string{PurchaseSubmitted}, PurchaseApproved, "approver"},
	"reject":   {[]string{PurchaseSubmitted}, PurchaseRejected, "approver"},
	"order":    {[]string{PurchaseApproved}, PurchaseOrdered, "approver"},
	"receive":  {[]string{PurchaseOrdered, PurchasePartiallyReceived}, "", "approver"}, // to depends on what arrived
	"close":    {[]string{PurchasePartiallyReceived, PurchaseReceived}, PurchaseClosed, "approver"},
}

var (
	errPurchaseState = errors.New("This request can't do that in its current state.")
	errPurchaseWho   = errors.New("You can't do that to this request.")
)

// checkPurchaseMove says whether me may take action on r.
func checkPurchaseMove(r PurchaseRequest, me authUser, action string) error {
	rule, ok := purchaseMoveRules[action]
	if !ok {
		return errors.New("Unknown action.")
	}
	switch rule.who {
	case "requester":
		if r.RequesterID != me.ID {
			return errPurchaseWho
		}
	case "approver":
		if !me.can(PermApprovePurchases) {
			return errPurchaseWho
		}
	}
	for _, s := range rule.from {
		if r.Status == s {
			return nil
		}
	}
	return errPurchaseState
}

const (
	maxPurchaseLines     = 50
	maxPurchaseQuantity  = 10000
	maxPurchasePaise     = 100_000_000_00 // ₹10 crore per unit: a typo guard
	maxEquipmentPerLine  = 100            // each unit becomes its own item
	maxPurchaseTextShort = 200
	maxPurchaseTextLong  = 2000
)

type purchaseLineInput struct {
	Description   string `json:"description"`
	Link          string `json:"link"`
	Vendor        string `json:"vendor"`
	Quantity      int    `json:"quantity"`
	UnitCostPaise int64  `json:"unit_cost_paise"`
	ItemID        *uint  `json:"item_id"`
	Into          string `json:"into"`
}

type purchaseInput struct {
	Reason        string              `json:"reason"`
	ThreadID      *uint               `json:"thread_id"`
	FundingSource string              `json:"funding_source"`
	Urgency       string              `json:"urgency"`
	Lines         []purchaseLineInput `json:"lines"`
	Submit        bool                `json:"submit"` // send for approval now rather than keep a draft
}

func tooLong(s string, n int) bool { return utf8.RuneCountInString(s) > n }

// safeLink accepts only http(s) links, so a link can't run script when shown.
func safeLink(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// validatePurchase tidies in and returns the lines to save, or an error for
// the person filling in the form.
func validatePurchase(in *purchaseInput) ([]PurchaseLine, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	in.FundingSource = strings.TrimSpace(in.FundingSource)
	if in.Urgency == "" {
		in.Urgency = UrgencyNormal
	}
	if in.Urgency != UrgencyLow && in.Urgency != UrgencyNormal && in.Urgency != UrgencyUrgent {
		return nil, errors.New("Pick an urgency: low, normal or urgent.")
	}
	if in.Reason == "" || tooLong(in.Reason, maxPurchaseTextLong) {
		return nil, fmt.Errorf("Say why the lab needs this (up to %d characters).", maxPurchaseTextLong)
	}
	if tooLong(in.FundingSource, maxPurchaseTextShort) {
		return nil, errors.New("The funding source is too long.")
	}
	if len(in.Lines) == 0 || len(in.Lines) > maxPurchaseLines {
		return nil, fmt.Errorf("Add between 1 and %d things to buy.", maxPurchaseLines)
	}
	lines := make([]PurchaseLine, 0, len(in.Lines))
	for i, l := range in.Lines {
		n := i + 1
		l.Description, l.Link, l.Vendor = strings.TrimSpace(l.Description), strings.TrimSpace(l.Link), strings.TrimSpace(l.Vendor)
		if l.Description == "" || tooLong(l.Description, maxPurchaseTextShort) {
			return nil, fmt.Errorf("Line %d: describe what to buy (up to %d characters).", n, maxPurchaseTextShort)
		}
		if !safeLink(l.Link) || tooLong(l.Link, 500) {
			return nil, fmt.Errorf("Line %d: the link must start with http:// or https://.", n)
		}
		if tooLong(l.Vendor, maxPurchaseTextShort) {
			return nil, fmt.Errorf("Line %d: the vendor is too long.", n)
		}
		if l.Quantity < 1 || l.Quantity > maxPurchaseQuantity {
			return nil, fmt.Errorf("Line %d: the quantity must be between 1 and %d.", n, maxPurchaseQuantity)
		}
		if l.UnitCostPaise < 0 || l.UnitCostPaise > maxPurchasePaise {
			return nil, fmt.Errorf("Line %d: check the estimated cost.", n)
		}
		if l.ItemID != nil {
			l.Into = LineIntoNothing
		} else if l.Into != LineIntoNothing && l.Into != LineIntoEquipment && l.Into != LineIntoConsumable {
			return nil, fmt.Errorf("Line %d: pick what it becomes in the inventory.", n)
		}
		if l.ItemID == nil && l.Into == LineIntoEquipment && l.Quantity > maxEquipmentPerLine {
			return nil, fmt.Errorf("Line %d: new equipment gets one asset tag per unit, so at most %d per line.", n, maxEquipmentPerLine)
		}
		lines = append(lines, PurchaseLine{Description: l.Description, Link: l.Link, Vendor: l.Vendor, Quantity: l.Quantity,
			UnitCostPaise: l.UnitCostPaise, ItemID: l.ItemID, Into: l.Into})
	}
	return lines, nil
}

func estimateOf(lines []PurchaseLine) int64 {
	var sum int64
	for _, l := range lines {
		sum += int64(l.Quantity) * l.UnitCostPaise
	}
	return sum
}

// rupees formats paise for notifications: ₹1,234.50.
func rupees(paise int64) string {
	neg := paise < 0
	if neg {
		paise = -paise
	}
	whole := strconv.FormatInt(paise/100, 10)
	// Indian grouping: last three digits, then pairs.
	if len(whole) > 3 {
		head, tail := whole[:len(whole)-3], whole[len(whole)-3:]
		var parts []string
		for len(head) > 2 {
			parts = append([]string{head[len(head)-2:]}, parts...)
			head = head[:len(head)-2]
		}
		if head != "" {
			parts = append([]string{head}, parts...)
		}
		whole = strings.Join(parts, ",") + "," + tail
	}
	s := fmt.Sprintf("₹%s.%02d", whole, paise%100)
	if neg {
		return "-" + s
	}
	return s
}

// --- RECEIVING INTO THE INVENTORY ---

// createItemsFromPurchase makes the catalogue entries for qty units of a
// received line that has no consumable to restock: one item per unit for
// equipment (each gets its own asset tag), or a single consumable stocked
// with qty. A line linked to existing equipment copies that item's name and
// details. Each new item's history starts with "Received from purchase
// request #N". It runs inside the receipt's transaction.
//
// It is the one place a purchase creates items, so a later change (opening
// the inventory's edit form for each new item) only needs the ids it returns.
func createItemsFromPurchase(tx *gorm.DB, r PurchaseRequest, line PurchaseLine, qty int, actor eventActor, now time.Time) ([]Item, error) {
	unitCost := line.ActualUnitCostPaise
	if unitCost == 0 {
		unitCost = line.UnitCostPaise
	}
	date := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	template := Item{Name: line.Description, Kind: ItemKindEquipment}
	if line.ItemID != nil {
		if err := tx.First(&template, "id = ?", *line.ItemID).Error; err != nil {
			return nil, fmt.Errorf("item %d: %w", *line.ItemID, err)
		}
	} else if line.Into == LineIntoConsumable {
		template.Kind = ItemKindConsumable
	}
	base := Item{
		Name: template.Name, NameKey: itemKey(template.Name), HomeLab: template.HomeLab, Kind: template.Kind,
		Category: template.Category, LocationID: template.LocationID, Manufacturer: template.Manufacturer,
		ModelNumber: template.ModelNumber, Unit: template.Unit, ReorderLevel: template.ReorderLevel,
		NeedsApproval: template.NeedsApproval, LabOnly: template.LabOnly, RequiresTrainingID: template.RequiresTrainingID,
		PurchaseCostPaise: unitCost, PurchaseDate: &date, FundingSource: r.FundingSource,
		Notes: fmt.Sprintf("From purchase request #%d", r.ID),
	}
	detail := fmt.Sprintf("Received from purchase request #%d", r.ID)
	var made []Item
	if base.Kind == ItemKindConsumable {
		it := base
		it.StockLevel = qty
		if err := tx.Create(&it).Error; err != nil {
			return nil, err
		}
		if err := logItemEvent(tx, it.ID, actor, EventCreated, detail, qty); err != nil {
			return nil, err
		}
		return []Item{it}, nil
	}
	for i := 0; i < qty; i++ {
		it := base
		it.TotalQuantity = 1
		if err := tx.Create(&it).Error; err != nil {
			return nil, err
		}
		if err := logItemEvent(tx, it.ID, actor, EventCreated, detail, 1); err != nil {
			return nil, err
		}
		made = append(made, it)
	}
	return made, nil
}

type receiptLine struct {
	LineID              uint  `json:"line_id"`
	Quantity            int   `json:"quantity"`
	ActualUnitCostPaise int64 `json:"actual_unit_cost_paise"`
}

var errReceiptTooMany = errors.New("That is more than is still to arrive on a line.")

// receivePurchase records what arrived, in one transaction: each line's
// received count goes up (never past what was ordered, even with two people
// receiving at once), a linked consumable's stock goes up and is logged as
// restocked, and anything else becomes new items. It returns the request's
// new status and the items it created.
func receivePurchase(db *gorm.DB, requestID uint, got []receiptLine, actor eventActor, now time.Time) (string, []Item, error) {
	var status string
	var created []Item
	err := db.Transaction(func(tx *gorm.DB) error {
		var r PurchaseRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&r, "id = ?", requestID).Error; err != nil {
			return err
		}
		if r.Status != PurchaseOrdered && r.Status != PurchasePartiallyReceived {
			return errPurchaseState
		}
		gotSome := false
		for _, g := range got {
			if g.Quantity == 0 {
				continue
			}
			if g.Quantity < 0 || g.ActualUnitCostPaise < 0 || g.ActualUnitCostPaise > maxPurchasePaise {
				return errors.New("Check the quantities and costs.")
			}
			var line PurchaseLine
			if err := tx.First(&line, "id = ? AND request_id = ?", g.LineID, r.ID).Error; err != nil {
				return errors.New("A line is not on this request.")
			}
			res := tx.Model(&PurchaseLine{}).Where("id = ? AND quantity_received + ? <= quantity", line.ID, g.Quantity).
				Update("quantity_received", gorm.Expr("quantity_received + ?", g.Quantity))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errReceiptTooMany
			}
			if g.ActualUnitCostPaise > 0 {
				line.ActualUnitCostPaise = g.ActualUnitCostPaise
				if err := tx.Model(&line).Update("actual_unit_cost_paise", g.ActualUnitCostPaise).Error; err != nil {
					return err
				}
			}
			gotSome = true
			detail := fmt.Sprintf("Received from purchase request #%d", r.ID)
			var target Item
			restock := false
			if line.ItemID != nil {
				if err := tx.First(&target, "id = ?", *line.ItemID).Error; err != nil {
					return fmt.Errorf("The item on line %q no longer exists.", line.Description)
				}
				restock = target.Kind == ItemKindConsumable
			}
			switch {
			case restock:
				if err := tx.Model(&Item{}).Where("id = ?", target.ID).
					Update("stock_level", gorm.Expr("stock_level + ?", g.Quantity)).Error; err != nil {
					return err
				}
				if err := logItemEvent(tx, target.ID, actor, EventRestocked, detail, g.Quantity); err != nil {
					return err
				}
			case line.ItemID != nil || line.Into != LineIntoNothing:
				items, err := createItemsFromPurchase(tx, r, line, g.Quantity, actor, now)
				if err != nil {
					return err
				}
				created = append(created, items...)
				// A new consumable is restocked by later receipts of the line.
				if line.ItemID == nil && line.Into == LineIntoConsumable && len(items) == 1 {
					if err := tx.Model(&line).Update("item_id", items[0].ID).Error; err != nil {
						return err
					}
				}
			}
		}
		if !gotSome {
			return errors.New("Enter how many arrived on at least one line.")
		}
		var outstanding int64
		if err := tx.Model(&PurchaseLine{}).Where("request_id = ? AND quantity_received < quantity", r.ID).Count(&outstanding).Error; err != nil {
			return err
		}
		status = PurchasePartiallyReceived
		updates := map[string]interface{}{"status": status}
		if outstanding == 0 {
			status = PurchaseReceived
			updates["status"], updates["received_at"] = status, now
		}
		if err := tx.Model(&r).Updates(updates).Error; err != nil {
			return err
		}
		return addPurchaseEvent(tx, r.ID, actor, r.Status, status, "")
	})
	return status, created, err
}

func addPurchaseEvent(tx *gorm.DB, requestID uint, actor eventActor, from, to, comment string) error {
	return tx.Create(&PurchaseEvent{RequestID: requestID, UserID: actor.UserID, Actor: actor.Name, From: from, To: to, Comment: comment}).Error
}

// --- SPENDING ---

// SpendingRow is the money for one research thread or funding source.
type SpendingRow struct {
	Name     string `json:"name"` // "" = none given
	ThreadID *uint  `json:"thread_id,omitempty"`
	Requests int    `json:"requests"`
	// Approved is what approvers agreed to: the actual cost where known,
	// otherwise the estimate. Spent counts only actual costs.
	ApprovedPaise int64 `json:"approved_paise"`
	SpentPaise    int64 `json:"spent_paise"`
}

type PurchaseSpending struct {
	ByThread      []SpendingRow `json:"by_thread"`
	ByFunding     []SpendingRow `json:"by_funding"`
	ApprovedPaise int64         `json:"approved_paise"`
	SpentPaise    int64         `json:"spent_paise"`
}

// purchaseSpending totals the requests approved between from and to (by
// approval date; a zero time leaves that end open), per research thread and
// per funding source. Rows are sorted by name.
func purchaseSpending(db *gorm.DB, from, to time.Time) (PurchaseSpending, error) {
	q := db.Model(&PurchaseRequest{}).Where("status IN ?", purchaseCommitted)
	if !from.IsZero() {
		q = q.Where("decided_at >= ?", from)
	}
	if !to.IsZero() {
		q = q.Where("decided_at < ?", to)
	}
	type row struct {
		ThreadID   *uint
		ThreadName string
		Funding    string
		Requests   int
		Approved   int64
		Spent      int64
	}
	sel := `COUNT(*) AS requests,
		COALESCE(SUM(CASE WHEN actual_cost_paise > 0 THEN actual_cost_paise ELSE estimated_paise END), 0) AS approved,
		COALESCE(SUM(actual_cost_paise), 0) AS spent`
	var byThread, byFunding []row
	if err := q.Session(&gorm.Session{}).Select("thread_id, MAX(thread_name) AS thread_name, " + sel).
		Group("thread_id").Order("thread_name").Scan(&byThread).Error; err != nil {
		return PurchaseSpending{}, err
	}
	if err := q.Session(&gorm.Session{}).Select("funding_source AS funding, " + sel).
		Group("funding_source").Order("funding_source").Scan(&byFunding).Error; err != nil {
		return PurchaseSpending{}, err
	}
	out := PurchaseSpending{ByThread: []SpendingRow{}, ByFunding: []SpendingRow{}}
	for _, r := range byThread {
		name := r.ThreadName
		if r.ThreadID == nil {
			name = ""
		}
		out.ByThread = append(out.ByThread, SpendingRow{Name: name, ThreadID: r.ThreadID, Requests: r.Requests, ApprovedPaise: r.Approved, SpentPaise: r.Spent})
		out.ApprovedPaise += r.Approved
		out.SpentPaise += r.Spent
	}
	for _, r := range byFunding {
		out.ByFunding = append(out.ByFunding, SpendingRow{Name: r.Funding, Requests: r.Requests, ApprovedPaise: r.Approved, SpentPaise: r.Spent})
	}
	return out, nil
}

// --- ROUTES ---

// parseID reads a numeric path value, so it never reaches a query as text.
func pathUint(c *gin.Context, name string) (uint, bool) {
	n, err := strconv.ParseUint(c.Param(name), 10, 32)
	if err != nil || n == 0 {
		return 0, false
	}
	return uint(n), true
}

// parseDay reads a YYYY-MM-DD query value in local time; empty gives zero.
func parseDay(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.ParseInLocation("2006-01-02", s, time.Local)
}

func registerPurchaseRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	g := api.Group("/purchases", limitBody(defaultBodyLimit), requireLogin,
		requireAnyPerm(PermRequestPurchases, PermApprovePurchases, PermViewReports))
	seesAll := func(me authUser) bool { return me.can(PermApprovePurchases) || me.can(PermViewReports) }

	// load fetches :id with its lines; only its requester and staff see it.
	load := func(c *gin.Context, withEvents bool) (PurchaseRequest, bool) {
		var r PurchaseRequest
		id, ok := pathUint(c, "id")
		q := db.Preload("Lines", func(db *gorm.DB) *gorm.DB { return db.Order("id") })
		if withEvents {
			q = q.Preload("Events", func(db *gorm.DB) *gorm.DB { return db.Order("id") })
		}
		if !ok || q.First(&r, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Purchase request not found."})
			return r, false
		}
		me := currentUser(c)
		if r.RequesterID != me.ID && !seesAll(me) {
			c.JSON(404, gin.H{"error": "Purchase request not found."})
			return r, false
		}
		return r, true
	}

	// filtered applies the list filters from the query string.
	filtered := func(c *gin.Context, q *gorm.DB) (*gorm.DB, bool) {
		if s := c.Query("status"); s != "" {
			q = q.Where("status = ?", s)
		}
		if t := c.Query("thread_id"); t != "" {
			if t == "none" {
				q = q.Where("thread_id IS NULL")
			} else if n, err := strconv.ParseUint(t, 10, 32); err == nil {
				q = q.Where("thread_id = ?", n)
			} else {
				c.JSON(400, gin.H{"error": "Unknown research thread."})
				return nil, false
			}
		}
		if f, ok := c.GetQuery("funding_source"); ok && f != "" {
			q = q.Where("funding_source = ?", f)
		}
		from, err1 := parseDay(c.Query("from"))
		to, err2 := parseDay(c.Query("to"))
		if err1 != nil || err2 != nil {
			c.JSON(400, gin.H{"error": "Dates must look like 2026-12-31."})
			return nil, false
		}
		if !from.IsZero() {
			q = q.Where("created_at >= ?", from)
		}
		if !to.IsZero() {
			q = q.Where("created_at < ?", to.AddDate(0, 0, 1))
		}
		return q, true
	}

	// GET /api/purchases?scope=mine|approvals|all&status=&thread_id=&funding_source=
	g.GET("", func(c *gin.Context) {
		me := currentUser(c)
		q := db.Model(&PurchaseRequest{}).Preload("Lines", func(db *gorm.DB) *gorm.DB { return db.Order("id") })
		switch c.DefaultQuery("scope", "mine") {
		case "mine":
			q = q.Where("requester_id = ?", me.ID)
		case "approvals":
			if !me.can(PermApprovePurchases) {
				c.JSON(403, gin.H{"error": "You don't have permission to do this"})
				return
			}
			// Waiting for a decision, plus approved ones still to order and
			// ordered ones still to arrive: the approver's to-do list.
			q = q.Where("status IN ?", []string{PurchaseSubmitted, PurchaseApproved, PurchaseOrdered, PurchasePartiallyReceived})
		case "all":
			if !seesAll(me) {
				c.JSON(403, gin.H{"error": "You don't have permission to do this"})
				return
			}
			q = q.Where("status <> ?", PurchaseDraft)
		default:
			c.JSON(400, gin.H{"error": "Unknown list."})
			return
		}
		q, ok := filtered(c, q)
		if !ok {
			return
		}
		var out []PurchaseRequest
		if err := q.Order("created_at DESC").Limit(500).Find(&out).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load purchase requests."})
			return
		}
		if out == nil {
			out = []PurchaseRequest{}
		}
		c.JSON(200, out)
	})

	// What the form offers: the requester's threads and funding sources used before.
	g.GET("/options", func(c *gin.Context) {
		me := currentUser(c)
		var threads []Thread
		db.Where("active = ? AND id IN (?)", true, db.Model(&ThreadMember{}).Select("thread_id").Where("user_id = ?", me.ID)).
			Order("name").Find(&threads)
		type opt struct {
			ID   uint   `json:"id"`
			Name string `json:"name"`
		}
		mine := []opt{}
		for _, t := range threads {
			mine = append(mine, opt{t.ID, t.Name})
		}
		var funding []string
		db.Model(&PurchaseRequest{}).Where("funding_source <> ''").Distinct().Order("funding_source").Pluck("funding_source", &funding)
		var fromItems []string
		db.Model(&Item{}).Where("funding_source <> ''").Distinct().Order("funding_source").Pluck("funding_source", &fromItems)
		seen := map[string]bool{}
		all := []string{}
		for _, f := range append(funding, fromItems...) {
			if !seen[f] {
				seen[f] = true
				all = append(all, f)
			}
		}
		// Every thread for staff filters.
		allThreads := []opt{}
		if seesAll(me) {
			var ts []Thread
			db.Order("name").Find(&ts)
			for _, t := range ts {
				allThreads = append(allThreads, opt{t.ID, t.Name})
			}
		}
		c.JSON(200, gin.H{"threads": mine, "all_threads": allThreads, "funding_sources": all})
	})

	g.GET("/spending", requireAnyPerm(PermApprovePurchases, PermViewReports), func(c *gin.Context) {
		from, err1 := parseDay(c.Query("from"))
		to, err2 := parseDay(c.Query("to"))
		if err1 != nil || err2 != nil {
			c.JSON(400, gin.H{"error": "Dates must look like 2026-12-31."})
			return
		}
		if !to.IsZero() {
			to = to.AddDate(0, 0, 1)
		}
		s, err := purchaseSpending(db, from, to)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not add up the spending."})
			return
		}
		c.JSON(200, s)
	})

	g.GET("/export.csv", requireAnyPerm(PermApprovePurchases, PermViewReports), func(c *gin.Context) {
		q, ok := filtered(c, db.Model(&PurchaseRequest{}).Where("status <> ?", PurchaseDraft))
		if !ok {
			return
		}
		var reqs []PurchaseRequest
		if err := q.Preload("Lines", func(db *gorm.DB) *gorm.DB { return db.Order("id") }).Order("id").Find(&reqs).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not export purchase requests."})
			return
		}
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", `attachment; filename="purchase-requests.csv"`)
		w := newSafeCSVWriter(c.Writer)
		w.Write([]string{"Request", "Created", "Requested by", "Status", "Urgency", "Research thread", "Funding source", "Reason",
			"Line", "Quantity", "Received", "Estimated unit cost (₹)", "Actual unit cost (₹)", "Link", "Vendor",
			"Request estimate (₹)", "Request actual cost (₹)", "Order ref", "Decided by", "Decision comment"})
		money := func(p int64) string {
			if p == 0 {
				return ""
			}
			return fmt.Sprintf("%d.%02d", p/100, p%100)
		}
		for _, r := range reqs {
			for _, l := range r.Lines {
				vendor := l.Vendor
				if vendor == "" {
					vendor = r.Vendor
				}
				w.Write([]string{strconv.Itoa(int(r.ID)), r.CreatedAt.Format("2006-01-02 15:04"), r.RequesterName, r.Status, r.Urgency,
					r.ThreadName, r.FundingSource, r.Reason, l.Description, strconv.Itoa(l.Quantity), strconv.Itoa(l.QuantityReceived),
					money(l.UnitCostPaise), money(l.ActualUnitCostPaise), l.Link, vendor,
					money(r.EstimatedPaise), money(r.ActualCostPaise), r.OrderRef, r.DecidedBy, r.DecisionComment})
			}
		}
		w.Flush()
	})

	g.GET("/:id", func(c *gin.Context) {
		r, ok := load(c, true)
		if !ok {
			return
		}
		me := currentUser(c)
		actions := []string{}
		for _, a := range []string{"submit", "withdraw", "approve", "reject", "order", "receive", "close"} {
			if checkPurchaseMove(r, me, a) == nil {
				actions = append(actions, a)
			}
		}
		if r.Status == PurchaseDraft && r.RequesterID == me.ID {
			actions = append(actions, "edit")
		}
		c.JSON(200, gin.H{"request": r, "actions": actions})
	})

	// Requester's thread must be one they belong to.
	checkThread := func(c *gin.Context, me authUser, id *uint) (string, bool) {
		if id == nil {
			return "", true
		}
		var t Thread
		if db.First(&t, "id = ?", *id).Error != nil || !isThreadMember(db, t.ID, me.ID) {
			c.JSON(400, gin.H{"error": "Pick a research thread you are a member of."})
			return "", false
		}
		return t.Name, true
	}
	checkItems := func(c *gin.Context, lines []PurchaseLine) bool {
		for _, l := range lines {
			if l.ItemID == nil {
				continue
			}
			var n int64
			db.Model(&Item{}).Where("id = ?", *l.ItemID).Count(&n)
			if n == 0 {
				c.JSON(400, gin.H{"error": fmt.Sprintf("The item to restock for %q is not in the inventory.", l.Description)})
				return false
			}
		}
		return true
	}

	g.POST("", requirePerm(PermRequestPurchases), func(c *gin.Context) {
		var in purchaseInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
			return
		}
		lines, err := validatePurchase(&in)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		me := currentUser(c)
		threadName, ok := checkThread(c, me, in.ThreadID)
		if !ok || !checkItems(c, lines) {
			return
		}
		now := time.Now()
		r := PurchaseRequest{RequesterID: me.ID, RequesterName: me.Name, Reason: in.Reason, ThreadID: in.ThreadID, ThreadName: threadName,
			FundingSource: in.FundingSource, Urgency: in.Urgency, Status: PurchaseDraft, EstimatedPaise: estimateOf(lines), Lines: lines}
		if in.Submit {
			r.Status, r.SubmittedAt = PurchaseSubmitted, &now
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&r).Error; err != nil {
				return err
			}
			return addPurchaseEvent(tx, r.ID, actorFor(me), "", r.Status, "")
		})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save the request. Please try again."})
			return
		}
		if in.Submit {
			notifyPurchaseApprovers(db, r)
		}
		msg := "Draft saved"
		if in.Submit {
			msg = "Request sent for approval"
		}
		c.JSON(200, gin.H{"message": msg, "id": r.ID})
	})

	// Edit a draft. Lines are replaced as a whole.
	g.PUT("/:id", requirePerm(PermRequestPurchases), func(c *gin.Context) {
		var in purchaseInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
			return
		}
		r, ok := load(c, false)
		if !ok {
			return
		}
		me := currentUser(c)
		if r.RequesterID != me.ID {
			c.JSON(403, gin.H{"error": errPurchaseWho.Error()})
			return
		}
		if r.Status != PurchaseDraft {
			c.JSON(409, gin.H{"error": "Only a draft can be edited. Withdraw it and ask again to change it."})
			return
		}
		lines, err := validatePurchase(&in)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		threadName, ok := checkThread(c, me, in.ThreadID)
		if !ok || !checkItems(c, lines) {
			return
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&PurchaseRequest{}).Where("id = ? AND status = ?", r.ID, PurchaseDraft).Updates(map[string]interface{}{
				"reason": in.Reason, "thread_id": in.ThreadID, "thread_name": threadName, "funding_source": in.FundingSource,
				"urgency": in.Urgency, "estimated_paise": estimateOf(lines)})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errPurchaseState
			}
			if err := tx.Where("request_id = ?", r.ID).Delete(&PurchaseLine{}).Error; err != nil {
				return err
			}
			for i := range lines {
				lines[i].RequestID = r.ID
			}
			return tx.Create(&lines).Error
		})
		if errors.Is(err, errPurchaseState) {
			c.JSON(409, gin.H{"error": err.Error()})
			return
		} else if err != nil {
			c.JSON(500, gin.H{"error": "Could not save the request. Please try again."})
			return
		}
		if in.Submit {
			if code, body := movePurchase(db, r.ID, me, "submit", nil); code != 200 {
				c.JSON(code, body)
				return
			}
			c.JSON(200, gin.H{"message": "Request sent for approval"})
			return
		}
		c.JSON(200, gin.H{"message": "Draft saved"})
	})

	// POST /api/purchases/:id/<action> for submit, withdraw, approve, reject, order, close.
	for _, action := range []string{"submit", "withdraw", "approve", "reject", "order", "close"} {
		action := action
		g.POST("/:id/"+action, func(c *gin.Context) {
			var body map[string]interface{}
			if c.Request.ContentLength != 0 {
				if err := c.ShouldBindJSON(&body); err != nil {
					c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
					return
				}
			}
			r, ok := load(c, false)
			if !ok {
				return
			}
			code, out := movePurchase(db, r.ID, currentUser(c), action, body)
			c.JSON(code, out)
		})
	}

	g.POST("/:id/receive", func(c *gin.Context) {
		var body struct {
			Lines []receiptLine `json:"lines"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the request. Please try again."})
			return
		}
		r, ok := load(c, false)
		if !ok {
			return
		}
		me := currentUser(c)
		if err := checkPurchaseMove(r, me, "receive"); err != nil {
			c.JSON(purchaseErrCode(err), gin.H{"error": err.Error()})
			return
		}
		status, items, err := receivePurchase(db, r.ID, body.Lines, actorFor(me), time.Now())
		if err != nil {
			code := purchaseErrCode(err)
			msg := err.Error()
			if code == 500 && !strings.HasSuffix(msg, ".") {
				msg = "Could not record what arrived. Please try again."
			}
			c.JSON(code, gin.H{"error": msg})
			return
		}
		if status == PurchaseReceived {
			notify(db, []uint{r.RequesterID}, fmt.Sprintf("Everything on your purchase request #%d has arrived.", r.ID), purchaseLink(r.ID))
		} else {
			notify(db, []uint{r.RequesterID}, fmt.Sprintf("Part of your purchase request #%d has arrived.", r.ID), purchaseLink(r.ID))
		}
		type made struct {
			ID       uint    `json:"id"`
			Name     string  `json:"name"`
			AssetTag *string `json:"asset_tag"`
			Kind     string  `json:"kind"`
		}
		out := []made{}
		for _, it := range items {
			out = append(out, made{it.ID, it.Name, it.AssetTag, it.Kind})
		}
		c.JSON(200, gin.H{"message": "Receipt recorded", "status": status, "created_items": out})
	})
}

func purchaseLink(id uint) string { return fmt.Sprintf("/purchases?id=%d", id) }

func purchaseErrCode(err error) int {
	switch {
	case errors.Is(err, errPurchaseWho):
		return 403
	case errors.Is(err, errPurchaseState), errors.Is(err, errReceiptTooMany):
		return 409
	case errors.Is(err, gorm.ErrRecordNotFound):
		return 404
	}
	if msg := err.Error(); strings.HasSuffix(msg, ".") && len(msg) > 0 && msg[0] >= 'A' && msg[0] <= 'Z' {
		return 400 // a sentence written for the person
	}
	return 500
}

func notifyPurchaseApprovers(db *gorm.DB, r PurchaseRequest) {
	var ids []uint
	for _, id := range usersWithPerm(db, PermApprovePurchases) {
		if id != r.RequesterID {
			ids = append(ids, id)
		}
	}
	urgent := ""
	if r.Urgency == UrgencyUrgent {
		urgent = "Urgent: "
	}
	notify(db, ids, fmt.Sprintf("%s%s asks to buy %s (%s, purchase request #%d)", urgent, r.RequesterName,
		purchaseSummary(db, r), rupees(r.EstimatedPaise), r.ID), purchaseLink(r.ID))
}

// purchaseSummary is "Arduino Uno" or "Arduino Uno and 2 more".
func purchaseSummary(db *gorm.DB, r PurchaseRequest) string {
	lines := r.Lines
	if len(lines) == 0 {
		db.Where("request_id = ?", r.ID).Order("id").Find(&lines)
	}
	if len(lines) == 0 {
		return "something"
	}
	if len(lines) == 1 {
		return lines[0].Description
	}
	return fmt.Sprintf("%s and %d more", lines[0].Description, len(lines)-1)
}

// movePurchase runs one step of the workflow (all but receive) and returns
// the HTTP status and body. The status change is a conditional update, so
// two people acting at once can't both move it.
func movePurchase(db *gorm.DB, id uint, me authUser, action string, body map[string]interface{}) (int, gin.H) {
	text := func(k string) string {
		s, _ := body[k].(string)
		return strings.TrimSpace(s)
	}
	var r PurchaseRequest
	if err := db.First(&r, "id = ?", id).Error; err != nil {
		return 404, gin.H{"error": "Purchase request not found."}
	}
	if err := checkPurchaseMove(r, me, action); err != nil {
		return purchaseErrCode(err), gin.H{"error": err.Error()}
	}
	rule := purchaseMoveRules[action]
	now := time.Now()
	updates := map[string]interface{}{"status": rule.to}
	comment := text("comment")
	if tooLong(comment, maxPurchaseTextLong) {
		return 400, gin.H{"error": "The comment is too long."}
	}
	var message, note string
	switch action {
	case "submit":
		updates["submitted_at"] = now
		message = "Request sent for approval"
	case "withdraw":
		message = "Request withdrawn"
	case "approve", "reject":
		if r.RequesterID == me.ID && len(usersWithPerm(db, PermApprovePurchases)) > 1 {
			return 403, gin.H{"error": "Someone else has to decide on your own request."}
		}
		if action == "reject" && comment == "" {
			return 400, gin.H{"error": "Say why it is declined, so the requester knows."}
		}
		updates["decided_at"], updates["decided_by"], updates["decision_comment"] = now, me.Name, comment
		if action == "approve" {
			message = "Request approved"
			note = fmt.Sprintf("Your purchase request #%d (%s) was approved by %s.", r.ID, purchaseSummary(db, r), me.Name)
		} else {
			message = "Request declined"
			note = fmt.Sprintf("Your purchase request #%d (%s) was declined by %s: %s", r.ID, purchaseSummary(db, r), me.Name, comment)
		}
		if comment != "" && action == "approve" {
			note += " " + comment
		}
	case "order":
		ref, vendor := text("order_ref"), text("vendor")
		if tooLong(ref, maxPurchaseTextShort) || tooLong(vendor, maxPurchaseTextShort) {
			return 400, gin.H{"error": "The order reference or vendor is too long."}
		}
		var cost int64
		if v, ok := body["actual_cost_paise"].(float64); ok {
			if v < 0 || v > maxPurchasePaise*maxPurchaseQuantity || v != float64(int64(v)) {
				return 400, gin.H{"error": "Check the actual cost."}
			}
			cost = int64(v)
		}
		updates["ordered_at"], updates["order_ref"], updates["vendor"], updates["actual_cost_paise"] = now, ref, vendor, cost
		message = "Marked as ordered"
		note = fmt.Sprintf("Your purchase request #%d (%s) has been ordered.", r.ID, purchaseSummary(db, r))
	case "close":
		updates["closed_at"] = now
		message = "Request closed"
		note = fmt.Sprintf("Your purchase request #%d is closed.", r.ID)
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&PurchaseRequest{}).Where("id = ? AND status = ?", r.ID, r.Status).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errPurchaseState
		}
		return addPurchaseEvent(tx, r.ID, actorFor(me), r.Status, rule.to, comment)
	})
	if err != nil {
		code := purchaseErrCode(err)
		if code == 500 {
			return 500, gin.H{"error": "Could not save. Please try again."}
		}
		return code, gin.H{"error": err.Error()}
	}
	r.Status = rule.to
	if action == "submit" {
		notifyPurchaseApprovers(db, r)
	}
	if note != "" && r.RequesterID != me.ID {
		notify(db, []uint{r.RequesterID}, note, purchaseLink(r.ID))
	}
	return 200, gin.H{"message": message, "status": rule.to}
}
