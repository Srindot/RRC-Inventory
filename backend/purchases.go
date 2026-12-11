package main

// Purchase requests: someone asks the lab to buy something, a staff member
// approves or declines it, orders it and receives it into the inventory.
//
//	draft → submitted → approved → ordered → partially_received → received → closed
//	                  ↘ rejected
//	draft, submitted → withdrawn (by the requester)
//	approved, ordered → cancelled (by an approver, with a reason)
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
	"regexp"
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
	PurchaseCancelled         = "cancelled"
)

var purchaseStatuses = []string{PurchaseDraft, PurchaseSubmitted, PurchaseApproved, PurchaseRejected, PurchaseOrdered,
	PurchasePartiallyReceived, PurchaseReceived, PurchaseClosed, PurchaseWithdrawn, PurchaseCancelled}

// Statuses whose money counts as committed (approved and not undone; a
// cancelled request is not committed).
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
	// The order total typed in when it is ordered. Without one (0), it is
	// worked out from the actual unit costs entered on receipt (quantity
	// received × actual cost each) and CostFromReceipts is set. An order
	// total, when given, always wins. 0 = unknown.
	ActualCostPaise  int64      `json:"actual_cost_paise" gorm:"not null;default:0"`
	CostFromReceipts bool       `json:"cost_from_receipts" gorm:"not null;default:false"`
	OrderRef         string     `json:"order_ref"`
	Vendor           string     `json:"vendor"`
	SubmittedAt      *time.Time `json:"submitted_at"`
	DecidedAt        *time.Time `json:"decided_at" gorm:"index"`
	DecidedBy        string     `json:"decided_by"`
	DecisionComment  string     `json:"decision_comment"`
	OrderedAt        *time.Time `json:"ordered_at"`
	ReceivedAt       *time.Time `json:"received_at"`
	ClosedAt         *time.Time `json:"closed_at"`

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
	"cancel":   {[]string{PurchaseApproved, PurchaseOrdered}, PurchaseCancelled, "approver"},
}

// purchaseActions is every action, in the order the page offers them.
var purchaseActions = []string{"submit", "withdraw", "approve", "reject", "order", "receive", "close", "cancel"}

var (
	errPurchaseState = errors.New("This request can't do that in its current state.")
	errPurchaseWho   = errors.New("You can't do that to this request.")
	errPurchaseOwn   = errors.New("Someone else has to decide on your own request.")
)

// checkPurchaseMove says whether me may take action on r. approvers is how
// many people hold approve_purchases: nobody approves or declines their own
// request unless they are the only approver.
func checkPurchaseMove(r PurchaseRequest, me authUser, action string, approvers int) error {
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
			if (action == "approve" || action == "reject") && r.RequesterID == me.ID && approvers > 1 {
				return errPurchaseOwn
			}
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
	maxItemsPerReceipt   = 200            // new items one receipt may make; record the rest in another
	maxPurchasesPerDay   = 20             // requests one person may create in 24 hours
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

// pooledEquipment is equipment counted as a pool (one item, several units,
// TotalQuantity above 1): more of it raises the count instead of adding an
// item per unit. Equipment with a count of 0 (never counted) or 1 is per
// unit, so more of it gets an item and an asset tag each.
func pooledEquipment(it Item) bool {
	return it.Kind == ItemKindEquipment && it.TotalQuantity > 1
}

// linkedItem finds the item a line points at, following merges: a deleted
// item whose name is now an alias of another item (inventory.go's merge)
// leads to that item. found is false when the item is gone for good; gone
// is then the deleted row, if there is one, to copy details from.
func linkedItem(tx *gorm.DB, id uint) (item Item, found bool, gone Item, err error) {
	for hops := 0; hops < 5; hops++ {
		if err = tx.First(&item, "id = ?", id).Error; err == nil {
			return item, true, gone, nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return Item{}, false, gone, err
		}
		var dead Item
		if err = tx.Unscoped().First(&dead, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return Item{}, false, gone, nil
			}
			return Item{}, false, gone, err
		}
		if gone.ID == 0 {
			gone = dead
		}
		var alias ItemAlias
		if dead.NameKey == "" || tx.Where("name_key = ?", dead.NameKey).First(&alias).Error != nil || alias.ItemID == id {
			return Item{}, false, gone, nil
		}
		id = alias.ItemID
	}
	return Item{}, false, gone, nil
}

