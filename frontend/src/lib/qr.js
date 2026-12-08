// QR codes for asset tags: what a label encodes, how to read a scan back,
// and drawing a code for a printable label. The `qrcode` library is loaded
// only when a code is drawn, so pages that never print labels don't pay
// for it.
//
// A label encodes a link, https://<site>/scan?tag=RRC-0142, so a phone's own
// camera app opens the item too; the in-site scanner (QrScanner.svelte)
// accepts that link or a bare tag.

const TAG = /^RRC-?(\d{1,12})$/i;

/** "rrc-142" or "RRC0142" -> "RRC-0142"; anything else -> ''. */
export function normaliseTag(text) {
    const m = TAG.exec(String(text || '').trim());
    return m ? `RRC-${m[1].padStart(4, '0')}` : '';
}

/** Whether text looks like an asset tag (for search boxes). */
export function looksLikeTag(text) {
    return normaliseTag(text) !== '';
}

/** The link a label for tag encodes. origin defaults to this site. */
export function tagUrl(tag, origin = typeof location !== 'undefined' ? location.origin : '') {
    return `${origin}/scan?tag=${encodeURIComponent(normaliseTag(tag) || tag)}`;
}

/**
 * The asset tag in a scanned code: a label link from this site, or a bare
 * tag. Returns '' for anything else (a code from some other product).
 */
export function tagFromScan(text) {
    const raw = String(text || '').trim();
    const bare = normaliseTag(raw);
    if (bare) return bare;
    try {
        const url = new URL(raw);
        return normaliseTag(url.searchParams.get('tag') || '');
    } catch {
        return '';
    }
}

async function lib() {
    const mod = await import('qrcode');
    return mod.default || mod;
}

const DEFAULTS = { errorCorrectionLevel: 'M', margin: 1 };

/** An <svg> string of the code, black on white, for labels and print. */
export async function qrSvg(text, options = {}) {
    return (await lib()).toString(text, { ...DEFAULTS, ...options, type: 'svg' });
}

/** A data: URL (PNG) of the code, for an <img> or a download. */
export async function qrDataUrl(text, options = {}) {
    return (await lib()).toDataURL(text, { ...DEFAULTS, width: 256, ...options });
}
