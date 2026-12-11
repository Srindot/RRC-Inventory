package main

// Stock-takes: an inventory manager counts one location (and everything
// below it: a room's shelves and bins). Starting one writes a line for every
// item that should be there. The counter scans labels or ticks items off,
// and enters a count for consumables; scanning something that belongs
// elsewhere adds an "unexpected" line. Progress is saved line by line, so a
// stock-take started on a laptop can be finished on a phone.
//
// Applying it, once, in one transaction (item rows locked in id order):
//   - consumable counts become the stock level (logged as "counted"). Takes,
//     restocks, write-offs and merges made after an item was counted are
//     added on top: the level is counted + the changes since. A "set the
//     count" made since is overruled by the stock-take's own count.
//   - unexpected items the counter chose are moved here ("moved").
//   - missing equipment the counter chose is flagged the way a custodian's
//     "can't find it" is: MissingReportedAt, a "missing" event and the issue
//     line on the item. Equipment with a loan open is never flagged.
//   - equipment found again loses its missing flag and the issue an earlier
//     stock-take left on it.
//
// Equipment that is out on loan is not expected on the shelf: availability
// comes from open loans (inventory.go), as everywhere else. Loans are looked
// up again when the stock-take is shown and applied, so something borrowed
// after it started is "on loan", not missing.
//
// Two open stock-takes never overlap: a location can't be counted while a
// stock-take of a place above or below it is open.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	StockTakeOpen      = "open"
	StockTakeApplied   = "applied"
	StockTakeCancelled = "cancelled"
)

// stockTakeIssuePrefix starts the issue a stock-take leaves on equipment it
// could not find; finding the item again clears it.
const stockTakeIssuePrefix = "Not found in stock-take"

// stockTakeLockKey serialises starting stock-takes, so two overlapping ones
// can't both start.
const stockTakeLockKey int64 = 0x5354_4f43_4b54 // "STOCKT"

// StockTake is one count of a location.
type StockTake struct {
	gorm.Model
	LocationID   uint       `json:"location_id" gorm:"index"`
	LocationName string     `json:"location_name"` // the path when it started
	Status       string     `json:"status" gorm:"index"`
	StartedByID  *uint      `json:"started_by_id"`
	StartedBy    string     `json:"started_by"`
	FinishedAt   *time.Time `json:"finished_at"`
	FinishedBy   string     `json:"finished_by"`
	// The result, filled in when it is applied.
	Found      int `json:"found"`
	Missing    int `json:"missing"`
	Unexpected int `json:"unexpected"`
	Counted    int `json:"counted"`
}

// StockTakeLine is one item in a stock-take.
type StockTakeLine struct {
	ID          uint `json:"id"`
	StockTakeID uint `json:"stock_take_id" gorm:"uniqueIndex:idx_stock_take_item"`
	ItemID      uint `json:"item_id" gorm:"uniqueIndex:idx_stock_take_item"`
	// Expected: the item lives at this location (or below it). Lines for
	// items that turned up from elsewhere are not expected.
	Expected bool `json:"expected"`
	// ExpectedQty: equipment, how many should be on the shelf (the total
	// less what is out on loan); consumables, the stock level at the start.
	ExpectedQty int  `json:"expected_qty"`
	OnLoan      int  `json:"on_loan"` // equipment out on loan at the start
	Found       bool `json:"found"`
	// Consumables: what was counted, and the stock level at that moment.
	CountedQty   *int       `json:"counted_qty"`
	StockAtCount int        `json:"stock_at_count"`
	CountedBy    string     `json:"counted_by"`
	CountedAt    *time.Time `json:"counted_at"`
	Outcome      string     `json:"outcome"` // after applying: counted, moved, missing, found
}

// locationSubtree is root and every location below it.
func locationSubtree(db *gorm.DB, root uint) ([]uint, error) {
	var all []Location
	if err := db.Select("id", "parent_id").Find(&all).Error; err != nil {
		return nil, err
	}
	children := map[uint][]uint{}
	for _, l := range all {
		if l.ParentID != nil {
			children[*l.ParentID] = append(children[*l.ParentID], l.ID)
		}
	}
	seen := map[uint]bool{root: true}
	out := []uint{root}
	for i := 0; i < len(out); i++ {
		for _, ch := range children[out[i]] {
			if !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
			}
		}
	}
	return out, nil
}

