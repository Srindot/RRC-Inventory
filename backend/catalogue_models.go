package main

// Shared models and helpers for the inventory catalogue, so the teams
// building consumables, stock-takes, maintenance, training, purchases and
// reports start from one vocabulary:
//
//   - Item's catalogue fields live on Item itself (main.go); the constants
//     for its Kind and Status are here.
//   - Location is where things live: lab › room › shelf › bin.
//   - ItemEvent is an item's history. Every flow that changes an item or a
//     loan of it calls logItemEvent (or logLoanEvent) in the same
//     transaction, so the history is never missing a step.
//   - nextAssetTag hands out "RRC-0001"-style tags; every new item gets one.

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

// --- ITEM KIND AND STATUS ---

const (
	ItemKindEquipment  = "equipment"  // borrowed and returned
	ItemKindConsumable = "consumable" // taken and restocked; has StockLevel
)

const (
	ItemWorking      = "working"
	ItemNeedsRepair  = "needs_repair"
	ItemOutOfService = "out_of_service"
	ItemRetired      = "retired"
)

var itemKinds = []string{ItemKindEquipment, ItemKindConsumable}
var itemStatuses = []string{ItemWorking, ItemNeedsRepair, ItemOutOfService, ItemRetired}

// BeforeCreate fills the defaults and gives every new item an asset tag.
// gorm runs it inside the create's transaction (or the caller's), which is
// what nextAssetTag's lock needs.
func (it *Item) BeforeCreate(tx *gorm.DB) error {
	if it.Kind == "" {
		it.Kind = ItemKindEquipment
	}
	if it.Status == "" {
		it.Status = ItemWorking
	}
	if it.AssetTag == nil || *it.AssetTag == "" {
		tag, err := nextAssetTag(tx)
		if err != nil {
			return err
		}
		it.AssetTag = &tag
	}
	return nil
}

// --- ASSET TAGS ---

const (
	assetTagPrefix  = "RRC-"
	assetTagLockKey = 7_311_003 // with 0: serialises handing out asset tags
)

var errNotInTransaction = errors.New("nextAssetTag must run inside a transaction")

// maxAssetTagNumber is the highest RRC number handed out or typed in by
// hand. nextAssetTag counts only tags up to here, so one mistyped
// "RRC-999999999999" can't push every later tag out of range.
const maxAssetTagNumber = 999_999

// assetTagDigits is how many digits maxAssetTagNumber has.
const assetTagDigits = 6

// errAssetTagsExhausted means every RRC number up to maxAssetTagNumber is used.
var errAssetTagsExhausted = inputError("Every asset tag up to RRC-999999 is used. Type a tag from an older label instead.")

// TagAlias is an asset tag an item no longer carries: its old tag after a
// retag, or the tag of an item merged into it. Lookups follow it, so a label
// already printed still opens the right item, and nextAssetTag never hands
// the number out again.
type TagAlias struct {
	ID        uint      `json:"id"`
	Tag       string    `json:"tag" gorm:"uniqueIndex;not null"`
	ItemID    uint      `json:"item_id" gorm:"index;not null"`
	CreatedAt time.Time `json:"created_at"`
}

// highestAssetTag is the highest RRC number in use, up to
// maxAssetTagNumber: on items (deleted ones too, so a printed label is never
// reused) and on retired tags (TagAlias).
func highestAssetTag(db *gorm.DB) (int64, error) {
	var highest int64
	// The offset and pattern are constants, written into the SQL: SUBSTRING
	// won't take the offset as a bound parameter.
	from := len(assetTagPrefix) + 1
	pattern := fmt.Sprintf("^%s[0-9]{1,%d}$", assetTagPrefix, assetTagDigits)
	query := fmt.Sprintf(`SELECT COALESCE(MAX(n), 0) FROM (
		SELECT SUBSTRING(asset_tag FROM %d)::bigint AS n FROM items WHERE asset_tag ~ '%s'
		UNION ALL
		SELECT SUBSTRING(tag FROM %d)::bigint FROM tag_aliases WHERE tag ~ '%s'
	) AS used`, from, pattern, from, pattern)
	err := db.Session(&gorm.Session{NewDB: true}).Raw(query).Scan(&highest).Error
	return highest, err
}

