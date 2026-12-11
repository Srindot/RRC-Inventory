package main

// The inventory catalogue: browsing it, an item's page, and keeping it up
// to date (manage_inventory). Locations are in catalogue_locations.go,
// documents in catalogue_docs.go, CSV import and export in
// catalogue_import.go and the borrowing rules in catalogue_borrow.go.
//
// Every route lives under /api/catalogue. Reads are public, like the loans
// list and /api/items: the lab's equipment is no secret and people borrow
// without an account. Changes need manage_inventory.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// LabelPrint records when an item's QR label was last printed, so the labels
// page can offer "everything not printed yet".
type LabelPrint struct {
	ItemID    uint      `json:"item_id" gorm:"primaryKey;autoIncrement:false"`
	PrintedAt time.Time `json:"printed_at"`
	PrintedBy string    `json:"printed_by"`
}

// setupCatalogue creates the catalogue's own tables and the documents folder.
func setupCatalogue(db *gorm.DB) error {
	hadStaffOnly := db.Migrator().HasTable(&ItemDocument{}) && db.Migrator().HasColumn(&ItemDocument{}, "staff_only")
	if err := db.AutoMigrate(&ItemDocument{}, &LabelPrint{}, &TagAlias{}); err != nil {
		return err
	}
	if !hadStaffOnly {
		// Files uploaded before documents could be staff-only may be
		// invoices or quotes: keep them to staff until someone opens them up.
		if err := db.Model(&ItemDocument{}).Where("kind = ?", DocFile).Update("staff_only", true).Error; err != nil {
			return err
		}
	}
	if err := os.MkdirAll(docDir, 0o755); err != nil {
		log.Printf("Warning: could not create %s: %v", docDir, err)
	}
	return nil
}

// --- ASSET TAGS TYPED BY HAND ---

