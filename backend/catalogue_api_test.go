package main

import (
	"fmt"
	"testing"
)

func TestNormaliseAssetTag(t *testing.T) {
	good := map[string]string{"rrc-142": "RRC-0142", "RRC0142": "RRC-0142", " RRC-12345 ": "RRC-12345", "mech-17": "MECH-17"}
	for in, want := range good {
		if got, err := normaliseAssetTag(in); err != nil || got != want {
			t.Errorf("normaliseAssetTag(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "RRC-0", "RRC-abc", "has space", "../x", "RRC-", "a\"b", "x" + string(make([]byte, 40))} {
		if got, err := normaliseAssetTag(in); err == nil {
			t.Errorf("normaliseAssetTag(%q) = %q, want an error", in, got)
		}
	}
}

func TestParseRupees(t *testing.T) {
	good := map[string]int64{"1200": 120000, "₹1,23,456.50": 12345650, "Rs. 99.5": 9950, "0.05": 5, "INR 10": 1000}
	for in, want := range good {
		if got, err := parseRupees(in); err != nil || got != want {
			t.Errorf("parseRupees(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"abc", "1.234", "-5", "1.", "12e3"} {
		if _, err := parseRupees(in); err == nil {
			t.Errorf("parseRupees(%q) accepted", in)
		}
	}
	if got := costText(12345650); got != "₹1,23,456.50" {
		t.Errorf("rupees: %s", got)
	}
}

func TestGuessMappingAndCells(t *testing.T) {
	got := guessMapping([]string{"Tag", "Item Name", "Serial No.", "Cost", "Where", "Item", "Random"})
	want := []string{"asset_tag", "name", "serial_number", "purchase_cost", "location", "", ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("guessMapping: got %v, want %v", got, want)
	}
	if got := importCell("  '=SUM(A1)  "); got != "=SUM(A1)" {
		t.Errorf("importCell undoes the export's quote: %q", got)
	}
	if got := importCell("'quoted"); got != "'quoted" {
		t.Errorf("importCell keeps other quotes: %q", got)
	}
	if got := fmt.Sprint(splitLocationPath(" Main Lab >Room  2 › Shelf B > ")); got != "[Main Lab Room 2 Shelf B]" {
		t.Errorf("splitLocationPath: %s", got)
	}
	if got := displayName("..\\..\\evil\x00\".pdf"); got != "evil.pdf" {
		t.Errorf("displayName: %q", got)
	}
}
