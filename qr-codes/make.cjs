// Builds qr-sheet.html: an A4 sheet of QR codes for the site's main pages.
const QRCode = require('qrcode');
const fs = require('fs');
const base = process.argv[2] || 'http://10.1.69.243';
const pages = [
  ['Lab Equipment Site', '/', 'Everything in one place'],
  ['Borrow', '/?view=borrow', 'Take equipment from the lab'],
  ['Return', '/?view=return', 'Give equipment back'],
  ['Inventory', '/items', "See what's in the lab"],
  ['3D Printers', '/printers', 'See which printers are free'],
  ['Paper Printer', '/paper', 'Print documents in the lab'],
  ['MoCap Lab', '/mocap', 'Book a slot, see the calendar'],
  ['Mech Lab', '/mechlab', 'Book a robot'],
];
(async () => {
  let cards = '';
  for (const [title, path, sub] of pages) {
    const url = base + path;
    const svg = await QRCode.toString(url, { type: 'svg', errorCorrectionLevel: 'M', margin: 2, color: { dark: '#000000', light: '#ffffff' } });
    cards += `<div class="card"><div class="qr">${svg}</div><div class="t">${title}</div><div class="s">${sub}</div><div class="u">${url.replace(/^https?:\/\//, '')}</div></div>\n`;
  }
  const logo = fs.readFileSync('../frontend/static/rrc_logo_header_light.png').toString('base64');
  fs.writeFileSync('qr-sheet.html', `<!doctype html><html><head><meta charset="utf-8"><title>RRC QR Codes</title><style>
@page { size: A4; margin: 0; }
* { box-sizing: border-box; }
body { margin: 0; font-family: 'Helvetica Neue', Arial, sans-serif; color: #111; }
.sheet { width: 210mm; height: 297mm; padding: 10mm 12mm; display: flex; flex-direction: column; }
header { display: flex; align-items: center; gap: 4mm; margin-bottom: 5mm; }
header img { height: 14mm; }
header h1 { font-size: 15pt; margin: 0; }
header p { margin: 1mm 0 0; font-size: 9pt; color: #555; }
.grid { flex: 1; display: grid; grid-template-columns: 1fr 1fr; grid-template-rows: repeat(4, 1fr); gap: 4mm; }
.card { border: 0.3mm dashed #999; border-radius: 3mm; display: grid; grid-template-columns: 52mm 1fr; grid-template-rows: auto auto 1fr; column-gap: 4mm; padding: 4mm; align-items: start; }
.qr { grid-row: 1 / span 3; width: 52mm; height: 52mm; }
.qr svg { width: 100%; height: 100%; display: block; }
.t { font-size: 15pt; font-weight: 700; margin-top: 2mm; }
.s { font-size: 9.5pt; color: #444; margin-top: 1.5mm; }
.u { font-size: 8pt; color: #666; font-family: ui-monospace, Menlo, monospace; align-self: end; word-break: break-all; }
footer { font-size: 7.5pt; color: #777; margin-top: 3mm; text-align: center; }
</style></head><body><div class="sheet">
<header><img src="data:image/png;base64,${logo}" alt=""><div><h1>Robotics Research Centre</h1><p>Scan with your phone's camera to open the lab site. Works on the lab Wi-Fi or network.</p></div></header>
<div class="grid">
${cards}</div>
<footer>Cut along the dashed lines. Links go to ${base}.</footer>
</div></body></html>`);
})();
