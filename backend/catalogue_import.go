package main

// CSV import and export of the catalogue (manage_inventory).
//
// Import is two steps through the same route: without apply it is a dry
// run that reports, row by row, what would be created, updated or refused;
// with apply it does exactly that in one transaction. Both run the same
// code, the dry run simply rolls back at the end, so what the preview shows
// (asset tags included) is what applying does.
//
// A row finds its item by asset tag first, then by name (case, spaces and
// punctuation ignored, like everywhere else); otherwise it is a new item.
// Empty cells leave a field as it is. Locations are given as a path,
// "Main Lab > Room 2 > Shelf B", and created when missing.

import (
	"bytes"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	maxImportBytes = 2 * 1024 * 1024
	maxImportRows  = 2000
)

// importField is a column the import understands.
type importField struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	aliases []string // header spellings that map to it, compared with itemKey
}

var importFields = []importField{
	{"asset_tag", "Asset tag", []string{"assettag", "tag", "asset", "assetno", "assetnumber", "label"}},
	{"name", "Name", []string{"name", "item", "itemname", "description", "equipment"}},
	{"kind", "Kind", []string{"kind", "type", "itemtype"}},
	{"category", "Category", []string{"category", "group", "class"}},
	{"location", "Location", []string{"location", "locationpath", "place", "where", "storedat", "shelf"}},
	{"status", "Status", []string{"status", "condition", "state"}},
	{"serial_number", "Serial number", []string{"serialnumber", "serial", "serialno", "sn", "sno"}},
	{"manufacturer", "Manufacturer", []string{"manufacturer", "make", "brand", "vendor", "maker"}},
	{"model_number", "Model number", []string{"modelnumber", "model", "modelno", "partnumber"}},
	{"purchase_cost", "Purchase cost (₹)", []string{"purchasecost", "cost", "price", "costrs", "costinr", "purchaseprice", "amount", "value"}},
	{"purchase_date", "Purchase date", []string{"purchasedate", "date", "purchased", "dateofpurchase", "boughton"}},
	{"funding_source", "Funding source", []string{"fundingsource", "funding", "grant", "fundedby", "budget", "project"}},
	{"unit", "Unit", []string{"unit", "units", "uom"}},
	{"stock_level", "Stock level", []string{"stocklevel", "stock", "instock", "onhand"}},
	{"reorder_level", "Reorder level", []string{"reorderlevel", "reorder", "reorderat", "minstock"}},
	{"total_quantity", "Total quantity", []string{"totalquantity", "quantity", "qty", "count", "total"}},
	{"home_lab", "Home lab", []string{"homelab", "lab"}},
	{"notes", "Notes", []string{"notes", "note", "remarks", "comments", "comment"}},
}

func importFieldKeys() map[string]bool {
	m := map[string]bool{}
	for _, f := range importFields {
		m[f.Key] = true
	}
	return m
}

// guessMapping maps each header to a field, or "" to ignore it. A field is
// used once, by the first header that matches it.
func guessMapping(headers []string) []string {
	out := make([]string, len(headers))
	used := map[string]bool{}
	for i, h := range headers {
		k := itemKey(h)
		for _, f := range importFields {
			if used[f.Key] {
				continue
			}
			if itemKey(f.Key) == k || itemKey(f.Label) == k || containsString(f.aliases, k) {
				out[i], used[f.Key] = f.Key, true
				break
			}
		}
	}
	return out
}

// importCell cleans a cell: trims it, and undoes the leading quote our own
// export puts before = + - @ (csv_safe.go), so an export imports back.
func importCell(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1 && s[0] == '\'' && strings.ContainsRune("=+-@", rune(s[1])) {
		s = s[1:]
	}
	return s
}

