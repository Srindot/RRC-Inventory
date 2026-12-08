package main

import (
	"gorm.io/gorm"
)

// borrowCheck decides whether someone may borrow item right now. It is the
// one place the borrowing rules about the item itself live: POST /api/borrow
// refuses when block is set, and the item page and the borrow form show
// block and warn before anyone tries.
//
//   - block: why they can't borrow it ("" when they can). Shown as written.
//   - warn: something to know first, e.g. it needs repair ("" for nothing).
//
// me is the logged-in borrower; loggedIn is false for a borrow made with a
// name and phone. Add new rules here (training: check item.RequiresTrainingID
// against me's training records), not in the handlers.
func borrowCheck(db *gorm.DB, item Item, me authUser, loggedIn bool) (block, warn string) {
	switch item.Status {
	case ItemRetired:
		return item.Name + " has been retired and can't be borrowed.", ""
	case ItemOutOfService:
		return item.Name + " is out of service and can't be borrowed until it is fixed.", ""
	case ItemNeedsRepair:
		warn = item.Name + " needs repair. Check it works for what you need before you take it."
	}
	if item.Issue != "" && warn == "" {
		warn = "Reported problem: " + item.Issue
	}
	return "", warn
}
