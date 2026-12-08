#!/bin/sh
# Starts CUPS and sets up the "paper" queue for the printer in PAPER_PRINTER
# (Name|host, the same setting the backend reads).
#
# "-m everywhere" asks the printer what it supports, so it only works while the
# printer is reachable: until then this keeps retrying, and the site shows the
# printer as offline.
set -u

QUEUE=paper
HOST=$(printf '%s' "${PAPER_PRINTER:-}" | cut -s -d'|' -f2 | tr -d ' ')
URI=${PAPER_PRINTER_URI:-}
if [ -z "$URI" ] && [ -n "$HOST" ]; then
    case "$HOST" in *:*) ;; *) HOST="$HOST:631" ;; esac
    URI="ipp://$HOST/ipp/print"
fi

setup_queue() {
    # Wait for cupsd to answer
    until lpstat -r >/dev/null 2>&1; do sleep 1; done
    if [ -z "$URI" ]; then
        echo "cups: PAPER_PRINTER is not set; no queue created"
        return
    fi
    while :; do
        if lpadmin -p "$QUEUE" -E -v "$URI" -m everywhere \
               -o printer-error-policy=abort-job \
               -o media-default=iso_a4_210x297mm \
               -o print-color-mode-default=monochrome 2>/tmp/lpadmin.err; then
            cupsenable "$QUEUE" && cupsaccept "$QUEUE"
            echo "cups: queue $QUEUE ready for $URI"
            return
        fi
        # A failed "-m everywhere" can leave a half-made queue behind that
        # would send PDFs to the printer unconverted; never keep it.
        lpadmin -x "$QUEUE" 2>/dev/null
        echo "cups: printer at $URI not ready ($(tr '\n' ' ' </tmp/lpadmin.err)); retrying in 30 s"
        sleep 30
    done
}

setup_queue &
exec cupsd -f
