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
	up, err := paperStore.add(ctx, me.ID, "test.pdf", testPDF(portraitPages(3)))
	if err != nil {
		t.Fatal(err)
	}
	job, err := pp.Submit(ctx, me, false, up, PaperSettings{Copies: 2, Sides: "two-sided-long-edge", NumberUp: 2})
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
	up2, err := paperStore.add(ctx, me.ID, "cancel.pdf", []byte(tinyPDF))
	if err != nil {
		t.Fatal(err)
	}
	job2, err := pp.Submit(ctx, me, false, up2, PaperSettings{})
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

// TestPaperEndToEndSettings sends one job per kind of setting through the
// real queue, for checking the raster the stand-in printer receives (its
// spool keeps each job as <id>-<name>.pwg). Each job's name says what to
// expect. Needs the same variables as above and PAPER_E2E_MATRIX=1.
func TestPaperEndToEndSettings(t *testing.T) {
	cups, printer, dsn := os.Getenv("PAPER_E2E_CUPS"), os.Getenv("PAPER_E2E_PRINTER"), os.Getenv("TEST_DATABASE_URL")
	if cups == "" || printer == "" || dsn == "" || os.Getenv("PAPER_E2E_MATRIX") == "" {
		t.Skip("PAPER_E2E_CUPS, PAPER_E2E_PRINTER, TEST_DATABASE_URL and PAPER_E2E_MATRIX not set")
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
	me := authUser{User: User{Name: "Tester"}}
	me.ID = 8

	cases := []struct {
		name     string
		doc      []byte
		settings PaperSettings
	}{
		{"m1-default-3p", testPDF(portraitPages(3)), PaperSettings{}},
		{"m2-2up-long-borders-5p", testPDF(portraitPages(5)), PaperSettings{NumberUp: 2, Sides: "two-sided-long-edge", Borders: true}},
		{"m3-4up-short-colour-high-9p", testPDF(portraitPages(9)), PaperSettings{NumberUp: 4, Sides: "two-sided-short-edge", Color: true, Quality: 5}},
		{"m4-odd-reverse-5p", testPDF(portraitPages(5)), PaperSettings{PageSet: "odd", Reverse: true}},
		{"m5-landscape-letter-2p", testPDF(portraitPages(2)), PaperSettings{Orientation: "landscape", Media: "na_letter_8.5x11in"}},
		{"m6-copies2-collated-3p", testPDF(portraitPages(3)), PaperSettings{Copies: 2, Collate: true}},
		{"m7-copies2-uncollated-duplex-3p", testPDF(portraitPages(3)), PaperSettings{Copies: 2, Collate: false, Sides: "two-sided-long-edge"}},
		{"m8-photo-4x6-glossy-borderless-fill", testJPEG(600, 400), PaperSettings{Media: "na_index-4x6_4x6in", MediaType: "photographic-glossy", Borderless: true, Scale: "fill", Color: true}},
		{"m9-scale50-draft-1p", testPDF(portraitPages(1)), PaperSettings{Scale: "custom", ScalePercent: 50, Quality: 3}},
		{"m10-range-6up-vertical-12p", testPDF(portraitPages(12)), PaperSettings{PageSet: "range", Pages: "2-7, 10", NumberUp: 6, Layout: "vertical"}},
	}
	var jobs []PaperJob
	for _, c := range cases {
		up, err := paperStore.add(ctx, me.ID, c.name, c.doc)
		if err != nil {
			t.Fatal(err)
		}
		job, err := pp.Submit(ctx, me, true, up, c.settings)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		t.Logf("%s: CUPS job %d, %d sheets planned, %s", c.name, job.CupsJobID, job.Planned, job.Summary)
		jobs = append(jobs, job)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for _, job := range jobs {
		for time.Now().Before(deadline) {
			pp.pollOnce(ctx)
			db.First(&job, job.ID)
			if job.State == PaperDone || job.State == PaperFailed {
				break
			}
			time.Sleep(time.Second)
		}
		if job.State != PaperDone {
			t.Errorf("%s ended %q (%s)", job.FileName, job.State, job.Detail)
		}
	}
}