var (
	rrcTagPattern   = regexp.MustCompile(`^RRC-?(\d{1,12})$`)
	rrcLikePattern  = regexp.MustCompile(`^RRC-?\d+$`)
	otherTagPattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._/-]{0,31}$`)
)

// normaliseAssetTag tidies a tag typed in or scanned, the way lib/qr.js
// does: "rrc-142" and "RRC0142" are "RRC-0142". Other labels the lab already
// has ("MECH-17") are kept, upper-cased, if they are short and plain. It
// accepts every tag that may already be on an item, so it serves lookups;
// checkNewAssetTag adds the rules for a tag being given to an item.
func normaliseAssetTag(s string) (string, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if m := rrcTagPattern.FindStringSubmatch(s); m != nil {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil && n > 0 {
			return formatAssetTag(n), nil
		}
	}
	if !otherTagPattern.MatchString(s) || strings.HasPrefix(s, assetTagPrefix) || rrcLikePattern.MatchString(s) {
		return "", fmt.Errorf("%q is not an asset tag. Use the form RRC-0142, or letters, digits and dashes for an older label.", s)
	}
	return s, nil
}

// checkNewAssetTag is normaliseAssetTag for a tag being put on an item: RRC
// numbers stay within what nextAssetTag counts, and no "/" (it can't be
// part of a page address, so the item could not be opened by its tag).
func checkNewAssetTag(s string) (string, error) {
	tag, err := normaliseAssetTag(s)
	if err != nil {
		return "", err
	}
	if m := rrcTagPattern.FindStringSubmatch(tag); m != nil {
		if n, _ := strconv.ParseInt(m[1], 10, 64); n > maxAssetTagNumber {
			return "", inputErrorf("RRC asset tags go up to RRC-%d. Check the number on the label.", maxAssetTagNumber)
		}
	}
	if strings.Contains(tag, "/") {
		return "", inputError("An asset tag can't contain /. Use a dash instead, e.g. MECH-17.")
	}
	return tag, nil
}

// --- ITEM INPUT (the edit form and CSV rows) ---

// itemInput is a change to an item. A nil field is left as it is, so the
// same struct serves the edit form (which sends everything) and CSV rows
// (which carry only the mapped, non-empty cells).
type itemInput struct {
	Name              *string `json:"name"`
	AssetTag          *string `json:"asset_tag"` // "" on a new item: give it the next tag
	Kind              *string `json:"kind"`
	Category          *string `json:"category"`
	LocationID        *int64  `json:"location_id"` // 0: no location
	Status            *string `json:"status"`
	SerialNumber      *string `json:"serial_number"`
	Manufacturer      *string `json:"manufacturer"`
	ModelNumber       *string `json:"model_number"`
	PurchaseCostPaise *int64  `json:"purchase_cost_paise"`
	PurchaseDate      *string `json:"purchase_date"` // YYYY-MM-DD, "" clears it
	FundingSource     *string `json:"funding_source"`
	Unit              *string `json:"unit"`
	StockLevel        *int    `json:"stock_level"` // only when the item is created; stock changes belong to the consumables flows
	ReorderLevel      *int    `json:"reorder_level"`
	TotalQuantity     *int    `json:"total_quantity"`
	HomeLab           *string `json:"home_lab"`
	Notes             *string `json:"notes"`
	Tracked           *bool   `json:"tracked"`
	LabOnly           *bool   `json:"lab_only"`
	NeedsApproval     *bool   `json:"needs_approval"`
}

// inputError is a problem with what someone typed; the message is shown to
// them as it is.
type inputError string

func (e inputError) Error() string { return string(e) }

func inputErrorf(format string, args ...interface{}) error {
	return inputError(fmt.Sprintf(format, args...))
}

// applyItemInput checks in and writes it into item (not the database).
// Uniqueness of the name and the asset tag is checked against db, leaving
// out item itself.
func applyItemInput(db *gorm.DB, item *Item, in itemInput, creating bool) error {
	text := func(field string, p *string, max int, dst *string) error {
		if p == nil {
			return nil
		}
		v := strings.TrimSpace(*p)
		if len([]rune(v)) > max {
			return inputErrorf("%s can be at most %d characters.", field, max)
		}
		*dst = v
		return nil
	}
	checks := []error{
		text("Category", in.Category, 60, &item.Category),
		text("Serial number", in.SerialNumber, 100, &item.SerialNumber),
		text("Manufacturer", in.Manufacturer, 100, &item.Manufacturer),
		text("Model number", in.ModelNumber, 100, &item.ModelNumber),
		text("Funding source", in.FundingSource, 100, &item.FundingSource),
		text("Unit", in.Unit, 20, &item.Unit),
		text("Home lab", in.HomeLab, 50, &item.HomeLab),
		text("Notes", in.Notes, 500, &item.Notes),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if itemKey(name) == "" {
			return inputError("Give the item a name.")
		}
		if len([]rune(name)) > 100 {
			return inputError("The name can be at most 100 characters.")
		}
		key := itemKey(name)
		// Only a new name is checked against the others: items that already
		// share a name (one per unit received on a purchase, say) can still
		// be edited.
		if creating || key != item.NameKey {
			var clash Item
			if db.Where("name_key = ? AND id <> ?", key, item.ID).First(&clash).Error == nil {
				return inputErrorf("%s (%s) already has that name. Pick another name, or edit that item instead.", clash.Name, tagOf(clash))
			}
			var alias ItemAlias
			if db.Where("name_key = ?", key).First(&alias).Error == nil && alias.ItemID != item.ID {
				return inputError("That is the old name of an item another one was merged into. Pick another name.")
			}
		}
		item.Name, item.NameKey = name, key
	} else if creating {
		return inputError("Give the item a name.")
	}

	if in.AssetTag != nil {
		raw := strings.TrimSpace(*in.AssetTag)
		switch {
		case raw == "" && creating:
			item.AssetTag = nil // BeforeCreate hands out the next one
		case raw == "":
			// Keep the tag it has: every item has one.
		default:
			if !creating && item.AssetTag != nil {
				if same, err := normaliseAssetTag(raw); err == nil && same == *item.AssetTag {
					break // unchanged, even if it predates today's rules
				}
			}
			tag, err := checkNewAssetTag(raw)
			if err != nil {
				return inputError(err.Error())
			}
			// Deleted items keep their tags, and retired tags stay with
			// their item, so a printed label never points at something else.
			var other Item
			if db.Unscoped().Where("asset_tag = ? AND id <> ?", tag, item.ID).First(&other).Error == nil {
				if other.DeletedAt.Valid {
					return inputErrorf("%s belonged to a deleted item, so it can't be used again.", tag)
				}
				return inputErrorf("%s is already the tag of %s.", tag, other.Name)
			}
			var old TagAlias
			if db.Where("tag = ?", tag).First(&old).Error == nil && (creating || old.ItemID != item.ID) {
				return inputErrorf("%s is an old tag of another item, so it can't be used again.", tag)
			}
			item.AssetTag = &tag
		}
	}

	if in.Kind != nil {
		k := strings.ToLower(strings.TrimSpace(*in.Kind))
		if !containsString(itemKinds, k) {
			return inputError("Kind must be equipment or consumable.")
		}
		item.Kind = k
	}
	if in.Status != nil {
		s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(*in.Status), " ", "_"))
		if !containsString(itemStatuses, s) {
			return inputError("Status must be working, needs repair, out of service or retired.")
		}
		if s == ItemRetired && item.Status != ItemRetired && !creating {
			if err := checkNothingOut(db, item.ID); err != nil {
				return err
			}
		}
		item.Status = s
	}
	if in.LocationID != nil {
		if *in.LocationID <= 0 {
			item.LocationID = nil
		} else {
			var loc Location
			if db.First(&loc, "id = ?", *in.LocationID).Error != nil {
				return inputError("That location no longer exists.")
			}
			id := loc.ID
			item.LocationID = &id
		}
	}
	if in.PurchaseCostPaise != nil {
		if *in.PurchaseCostPaise < 0 {
			return inputError("The purchase cost can't be negative.")
		}
		if *in.PurchaseCostPaise > maxPurchaseCostPaise {
			return inputError("That purchase cost is too large. Check the amount (it is in rupees).")
		}
		item.PurchaseCostPaise = *in.PurchaseCostPaise
	}
	if in.PurchaseDate != nil {
		d := strings.TrimSpace(*in.PurchaseDate)
		if d == "" {
			item.PurchaseDate = nil
		} else {
			t, err := time.ParseInLocation("2006-01-02", d, time.Local)
			if err != nil {
				return inputError("Give the purchase date as YYYY-MM-DD, e.g. 2024-03-18.")
			}
			if t.After(time.Now().AddDate(0, 0, 1)) {
				return inputError("The purchase date can't be in the future.")
			}
			item.PurchaseDate = &t
		}
	}
	nonNegative := func(field string, p *int, dst *int) error {
		if p == nil {
			return nil
		}
		if *p < 0 || *p > 1_000_000_000 {
			return inputErrorf("%s must be zero or more.", field)
		}
		*dst = *p
		return nil
	}
	if creating {
		if err := nonNegative("Stock level", in.StockLevel, &item.StockLevel); err != nil {
			return err
		}
	}
	if err := nonNegative("Reorder level", in.ReorderLevel, &item.ReorderLevel); err != nil {
		return err
	}
	if err := nonNegative("Total quantity", in.TotalQuantity, &item.TotalQuantity); err != nil {
		return err
	}
	if in.Tracked != nil {
		item.Tracked = *in.Tracked
	}
	if in.LabOnly != nil {
		item.LabOnly = *in.LabOnly
	}
	if in.NeedsApproval != nil {
		item.NeedsApproval = *in.NeedsApproval
	}
	return nil
}

// maxPurchaseCostPaise is ₹1,000 crore: a guard against typos and overflow.
const maxPurchaseCostPaise = 10_000_000_000_000

// checkNothingOut refuses to retire an item someone still has or has asked
// for.
func checkNothingOut(db *gorm.DB, itemID uint) error {
	var open int64
	if err := db.Model(&Loan{}).Where("item_id = ? AND status IN ?", itemID, []string{LoanActive, LoanPending}).Count(&open).Error; err != nil {
		return err
	}
	if open > 0 {
		return inputError("Someone still has this item, or has asked for it. Retire it once it's back.")
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// catalogueChanges describes an edit for the item's history. It covers the
// fields itemChanges (inventory.go) does and the catalogue fields, except
// the location and status, which get their own moved and status_changed
// lines.
func catalogueChanges(before, after Item) string {
	parts := []string{}
	if c := itemChanges(before, after); c != "" {
		parts = append(parts, c)
	}
	shown := func(s string) string {
		if s == "" {
			return "(none)"
		}
		return s
	}
	add := func(field, a, b string) {
		if a != b {
			parts = append(parts, fmt.Sprintf("%s: %s → %s", field, shown(a), shown(b)))
		}
	}
	add("asset tag", tagOf(before), tagOf(after))
	add("kind", before.Kind, after.Kind)
	add("category", before.Category, after.Category)
	add("serial number", before.SerialNumber, after.SerialNumber)
	add("manufacturer", before.Manufacturer, after.Manufacturer)
	add("model number", before.ModelNumber, after.ModelNumber)
	add("purchase cost", costText(before.PurchaseCostPaise), costText(after.PurchaseCostPaise))
	add("purchase date", dateOf(before.PurchaseDate), dateOf(after.PurchaseDate))
	add("funding source", before.FundingSource, after.FundingSource)
	add("unit", before.Unit, after.Unit)
	add("reorder level", strconv.Itoa(before.ReorderLevel), strconv.Itoa(after.ReorderLevel))
	return strings.Join(parts, "; ")
}

// rupees formats paise as "₹1,234.50" for history lines ("" for unknown).
// costText is a cost for the edit history: blank when none was entered.
func costText(paise int64) string {
	if paise == 0 {
		return ""
	}
	return rupees(paise)
}

func dateOf(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format("2006-01-02")
}

// locationName is a location's path for history lines.
func locationName(db *gorm.DB, id *uint) string {
	if id == nil {
		return "no location"
	}
	p, err := locationPath(db, *id)
	if err != nil || p == "" {
		return "a deleted location"
	}
	return p
}

// saveItemChange writes an edited item and its history: one "edited" line
// for the fields, plus "moved" and "status_changed" lines when those change.
func saveItemChange(tx *gorm.DB, before, after Item, actor eventActor) error {
	err := tx.Model(&Item{}).Where("id = ?", before.ID).Updates(map[string]interface{}{
		"name": after.Name, "name_key": after.NameKey, "asset_tag": after.AssetTag, "kind": after.Kind,
		"category": after.Category, "location_id": after.LocationID, "status": after.Status,
		"serial_number": after.SerialNumber, "manufacturer": after.Manufacturer, "model_number": after.ModelNumber,
		"purchase_cost_paise": after.PurchaseCostPaise, "purchase_date": after.PurchaseDate,
		"funding_source": after.FundingSource, "unit": after.Unit, "reorder_level": after.ReorderLevel,
		"total_quantity": after.TotalQuantity, "home_lab": after.HomeLab, "notes": after.Notes,
		"tracked": after.Tracked, "lab_only": after.LabOnly, "needs_approval": after.NeedsApproval,
	}).Error
	if err != nil {
		return err
	}
	if before.Name != after.Name {
		// Loans keep the item's name for history and search.
		if err := tx.Model(&Loan{}).Where("item_id = ?", before.ID).Update("item_name", after.Name).Error; err != nil {
			return err
		}
		// Taking back its own old name: the alias is no longer needed.
		if err := tx.Where("name_key = ? AND item_id = ?", after.NameKey, before.ID).Delete(&ItemAlias{}).Error; err != nil {
			return err
		}
	}
	if tagOf(before) != tagOf(after) {
		if err := retireTag(tx, before, after); err != nil {
			return err
		}
	}
	if changes := catalogueChanges(before, after); changes != "" {
		if err := logItemEvent(tx, before.ID, actor, EventEdited, changes, 0); err != nil {
			return err
		}
	}
	if !sameLocation(before.LocationID, after.LocationID) {
		detail := fmt.Sprintf("Moved from %s to %s", locationName(tx, before.LocationID), locationName(tx, after.LocationID))
		if err := logItemEvent(tx, before.ID, actor, EventMoved, detail, 0); err != nil {
			return err
		}
	}
	if before.Status != after.Status {
		detail := fmt.Sprintf("Status: %s → %s", statusWords(before.Status), statusWords(after.Status))
		if err := logItemEvent(tx, before.ID, actor, EventStatusChanged, detail, 0); err != nil {
			return err
		}
	}
	return nil
}

// reorderAlert keeps the low-stock alert (stock.go) in step after an edit
// changed the reorder level or the kind. true means the item has just become
// low: call sendStockAlert after the commit.
func reorderAlert(tx *gorm.DB, before, after Item) (bool, error) {
	if before.ReorderLevel == after.ReorderLevel && before.Kind == after.Kind {
		return false, nil
	}
	if after.Kind != ItemKindConsumable {
		after.ReorderLevel = 0 // equipment has no stock to run low: clears any alert
	}
	return updateStockAlert(tx, after)
}

// retireTag keeps before's old tag pointing at the item after a retag, so
// its printed label still opens it and the number is never handed out
// again. Taking an old tag back drops its alias.
func retireTag(tx *gorm.DB, before, after Item) error {
	if after.AssetTag != nil {
		if err := tx.Where("tag = ? AND item_id = ?", *after.AssetTag, before.ID).Delete(&TagAlias{}).Error; err != nil {
			return err
		}
	}
	if before.AssetTag == nil || *before.AssetTag == "" {
		return nil
	}
	return addTagAlias(tx, *before.AssetTag, before.ID)
}

// addTagAlias points tag at itemID, taking it over from any item it pointed
// at before (an item merged into another).
func addTagAlias(tx *gorm.DB, tag string, itemID uint) error {
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tag"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"item_id": itemID}),
	}).Create(&TagAlias{Tag: tag, ItemID: itemID}).Error
}

func sameLocation(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// statusWords is "needs repair" for "needs_repair".
func statusWords(s string) string { return strings.ReplaceAll(s, "_", " ") }

// --- VIEWS ---

// viewer is how much of an item someone reading the catalogue may see.
// Anyone (even without an account) sees what an item is, where it is and
// who has it. The purchase details (cost, funding, date), serial number,
// notes and the detail of edits are for inventory staff; cost, funding and
// date also for purchase approvers, who weigh them up.
type viewer struct {
	inventory bool // manage_inventory
	money     bool // manage_inventory or approve_purchases
}

func viewerFor(me authUser, loggedIn bool) viewer {
	if !loggedIn {
		return viewer{}
	}
	inv := me.can(PermManageInventory)
	return viewer{inventory: inv, money: inv || me.can(PermApprovePurchases)}
}

// requestViewer is viewerFor the session on the request, if any.
func requestViewer(db *gorm.DB, sessions *sessionStore, c *gin.Context) viewer {
	return viewerFor(requestUser(db, sessions, c))
}

// publicItem is an item as the catalogue shows it, field by field, so a new
// column on Item is never shown to everyone by accident. The fields
// marked omitempty are blank for viewers who may not see them.
type publicItem struct {
	ID                 uint       `json:"ID"`
	CreatedAt          time.Time  `json:"CreatedAt"`
	UpdatedAt          time.Time  `json:"UpdatedAt"`
	Name               string     `json:"name"`
	AssetTag           *string    `json:"asset_tag"`
	Kind               string     `json:"kind"`
	Category           string     `json:"category"`
	Status             string     `json:"status"`
	LocationID         *uint      `json:"location_id"`
	HomeLab            string     `json:"home_lab"`
	TotalQuantity      int        `json:"total_quantity"`
	Manufacturer       string     `json:"manufacturer"`
	ModelNumber        string     `json:"model_number"`
	PhotoFilename      string     `json:"photo_filename"`
	Unit               string     `json:"unit"`
	StockLevel         int        `json:"stock_level"`
	ReorderLevel       int        `json:"reorder_level"`
	Issue              string     `json:"issue"`
	IssueReportedBy    string     `json:"issue_reported_by"`
	LabOnly            bool       `json:"lab_only"`
	NeedsApproval      bool       `json:"needs_approval"`
	Tracked            bool       `json:"tracked"`
	CustodianID        *uint      `json:"custodian_id"`
	LastVerifiedAt     *time.Time `json:"last_verified_at"`
	RequiresTrainingID *uint      `json:"requires_training_id"`

	// Staff only (viewer.inventory).
	SerialNumber      string     `json:"serial_number,omitempty"`
	Notes             string     `json:"notes,omitempty"`
	MissingReportedAt *time.Time `json:"missing_reported_at,omitempty"`
	// Staff and purchase approvers (viewer.money).
	PurchaseCostPaise int64      `json:"purchase_cost_paise,omitempty"`
	PurchaseDate      *time.Time `json:"purchase_date,omitempty"`
	FundingSource     string     `json:"funding_source,omitempty"`
}

func publicItemFor(it Item, v viewer) publicItem {
	p := publicItem{
		ID: it.ID, CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, Name: it.Name, AssetTag: it.AssetTag,
		Kind: it.Kind, Category: it.Category, Status: it.Status, LocationID: it.LocationID, HomeLab: it.HomeLab,
		TotalQuantity: it.TotalQuantity, Manufacturer: it.Manufacturer, ModelNumber: it.ModelNumber,
		PhotoFilename: it.PhotoFilename, Unit: it.Unit, StockLevel: it.StockLevel, ReorderLevel: it.ReorderLevel,
		Issue: it.Issue, IssueReportedBy: it.IssueReportedBy, LabOnly: it.LabOnly, NeedsApproval: it.NeedsApproval,
		Tracked: it.Tracked, CustodianID: it.CustodianID, LastVerifiedAt: it.LastVerifiedAt,
		RequiresTrainingID: it.RequiresTrainingID,
	}
	if v.inventory {
		p.SerialNumber, p.Notes, p.MissingReportedAt = it.SerialNumber, it.Notes, it.MissingReportedAt
	}
	if v.money {
		p.PurchaseCostPaise, p.PurchaseDate, p.FundingSource = it.PurchaseCostPaise, it.PurchaseDate, it.FundingSource
	}
	return p
}

// catalogueItem is an item as the catalogue lists it.
type catalogueItem struct {
	publicItem
	LocationPath   string       `json:"location_path"`
	Out            []PublicLoan `json:"out"`  // open loans: active and waiting for approval
	Free           *int         `json:"free"` // how many are free to borrow; nil when nobody counted them
	LabelPrintedAt *time.Time   `json:"label_printed_at"`
}

// freeCount is how many of item are free: its counted total less what is
// out or asked for (pending requests hold theirs). nil when the total is
// unknown. Everything that shows "free" uses this.
func freeCount(item Item, open []PublicLoan) *int {
	if item.TotalQuantity <= 0 {
		return nil
	}
	n := item.TotalQuantity
	for _, l := range open {
		n -= l.QuantityBorrowed
	}
	n = max(n, 0)
	return &n
}

// openLoansByItem is the active and pending loans of the given items (all
// items when ids is nil), with overdue worked out.
func openLoansByItem(db *gorm.DB, ids []uint) map[uint][]PublicLoan {
	var loans []Loan
	q := db.Where("item_id IS NOT NULL AND status IN ?", []string{LoanActive, LoanPending})
	if ids != nil {
		q = q.Where("item_id IN ?", ids)
	}
	q.Order("created_at").Find(&loans)
	now := time.Now()
	out := map[uint][]PublicLoan{}
	for i, pl := range toPublicLoans(loans) {
		if loans[i].Status == LoanActive {
			pl.Overdue, pl.DaysOverdue = loanOverdue(loans[i], now)
		}
		out[*pl.ItemID] = append(out[*pl.ItemID], pl)
	}
	return out
}

// likePattern makes text safe inside ILIKE '%…%'.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// findItemByRef finds an item by its asset tag ("RRC-0042", or an older
// label's "MECH-17" or "1042"), an old tag of it (after a retag or a
// merge), or else its ID ("42"). Tags come first: an old numeric label must
// open its own item, not the item that happens to have that ID.
func findItemByRef(db *gorm.DB, ref string) (Item, error) {
	ref = strings.TrimSpace(ref)
	item, err := findItemByTag(db, ref)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return item, err
	}
	if n, perr := strconv.ParseUint(ref, 10, 32); perr == nil && n > 0 {
		return item, db.First(&item, "id = ?", n).Error
	}
	return item, err
}

// findItemByTag finds the item carrying tag, or that carried it before a
// retag or a merge.
func findItemByTag(db *gorm.DB, raw string) (Item, error) {
	var item Item
	tag, err := normaliseAssetTag(raw)
	if err != nil {
		return item, gorm.ErrRecordNotFound
	}
	if err := db.Where("asset_tag = ?", tag).Limit(1).Find(&item).Error; err != nil || item.ID != 0 {
		return item, err
	}
	var alias TagAlias
	if err := db.Where("tag = ?", tag).Limit(1).Find(&alias).Error; err != nil {
		return item, err
	}
	if alias.ID != 0 {
		if err := db.Where("id = ?", alias.ItemID).Limit(1).Find(&item).Error; err != nil || item.ID != 0 {
			return item, err
		}
	}
	return item, gorm.ErrRecordNotFound
}

// itemFromRef loads the item a catalogue read names: ?tag= (a tag, which may
// hold a "/" no path can carry), ?by=id (the :ref is an ID: links on the
// site use IDs), or else :ref as findItemByRef reads it.
func itemFromRef(c *gin.Context, db *gorm.DB) (Item, error) {
	if t := strings.TrimSpace(c.Query("tag")); t != "" {
		return findItemByTag(db, t)
	}
	if c.Query("by") == "id" {
		var item Item
		id, ok := paramID(c, "ref")
		if !ok {
			return item, gorm.ErrRecordNotFound
		}
		return item, db.First(&item, "id = ?", id).Error
	}
	return findItemByRef(db, c.Param("ref"))
}

// paramID reads a numeric path value such as :id. Anything else is no ID,
// so it never reaches a query.
func paramID(c *gin.Context, name string) (uint, bool) {
	n, err := strconv.ParseUint(c.Param(name), 10, 32)
	return uint(n), err == nil && n > 0
}

// itemFromParam loads the item named by :id, or answers 404.
func itemFromParam(c *gin.Context, db *gorm.DB) (Item, bool) {
	var item Item
	id, ok := paramID(c, "id")
	if !ok || db.First(&item, "id = ?", id).Error != nil {
		c.JSON(404, gin.H{"error": "Item not found. It may have been deleted."})
		return item, false
	}
	return item, true
}

func registerCatalogueRoutes(api *gin.RouterGroup, db *gorm.DB, sessions *sessionStore, requireLogin gin.HandlerFunc) {
	cat := api.Group("/catalogue", limitBody(defaultBodyLimit))
	manage := cat.Group("", requireLogin, requirePerm(PermManageInventory))

	// The catalogue, filtered: ?q= searches name, tag, serial number,
	// category, manufacturer and model; ?category=, ?status=, ?kind= and
	// ?location_id= (that place and everything inside it) narrow it down.
	cat.GET("/items", func(c *gin.Context) {
		v := requestViewer(db, sessions, c)
		q := db.Model(&Item{})
		if s := strings.TrimSpace(c.Query("q")); s != "" {
			p := likePattern(s)
			cond := "name ILIKE ? OR asset_tag ILIKE ? OR category ILIKE ? OR manufacturer ILIKE ? OR model_number ILIKE ?"
			args := []interface{}{p, p, p, p, p}
			if v.inventory {
				// Only those who may see serial numbers may search by them.
				cond += " OR serial_number ILIKE ?"
				args = append(args, p)
			}
			if tag, err := normaliseAssetTag(s); err == nil {
				cond += " OR asset_tag = ?"
				args = append(args, tag)
			}
			q = q.Where("("+cond+")", args...)
		}
		if v := c.Query("category"); v != "" {
			q = q.Where("category = ?", v)
		}
		if v := c.Query("status"); v != "" {
			q = q.Where("status = ?", v)
		}
		if v := c.Query("kind"); v != "" {
			q = q.Where("kind = ?", v)
		}
		if v := c.Query("location_id"); v != "" {
			id, err := strconv.ParseUint(v, 10, 32)
			if err != nil {
				c.JSON(400, gin.H{"error": "Unknown location."})
				return
			}
			ids, err := locationAndInside(db, uint(id))
			if err != nil {
				c.JSON(500, gin.H{"error": "Could not load the locations."})
				return
			}
			q = q.Where("location_id IN ?", ids)
		}
		var items []Item
		if err := q.Order("name").Find(&items).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the catalogue. Please try again."})
			return
		}
		c.JSON(200, catalogueViews(db, items, v))
	})

	// The site's public address (SITE_URL) for QR labels: "" when unset,
	// and the labels page falls back to the address it was opened on.
	cat.GET("/site", func(c *gin.Context) {
		u := strings.TrimRight(strings.TrimSpace(os.Getenv("SITE_URL")), "/")
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			u = ""
		}
		c.JSON(200, gin.H{"site_url": u})
	})

	cat.GET("/categories", func(c *gin.Context) {
		var cats []string
		db.Model(&Item{}).Where("category <> ''").Distinct("category").Order("category").Pluck("category", &cats)
		c.JSON(200, cats)
	})

	// One item, by ID or asset tag, with everything its page shows.
	cat.GET("/items/:ref", func(c *gin.Context) {
		item, err := itemFromRef(c, db)
		if err != nil {
			c.JSON(404, gin.H{"error": "No item has that ID or asset tag."})
			return
		}
		me, loggedIn := requestUser(db, sessions, c)
		v := viewerFor(me, loggedIn)
		views := catalogueViews(db, []Item{item}, v)
		chain, _ := locationChain(db, item.LocationID)
		docs := []ItemDocument{}
		q := db.Where("item_id = ?", item.ID)
		if !v.inventory {
			q = q.Where("staff_only = ?", false)
		}
		q.Order("created_at").Find(&docs)
		verdict, err := borrowCheck(db, item, me, loggedIn)
		if err != nil {
			log.Printf("catalogue: borrow check for item %d: %v", item.ID, err)
		}
		outCount := 0
		for _, l := range views[0].Out {
			if l.Status == LoanActive {
				outCount += l.QuantityBorrowed
			}
		}
		c.JSON(200, gin.H{
			"item":           views[0],
			"location_chain": chain,
			"documents":      docs,
			"out_count":      outCount,
			"free":           views[0].Free,
			"borrow":         gin.H{"blocked": verdict.Block, "warning": verdict.Warn},
		})
	})

	// An item's history, newest first, a page at a time. What an edit
	// changed is for inventory staff: it can name the cost or serial number.
	cat.GET("/items/:ref/history", func(c *gin.Context) {
		item, err := itemFromRef(c, db)
		if err != nil {
			c.JSON(404, gin.H{"error": "No item has that ID or asset tag."})
			return
		}
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		per, _ := strconv.Atoi(c.DefaultQuery("per", "20"))
		page = max(page, 1)
		if per < 1 || per > 100 {
			per = 20
		}
		var total int64
		db.Model(&ItemEvent{}).Where("item_id = ?", item.ID).Count(&total)
		var events []ItemEvent
		db.Where("item_id = ?", item.ID).Order("created_at DESC, id DESC").Offset((page - 1) * per).Limit(per).Find(&events)
		if !requestViewer(db, sessions, c).inventory {
			for i := range events {
				if events[i].Kind == EventEdited || events[i].Kind == EventDocAdded {
					events[i].Detail = ""
				}
			}
		}
		c.JSON(200, gin.H{"events": events, "total": total, "page": page, "per": per})
	})

	// --- Changes (manage_inventory) ---

	manage.POST("/items", func(c *gin.Context) {
		var in itemInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		me := currentUser(c)
		var item Item
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := applyItemInput(tx, &item, in, true); err != nil {
				return err
			}
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
			detail := me.Name + " added it to the catalogue"
			if item.LocationID != nil {
				detail += " at " + locationName(tx, item.LocationID)
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventCreated, detail, item.StockLevel)
		})
		if catalogueError(c, "create item", err) {
			return
		}
		c.JSON(200, gin.H{"message": fmt.Sprintf("Added %s as %s", item.Name, tagOf(item)), "item": item})
	})

	manage.PUT("/items/:id", func(c *gin.Context) {
		var in itemInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		in.StockLevel = nil // stock moves through the consumables flows, which log why
		me := currentUser(c)
		var after Item
		alert := false
		err := db.Transaction(func(tx *gorm.DB) error {
			var before Item
			id, ok := paramID(c, "id")
			if !ok {
				return gorm.ErrRecordNotFound
			}
			if err := tx.First(&before, "id = ?", id).Error; err != nil {
				return err
			}
			after = before
			if err := applyItemInput(tx, &after, in, false); err != nil {
				return err
			}
			if err := saveItemChange(tx, before, after, actorFor(me)); err != nil {
				return err
			}
			var err error
			alert, err = reorderAlert(tx, before, after)
			return err
		})
		if catalogueError(c, "edit item", err) {
			return
		}
		if alert {
			sendStockAlert(db, after)
		}
		c.JSON(200, gin.H{"message": "Saved", "item": after})
	})

	// Retire: out of use for good, kept for its history. Shortcut for the
	// status field, so the item page can offer it as one button.
	manage.POST("/items/:id/retire", func(c *gin.Context) {
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			var before Item
			id, ok := paramID(c, "id")
			if !ok {
				return gorm.ErrRecordNotFound
			}
			if err := tx.First(&before, "id = ?", id).Error; err != nil {
				return err
			}
			if err := checkNothingOut(tx, before.ID); err != nil {
				return err
			}
			after := before
			after.Status = ItemRetired
			return saveItemChange(tx, before, after, actorFor(me))
		})
		if catalogueError(c, "retire item", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Retired"})
	})

	// Move items to a location (location_id 0 takes them off any shelf).
	manage.POST("/move", func(c *gin.Context) {
		var req struct {
			ItemIDs    []uint `json:"item_ids"`
			LocationID int64  `json:"location_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.ItemIDs) == 0 || len(req.ItemIDs) > 1000 {
			c.JSON(400, gin.H{"error": "Pick the items to move."})
			return
		}
		me := currentUser(c)
		moved := 0
		err := db.Transaction(func(tx *gorm.DB) error {
			var items []Item
			if err := tx.Where("id IN ?", req.ItemIDs).Find(&items).Error; err != nil {
				return err
			}
			if len(items) != len(req.ItemIDs) {
				return inputError("Some of those items no longer exist. Reload the page and try again.")
			}
			for _, before := range items {
				after := before
				loc := req.LocationID
				if err := applyItemInput(tx, &after, itemInput{LocationID: &loc}, false); err != nil {
					return err
				}
				if sameLocation(before.LocationID, after.LocationID) {
					continue
				}
				if err := saveItemChange(tx, before, after, actorFor(me)); err != nil {
					return err
				}
				moved++
			}
			return nil
		})
		if catalogueError(c, "move items", err) {
			return
		}
		c.JSON(200, gin.H{"message": fmt.Sprintf("Moved %s", plural(int64(moved), "item")), "moved": moved})
	})

	// The item's photo: replaces the old one.
	manage.POST("/items/:id/photo", func(c *gin.Context) {
		item, ok := itemFromParam(c, db)
		if !ok {
			return
		}
		form, err := c.MultipartForm()
		if err != nil {
			if bodyTooLarge(err) {
				c.JSON(413, gin.H{"error": "That photo is too large. Photos can be up to 10MB."})
				return
			}
			c.JSON(400, gin.H{"error": "Choose a photo to upload."})
			return
		}
		files := form.File["photo"]
		if len(files) == 0 {
			c.JSON(400, gin.H{"error": "Choose a photo to upload."})
			return
		}
		name, err := savePhoto(c, files[:1])
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		me := currentUser(c)
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("photo_filename", name).Error; err != nil {
				return err
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventEdited, "New photo", 0)
		})
		if err != nil {
			os.Remove(uploadPath(name))
			c.JSON(500, gin.H{"error": "Could not save the photo. Please try again."})
			return
		}
		if item.PhotoFilename != "" {
			os.Remove(uploadPath(item.PhotoFilename))
		}
		c.JSON(200, gin.H{"message": "Photo saved", "photo_filename": name})
	})

	manage.DELETE("/items/:id/photo", func(c *gin.Context) {
		item, ok := itemFromParam(c, db)
		if !ok {
			return
		}
		if item.PhotoFilename == "" {
			c.JSON(200, gin.H{"message": "No photo to remove"})
			return
		}
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("photo_filename", "").Error; err != nil {
				return err
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventEdited, "Photo removed", 0)
		})
		if catalogueError(c, "remove photo", err) {
			return
		}
		os.Remove(uploadPath(item.PhotoFilename))
		c.JSON(200, gin.H{"message": "Photo removed"})
	})

	// Labels: record that these items' labels were printed.
	manage.POST("/labels/printed", func(c *gin.Context) {
		var req struct {
			ItemIDs []uint `json:"item_ids"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.ItemIDs) == 0 || len(req.ItemIDs) > 2000 {
			c.JSON(400, gin.H{"error": "Pick the items whose labels were printed."})
			return
		}
		me := currentUser(c)
		now := time.Now()
		err := db.Transaction(func(tx *gorm.DB) error {
			var ids []uint
			if err := tx.Model(&Item{}).Where("id IN ?", req.ItemIDs).Pluck("id", &ids).Error; err != nil {
				return err
			}
			for _, id := range ids {
				lp := LabelPrint{ItemID: id, PrintedAt: now, PrintedBy: me.Name}
				if err := tx.Save(&lp).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if catalogueError(c, "mark labels printed", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Marked as printed"})
	})

	registerLocationRoutes(cat, manage, db)
	registerDocumentRoutes(cat.Group("", requireLogin), manage, db)
	registerImportRoutes(manage, db)
}

// catalogueViews adds location paths, open loans and label dates to items.
func catalogueViews(db *gorm.DB, items []Item, v viewer) []catalogueItem {
	paths, _ := locationPaths(db)
	ids := make([]uint, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	loans := openLoansByItem(db, ids)
	var prints []LabelPrint
	db.Where("item_id IN ?", ids).Find(&prints)
	printed := map[uint]time.Time{}
	for _, p := range prints {
		printed[p.ItemID] = p.PrintedAt
	}
	out := make([]catalogueItem, 0, len(items))
	for _, it := range items {
		ci := catalogueItem{publicItem: publicItemFor(it, v), Out: append([]PublicLoan{}, loans[it.ID]...)}
		ci.Free = freeCount(it, ci.Out)
		if it.LocationID != nil {
			ci.LocationPath = paths[*it.LocationID]
		}
		if t, ok := printed[it.ID]; ok {
			ci.LabelPrintedAt = &t
		}
		out = append(out, ci)
	}
	return out
}

// catalogueError writes the response for a failed change and reports
// whether there was one.
func catalogueError(c *gin.Context, what string, err error) bool {
	if err == nil {
		return false
	}
	var ie inputError
	switch {
	case errors.As(err, &ie):
		c.JSON(400, gin.H{"error": string(ie)})
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(404, gin.H{"error": "Not found. It may have been deleted."})
	default:
		log.Printf("catalogue: %s: %v", what, err)
		c.JSON(500, gin.H{"error": "Could not save. Please try again."})
	}
	return true
}

// uploadPath is where a stored upload lives. Names come from savePhoto or
// saveDocument (random), never from the client; Base is belt and braces.
func uploadPath(name string) string {
	return "./uploads/" + baseName(name)
}

func baseName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "." || name == ".." {
		return ""
	}
	return name
}
