package main

import (
	"slices"
	"testing"
)

func TestItemChanges(t *testing.T) {
	before := Item{Name: "Drill", TotalQuantity: 1, Notes: "old"}
	after := before
	if got := itemChanges(before, after); got != "" {
		t.Errorf("no change: got %q", got)
	}
	after.Name, after.TotalQuantity, after.Tracked, after.Notes = "Cordless drill", 2, true, "new"
	want := "name: Drill → Cordless drill; total quantity: 1 → 2; tracked: false → true; notes changed"
	if got := itemChanges(before, after); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFormatAssetTag(t *testing.T) {
	for n, want := range map[int64]string{1: "RRC-0001", 142: "RRC-0142", 12345: "RRC-12345"} {
		if got := formatAssetTag(n); got != want {
			t.Errorf("formatAssetTag(%d) = %s, want %s", n, got, want)
		}
	}
}

// The lab-management permissions exist, staff ones can't be picked at
// sign-up, and students get only the self-service ones.
func TestLabManagementPerms(t *testing.T) {
	staff := []string{PermManageMaintenance, PermManageTraining, PermPostAnnouncements, PermViewReports}
	self := []string{PermRequestPurchases, PermSignPresence}
	// Profs approve purchases, and Prof stays a group people pick at sign-up.
	if slices.Contains(staffPerms, PermApprovePurchases) || slices.Contains(studentPerms, PermApprovePurchases) || !slices.Contains(labAdminPerms, PermApprovePurchases) {
		t.Error("approve_purchases: want Lab Admin and Prof, not students, and not a staff-only perm")
	}
	for _, g := range defaultGroups {
		if g.Name == "Prof" && !slices.Contains(g.Perms, PermApprovePurchases) {
			t.Error("the Prof group should approve purchases")
		}
	}
	for _, p := range append(slices.Clone(staff), PermApprovePurchases, PermRequestPurchases, PermSignPresence) {
		if !validPerm(p) {
			t.Errorf("%s is not in allPerms", p)
		}
		if !slices.ContainsFunc(permRollouts, func(r struct {
			Perm string
			To   []string
		}) bool {
			return r.Perm == p
		}) {
			t.Errorf("%s has no rollout to existing groups", p)
		}
	}
	for _, p := range staff {
		if !slices.Contains(staffPerms, p) || slices.Contains(studentPerms, p) || !slices.Contains(labAdminPerms, p) {
			t.Errorf("%s: want staff-only, held by Lab Admin", p)
		}
	}
	for _, p := range self {
		if !slices.Contains(studentPerms, p) || slices.Contains(staffPerms, p) {
			t.Errorf("%s: want every student to have it", p)
		}
	}
}
