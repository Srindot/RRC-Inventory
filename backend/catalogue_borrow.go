package main

import (
	"net/http"

	"gorm.io/gorm"
)

// borrowVerdict is borrowCheck's answer.
//
//   - Block: why they can't have it ("" when they can). Shown as written.
//   - Code: the HTTP status to refuse with when Block is set.
//   - Warn: something to know first, e.g. it needs repair ("" for nothing).
type borrowVerdict struct {
	Block string
	Code  int
	Warn  string
}

// borrowCheck decides whether someone may have item on loan right now. It is
// the one place the borrowing rules about the item itself live, and every
// way an item reaches someone goes through it: POST /api/borrow, both steps
// of a hand-over (checked against the person receiving it) and approving a
// request (checked against the borrower). The item page and the borrow form
// show Block and Warn before anyone tries.
//
// me is the person who would hold it; loggedIn is false for a borrow made
// with a name and phone. Add new rules here, not in the handlers.
func borrowCheck(db *gorm.DB, item Item, me authUser, loggedIn bool) (borrowVerdict, error) {
	var v borrowVerdict
	if item.Kind == ItemKindConsumable {
		return borrowVerdict{Block: item.Name + " is a consumable: take it on the Consumables page instead of borrowing it.", Code: http.StatusBadRequest}, nil
	}
	switch item.Status {
	case ItemRetired:
		return borrowVerdict{Block: item.Name + " has been retired and can't be borrowed.", Code: http.StatusConflict}, nil
	case ItemOutOfService:
		return borrowVerdict{Block: item.Name + " is out of service and can't be borrowed until it is fixed.", Code: http.StatusConflict}, nil
	case ItemNeedsRepair:
		v.Warn = item.Name + " needs repair. Check it works for what you need before you take it."
	}
	// Training: the item's required training, unless they manage the
	// inventory or training (training.go decides). Someone without an
	// account can't show a training record, so never gets a gated item.
	reason, err := borrowTrainingCheck(db, me, loggedIn, item)
	if err != nil {
		return v, err
	}
	if reason == "" && !loggedIn && item.RequiresTrainingID != nil {
		reason = "You need training to borrow " + item.Name + ". Log in so we can check your training record."
	}
	if reason != "" {
		return borrowVerdict{Block: reason, Code: http.StatusForbidden}, nil
	}
	if item.Issue != "" && v.Warn == "" {
		v.Warn = "Reported problem: " + item.Issue
	}
	return v, nil
}