// parseRupees reads "₹1,23,456.50", "Rs. 1200" or "1200" as paise.
func parseRupees(s string) (int64, error) {
	t := strings.ToLower(s)
	for _, cut := range []string{"₹", "inr", "rs.", "rs", ",", " "} {
		t = strings.ReplaceAll(t, cut, "")
	}
	whole, frac, hasFrac := strings.Cut(t, ".")
	if whole == "" {
		whole = "0"
	}
	if !isDigits(whole) || (hasFrac && (!isDigits(frac) || len(frac) > 2 || frac == "")) || len(whole) > 11 {
		return 0, inputErrorf("%q is not an amount in rupees.", s)
	}
	w, _ := strconv.ParseInt(whole, 10, 64)
	var f int64
	if hasFrac {
		f, _ = strconv.ParseInt(frac, 10, 64)
		if len(frac) == 1 {
			f *= 10
		}
	}
	return w*100 + f, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// parseImportDate accepts 2024-03-18, 18/03/2024 and 18-03-2024, and gives
// back YYYY-MM-DD.
func parseImportDate(s string) (string, error) {
	for _, layout := range []string{"2006-01-02", "02/01/2006", "2/1/2006", "02-01-2006", "2-1-2006", "2006/01/02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	return "", inputErrorf("%q is not a date. Use YYYY-MM-DD or DD/MM/YYYY.", s)
}

func parseCount(field, s string) (*int, error) {
	n, err := strconv.Atoi(strings.ReplaceAll(s, ",", ""))
	if err != nil || n < 0 {
		return nil, inputErrorf("%s must be a whole number of zero or more, not %q.", field, s)
	}
	return &n, nil
}

// importInput turns a row's mapped, non-empty cells into an item change.
// The location path comes back separately: creating it is a database step.
func importInput(cells map[string]string) (itemInput, string, error) {
	var in itemInput
	str := func(key string) *string {
		if v, ok := cells[key]; ok && v != "" {
			return &v
		}
		return nil
	}
	in.AssetTag, in.Name, in.Kind, in.Category = str("asset_tag"), str("name"), str("kind"), str("category")
	in.Status, in.SerialNumber, in.Manufacturer = str("status"), str("serial_number"), str("manufacturer")
	in.ModelNumber, in.FundingSource, in.Unit = str("model_number"), str("funding_source"), str("unit")
	in.HomeLab, in.Notes = str("home_lab"), str("notes")
	if v := str("purchase_cost"); v != nil {
		p, err := parseRupees(*v)
		if err != nil {
			return in, "", err
		}
		in.PurchaseCostPaise = &p
	}
	if v := str("purchase_date"); v != nil {
		d, err := parseImportDate(*v)
		if err != nil {
			return in, "", err
		}
		in.PurchaseDate = &d
	}
	for _, f := range []struct {
		key, label string
		dst        **int
	}{
		{"stock_level", "Stock level", &in.StockLevel},
		{"reorder_level", "Reorder level", &in.ReorderLevel},
		{"total_quantity", "Total quantity", &in.TotalQuantity},
	} {
		if v := str(f.key); v != nil {
			n, err := parseCount(f.label, *v)
			if err != nil {
				return in, "", err
			}
			*f.dst = n
		}
	}
	loc := ""
	if v := str("location"); v != nil {
		loc = *v
	}
	return in, loc, nil
}

// importRowResult is what happened (or would happen) to one row.
type importRowResult struct {
	Row          int      `json:"row"` // line in the file, header is line 1
	Action       string   `json:"action"`
	ItemID       uint     `json:"item_id,omitempty"`
	Tag          string   `json:"tag,omitempty"`
	Name         string   `json:"name,omitempty"`
	Changes      string   `json:"changes,omitempty"`
	Error        string   `json:"error,omitempty"`
	NewLocations []string `json:"new_locations,omitempty"`
	needsTag     bool     // created with a stand-in tag; runImport gives it a real one
	lowStock     bool     // just became low on stock: alert once the import is applied
}

const (
	importCreate    = "create"
	importUpdate    = "update"
	importUnchanged = "unchanged"
	importError     = "error"
)

// importRow applies one row inside tx. An inputError is the row's problem;
// any other error is the database's and stops the import.
func importRow(tx *gorm.DB, cells map[string]string, actor eventActor, touched map[uint]int, line int, standIn string) (importRowResult, error) {
	res := importRowResult{Row: line}
	in, locPath, err := importInput(cells)
	if err != nil {
		return res, err
	}
	if locPath != "" {
		id, created, err := ensureLocationPath(tx, locPath)
		if err != nil {
			return res, err
		}
		lid := int64(id)
		in.LocationID = &lid
		res.NewLocations = created
	}

	// Which item is it?
	var item Item
	found := false
	if in.AssetTag != nil {
		tag, err := normaliseAssetTag(*in.AssetTag)
		if err != nil {
			return res, inputError(err.Error())
		}
		in.AssetTag = &tag
		if item, err = findItemByTag(tx, tag); err == nil {
			found = true
			if tagOf(item) != tag {
				in.AssetTag = nil // an old tag of the item: keep the one it has
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return res, err
		}
	}
	if !found && in.Name != nil {
		key := itemKey(*in.Name)
		found = key != "" && tx.Where("name_key = ?", key).First(&item).Error == nil
		if !found {
			var alias ItemAlias
			if key != "" && tx.Where("name_key = ?", key).First(&alias).Error == nil {
				found = tx.First(&item, "id = ?", alias.ItemID).Error == nil
			}
		}
	}
	if found {
		if first, ok := touched[item.ID]; ok {
			return res, inputErrorf("This is the same item as row %d.", first)
		}
		// A name merged into this item (an old spreadsheet) finds it but
		// doesn't rename it back, which would also drop the alias.
		if in.Name != nil && itemKey(*in.Name) != item.NameKey {
			var alias ItemAlias
			if tx.Where("name_key = ? AND item_id = ?", itemKey(*in.Name), item.ID).Limit(1).Find(&alias).Error == nil && alias.ID != 0 {
				in.Name = nil
			}
		}
		touched[item.ID] = line
		res.ItemID, res.Tag, res.Name = item.ID, tagOf(item), item.Name
		before, after := item, item
		if err := applyItemInput(tx, &after, in, false); err != nil {
			return res, err
		}
		changes := catalogueChanges(before, after)
		if !sameLocation(before.LocationID, after.LocationID) {
			changes = joinChanges(changes, "location: "+locationName(tx, before.LocationID)+" → "+locationName(tx, after.LocationID))
		}
		if before.Status != after.Status {
			changes = joinChanges(changes, "status: "+statusWords(before.Status)+" → "+statusWords(after.Status))
		}
		if changes == "" {
			res.Action = importUnchanged
			return res, nil
		}
		res.Action, res.Changes, res.Tag, res.Name = importUpdate, changes, tagOf(after), after.Name
		if err := saveItemChange(tx, before, after, actor); err != nil {
			return res, err
		}
		res.lowStock, err = reorderAlert(tx, before, after)
		return res, err
	}

	if in.Name == nil {
		return res, inputError("Give the item a name: no item has this asset tag yet.")
	}
	if err := applyItemInput(tx, &item, in, true); err != nil {
		return res, err
	}
	if item.AssetTag == nil {
		// A stand-in until runImport hands out the real tags all at once,
		// so the tag lock isn't held while rows are worked through.
		stand := fmt.Sprintf("%s%d", standIn, line)
		item.AssetTag = &stand
		res.needsTag = true
	}
	if err := tx.Create(&item).Error; err != nil {
		return res, err
	}
	touched[item.ID] = line
	res.Action, res.ItemID, res.Tag, res.Name = importCreate, item.ID, tagOf(item), item.Name
	detail := "Imported from a CSV file"
	if item.LocationID != nil {
		detail += " at " + locationName(tx, item.LocationID)
	}
	if err := logItemEvent(tx, item.ID, actor, EventCreated, detail, item.StockLevel); err != nil {
		return res, err
	}
	if item.Kind == ItemKindConsumable {
		res.lowStock, err = updateStockAlert(tx, item)
	}
	return res, err
}

func joinChanges(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// readImportCSV reads the uploaded file: header row and data rows.
func readImportCSV(raw []byte) ([]string, [][]string, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")) // Excel's UTF-8 mark
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return nil, nil, inputError("That file has no header row. The first line should name the columns.")
	}
	var rows [][]string
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, inputErrorf("Could not read the file as CSV: %v. Save it from your spreadsheet as CSV (UTF-8) and try again.", err)
		}
		if len(rows) >= maxImportRows {
			return nil, nil, inputErrorf("That file has more than %d rows. Split it into smaller files.", maxImportRows)
		}
		rows = append(rows, rec)
	}
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	return header, rows, nil
}

// runImport processes every row in one transaction, each row in its own
// savepoint. It commits only when apply is set and nothing (or, with
// skipErrors, only bad rows) went wrong.
//
// New items are created with a stand-in tag and get their real tags at the
// end, in one go: an import that commits takes the tag lock only for that
// last step, and a dry run never takes it (its tags are a prediction, read
// from the highest tag in use). So a long import doesn't hold up everyone
// else adding items.
func runImport(db *gorm.DB, mapping []string, rows [][]string, actor eventActor, apply, skipErrors bool) ([]importRowResult, bool, error) {
	results := make([]importRowResult, 0, len(rows))
	errorCount := 0
	errRollback := errors.New("dry run")
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return nil, false, err
	}
	standIn := "~IMPORT-" + hex.EncodeToString(suffix) + "-"
	err := db.Transaction(func(tx *gorm.DB) error {
		touched := map[uint]int{}
		for i, rec := range rows {
			line := i + 2
			cells := map[string]string{}
			blank := true
			for col, key := range mapping {
				if key == "" || col >= len(rec) {
					continue
				}
				if v := importCell(rec[col]); v != "" {
					cells[key], blank = v, false
				}
			}
			if blank {
				continue
			}
			var res importRowResult
			err := tx.Transaction(func(rtx *gorm.DB) error {
				var err error
				res, err = importRow(rtx, cells, actor, touched, line, standIn)
				return err
			})
			var ie inputError
			switch {
			case errors.As(err, &ie):
				res.Action, res.Error = importError, string(ie)
				if res.Name == "" {
					res.Name = cells["name"]
				}
				if res.ItemID != 0 && touched[res.ItemID] == line {
					delete(touched, res.ItemID)
				}
				errorCount++
			case err != nil:
				return err
			}
			results = append(results, res)
		}
		commit := apply && (errorCount == 0 || skipErrors)
		if err := giveImportTags(tx, results, commit); err != nil {
			return err
		}
		if !commit {
			return errRollback
		}
		return nil
	})
	if errors.Is(err, errRollback) {
		return results, false, nil
	}
	return results, err == nil, err
}