// lockAssetTags takes the lock that serialises handing out tags. It is held
// until tx commits, so tx must save the tags it hands out before then.
func lockAssetTags(tx *gorm.DB) error {
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return errNotInTransaction
	}
	return tx.Session(&gorm.Session{NewDB: true}).Exec("SELECT pg_advisory_xact_lock(?::int, 0)", assetTagLockKey).Error
}

// nextAssetTag returns the next free tag, "RRC-0001" upwards (more digits
// past 9999, up to maxAssetTagNumber). It must run inside a transaction and
// the tag must be saved in that same transaction: the advisory lock it takes
// is held until commit, so two concurrent callers never get the same tag.
// Tags on deleted items and retired tags count too, so a printed label is
// never reused for something else.
func nextAssetTag(tx *gorm.DB) (string, error) {
	if err := lockAssetTags(tx); err != nil {
		return "", err
	}
	highest, err := highestAssetTag(tx)
	if err != nil {
		return "", err
	}
	if highest >= maxAssetTagNumber {
		return "", errAssetTagsExhausted
	}
	return formatAssetTag(highest + 1), nil
}

func formatAssetTag(n int64) string {
	return fmt.Sprintf("%s%04d", assetTagPrefix, n)
}

// backfillAssetTags gives a tag to every item that has none, oldest first.
// It runs at every start and does nothing once all items are tagged.
func backfillAssetTags(db *gorm.DB) error {
	var ids []uint
	if err := db.Model(&Item{}).Where("asset_tag IS NULL").Order("id").Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		err := db.Transaction(func(tx *gorm.DB) error {
			tag, err := nextAssetTag(tx)
			if err != nil {
				return err
			}
			return tx.Model(&Item{}).Where("id = ? AND asset_tag IS NULL", id).Update("asset_tag", tag).Error
		})
		if err != nil {
			return fmt.Errorf("tag item %d: %w", id, err)
		}
	}
	if len(ids) > 0 {
		log.Printf("Gave asset tags to %d items", len(ids))
	}
	return nil
}

// --- LOCATIONS ---

const (
	LocationLab   = "lab"
	LocationRoom  = "room"
	LocationShelf = "shelf"
	LocationBin   = "bin"
)

var locationKinds = []string{LocationLab, LocationRoom, LocationShelf, LocationBin}