// reserveAssetTags hands out n consecutive asset tags with one read: it
// takes the same advisory lock as nextAssetTag (held until the transaction
// commits) and counts up from the highest tag, so a big receipt doesn't
// scan the tags once per item. The items must be created in tx.
func reserveAssetTags(tx *gorm.DB, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return nil, errNotInTransaction
	}
	s := tx.Session(&gorm.Session{NewDB: true})
	if err := s.Exec("SELECT pg_advisory_xact_lock(?::int, 0)", assetTagLockKey).Error; err != nil {
		return nil, err
	}
	var highest int64
	query := fmt.Sprintf(`SELECT COALESCE(MAX(SUBSTRING(asset_tag FROM %d)::bigint), 0) FROM items WHERE asset_tag ~ ?`, len(assetTagPrefix)+1)
	if err := s.Raw(query, "^"+assetTagPrefix+"[0-9]{1,12}$").Scan(&highest).Error; err != nil {
		return nil, err
	}
	tags := make([]string, n)
	for i := range tags {
		tags[i] = formatAssetTag(highest + 1 + int64(i))
	}
	return tags, nil
}

const maxItemName = 100 // what the item editors accept

var tagSuffix = regexp.MustCompile(`\s*\(` + assetTagPrefix + `[0-9]+\)$`)

// purchaseItemName is the name for a received item: the line's (or linked
// item's) name without any "(RRC-0153)" on the end, plus " (tag)" when tag
// is given, cut to fit the editors' 100 characters.
func purchaseItemName(base, tag string) string {
	base = strings.TrimSpace(tagSuffix.ReplaceAllString(strings.TrimSpace(base), ""))
	room := maxItemName
	suffix := ""
	if tag != "" {
		suffix = " (" + tag + ")"
		room -= utf8.RuneCountInString(suffix)
	}
	if r := []rune(base); len(r) > room {
		base = strings.TrimSpace(string(r[:room]))
	}
	return base + suffix
}

// itemNameTaken says whether a live item, or a name merged into one, already
// has name: the item editors refuse a name another item has.
func itemNameTaken(tx *gorm.DB, name string) bool {
	key := itemKey(name)
	var n int64
	tx.Model(&Item{}).Where("name_key = ?", key).Count(&n)
	if n == 0 {
		tx.Model(&ItemAlias{}).Where("name_key = ?", key).Count(&n)
	}
	return n > 0
}

