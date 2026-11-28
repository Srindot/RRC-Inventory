package main

import "testing"

// Only one file may be on its way to a printer at a time.
func TestBeginSendOnePerPrinter(t *testing.T) {
	m := &PrinterManager{byID: map[string]*printer{"p1": {}, "p2": {}}}
	if !m.BeginSend("p1") {
		t.Fatal("first send to p1 refused")
	}
	if m.BeginSend("p1") {
		t.Fatal("second send to p1 allowed while the first is running")
	}
	if !m.BeginSend("p2") {
		t.Fatal("a send to another printer was blocked")
	}
	m.EndSend("p1")
	if !m.BeginSend("p1") {
		t.Fatal("p1 still blocked after the first send ended")
	}
}