// onLoan is how many of each item are out of the lab: borrowed, or borrowed
// and since reported missing. Requests waiting for approval never left.
func onLoan(db *gorm.DB, itemIDs []uint) map[uint]int {
	var rows []struct {
		ItemID uint
		Out    int
	}
	db.Model(&Loan{}).Select("item_id, COALESCE(SUM(quantity_borrowed), 0) AS out").
		Where("item_id IN ? AND status IN ?", itemIDs, []string{LoanActive, LoanMissing}).
		Group("item_id").Scan(&rows)
	out := map[uint]int{}
	for _, r := range rows {
		out[r.ItemID] = r.Out
	}
	return out
}

// newStockTakeLine is the line for an item that is expected at the location.
func newStockTakeLine(takeID uint, it Item, out int) StockTakeLine {
	line := StockTakeLine{StockTakeID: takeID, ItemID: it.ID, Expected: true}
	if it.Kind == ItemKindConsumable {
		line.ExpectedQty = it.StockLevel
	} else {
		line.OnLoan = out
		line.ExpectedQty = max(max(it.TotalQuantity, 1)-out, 0) // 0 total means nobody counted: at least one
	}
	return line
}

// lineState is what the page shows for a line: found, pending (expected and
// not found, or not found when it was applied), on_loan (expected but out,
// so not on the shelf), unexpected (found here, belongs elsewhere), or,
// once applied, missing (flagged as missing when it was applied).
func lineState(l StockTakeLine, applied bool) string {
	switch {
	case !l.Expected:
		return "unexpected"
	case l.Found:
		return "found"
	case l.ExpectedQty == 0 && l.OnLoan > 0:
		return "on_loan"
	case applied && l.Outcome == "missing":
		return "missing"
	}
	return "pending"
}

// refreshOnLoan brings the loan figures of equipment lines not found yet up
// to date, so something borrowed after the stock-take started counts as on
// loan rather than missing. items holds the lines' items by id.
func refreshOnLoan(db *gorm.DB, lines []StockTakeLine, items map[uint]Item) {
	var ids []uint
	for _, l := range lines {
		if it, ok := items[l.ItemID]; ok && l.Expected && !l.Found && it.Kind != ItemKindConsumable {
			ids = append(ids, l.ItemID)
		}
	}
	if len(ids) == 0 {
		return
	}
	out := onLoan(db, ids)
	for i := range lines {
		l := &lines[i]
		it, ok := items[l.ItemID]
		if !ok || !l.Expected || l.Found || it.Kind == ItemKindConsumable {
			continue
		}
		fresh := newStockTakeLine(l.StockTakeID, it, out[l.ItemID])
		l.OnLoan, l.ExpectedQty = fresh.OnLoan, fresh.ExpectedQty
	}
}

// stockChangesSince is the total change to an item's stock from takes,
// restocks, write-offs and merges after since. Counts ("counted") are left
// out: they set the level rather than move it.
func stockChangesSince(tx *gorm.DB, itemID uint, since time.Time) (int, error) {
	var total int
	err := tx.Model(&ItemEvent{}).Select("COALESCE(SUM(quantity_delta), 0)").
		Where("item_id = ? AND created_at > ? AND kind IN ?", itemID, since,
			[]string{EventTaken, EventRestocked, EventWrittenOff, EventMerged}).Scan(&total).Error
	return total, err
}

