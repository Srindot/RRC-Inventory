package main

// End-to-end check of the paper printer against a real CUPS queue and a
// stand-in printer. Skipped unless PAPER_E2E_CUPS (the queue's http:// URL),
// PAPER_E2E_PRINTER (the printer's http:// IPP URL) and TEST_DATABASE_URL are
// set; see cups/README.md for the containers.

import (
	"context"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// A one-page PDF with a line of text.
const tinyPDF = "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
	"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
	"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n" +
	"4 0 obj<</Length 44>>stream\nBT /F1 24 Tf 72 700 Td (RRC test page) Tj ET\nendstream endobj\n" +
	"5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\n" +
	"trailer<</Root 1 0 R>>\n%%EOF\n"

func TestPaperEndToEnd(t *testing.T) {
	cups, printer, dsn := os.Getenv("PAPER_E2E_CUPS"), os.Getenv("PAPER_E2E_PRINTER"), os.Getenv("TEST_DATABASE_URL")
	if cups == "" || printer == "" || dsn == "" {
		t.Skip("PAPER_E2E_CUPS, PAPER_E2E_PRINTER and TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&PaperJob{}, &Notification{}); err != nil {
		t.Fatal(err)
	}
	pp := &PaperPrinter{cfg: PaperConfig{Name: "Test", CupsURL: cups, PrinterURL: printer}, db: db,
		client: (&PaperPrinter{}).defaultClient()}
	ctx := context.Background()

	st := pp.Status(ctx)
	t.Logf("status: %+v", st)
	if !st.Online || !st.QueueReady {
		t.Fatalf("printer or queue not ready: %+v", st)
	}

	me := authUser{User: User{Name: "Tester"}}
	me.ID = 7
	job, err := pp.Submit(ctx, me, false, PaperRequest{FileName: "test.pdf", Data: []byte(tinyPDF), Copies: 2,
		Sides: "two-sided-long-edge", Pages: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if job.CupsJobID == 0 {
		t.Fatal("no CUPS job id")
	}

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		pp.pollOnce(ctx)
		db.First(&job, job.ID)
		if job.State == PaperDone || job.State == PaperFailed {
			break
		}
		time.Sleep(time.Second)
	}
	if job.State != PaperDone {
		t.Fatalf("job ended %q (%s)", job.State, job.Detail)
	}
	t.Logf("printed: %+v", job)

	// A second job, cancelled straight away
	job2, err := pp.Submit(ctx, me, false, PaperRequest{FileName: "cancel.pdf", Data: []byte(tinyPDF)})
	if err != nil {
		t.Fatal(err)
	}
	if err := pp.Cancel(ctx, &job2, "Tester"); err != nil {
		t.Fatal(err)
	}
	if job2.State != PaperCancelled {
		t.Errorf("cancel left state %q", job2.State)
	}
}
