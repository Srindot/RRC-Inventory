package main

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// An unsalted hash wrapped in bcrypt still accepts the old password, asks to
// be upgraded, and no longer contains the unsalted value.
func TestWrappedLegacyHashStillLogsIn(t *testing.T) {
	old := legacySHA256("hunter22")
	inner, err := bcrypt.GenerateFromPassword([]byte(old), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	stored := wrappedLegacyPrefix + string(inner)
	if strings.Contains(stored, old) {
		t.Fatal("wrapped hash still holds the unsalted value")
	}
	if ok, upgrade := verifyPassword(stored, "hunter22"); !ok || !upgrade {
		t.Fatalf("right password: ok=%v upgrade=%v, want true true", ok, upgrade)
	}
	if ok, _ := verifyPassword(stored, "wrong"); ok {
		t.Fatal("wrong password accepted")
	}
}
