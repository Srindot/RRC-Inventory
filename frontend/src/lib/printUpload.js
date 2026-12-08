// Sending a sliced file to a printer happens in two hops: the browser uploads
// it to the lab server (fast, on the LAN), then the server copies it onto the
// printer's card over FTPS (slower). The browser only sees the first hop, so
// the server reports the second one at /api/printers/:id/send-progress.
//
// sendPrintFile reports one bar across both hops through onProgress:
//   { percent: 0-100 (never goes down), label: what is happening }
// and resolves with { status, body } from the upload request. A 409 with
// body.exists means a file of that name is already there; send again with
// { overwrite: true } to replace it (needs an account, see backend).

import { getToken } from '$lib/auth.js';

// The first hop is quick, so it gets the first fifth of the bar
const UPLOAD_SHARE = 20;

export function sendPrintFile(printer, file, onProgress = () => {}, { overwrite = false } = {}) {
    let shown = 0;
    const report = (percent, label) => {
        shown = Math.max(shown, Math.min(100, Math.round(percent)));
        onProgress({ percent: shown, label });
    };

    report(0, 'Uploading...');

    return new Promise((resolve) => {
        const form = new FormData();
        if (overwrite) form.append('overwrite', 'true');
        form.append('file', file);

        let polling = null;
        const stopPolling = () => {
            if (polling) clearInterval(polling);
            polling = null;
        };

        // Once the browser has handed over the whole file, follow the
        // server's copy onto the printer
        const startPolling = () => {
            if (polling) return;
            report(UPLOAD_SHARE, `Copying to ${printer.name}...`);
            polling = setInterval(async () => {
                try {
                    const response = await fetch(`/api/printers/${printer.id}/send-progress`, { cache: 'no-store' });
                    if (!response.ok) return;
                    const p = await response.json();
                    if (p.active && p.total > 0) {
                        const part = Math.min(1, p.sent / p.total);
                        // Once every byte is out, the printer still has to
                        // finish writing and the server checks the size
                        const label = part >= 1
                            ? `Checking the file on ${printer.name}...`
                            : `Copying to ${printer.name}... ${Math.round(part * 100)}%`;
                        report(UPLOAD_SHARE + part * (100 - UPLOAD_SHARE - 2), label);
                    }
                } catch {
                    // a missed poll is fine; the next one catches up
                }
            }, 700);
        };

        const xhr = new XMLHttpRequest();
        // The name goes ahead of the file, so a taken or bad name is refused
        // before the whole file has been uploaded
        const query = `name=${encodeURIComponent(file.name)}${overwrite ? '&overwrite=true' : ''}`;
        xhr.open('POST', `/api/printers/${printer.id}/files?${query}`);
        const token = getToken();
        if (token) xhr.setRequestHeader('Authorization', `Bearer ${token}`);
        xhr.upload.onprogress = (e) => {
            if (e.lengthComputable && e.total > 0) {
                report((e.loaded / e.total) * UPLOAD_SHARE, `Uploading... ${Math.round((e.loaded / e.total) * 100)}%`);
            }
        };
        xhr.upload.onload = startPolling;
        xhr.onload = () => {
            stopPolling();
            let body = {};
            try {
                body = JSON.parse(xhr.responseText);
            } catch {
                body = {};
            }
            if (xhr.status === 200) report(100, 'Sent');
            resolve({ status: xhr.status, body });
        };
        xhr.onerror = () => {
            stopPolling();
            resolve({ status: 0, body: {} });
        };
        xhr.send(form);
    });
}