// giveImportTags hands the rows created with a stand-in tag their real
// tags, in row order. With save it takes the tag lock and writes them;
// without, it only predicts them for the preview.
func giveImportTags(tx *gorm.DB, results []importRowResult, save bool) error {
	var waiting []int
	for i, r := range results {
		if r.needsTag && r.Action == importCreate {
			waiting = append(waiting, i)
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	if save {
		if err := lockAssetTags(tx); err != nil {
			return err
		}
	}
	highest, err := highestAssetTag(tx)
	if err != nil {
		return err
	}
	if highest+int64(len(waiting)) > maxAssetTagNumber {
		return errAssetTagsExhausted
	}
	for n, i := range waiting {
		tag := formatAssetTag(highest + 1 + int64(n))
		results[i].Tag = tag
		if save {
			if err := tx.Model(&Item{}).Where("id = ?", results[i].ItemID).Update("asset_tag", tag).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

var importHeader = func() []string {
	h := make([]string, len(importFields))
	for i, f := range importFields {
		h[i] = f.Key
	}
	return h
}()

// exportRow is an item as a CSV row, in importHeader's order.
func exportRow(it Item, path string) []string {
	cost := ""
	if it.PurchaseCostPaise != 0 {
		cost = fmt.Sprintf("%d.%02d", it.PurchaseCostPaise/100, it.PurchaseCostPaise%100)
	}
	tag := ""
	if it.AssetTag != nil {
		tag = *it.AssetTag
	}
	return []string{
		tag, it.Name, it.Kind, it.Category, strings.ReplaceAll(path, locationSeparator, " > "), it.Status,
		it.SerialNumber, it.Manufacturer, it.ModelNumber, cost, dateOf(it.PurchaseDate), it.FundingSource,
		it.Unit, strconv.Itoa(it.StockLevel), strconv.Itoa(it.ReorderLevel), strconv.Itoa(it.TotalQuantity),
		it.HomeLab, it.Notes,
	}
}

func registerImportRoutes(manage *gin.RouterGroup, db *gorm.DB) {
	// The whole catalogue as CSV, in the columns the import reads.
	manage.GET("/export.csv", func(c *gin.Context) {
		var items []Item
		if err := db.Order("asset_tag, name").Find(&items).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not export the catalogue. Please try again."})
			return
		}
		paths, _ := locationPaths(db)
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="catalogue-%s.csv"`, time.Now().Format("2006-01-02")))
		w := newSafeCSVWriter(c.Writer)
		w.Write(importHeader)
		for _, it := range items {
			path := ""
			if it.LocationID != nil {
				path = paths[*it.LocationID]
			}
			w.Write(exportRow(it, path))
		}
		w.Flush()
	})

	// A file to fill in: the columns and two example rows.
	manage.GET("/import/template.csv", func(c *gin.Context) {
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", `attachment; filename="catalogue-template.csv"`)
		w := newSafeCSVWriter(c.Writer)
		w.Write(importHeader)
		w.Write([]string{"", "RealSense D435i", "equipment", "Cameras", "Main Lab > Room 2 > Shelf B", "working",
			"F1234567", "Intel", "D435i", "32000.00", "2024-03-18", "SERB grant", "", "", "", "2", "Main Lab", "Comes with a USB-C cable"})
		w.Write([]string{"", "M3 bolts, 10 mm", "consumable", "Fasteners", "Mech Lab > Cabinet 1 > Bin 4", "working",
			"", "", "", "", "", "", "pcs", "200", "50", "", "Mech Lab", ""})
		w.Flush()
	})

	// Dry run (default) or apply (apply=true). Multipart: file, and
	// optionally mapping (a JSON list naming each column's field, "" to
	// ignore it; guessed from the headers when left out) and skip_errors.
	manage.POST("/import", func(c *gin.Context) {
		fh, err := c.FormFile("file")
		if err != nil {
			if bodyTooLarge(err) {
				c.JSON(413, gin.H{"error": "That file is too large. Import files can be up to 2MB."})
				return
			}
			c.JSON(400, gin.H{"error": "Choose a CSV file to import."})
			return
		}
		if fh.Size > maxImportBytes {
			c.JSON(413, gin.H{"error": "That file is too large. Import files can be up to 2MB."})
			return
		}
		f, err := fh.Open()
		if err != nil {
			c.JSON(400, gin.H{"error": "Could not read the file. Please try again."})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxImportBytes+1))
		f.Close()
		if err != nil || len(raw) > maxImportBytes {
			c.JSON(400, gin.H{"error": "Could not read the file. Please try again."})
			return
		}
		headers, rows, err := readImportCSV(raw)
		if catalogueError(c, "read import", err) {
			return
		}
		mapping := guessMapping(headers)
		if m := c.PostForm("mapping"); m != "" {
			var given []string
			if json.Unmarshal([]byte(m), &given) != nil || len(given) != len(headers) {
				c.JSON(400, gin.H{"error": "The column mapping doesn't match the file. Choose the file again."})
				return
			}
			known, seen := importFieldKeys(), map[string]bool{}
			for _, k := range given {
				if k == "" {
					continue
				}
				if !known[k] || seen[k] {
					c.JSON(400, gin.H{"error": "Each field can be picked for one column only."})
					return
				}
				seen[k] = true
			}
			mapping = given
		}
		if !containsString(mapping, "name") && !containsString(mapping, "asset_tag") {
			c.JSON(200, gin.H{"headers": headers, "mapping": mapping, "fields": importFields, "rows": []importRowResult{},
				"summary": gin.H{}, "applied": false, "sample": sampleRows(rows),
				"error": "Pick which column holds the item name or the asset tag."})
			return
		}
		apply, skip := c.PostForm("apply") == "true", c.PostForm("skip_errors") == "true"
		me := currentUser(c)
		results, applied, err := runImport(db, mapping, rows, actorFor(me), apply, skip)
		if catalogueError(c, "import", err) {
			return
		}
		if applied {
			for _, r := range results {
				var it Item
				if r.lowStock && r.Action != importError && db.First(&it, "id = ?", r.ItemID).Error == nil {
					sendStockAlert(db, it)
				}
			}
		}
		summary := map[string]int{importCreate: 0, importUpdate: 0, importUnchanged: 0, importError: 0}
		for _, r := range results {
			summary[r.Action]++
		}
		body := gin.H{"headers": headers, "mapping": mapping, "fields": importFields, "rows": results,
			"summary": summary, "applied": applied, "sample": sampleRows(rows)}
		if apply && !applied {
			body["error"] = fmt.Sprintf("Nothing was imported: %d rows have errors. Fix them, or choose to skip them.", summary[importError])
			if summary[importError] == 1 {
				body["error"] = "Nothing was imported: 1 row has an error. Fix it, or choose to skip it."
			}
			c.JSON(409, body)
			return
		}
		c.JSON(200, body)
	})
}

// sampleRows is the first few rows, for the mapping preview.
func sampleRows(rows [][]string) [][]string {
	if len(rows) > 5 {
		rows = rows[:5]
	}
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = make([]string, len(r))
		for j, cell := range r {
			out[i][j] = strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, cell)
		}
	}
	return out
}
