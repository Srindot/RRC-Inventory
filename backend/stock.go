package main

// Consumables: items of Kind "consumable" are taken, not borrowed, and
// counted in StockLevel. Anyone who may borrow can take some; inventory
// managers restock them, write broken or used-up stock off and correct the
// count. Every change locks the item's row, never lets the level go below
// zero and writes a line to the item's history in the same transaction.
//
// When a change leaves an item at or below its ReorderLevel, the inventory
// managers get one notification; it is not repeated until the item has been
// restocked above the level and runs low again (StockAlert remembers it).
// lowStockItems is the reorder list, for the reports and purchases features.

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxStockChange = 1_000_000 // per take, restock or count: catches typos like 50000 for 50
	maxStockNote   = 300
)

// StockAlert marks an item the inventory managers have been told is low on
// stock. It is deleted when the item is restocked above its reorder level,
// so the next time it runs low they are told again.
type StockAlert struct {
	ItemID    uint      `json:"item_id" gorm:"primaryKey;autoIncrement:false"`
	AlertedAt time.Time `json:"alerted_at"`
}

// setupStock creates the tables of the consumables and stock-take features.
func setupStock(db *gorm.DB) error {
	return db.AutoMigrate(&StockAlert{}, &StockTake{}, &StockTakeLine{})
}

// --- RULES ---

// isLowStock: at or below the reorder level counts as low; a reorder level
// of 0 means the item never raises an alert.
func isLowStock(level, reorder int) bool {
	return reorder > 0 && level <= reorder
}

// stockStatus is the badge for a consumable: out_of_stock, low_stock or
// in_stock (ui/status.js has the words and colours).
func stockStatus(level, reorder int) string {
	switch {
	case level <= 0:
		return "out_of_stock"
	case isLowStock(level, reorder):
		return "low_stock"
	}
	return "in_stock"
}

// unitOf names a quantity in the item's unit: "3 pcs", "250 g".
func unitOf(n int, unit string) string {
	if unit == "" {
		return strconv.Itoa(n)
	}
	return fmt.Sprintf("%d %s", n, unit)
}

var (
	errNoConsumable  = httpError{404, "That consumable no longer exists.", nil}
	errNotConsumable = httpError{400, "That item is not a consumable.", nil}
)

// changeStock locks a consumable's row, works out its new level with
// next(current), saves it and logs it as kind with detail. It runs inside tx;
// the caller commits. alert is true when the item has just become low on
// stock and nobody has been told yet: call sendStockAlert after the commit.
func changeStock(tx *gorm.DB, itemID uint, actor eventActor, kind string, next func(Item) (int, string, error)) (item Item, alert bool, err error) {
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", itemID).First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return item, false, errNoConsumable
	}
	if err != nil {
		return item, false, err
	}
	if item.Kind != ItemKindConsumable {
		return item, false, errNotConsumable
	}
	level, detail, err := next(item)
	if err != nil {
		return item, false, err
	}
	if level < 0 {
		return item, false, httpError{409, fmt.Sprintf("Only %s of %s left.", unitOf(item.StockLevel, item.Unit), item.Name), gin.H{"stock_level": item.StockLevel}}
	}
	delta := level - item.StockLevel
	if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("stock_level", level).Error; err != nil {
		return item, false, err
	}
	item.StockLevel = level
	if err := logItemEvent(tx, item.ID, actor, kind, detail, delta); err != nil {
		return item, false, err
	}
	alert, err = updateStockAlert(tx, item)
	return item, alert, err
}

// updateStockAlert keeps StockAlert in step with item's level and reports
// whether a new alert is due (the item is low and was not before).
func updateStockAlert(tx *gorm.DB, item Item) (bool, error) {
	s := tx.Session(&gorm.Session{NewDB: true})
	if !isLowStock(item.StockLevel, item.ReorderLevel) {
		return false, s.Where("item_id = ?", item.ID).Delete(&StockAlert{}).Error
	}
	res := s.Clauses(clause.OnConflict{DoNothing: true}).Create(&StockAlert{ItemID: item.ID, AlertedAt: time.Now()})
	return res.RowsAffected == 1, res.Error
}