// Location is a place things are kept. Locations form a tree through
// ParentID: a lab holds rooms, a room shelves, a shelf bins.
type Location struct {
	gorm.Model
	ParentID *uint  `json:"parent_id" gorm:"index"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // LocationLab, LocationRoom, LocationShelf, LocationBin
	Notes    string `json:"notes"`
}

// locationSeparator joins the parts of a location path.
const locationSeparator = " › "

// maxLocationDepth stops a path at this many levels, so a loop someone made
// by mistake (A inside B inside A) can't hang a request.
const maxLocationDepth = 16

// locationPath is the full name of a location, "Main Lab › Room 2 › Shelf B".
func locationPath(db *gorm.DB, id uint) (string, error) {
	byID := map[uint]Location{}
	next := &id
	for depth := 0; next != nil && depth < maxLocationDepth; depth++ {
		if _, seen := byID[*next]; seen {
			break
		}
		var loc Location
		if err := db.First(&loc, *next).Error; err != nil {
			if depth == 0 {
				return "", err
			}
			break // a parent was deleted: show what is left
		}
		byID[loc.ID] = loc
		next = loc.ParentID
	}
	return pathFrom(byID, id), nil
}

// locationPaths is locationPath for every location at once, for lists.
func locationPaths(db *gorm.DB) (map[uint]string, error) {
	var all []Location
	if err := db.Find(&all).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint]Location, len(all))
	for _, l := range all {
		byID[l.ID] = l
	}
	out := make(map[uint]string, len(all))
	for _, l := range all {
		out[l.ID] = pathFrom(byID, l.ID)
	}
	return out, nil
}

func pathFrom(byID map[uint]Location, id uint) string {
	var parts []string
	seen := map[uint]bool{}
	for cur, ok := byID[id]; ok && !seen[cur.ID] && len(parts) < maxLocationDepth; {
		seen[cur.ID] = true
		parts = append(parts, cur.Name)
		if cur.ParentID == nil {
			break
		}
		cur, ok = byID[*cur.ParentID]
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, locationSeparator)
}

// --- ITEM HISTORY ---

// Kinds of ItemEvent. Add new ones here rather than inventing strings in a
// handler, so reports and the history view can name them all.
const (
	EventCreated       = "created"
	EventEdited        = "edited"
	EventRequested     = "requested" // a loan waiting for approval
	EventApproved      = "approved"
	EventDeclined      = "declined"
	EventWithdrawn     = "withdrawn"
	EventBorrowed      = "borrowed"
	EventReturned      = "returned"
	EventExtended      = "extended"
	EventHandedOver    = "handed_over"
	EventMissing       = "missing"
	EventFound         = "found"
	EventIssueReported = "issue_reported"
	EventIssueCleared  = "issue_cleared"
	EventVerified      = "verified" // the custodian's monthly "yes, it's there"
	EventMerged        = "merged"
	EventDeleted       = "deleted"
	EventMoved         = "moved"
	EventCounted       = "counted" // a stock-take
	EventRepaired      = "repaired"
	EventServiced      = "serviced" // maintenance other than a repair: service, calibration, inspection
	EventStatusChanged = "status_changed"
	EventRestocked     = "restocked"
	EventTaken         = "taken"
	EventWrittenOff    = "written_off"
	EventDocAdded      = "doc_added"
)

// ItemEvent is one line of an item's history.
//
// QuantityDelta is the change in how many are in the lab: a borrow of 2 is
// -2, its return +2, a restock +50, a hand-over between two people 0.
type ItemEvent struct {
	ID            uint      `json:"id"`
	ItemID        uint      `json:"item_id" gorm:"index;not null"`
	LoanID        *uint     `json:"loan_id" gorm:"index"`
	UserID        *uint     `json:"user_id" gorm:"index"` // nil for borrowers without an account and the system
	Actor         string    `json:"actor"`                // the name as it was at the time
	Kind          string    `json:"kind" gorm:"index"`
	Detail        string    `json:"detail"`
	QuantityDelta int       `json:"quantity_delta" gorm:"not null;default:0"`
	CreatedAt     time.Time `json:"created_at" gorm:"index"`
}

// eventActor is who did something: an account, or just a name (a borrower
// without an account, or the system).
type eventActor struct {
	UserID *uint
	Name   string
}

func actorFor(u authUser) eventActor { return actorForUser(u.User) }

func actorForUser(u User) eventActor {
	id := u.ID
	return eventActor{UserID: &id, Name: u.Name}
}

// actorNamed is someone without an account, e.g. a borrower who gave only a
// name and phone.
func actorNamed(name string) eventActor { return eventActor{Name: name} }

var systemActor = eventActor{Name: "System"}

const maxEventDetail = 500

// logItemEvent adds a line to an item's history. Call it with the same
// transaction that makes the change, so the two commit together.
func logItemEvent(tx *gorm.DB, itemID uint, actor eventActor, kind, detail string, delta int) error {
	return recordItemEvent(tx, ItemEvent{ItemID: itemID, UserID: actor.UserID, Actor: actor.Name, Kind: kind, Detail: detail, QuantityDelta: delta})
}

// logLoanEvent is logItemEvent for something that happened to a loan; it
// links the line to the loan. Loans from before the catalogue have no item
// and are skipped.
func logLoanEvent(tx *gorm.DB, loan Loan, actor eventActor, kind, detail string, delta int) error {
	if loan.ItemID == nil {
		return nil
	}
	id := loan.ID
	return recordItemEvent(tx, ItemEvent{ItemID: *loan.ItemID, LoanID: &id, UserID: actor.UserID, Actor: actor.Name, Kind: kind, Detail: detail, QuantityDelta: delta})
}

func recordItemEvent(tx *gorm.DB, ev ItemEvent) error {
	if ev.ItemID == 0 {
		return errors.New("item event without an item")
	}
	if utf8.RuneCountInString(ev.Detail) > maxEventDetail {
		ev.Detail = string([]rune(ev.Detail)[:maxEventDetail-1]) + "…"
	}
	return tx.Session(&gorm.Session{NewDB: true}).Create(&ev).Error
}

// logOrWarn records an event outside a transaction (after a change that
// already committed): a failure is logged, not returned, because the change
// itself went through.
func logOrWarn(err error) {
	if err != nil {
		log.Printf("item history: %v", err)
	}
}
