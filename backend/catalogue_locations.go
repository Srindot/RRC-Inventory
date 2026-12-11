package main

// Locations: the lab › room › shelf › bin tree items are kept in. Staff with
// manage_inventory create, rename, move and delete them (delete only when
// nothing is in them); anyone can browse.

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// locationMoveLockKey (with 0) serialises moving locations.
const locationMoveLockKey = 7_311_041

// locationView is a location as the locations page lists it.
type locationView struct {
	Location
	Path      string `json:"path"`
	ItemCount int64  `json:"item_count"` // items kept directly here
}

// locationRef is one step of an item's location, for breadcrumbs.
type locationRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// locationChain is the path to a location from the top, lab first.
func locationChain(db *gorm.DB, id *uint) ([]locationRef, error) {
	out := []locationRef{}
	seen := map[uint]bool{}
	for next := id; next != nil && !seen[*next] && len(out) < maxLocationDepth; {
		seen[*next] = true
		var loc Location
		if err := db.First(&loc, "id = ?", *next).Error; err != nil {
			break
		}
		out = append([]locationRef{{loc.ID, loc.Name, loc.Kind}}, out...)
		next = loc.ParentID
	}
	return out, nil
}

// locationAndInside is the location and everything inside it, at any depth.
func locationAndInside(db *gorm.DB, id uint) ([]uint, error) {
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
	out := []uint{id}
	seen := map[uint]bool{id: true}
	for i := 0; i < len(out); i++ {
		for _, c := range children[out[i]] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// childKind is the usual kind of a location inside parent: rooms in labs,
// shelves in rooms, bins in shelves.
func childKind(parent *Location) string {
	if parent == nil {
		return LocationLab
	}
	switch parent.Kind {
	case LocationLab:
		return LocationRoom
	case LocationRoom:
		return LocationShelf
	default:
		return LocationBin
	}
}

type locationInput struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	ParentID int64  `json:"parent_id"` // 0: at the top
	Notes    string `json:"notes"`
}

// checkLocation validates in for the location with id self (0 when new)
// and returns its parent.
func checkLocation(db *gorm.DB, self uint, in *locationInput) (*Location, error) {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.Notes = strings.TrimSpace(in.Notes)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	if in.Name == "" || len([]rune(in.Name)) > 60 {
		return nil, inputError("Give the location a name of up to 60 characters.")
	}
	if strings.ContainsAny(in.Name, ">›") {
		return nil, inputError("A location name can't contain > or ›: they separate the parts of a path.")
	}
	if len([]rune(in.Notes)) > 300 {
		return nil, inputError("Notes can be at most 300 characters.")
	}
	var parent *Location
	if in.ParentID > 0 {
		var p Location
		if db.First(&p, "id = ?", in.ParentID).Error != nil {
			return nil, inputError("The location it goes in no longer exists.")
		}
		if self != 0 {
			inside, err := locationAndInside(db, self)
			if err != nil {
				return nil, err
			}
			if containsUint(inside, p.ID) {
				return nil, inputError("A location can't go inside itself or one of its own shelves.")
			}
		}
		parent = &p
	}
	if in.Kind == "" {
		in.Kind = childKind(parent)
	}
	if !containsString(locationKinds, in.Kind) {
		return nil, inputError("Kind must be lab, room, shelf or bin.")
	}
	q := db.Model(&Location{}).Where("LOWER(name) = LOWER(?) AND id <> ?", in.Name, self)
	if parent == nil {
		q = q.Where("parent_id IS NULL")
	} else {
		q = q.Where("parent_id = ?", parent.ID)
	}
	var clash int64
	q.Count(&clash)
	if clash > 0 {
		return nil, inputErrorf("There is already a %s there.", in.Name)
	}
	return parent, nil
}

// namesKnownLab is whether name is one of knownLabs, ignoring case.
func namesKnownLab(db *gorm.DB, name string) bool {
	for _, l := range knownLabs(db) {
		if strings.EqualFold(l, name) {
			return true
		}
	}
	return false
}

func containsUint(list []uint, v uint) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// splitLocationPath reads "Main Lab > Room 2 > Shelf B" (or with ›).
func splitLocationPath(path string) []string {
	path = strings.ReplaceAll(path, "›", ">")
	var parts []string
	for _, p := range strings.Split(path, ">") {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// ensureLocationPath finds the location at path, creating any missing
// steps (names match without regard to case). It returns the location's ID
// and the paths of the locations it created.
func ensureLocationPath(tx *gorm.DB, path string) (uint, []string, error) {
	parts := splitLocationPath(path)
	if len(parts) == 0 {
		return 0, nil, nil
	}
	if len(parts) > maxLocationDepth {
		return 0, nil, inputErrorf("A location path can have at most %d parts.", maxLocationDepth)
	}
	var parent *Location
	var created []string
	for i, name := range parts {
		var loc Location
		q := tx.Where("LOWER(name) = LOWER(?)", name)
		if parent == nil {
			q = q.Where("parent_id IS NULL")
		} else {
			q = q.Where("parent_id = ?", parent.ID)
		}
		if err := q.Order("id").First(&loc).Error; err != nil {
			in := locationInput{Name: name}
			if parent != nil {
				in.ParentID = int64(parent.ID)
			} else if !namesKnownLab(tx, name) {
				// A new top-level place from a spreadsheet is a room
				// unless it names a lab: labs feed Who's In and the lab
				// lists, so only the "Add a lab" button makes new ones.
				in.Kind = LocationRoom
			}
			if _, err := checkLocation(tx, 0, &in); err != nil {
				return 0, nil, err
			}
			loc = Location{Name: in.Name, Kind: in.Kind}
			if parent != nil {
				pid := parent.ID
				loc.ParentID = &pid
			}
			if err := tx.Create(&loc).Error; err != nil {
				return 0, nil, err
			}
			created = append(created, strings.Join(parts[:i+1], locationSeparator))
		}
		l := loc
		parent = &l
	}
	return parent.ID, created, nil
}

func registerLocationRoutes(cat, manage *gin.RouterGroup, db *gorm.DB) {
	cat.GET("/locations", func(c *gin.Context) {
		var all []Location
		if err := db.Order("name").Find(&all).Error; err != nil {
			c.JSON(500, gin.H{"error": "Could not load the locations. Please try again."})
			return
		}
		paths, _ := locationPaths(db)
		type count struct {
			LocationID uint
			N          int64
		}
		var counts []count
		db.Model(&Item{}).Select("location_id, COUNT(*) AS n").Where("location_id IS NOT NULL").Group("location_id").Scan(&counts)
		byID := map[uint]int64{}
		for _, ct := range counts {
			byID[ct.LocationID] = ct.N
		}
		out := make([]locationView, 0, len(all))
		for _, l := range all {
			out = append(out, locationView{Location: l, Path: paths[l.ID], ItemCount: byID[l.ID]})
		}
		c.JSON(200, out)
	})

	manage.POST("/locations", func(c *gin.Context) {
		var in locationInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		var loc Location
		err := db.Transaction(func(tx *gorm.DB) error {
			parent, err := checkLocation(tx, 0, &in)
			if err != nil {
				return err
			}
			loc = Location{Name: in.Name, Kind: in.Kind, Notes: in.Notes}
			if parent != nil {
				pid := parent.ID
				loc.ParentID = &pid
			}
			return tx.Create(&loc).Error
		})
		if catalogueError(c, "create location", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Added " + loc.Name, "location": loc})
	})

	// Rename, re-kind or move a location (with everything in it).
	manage.PUT("/locations/:id", func(c *gin.Context) {
		var in locationInput
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		id, ok := paramID(c, "id")
		if !ok {
			c.JSON(404, gin.H{"error": "Location not found."})
			return
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			// Moves take turns, so two moves at once (A into B, B into A)
			// can't each pass the loop check and make a cycle together.
			if err := tx.Exec("SELECT pg_advisory_xact_lock(?::int, 0)", locationMoveLockKey).Error; err != nil {
				return err
			}
			var loc Location
			if err := tx.First(&loc, "id = ?", id).Error; err != nil {
				return err
			}
			parent, err := checkLocation(tx, loc.ID, &in)
			if err != nil {
				return err
			}
			var parentID *uint
			if parent != nil {
				pid := parent.ID
				parentID = &pid
			}
			return tx.Model(&Location{}).Where("id = ?", loc.ID).Updates(map[string]interface{}{
				"name": in.Name, "kind": in.Kind, "notes": in.Notes, "parent_id": parentID,
			}).Error
		})
		if catalogueError(c, "edit location", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	// Delete a location, only once nothing is kept in it.
	manage.DELETE("/locations/:id", func(c *gin.Context) {
		id, ok := paramID(c, "id")
		if !ok {
			c.JSON(404, gin.H{"error": "Location not found."})
			return
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			var loc Location
			if err := tx.First(&loc, "id = ?", id).Error; err != nil {
				return err
			}
			var children, items int64
			tx.Model(&Location{}).Where("parent_id = ?", loc.ID).Count(&children)
			tx.Model(&Item{}).Where("location_id = ?", loc.ID).Count(&items)
			if children > 0 || items > 0 {
				return inputError(fmt.Sprintf("%s still holds %s and %s. Move them out first.",
					loc.Name, plural(items, "item"), plural(children, "location")))
			}
			inside, err := locationAndInside(tx, loc.ID)
			if err != nil {
				return err
			}
			// A stock-take in progress would put its items back here when
			// it is applied. stocktake.go owns the table; read it directly.
			var counting int64
			if err := tx.Table("stock_takes").Where("location_id IN ? AND status = ? AND deleted_at IS NULL", inside, "open").Count(&counting).Error; err != nil {
				return err
			}
			if counting > 0 {
				return inputErrorf("A stock-take of %s is still open. Finish or cancel it first.", loc.Name)
			}
			return tx.Delete(&loc).Error
		})
		if catalogueError(c, "delete location", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Location deleted"})
	})
}