// createItemsFromPurchase makes the catalogue entries for qty units of a
// received line, copying details from template (the linked item, or just a
// name and kind): one item per unit for equipment (each with its own asset
// tag), or a single consumable stocked with qty. Each new item's history
// starts with "Received from purchase request #N". It runs inside the
// receipt's transaction.
//
// Names stay unique, so every item can be edited: a single unit keeps the
// plain name if no other item has it; otherwise each unit is named after its
// tag, "Oscilloscope (RRC-0153)", the way two identical items are told apart
// in the catalogue.
func createItemsFromPurchase(tx *gorm.DB, r PurchaseRequest, line PurchaseLine, template Item, qty int, actor eventActor, now time.Time) ([]Item, error) {
	unitCost := line.ActualUnitCostPaise
	if unitCost == 0 {
		unitCost = line.UnitCostPaise
	}
	if template.Kind != ItemKindConsumable {
		template.Kind = ItemKindEquipment
	}
	date := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	base := Item{
		HomeLab: template.HomeLab, Kind: template.Kind,
		Category: template.Category, LocationID: template.LocationID, Manufacturer: template.Manufacturer,
		ModelNumber: template.ModelNumber, Unit: template.Unit, ReorderLevel: template.ReorderLevel,
		NeedsApproval: template.NeedsApproval, LabOnly: template.LabOnly, RequiresTrainingID: template.RequiresTrainingID,
		PurchaseCostPaise: unitCost, PurchaseDate: &date, FundingSource: r.FundingSource,
		Notes: fmt.Sprintf("From purchase request #%d", r.ID),
	}
	n := qty
	if base.Kind == ItemKindConsumable {
		n = 1
	}
	tags, err := reserveAssetTags(tx, n)
	if err != nil {
		return nil, err
	}
	plain := purchaseItemName(template.Name, "")
	usePlain := (base.Kind == ItemKindConsumable || line.Quantity == 1) && itemKey(plain) != "" && !itemNameTaken(tx, plain)
	detail := fmt.Sprintf("Received from purchase request #%d", r.ID)
	made := make([]Item, 0, n)
	for i := 0; i < n; i++ {
		it := base
		tag := tags[i]
		it.AssetTag = &tag
		it.Name = plain
		if !usePlain {
			it.Name = purchaseItemName(template.Name, tag)
		}
		it.NameKey = itemKey(it.Name)
		delta := 1
		if it.Kind == ItemKindConsumable {
			it.StockLevel, delta = qty, qty
		} else {
			it.TotalQuantity = 1
		}
		if err := tx.Create(&it).Error; err != nil {
			return nil, err
		}
		if err := logItemEvent(tx, it.ID, actor, EventCreated, detail, delta); err != nil {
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

var (
	errReceiptTooMany  = errors.New("That is more than is still to arrive on a line.")
	errReceiptTooLarge = fmt.Errorf("One receipt can add at most %d new items. Record the rest in a second receipt.", maxItemsPerReceipt)
)

// receiveLine puts qty units of line into the inventory: a linked consumable
// is restocked, linked pooled equipment has its count raised, linked
// per-unit equipment gets more items like it, and a line for something new
// becomes new items. A linked item that was merged into another is followed
// to it; one deleted for good is replaced by a new item made from the line.
// New items are appended to created.
func receiveLine(tx *gorm.DB, r PurchaseRequest, line PurchaseLine, qty int, actor eventActor, now time.Time, created *[]Item) error {
	detail := fmt.Sprintf("Received from purchase request #%d", r.ID)
	var target, gone Item
	found := false
	if line.ItemID != nil {
		var err error
		if target, found, gone, err = linkedItem(tx, *line.ItemID); err != nil {
			return err
		}
		if found && target.ID != *line.ItemID {
			if err := tx.Model(&line).Update("item_id", target.ID).Error; err != nil {
				return err
			}
		}
	}
	makeItems := func(template Item) error {
		if template.Kind != ItemKindConsumable && len(*created)+qty > maxItemsPerReceipt {
			return errReceiptTooLarge
		}
		items, err := createItemsFromPurchase(tx, r, line, template, qty, actor, now)
		if err != nil {
			return err
		}
		*created = append(*created, items...)
		// Later receipts of the line restock (or add more like) what was made.
		if len(items) > 0 && !found {
			return tx.Model(&line).Update("item_id", items[0].ID).Error
		}
		return nil
	}
	switch {
	case found && target.Kind == ItemKindConsumable:
		if err := tx.Model(&Item{}).Where("id = ?", target.ID).
			Update("stock_level", gorm.Expr("stock_level + ?", qty)).Error; err != nil {
			return err
		}
		return logItemEvent(tx, target.ID, actor, EventRestocked, detail, qty)
	case found && pooledEquipment(target):
		if err := tx.Model(&Item{}).Where("id = ?", target.ID).
			Update("total_quantity", gorm.Expr("total_quantity + ?", qty)).Error; err != nil {
			return err
		}
		return logItemEvent(tx, target.ID, actor, EventRestocked, fmt.Sprintf("%d more received from purchase request #%d", qty, r.ID), qty)
	case found:
		return makeItems(target)
	case line.ItemID != nil:
		// Deleted for good: make it again from the line, like the old one.
		template := gone
		template.Name = line.Description
		return makeItems(template)
	case line.Into == LineIntoEquipment:
		return makeItems(Item{Name: line.Description, Kind: ItemKindEquipment})
	case line.Into == LineIntoConsumable:
		return makeItems(Item{Name: line.Description, Kind: ItemKindConsumable})
	}
	return nil // not catalogued
}

// receivePurchase records what arrived, in one transaction: each line's
// received count goes up (never past what was ordered, even with two people
// receiving at once) and receiveLine puts it into the inventory. Without an
// order total, the request's actual cost becomes the sum over its lines of
// quantity received × actual cost each (lines with no actual cost count
// nothing). It returns the request's new status and the items it created.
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
			if err := receiveLine(tx, r, line, g.Quantity, actor, now, &created); err != nil {
				return err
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
		// An order total typed in wins; otherwise add up the receipts.
		if r.ActualCostPaise == 0 || r.CostFromReceipts {
			var sum int64
			if err := tx.Model(&PurchaseLine{}).Where("request_id = ?", r.ID).
				Select("COALESCE(SUM(quantity_received::bigint * actual_unit_cost_paise), 0)").Scan(&sum).Error; err != nil {
				return err
			}
			if sum > 0 {
				updates["actual_cost_paise"], updates["cost_from_receipts"] = sum, true
			}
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
		// A draft is the requester's own until it is sent.
		if r.RequesterID != me.ID && (!seesAll(me) || r.Status == PurchaseDraft) {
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
		approvers := len(usersWithPerm(db, PermApprovePurchases))
		for _, a := range purchaseActions {
			if checkPurchaseMove(r, me, a, approvers) == nil {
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
	// A linked item must exist and be something that can be restocked or
	// added to; more of per-unit equipment has the new-equipment cap.
	checkItems := func(c *gin.Context, lines []PurchaseLine) bool {
		for i, l := range lines {
			if l.ItemID == nil {
				continue
			}
			var it Item
			if db.First(&it, "id = ?", *l.ItemID).Error != nil {
				c.JSON(400, gin.H{"error": fmt.Sprintf("The item to restock for %q is not in the inventory.", l.Description)})
				return false
			}
			if it.Kind != ItemKindConsumable && it.Kind != ItemKindEquipment {
				c.JSON(400, gin.H{"error": fmt.Sprintf("Line %d: %s can't be restocked or added to.", i+1, it.Name)})
				return false
			}
			if it.Kind == ItemKindEquipment && !pooledEquipment(it) && l.Quantity > maxEquipmentPerLine {
				c.JSON(400, gin.H{"error": fmt.Sprintf("Line %d: more of %s gets one asset tag per unit, so at most %d per line.", i+1, it.Name, maxEquipmentPerLine)})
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
		now := time.Now()
		var recent int64
		db.Model(&PurchaseRequest{}).Where("requester_id = ? AND created_at > ?", me.ID, now.Add(-24*time.Hour)).Count(&recent)
		if recent >= maxPurchasesPerDay {
			c.JSON(429, gin.H{"error": fmt.Sprintf("You have made %d purchase requests in the last day. Try again tomorrow, or add more lines to a draft.", maxPurchasesPerDay)})
			return
		}
		threadName, ok := checkThread(c, me, in.ThreadID)
		if !ok || !checkItems(c, lines) {
			return
		}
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

	// POST /api/purchases/:id/<action> for submit, withdraw, approve, reject, order, close, cancel.
	for _, action := range []string{"submit", "withdraw", "approve", "reject", "order", "close", "cancel"} {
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
		if err := checkPurchaseMove(r, me, "receive", 0); err != nil {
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
	case errors.Is(err, errPurchaseWho), errors.Is(err, errPurchaseOwn):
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
	if err := checkPurchaseMove(r, me, action, len(usersWithPerm(db, PermApprovePurchases))); err != nil {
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
		updates["cost_from_receipts"] = false
		message = "Marked as ordered"
		note = fmt.Sprintf("Your purchase request #%d (%s) has been ordered.", r.ID, purchaseSummary(db, r))
	case "close":
		updates["closed_at"] = now
		message = "Request closed"
		note = fmt.Sprintf("Your purchase request #%d is closed.", r.ID)
	case "cancel":
		if comment == "" {
			return 400, gin.H{"error": "Say why it is cancelled, so the requester knows."}
		}
		updates["closed_at"] = now
		message = "Request cancelled"
		note = fmt.Sprintf("Your purchase request #%d (%s) was cancelled by %s: %s", r.ID, purchaseSummary(db, r), me.Name, comment)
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