// sendStockAlert tells the inventory managers item has run low. Call it
// after the change committed.
func sendStockAlert(db *gorm.DB, item Item) {
	what := "is running low"
	if item.StockLevel <= 0 {
		what = "has run out"
	}
	notify(db, usersWithPerm(db, PermManageInventory),
		fmt.Sprintf("%s %s: %s left, reorder level %s", item.Name, what, unitOf(item.StockLevel, item.Unit), unitOf(item.ReorderLevel, item.Unit)),
		"/consumables?view=reorder")
}

// takeBlock is why me may not take some of item right now, or nil: the
// same rules as borrowing. Someone with an overdue loan or a booking pause
// is refused, as are retired and out-of-service items and items that need
// a training they don't hold (inventory managers bypass the training).
func takeBlock(tx *gorm.DB, me authUser, item Item, now time.Time) error {
	switch item.Status {
	case ItemRetired:
		return httpError{409, item.Name + " has been retired and can't be taken.", nil}
	case ItemOutOfService:
		return httpError{409, item.Name + " is out of service and can't be taken until it is sorted out.", nil}
	}
	if reason := userBlock(tx, me.ID, now); reason != "" {
		return httpError{403, reason, nil}
	}
	if err := trainingGate(tx, me, item.RequiresTrainingID, PermManageInventory); err != nil {
		var tr *TrainingRequiredError
		if errors.As(err, &tr) {
			return httpError{403, tr.For("take " + item.Name), nil}
		}
		return err
	}
	return nil
}

// mergeConsumableStock carries from's stock over to into when two items are
// merged: into's level goes up by from's, from's goes to 0, both are logged
// ("merged") and the low-stock alerts follow. from's lines in open
// stock-takes move to into (or are dropped where into already has a line).
// Equipment has no stock, so merging equipment only moves the stock-take
// lines; merging a consumable with stock into equipment is refused. Run it
// in the merge's transaction before from is deleted; if alert is true, call
// sendStockAlert(db, into) after the commit.
func mergeConsumableStock(tx *gorm.DB, from, into Item, actor eventActor) (alert bool, err error) {
	if from.ID == into.ID {
		return false, nil
	}
	// Lock both rows in id order, as stock-take apply does.
	var locked []Item
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", []uint{from.ID, into.ID}).Order("id").Find(&locked).Error; err != nil {
		return false, err
	}
	for _, it := range locked {
		if it.ID == from.ID {
			from = it
		} else {
			into = it
		}
	}
	if err := moveStockTakeLines(tx, from.ID, into.ID); err != nil {
		return false, err
	}
	if from.Kind != ItemKindConsumable || from.StockLevel == 0 {
		return false, tx.Session(&gorm.Session{NewDB: true}).Where("item_id = ?", from.ID).Delete(&StockAlert{}).Error
	}
	if into.Kind != ItemKindConsumable {
		return false, httpError{400, fmt.Sprintf("%s is a consumable with stock; merge it into another consumable.", from.Name), nil}
	}
	n := from.StockLevel
	if err := tx.Model(&Item{}).Where("id = ?", from.ID).Update("stock_level", 0).Error; err != nil {
		return false, err
	}
	if err := logItemEvent(tx, from.ID, actor, EventMerged, fmt.Sprintf("%s moved to %s in a merge", unitOf(n, from.Unit), into.Name), -n); err != nil {
		return false, err
	}
	into.StockLevel += n
	if err := tx.Model(&Item{}).Where("id = ?", into.ID).Update("stock_level", into.StockLevel).Error; err != nil {
		return false, err
	}
	if err := logItemEvent(tx, into.ID, actor, EventMerged, fmt.Sprintf("%s added from %s in a merge", unitOf(n, into.Unit), from.Name), n); err != nil {
		return false, err
	}
	if err := tx.Session(&gorm.Session{NewDB: true}).Where("item_id = ?", from.ID).Delete(&StockAlert{}).Error; err != nil {
		return false, err
	}
	return updateStockAlert(tx, into)
}

