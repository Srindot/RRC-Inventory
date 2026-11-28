package main

import (
	"encoding/csv"
	"io"
)

// safeCSVWriter is a csv.Writer that neutralises spreadsheet formulas.
// Exports carry text people typed (names, purposes, file names); a cell
// starting with = + - @ or a tab/CR is run as a formula by Excel, Sheets and
// LibreOffice when an admin opens the file. A leading quote makes it text.
type safeCSVWriter struct {
	*csv.Writer
}

func newSafeCSVWriter(w io.Writer) *safeCSVWriter {
	return &safeCSVWriter{csv.NewWriter(w)}
}

func (w *safeCSVWriter) Write(record []string) error {
	safe := make([]string, len(record))
	for i, cell := range record {
		safe[i] = csvSafeCell(cell)
	}
	return w.Writer.Write(safe)
}

func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}