// moveStockTakeLines moves an item's lines in open stock-takes to another
// item, for merges; where into already has a line in that stock-take, from's
// line is dropped. Finished stock-takes keep their lines as they were.
func moveStockTakeLines(tx *gorm.DB, from, into uint) error {
	s := tx.Session(&gorm.Session{NewDB: true})
	var lines []StockTakeLine
	open := s.Model(&StockTake{}).Select("id").Where("status = ?", StockTakeOpen)
	if err := s.Where("item_id = ? AND stock_take_id IN (?)", from, open).Find(&lines).Error; err != nil {
		return err
	}
	for _, l := range lines {
		var n int64
		if err := s.Model(&StockTakeLine{}).Where("stock_take_id = ? AND item_id = ?", l.StockTakeID, into).Count(&n).Error; err != nil {
			return err
		}
		var err error
		if n > 0 {
			err = s.Delete(&StockTakeLine{}, "id = ?", l.ID).Error
		} else {
			err = s.Model(&StockTakeLine{}).Where("id = ?", l.ID).Update("item_id", into).Error
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type stockTakeLineView struct {
	StockTakeLine
	State        string  `json:"state"`
	Name         string  `json:"name"`
	AssetTag     *string `json:"asset_tag"`
	Kind         string  `json:"kind"`
	Unit         string  `json:"unit"`
	StockLevel   int     `json:"stock_level"`
	LocationPath string  `json:"location_path"` // where the catalogue says it lives
}

func stockTakeLineViews(db *gorm.DB, take StockTake, lines []StockTakeLine) []stockTakeLineView {
	ids := make([]uint, len(lines))
	for i, l := range lines {
		ids[i] = l.ItemID
	}
	var items []Item
	db.Unscoped().Where("id IN ?", ids).Find(&items)
	byID := map[uint]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if take.Status == StockTakeOpen {
		lines = slices.Clone(lines)
		refreshOnLoan(db, lines, byID)
	}
	paths, _ := locationPaths(db)
	out := make([]stockTakeLineView, 0, len(lines))
	for _, l := range lines {
		it := byID[l.ItemID]
		v := stockTakeLineView{StockTakeLine: l, State: lineState(l, take.Status == StockTakeApplied),
			Name: it.Name, AssetTag: it.AssetTag, Kind: it.Kind, Unit: it.Unit, StockLevel: it.StockLevel}
		if it.LocationID != nil {
			v.LocationPath = paths[*it.LocationID]
		}
		out = append(out, v)
	}
	return out
}

// loadOpenTake locks an open stock-take for a change.
func loadOpenTake(tx *gorm.DB, id uint) (StockTake, error) {
	var take StockTake
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&take, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return take, httpError{404, "That stock-take no longer exists.", nil}
		}
		return take, err
	}
	if take.Status != StockTakeOpen {
		return take, httpError{409, "This stock-take is already finished.", nil}
	}
	return take, nil
}

func registerStockTakeRoutes(api *gin.RouterGroup, db *gorm.DB, requireLogin gin.HandlerFunc) {
	st := api.Group("/stocktakes", limitBody(1<<20), requireLogin, requirePerm(PermManageInventory))

	st.GET("", func(c *gin.Context) {
		var takes []StockTake
		if err := db.Order("created_at DESC").Limit(200).Find(&takes).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the stock-takes."})
			return
		}
		type row struct {
			StockTake
			Lines int `json:"lines"`
			Done  int `json:"done"` // found or counted so far
		}
		ids := make([]uint, len(takes))
		for i, t := range takes {
			ids[i] = t.ID
		}
		var counts []struct {
			StockTakeID uint
			Lines, Done int
		}
		db.Model(&StockTakeLine{}).Select("stock_take_id, COUNT(*) AS lines, COUNT(*) FILTER (WHERE found) AS done").
			Where("stock_take_id IN ?", ids).Group("stock_take_id").Scan(&counts)
		byID := map[uint][2]int{}
		for _, ct := range counts {
			byID[ct.StockTakeID] = [2]int{ct.Lines, ct.Done}
		}
		out := make([]row, 0, len(takes))
		for _, t := range takes {
			n := byID[t.ID]
			out = append(out, row{t, n[0], n[1]})
		}
		c.JSON(200, out)
	})

	// The locations to choose from, by full path.
	st.GET("/locations", func(c *gin.Context) {
		var locs []Location
		if err := db.Find(&locs).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the locations."})
			return
		}
		paths, _ := locationPaths(db)
		type row struct {
			ID       uint   `json:"id"`
			ParentID *uint  `json:"parent_id"`
			Kind     string `json:"kind"`
			Path     string `json:"path"`
		}
		out := make([]row, 0, len(locs))
		for _, l := range locs {
			out = append(out, row{l.ID, l.ParentID, l.Kind, paths[l.ID]})
		}
		slices.SortFunc(out, func(a, b row) int { return strings.Compare(a.Path, b.Path) })
		c.JSON(200, out)
	})

	// Start one, or carry on with the one already open for that location.
	st.POST("", func(c *gin.Context) {
		var req struct {
			LocationID uint `json:"location_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.LocationID == 0 {
			c.JSON(400, gin.H{"error": "Choose a location to count."})
			return
		}
		me := currentUser(c)
		var take StockTake
		resumed := false
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", stockTakeLockKey).Error; err != nil {
				return err
			}
			var loc Location
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&loc, "id = ?", req.LocationID).Error; err != nil {
				return httpError{404, "That location no longer exists.", nil}
			}
			if tx.Where("location_id = ? AND status = ?", loc.ID, StockTakeOpen).First(&take).Error == nil {
				resumed = true
				return nil
			}
			locs, err := locationSubtree(tx, loc.ID)
			if err != nil {
				return err
			}
			// A stock-take of a place above or below this one is open: the
			// two would count the same items.
			var open []StockTake
			if err := tx.Where("status = ?", StockTakeOpen).Find(&open).Error; err != nil {
				return err
			}
			for _, o := range open {
				overlaps := slices.Contains(locs, o.LocationID)
				if !overlaps {
					above, err := locationSubtree(tx, o.LocationID)
					if err != nil {
						return err
					}
					overlaps = slices.Contains(above, loc.ID)
				}
				if overlaps {
					return httpError{409, fmt.Sprintf("A stock-take of %s is already in progress and covers some of the same places. Finish or cancel it first.", o.LocationName),
						gin.H{"open_id": o.ID}}
				}
			}
			path, err := locationPath(tx, loc.ID)
			if err != nil {
				return err
			}
			uid := me.ID
			take = StockTake{LocationID: loc.ID, LocationName: path, Status: StockTakeOpen, StartedByID: &uid, StartedBy: me.Name}
			if err := tx.Create(&take).Error; err != nil {
				return err
			}
			var items []Item
			if err := tx.Where("location_id IN ? AND status <> ?", locs, ItemRetired).Order("name").Find(&items).Error; err != nil {
				return err
			}
			if len(items) == 0 {
				return nil
			}
			ids := make([]uint, len(items))
			for i, it := range items {
				ids[i] = it.ID
			}
			out := onLoan(tx, ids)
			lines := make([]StockTakeLine, 0, len(items))
			for _, it := range items {
				lines = append(lines, newStockTakeLine(take.ID, it, out[it.ID]))
			}
			return tx.Create(&lines).Error
		})
		if err != nil {
			replyStockError(c, err, "start stock-take")
			return
		}
		c.JSON(200, gin.H{"id": take.ID, "resumed": resumed})
	})

	st.GET("/:id", func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var take StockTake
		if err := db.First(&take, "id = ?", id).Error; err != nil {
			c.JSON(404, gin.H{"error": "That stock-take no longer exists."})
			return
		}
		var lines []StockTakeLine
		db.Where("stock_take_id = ?", take.ID).Order("id").Find(&lines)
		c.JSON(200, gin.H{"stock_take": take, "lines": stockTakeLineViews(db, take, lines)})
	})

	// Record one item: scanned (tag), ticked (item_id), unticked
	// (found: false) or counted (count, consumables).
	st.POST("/:id/scan", func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Tag    string `json:"tag"`
			ItemID uint   `json:"item_id"`
			Found  *bool  `json:"found"`
			Count  *int   `json:"count"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "Scan a label or type its asset tag."})
			return
		}
		if req.Count != nil && (*req.Count < 0 || *req.Count > maxStockChange) {
			c.JSON(400, gin.H{"error": "Enter how many there are."})
			return
		}
		me := currentUser(c)
		var take StockTake
		var line StockTakeLine
		var item Item
		removed := false // the item has no line any more: the page drops it
		err := db.Transaction(func(tx *gorm.DB) error {
			var err error
			if take, err = loadOpenTake(tx, id); err != nil {
				return err
			}
			switch {
			case req.ItemID != 0:
				err = tx.First(&item, "id = ?", req.ItemID).Error
			case strings.TrimSpace(req.Tag) != "":
				err = tx.First(&item, "UPPER(asset_tag) = ?", strings.ToUpper(strings.TrimSpace(req.Tag))).Error
			default:
				return httpError{400, "Scan a label or type its asset tag.", nil}
			}
			if err != nil {
				return httpError{404, "No item has that asset tag.", nil}
			}
			found := req.Found == nil || *req.Found
			err = tx.Where("stock_take_id = ? AND item_id = ?", take.ID, item.ID).First(&line).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if !found {
					removed = true // unticking something never recorded, or already removed
					return nil
				}
				// Not on the list: it belongs elsewhere (or nowhere yet).
				line = StockTakeLine{StockTakeID: take.ID, ItemID: item.ID}
				if item.LocationID != nil {
					locs, err := locationSubtree(tx, take.LocationID)
					if err != nil {
						return err
					}
					for _, l := range locs {
						if l == *item.LocationID { // moved here since the start
							line = newStockTakeLine(take.ID, item, onLoan(tx, []uint{item.ID})[item.ID])
							break
						}
					}
				}
			} else if err != nil {
				return err
			}
			now := time.Now()
			line.Found = found
			if !found {
				line.CountedQty, line.CountedBy, line.CountedAt = nil, "", nil
				if !line.Expected && line.ID != 0 {
					removed = true
					return tx.Delete(&line).Error
				}
			} else {
				line.CountedBy, line.CountedAt = me.Name, &now
				if item.Kind == ItemKindConsumable && req.Count != nil {
					n := *req.Count
					line.CountedQty, line.StockAtCount = &n, item.StockLevel
				}
			}
			return tx.Save(&line).Error
		})
		if err != nil {
			replyStockError(c, err, "stock-take scan")
			return
		}
		resp := gin.H{"removed": removed, "item_id": item.ID}
		if line.ID != 0 && !removed {
			resp["line"] = stockTakeLineViews(db, take, []StockTakeLine{line})[0]
		}
		c.JSON(200, resp)
	})

	st.POST("/:id/cancel", func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			take, err := loadOpenTake(tx, id)
			if err != nil {
				return err
			}
			now := time.Now()
			return tx.Model(&take).Updates(map[string]interface{}{"status": StockTakeCancelled, "finished_at": now, "finished_by": me.Name}).Error
		})
		if err != nil {
			replyStockError(c, err, "cancel stock-take")
			return
		}
		c.JSON(200, gin.H{"message": "Stock-take cancelled"})
	})

	// Finish and apply. move_item_ids: unexpected items to move here;
	// missing_item_ids: equipment not found, to flag as missing.
	st.POST("/:id/apply", func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			MoveItemIDs    []uint `json:"move_item_ids"`
			MissingItemIDs []uint `json:"missing_item_ids"`
		}
		c.ShouldBindJSON(&req)
		me := currentUser(c)
		actor := actorFor(me)
		var take StockTake
		var alerts []Item
		err := db.Transaction(func(tx *gorm.DB) error {
			var err error
			if take, err = loadOpenTake(tx, id); err != nil {
				return err
			}
			move := map[uint]bool{}
			for _, i := range req.MoveItemIDs {
				move[i] = true
			}
			missing := map[uint]bool{}
			for _, i := range req.MissingItemIDs {
				missing[i] = true
			}
			var lines []StockTakeLine
			if err := tx.Where("stock_take_id = ?", take.ID).Order("id").Find(&lines).Error; err != nil {
				return err
			}
			// Lock every item up front, in id order, so two applies (or an
			// apply and a merge) can't deadlock on each other's rows.
			ids := make([]uint, len(lines))
			for i, l := range lines {
				ids[i] = l.ItemID
			}
			var items []Item
			if len(ids) > 0 {
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", ids).Order("id").Find(&items).Error; err != nil {
					return err
				}
			}
			byID := map[uint]Item{}
			for _, it := range items {
				byID[it.ID] = it
			}
			refreshOnLoan(tx, lines, byID)
			where := fmt.Sprintf("stock-take #%d of %s", take.ID, take.LocationName)
			now := time.Now()
			for i := range lines {
				l := &lines[i]
				item, ok := byID[l.ItemID]
				if !ok {
					continue // deleted since
				}
				state := lineState(*l, false)
				switch {
				case state == "unexpected":
					take.Unexpected++
				case state == "found":
					take.Found++
				case state == "pending" && item.Kind != ItemKindConsumable:
					take.Missing++
				}

				// Consumable counts set the level.
				if item.Kind == ItemKindConsumable && l.CountedQty != nil {
					counted := *l.CountedQty
					since := 0
					if l.CountedAt != nil {
						var err error
						if since, err = stockChangesSince(tx, item.ID, *l.CountedAt); err != nil {
							return err
						}
					}
					it, alert, err := changeStock(tx, item.ID, actor, EventCounted, func(cur Item) (int, string, error) {
						level := max(counted+since, 0)
						detail := fmt.Sprintf("%s counted %s in %s", me.Name, unitOf(counted, cur.Unit), where)
						if level != counted {
							detail += fmt.Sprintf(" (%s since then)", unitOf(level-counted, cur.Unit))
						}
						return level, detail, nil
					})
					if err != nil {
						return err
					}
					if alert {
						alerts = append(alerts, it)
					}
					l.Outcome = "counted"
					take.Counted++
				}

				switch {
				case state == "unexpected" && move[item.ID]:
					from := "nowhere"
					if item.LocationID != nil {
						if p, err := locationPath(tx, *item.LocationID); err == nil {
							from = p
						}
					}
					locID := take.LocationID
					if err := tx.Model(&Item{}).Where("id = ?", item.ID).Update("location_id", locID).Error; err != nil {
						return err
					}
					if err := logItemEvent(tx, item.ID, actor, EventMoved, fmt.Sprintf("Found in %s; moved here from %s", where, from), 0); err != nil {
						return err
					}
					l.Outcome = "moved"
				case state == "pending" && item.Kind != ItemKindConsumable && missing[item.ID] && l.OnLoan == 0:
					// (Equipment with a loan open is never flagged: whoever has
					// it may simply have the rest.)
					updates := map[string]interface{}{"missing_reported_at": now}
					if item.Issue == "" {
						updates["issue"] = "Not found in " + where
						updates["issue_reported_by"] = me.Name
					}
					if err := tx.Model(&Item{}).Where("id = ?", item.ID).Updates(updates).Error; err != nil {
						return err
					}
					if err := logItemEvent(tx, item.ID, actor, EventMissing, fmt.Sprintf("%s could not find it in %s", me.Name, where), 0); err != nil {
						return err
					}
					l.Outcome = "missing"
				case state == "found" && (item.MissingReportedAt != nil || strings.HasPrefix(item.Issue, stockTakeIssuePrefix)):
					// It was reported missing and has turned up.
					updates := map[string]interface{}{"missing_reported_at": nil}
					clearIssue := strings.HasPrefix(item.Issue, stockTakeIssuePrefix)
					if clearIssue {
						updates["issue"], updates["issue_reported_by"] = "", ""
					}
					if err := tx.Model(&Item{}).Where("id = ?", item.ID).Updates(updates).Error; err != nil {
						return err
					}
					if item.MissingReportedAt != nil {
						if err := logItemEvent(tx, item.ID, actor, EventFound, "Found in "+where, 0); err != nil {
							return err
						}
					}
					if clearIssue {
						if err := logItemEvent(tx, item.ID, actor, EventIssueCleared, "Found in "+where, 0); err != nil {
							return err
						}
					}
					if l.Outcome == "" {
						l.Outcome = "found"
					}
				}
				if err := tx.Model(&StockTakeLine{}).Where("id = ?", l.ID).Updates(map[string]interface{}{
					"outcome": l.Outcome, "on_loan": l.OnLoan, "expected_qty": l.ExpectedQty,
				}).Error; err != nil {
					return err
				}
			}
			return tx.Model(&take).Updates(map[string]interface{}{
				"status": StockTakeApplied, "finished_at": now, "finished_by": me.Name,
				"found": take.Found, "missing": take.Missing, "unexpected": take.Unexpected, "counted": take.Counted,
			}).Error
		})
		if err != nil {
			replyStockError(c, err, "apply stock-take")
			return
		}
		for _, it := range alerts {
			sendStockAlert(db, it)
		}
		c.JSON(200, gin.H{"message": "Stock-take applied", "found": take.Found, "missing": take.Missing, "unexpected": take.Unexpected, "counted": take.Counted})
	})
}
