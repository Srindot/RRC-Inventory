package main

import (
	"bytes"
	"testing"
)

func TestCSVSafeCell(t *testing.T) {
	cases := map[string]string{
		"":                        "",
		"plain":                   "plain",
		"=HYPERLINK(\"x\",\"y\")": "'=HYPERLINK(\"x\",\"y\")",
		"+cmd":                    "'+cmd",
		"-2+3":                    "'-2+3",
		"@SUM(A1)":                "'@SUM(A1)",
		"\tx":                     "'\tx",
		"\rx":                     "'\rx",
		"a=b":                     "a=b",
		"2026-11-27 10:00":        "2026-11-27 10:00",
	}
	for in, want := range cases {
		if got := csvSafeCell(in); got != want {
			t.Errorf("csvSafeCell(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSafeCSVWriterEscapesEveryCell(t *testing.T) {
	var buf bytes.Buffer
	w := newSafeCSVWriter(&buf)
	w.Write([]string{"Name", "=1+1", "ok"})
	w.Flush()
	if got, want := buf.String(), "Name,'=1+1,ok\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