// --- THE REORDER LIST ---

// lowStockItems lists the consumables at or below their reorder level
// (items with a reorder level of 0 are never listed), emptiest first. It is
// the reorder list: the reports and purchase-request features reuse it.
func lowStockItems(db *gorm.DB) ([]Item, error) {
	var items []Item
	err := db.Where("kind = ? AND reorder_level > 0 AND stock_level <= reorder_level", ItemKindConsumable).
		Order("stock_level::float / reorder_level, name").Find(&items).Error
	return items, err
}

// suggestedReorder is how many to buy: enough to bring the stock back to
// twice the reorder level. A rule of thumb for the list, nothing more.
func suggestedReorder(item Item) int {
	return max(2*item.ReorderLevel-item.StockLevel, 1)
}

// consumableView is a consumable as the pages show it. It carries "id" as
// well as the embedded model's "ID", so pages can use item.id.
// consumableView embeds publicItem, not Item, so cost, funding and serial
// numbers reach only the staff allowed to see them (viewer in catalogue.go).
type consumableView struct {
	publicItem
	ID           uint   `json:"id"`
	LocationPath string `json:"location_path"`
	StockStatus  string `json:"stock_status"`
}

type reorderRow struct {
	consumableView
	SuggestedQuantity int        `json:"suggested_quantity"`
	LastRestockedAt   *time.Time `json:"last_restocked_at"`
}

func consumableViews(db *gorm.DB, items []Item, v viewer) []consumableView {
	paths, err := locationPaths(db)
	if err != nil {
		log.Printf("consumables: location paths: %v", err)
	}
	out := make([]consumableView, 0, len(items))
	for _, it := range items {
		cv := consumableView{publicItem: publicItemFor(it, v), ID: it.ID, StockStatus: stockStatus(it.StockLevel, it.ReorderLevel)}
		if it.LocationID != nil {
			cv.LocationPath = paths[*it.LocationID]
		}
		out = append(out, cv)
	}
	return out
}

