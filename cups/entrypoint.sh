#!/bin/sh
# Starts CUPS and sets up the "paper" queue for the printer in PAPER_PRINTER
# (Name|host, the same setting the backend reads).
#
# "-m everywhere" asks the printer what it supports, so it only works while the
# printer is reachable: until then this keeps retrying, and the site shows the
# printer as offline.
set -u

QUEUE=paper
SAVED_PPD=/var/cache/cups/$QUEUE-last.ppd
HOST=$(printf '%s' "${PAPER_PRINTER:-}" | cut -s -d'|' -f2 | tr -d ' ')
URI=${PAPER_PRINTER_URI:-}
if [ -z "$URI" ] && [ -n "$HOST" ]; then
    case "$HOST" in *:*) ;; *) HOST="$HOST:631" ;; esac
    URI="ipp://$HOST/ipp/print"
fi

# prefer_pwg sends PWG raster instead of Apple raster (URF) when the printer
# takes both. CUPS picks URF, but cups-filters writes its print-quality byte
# as 0, which a printer advertising PQ3-4-5 (the Brother DCP-T730DW) may take
# as invalid - the first test page came out blank. PWG raster is the IPP
# Everywhere format itself and defines 0 as "printer default".
# PAPER_RASTER=urf keeps CUPS's own choice.
prefer_pwg() {
    ppd=/etc/cups/ppd/$QUEUE.ppd
    [ "${PAPER_RASTER:-pwg}" = "pwg" ] || return 0
    grep -q '"image/urf image/urf' "$ppd" 2>/dev/null || return 0
    if ! ipptool -tv "$URI" /usr/share/cups/ipptool/get-printer-attributes.test 2>/dev/null \
         | grep -q "document-format-supported.*image/pwg-raster"; then
        echo "cups: printer does not take PWG raster; keeping URF"
        return 0
    fi
    # Also drop the JPEG pass-through: CUPS would hand photos to the
    # printer's own JPEG decoder untouched (it has a 16 MB limit and no
    # progressive or CMYK support), where every other document is drawn by
    # CUPS. With it gone, photos are rasterised like the rest.
    sed -e 's#^\*cupsFilter2: "image/urf image/urf \([0-9]*\) -"#*cupsFilter2: "image/pwg-raster image/pwg-raster \1 -"#' \
        -e '/^\*cupsFilter2: "image\/jpeg image\/jpeg/d' \
        "$ppd" > /tmp/$QUEUE-pwg.ppd \
        && lpadmin -p "$QUEUE" -P /tmp/$QUEUE-pwg.ppd \
        && echo "cups: queue $QUEUE sends PWG raster"
}

setup_queue() {
    # Wait for cupsd to answer
    until lpstat -r >/dev/null 2>&1; do sleep 1; done
    if [ -z "$URI" ]; then
        echo "cups: PAPER_PRINTER is not set; no queue created"
        return
    fi
    # cupsd answers lpstat a moment before it takes lpadmin ("Unable to
    # connect to server: Bad file descriptor"), so retry quickly at first and
    # slow down only once the printer itself is the problem.
    attempt=0
    while :; do
        attempt=$((attempt + 1))
        if lpadmin -p "$QUEUE" -E -v "$URI" -m everywhere \
               -o printer-error-policy=abort-job \
               -o media-default=iso_a4_210x297mm \
               -o print-color-mode-default=monochrome 2>/tmp/lpadmin.err; then
            prefer_pwg
            cupsenable "$QUEUE" && cupsaccept "$QUEUE"
            # Kept on the cache volume for a boot when the printer is asleep
            cp "/etc/cups/ppd/$QUEUE.ppd" "$SAVED_PPD" 2>/dev/null
            echo "cups: queue $QUEUE ready for $URI"
            return
        fi
        # A failed "-m everywhere" can leave a half-made queue behind that
        # would send PDFs to the printer unconverted; never keep it.
        lpadmin -x "$QUEUE" 2>/dev/null
        # Printer asleep or away, but it has been set up before: rebuild the
        # queue from the saved description so documents can wait in it.
        if [ "$attempt" -ge 3 ] && [ -s "$SAVED_PPD" ] && lpadmin -p "$QUEUE" -E -v "$URI" -P "$SAVED_PPD" \
               -o printer-error-policy=abort-job 2>/dev/null; then
            cupsenable "$QUEUE" && cupsaccept "$QUEUE"
            echo "cups: printer at $URI not answering; queue $QUEUE restored from the last setup"
            return
        fi
        wait=30
        [ "$attempt" -lt 10 ] && wait=3
        echo "cups: printer at $URI not ready ($(tr '\n' ' ' </tmp/lpadmin.err)); retrying in $wait s"
        sleep "$wait"
    done
}

setup_queue &
exec cupsd -f
