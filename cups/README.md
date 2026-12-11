# Paper printer queue

CUPS in front of the paper printer (`PAPER_PRINTER` in `.env`). The printer
cannot read a PDF, so CUPS converts PDFs and photos with the printer's own
driverless IPP Everywhere support. No Brother driver is involved. On start the
container creates the `paper` queue by asking the printer what it supports. It
retries every 30 s until the printer answers, so a printer that is off when the
site starts gets its queue once it is switched on.

Check it with `./logs.sh cups` ("queue paper ready for ...").

## Testing without the printer

`ippeveprinter` from `cups-ipp-utils` stands in for the printer. It needs
DNS-SD (avahi and dbus) and an IPv6-enabled network. The end-to-end test is
`TestPaperEndToEnd` in `backend/paper_e2e_test.go`, run with
`PAPER_E2E_CUPS`, `PAPER_E2E_PRINTER` and `TEST_DATABASE_URL` set.

`TestPaperEndToEndSettings` (also needs `PAPER_E2E_MATRIX=1`) prints ten
setting combinations to the stand-in. Start `ippeveprinter` with `-a` and an
attributes file copied from the real printer's Get-Printer-Attributes answer,
so it offers the same sizes, types and qualities; check the results by
decoding the raster files in its spool directory. Findings: CUPS needs the
`media` keyword to pick the paper size and `PageSize=<size>.Borderless` for
borderless, and it ignores `scaling`, which is why the backend lays out the
pages itself.
