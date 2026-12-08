# The print queue in front of the paper printer (see backend/paper.go).
#
# The Brother DCP-T730DW cannot read a PDF; CUPS turns PDFs and photos into
# what the printer accepts using its driverless IPP Everywhere support, so no
# Brother driver is needed. Only the backend reaches this container - port 631
# is not published.
#
# Pinned like the other images; bump deliberately.
FROM ubuntu:24.04

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
       cups cups-filters cups-ipp-utils ghostscript poppler-utils \
    && rm -rf /var/lib/apt/lists/*

COPY cupsd.conf /etc/cups/cupsd.conf
COPY entrypoint.sh /usr/local/bin/cups-entrypoint.sh
RUN chmod 755 /usr/local/bin/cups-entrypoint.sh

EXPOSE 631
ENTRYPOINT ["cups-entrypoint.sh"]