// reorderRows is lowStockItems with what the reorder page shows.
func reorderRows(db *gorm.DB) ([]reorderRow, error) {
	items, err := lowStockItems(db)
	if err != nil {
		return nil, err
	}
	ids := make([]uint, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	var restocks []struct {
		ItemID uint
		At     time.Time
	}
	db.Model(&ItemEvent{}).Select("item_id, MAX(created_at) AS at").
		Where("item_id IN ? AND kind = ?", ids, EventRestocked).Group("item_id").Scan(&restocks)
	last := map[uint]time.Time{}
	for _, r := range restocks {
		last[r.ItemID] = r.At
	}
	byID := make(map[uint]Item, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	rows := make([]reorderRow, 0, len(items))
	// Only inventory managers reach the reorder list, so they see it all.
	for _, v := range consumableViews(db, items, viewer{inventory: true, money: true}) {
		r := reorderRow{consumableView: v, SuggestedQuantity: suggestedReorder(byID[v.ID])}
		if at, ok := last[v.ID]; ok {
			r.LastRestockedAt = &at
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// HOOK(purchase requests): "Create a purchase request from the reorder list"
// goes here. Build it on reorderRows (or lowStockItems) and register its
// route in registerStockRoutes next to the reorder routes, e.g.
// POST /api/consumables/reorder/request, guarded by PermRequestPurchases.
// The reorder card on /consumables has the matching frontend hook.

// --- ROUTES ---

// pathID reads a numeric :id, so a path value never reaches a query as text.
func pathID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil || id == 0 {
		c.JSON(404, gin.H{"error": "Not found"})
		return 0, false
	}
	return uint(id), true
}

// cleanNote trims a free-text note and checks its length.
func cleanNote(s, what string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxStockNote {
		return "", httpError{400, fmt.Sprintf("Keep the %s under %d characters.", what, maxStockNote), nil}
	}
	return s, nil
}

// replyStockError sends err as the response.
func replyStockError(c *gin.Context, err error, what string) {
	var he httpError
	if errors.As(err, &he) {
		body := gin.H{"error": he.msg}
		for k, v := range he.extra {
			body[k] = v
		}
		c.JSON(he.code, body)
		return
	}
	log.Printf("%s: %v", what, err)
	c.JSON(500, gin.H{"error": "Could not save. Please try again."})
}

func registerStockRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	registerStockTakeRoutes(api, db, requireLogin)

	user := api.Group("", limitBody(1<<20), requireLogin)
	manage := requirePerm(PermManageInventory)

	// Every consumable with its level and where it is kept. Filtering and
	// search happen on the page: the list is small.
	user.GET("/consumables", func(c *gin.Context) {
		var items []Item
		if err := db.Where("kind = ?", ItemKindConsumable).Order("name").Find(&items).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the consumables. Please try again."})
			return
		}
		c.JSON(200, consumableViews(db, items, viewerFor(currentUser(c), true)))
	})

	// reply finishes a stock change: the alert if one is due, then the item.
	reply := func(c *gin.Context, item Item, alert bool, message string) {
		if alert {
			sendStockAlert(db, item)
		}
		c.JSON(200, gin.H{"message": message, "item": consumableViews(db, []Item{item}, viewerFor(currentUser(c), true))[0]})
	}

	// Take some, for yourself or a research thread.
	user.POST("/consumables/:id/take", requirePerm(PermBorrowItems), func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Quantity int    `json:"quantity"`
			Purpose  string `json:"purpose"`
			ThreadID *uint  `json:"thread_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Enter how many you are taking."})
			return
		}
		if req.Quantity < 1 || req.Quantity > maxStockChange {
			c.JSON(400, gin.H{"error": "Enter how many you are taking."})
			return
		}
		purpose, err := cleanNote(req.Purpose, "purpose")
		if err != nil {
			replyStockError(c, err, "take")
			return
		}
		me := currentUser(c)
		forThread := ""
		if req.ThreadID != nil && *req.ThreadID != 0 {
			var thread Thread
			if err := db.First(&thread, "id = ?", *req.ThreadID).Error; err != nil || !thread.Active {
				c.JSON(400, gin.H{"error": "That research thread no longer exists."})
				return
			}
			if thread.LeadID != me.ID && !isThreadMember(db, thread.ID, me.ID) && !me.can(PermManageInventory) {
				c.JSON(403, gin.H{"error": "You can only take things for research threads you are a member of."})
				return
			}
			forThread = " for " + thread.Name
		}
		var item Item
		var alert bool
		err = db.Transaction(func(tx *gorm.DB) error {
			item, alert, err = changeStock(tx, id, actorFor(me), EventTaken, func(it Item) (int, string, error) {
				if err := takeBlock(tx, me, it, time.Now()); err != nil {
					return 0, "", err
				}
				detail := fmt.Sprintf("%s took %s%s", me.Name, unitOf(req.Quantity, it.Unit), forThread)
				if purpose != "" {
					detail += ": " + purpose
				}
				return it.StockLevel - req.Quantity, detail, nil
			})
			return err
		})
		if err != nil {
			replyStockError(c, err, "take")
			return
		}
		reply(c, item, alert, fmt.Sprintf("Took %s of %s", unitOf(req.Quantity, item.Unit), item.Name))
	})

	// Restock: new stock arrived.
	user.POST("/consumables/:id/restock", manage, func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Quantity  int    `json:"quantity"`
			Note      string `json:"note"`
			CostPaise int64  `json:"cost_paise"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Quantity < 1 || req.Quantity > maxStockChange {
			c.JSON(400, gin.H{"error": "Enter how many arrived."})
			return
		}
		if req.CostPaise < 0 || req.CostPaise > 1_000_000_000_00 {
			c.JSON(400, gin.H{"error": "Enter the cost in rupees, or leave it empty."})
			return
		}
		note, err := cleanNote(req.Note, "note")
		if err != nil {
			replyStockError(c, err, "restock")
			return
		}
		me := currentUser(c)
		var item Item
		var alert bool
		err = db.Transaction(func(tx *gorm.DB) error {
			item, alert, err = changeStock(tx, id, actorFor(me), EventRestocked, func(it Item) (int, string, error) {
				detail := fmt.Sprintf("%s restocked %s", me.Name, unitOf(req.Quantity, it.Unit))
				if req.CostPaise > 0 {
					detail += " (" + rupees(req.CostPaise) + ")"
				}
				if note != "" {
					detail += ": " + note
				}
				return it.StockLevel + req.Quantity, detail, nil
			})
			return err
		})
		if err != nil {
			replyStockError(c, err, "restock")
			return
		}
		reply(c, item, alert, fmt.Sprintf("Added %s to %s", unitOf(req.Quantity, item.Unit), item.Name))
	})

	// Adjust: write some off (broken, expired, used without being taken) or
	// set the level to what was counted.
	user.POST("/consumables/:id/adjust", manage, func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Mode     string `json:"mode"` // write_off, count
			Quantity int    `json:"quantity"`
			Reason   string `json:"reason"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Enter a quantity."})
			return
		}
		reason, err := cleanNote(req.Reason, "reason")
		if err != nil {
			replyStockError(c, err, "adjust")
			return
		}
		var kind string
		switch req.Mode {
		case "write_off":
			kind = EventWrittenOff
			if req.Quantity < 1 || req.Quantity > maxStockChange {
				c.JSON(400, gin.H{"error": "Enter how many to write off."})
				return
			}
			if reason == "" {
				c.JSON(400, gin.H{"error": "Say why you are writing it off."})
				return
			}
		case "count":
			kind = EventCounted
			if req.Quantity < 0 || req.Quantity > maxStockChange {
				c.JSON(400, gin.H{"error": "Enter how many there are."})
				return
			}
		default:
			c.JSON(400, gin.H{"error": "Choose to write off or set the count."})
			return
		}
		me := currentUser(c)
		var item Item
		var alert bool
		err = db.Transaction(func(tx *gorm.DB) error {
			item, alert, err = changeStock(tx, id, actorFor(me), kind, func(it Item) (int, string, error) {
				var level int
				var detail string
				if kind == EventWrittenOff {
					level = it.StockLevel - req.Quantity
					detail = fmt.Sprintf("%s wrote off %s", me.Name, unitOf(req.Quantity, it.Unit))
				} else {
					level = req.Quantity
					detail = fmt.Sprintf("%s counted %s (was %s)", me.Name, unitOf(level, it.Unit), unitOf(it.StockLevel, it.Unit))
				}
				if reason != "" {
					detail += ": " + reason
				}
				return level, detail, nil
			})
			return err
		})
		if err != nil {
			replyStockError(c, err, "adjust")
			return
		}
		reply(c, item, alert, "Saved")
	})

	// The reorder list, and the same as a spreadsheet.
	user.GET("/consumables/reorder", manage, func(c *gin.Context) {
		rows, err := reorderRows(db)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the reorder list. Please try again."})
			return
		}
		c.JSON(200, rows)
	})
	user.GET("/consumables/reorder.csv", manage, func(c *gin.Context) {
		rows, err := reorderRows(db)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the reorder list."})
			return
		}
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=reorder-list-%s.csv", time.Now().Format("2006-01-02")))
		w := newSafeCSVWriter(c.Writer)
		defer w.Flush()
		w.Write([]string{"Name", "Asset tag", "Category", "Location", "Unit", "In stock", "Reorder level", "Suggested quantity", "Last restocked"})
		for _, r := range rows {
			tag, restocked := "", ""
			if r.AssetTag != nil {
				tag = *r.AssetTag
			}
			if r.LastRestockedAt != nil {
				restocked = r.LastRestockedAt.Local().Format("2006-01-02")
			}
			w.Write([]string{r.Name, tag, r.Category, r.LocationPath, r.Unit,
				strconv.Itoa(r.StockLevel), strconv.Itoa(r.ReorderLevel), strconv.Itoa(r.SuggestedQuantity), restocked})
		}
	})
}
