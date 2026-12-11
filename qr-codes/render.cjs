const { chromium } = require('playwright');
(async () => {
  const b = await chromium.launch();
  const p = await b.newPage({ viewport: { width: 794, height: 1123 }, deviceScaleFactor: 2 });
  await p.goto('file:///w/qr-sheet.html');
  await p.screenshot({ path: '/w/qr-sheet-preview.png', fullPage: true });
  await p.pdf({ path: '/w/qr-sheet.pdf', format: 'A4', printBackground: true, margin: { top: 0, right: 0, bottom: 0, left: 0 } });
  await b.close();
})();
