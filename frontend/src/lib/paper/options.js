// The paper printer's print settings in the browser: defaults from what the
// printer offers (GET /api/paper/options), the combinations it refuses, and
// the words for each choice. The server checks all of it again.

export const QUALITY = { 3: 'Draft', 4: 'Normal', 5: 'High' };

export const NUMBER_UP = [1, 2, 4, 6, 9, 16];

/** Settings for a new document, from the printer's options. */
export function defaultSettings(caps, photo) {
    const qualities = caps?.qualities || [4];
    return {
        copies: 1,
        collate: true,
        page_set: 'all',
        pages: '',
        reverse: false,
        orientation: 'auto',
        media: caps?.default_size || 'iso_a4_210x297mm',
        media_type: caps?.default_type || 'stationery',
        sides: 'one-sided',
        color: !!(photo && caps?.color),
        quality: qualities.includes(4) ? 4 : qualities[0],
        number_up: 1,
        layout: 'horizontal',
        borders: false,
        scale: 'fit',
        scale_percent: 100,
        borderless: false
    };
}

/** The job's values as the printer's job-constraints-supported name them. */
function jobValues(caps, s) {
    const size = caps.sizes.find((z) => z.key === s.media);
    const m = s.borderless || !size ? [0, 0, 0, 0] : size.margins;
    return {
        media: s.media,
        'media-type': s.media_type,
        sides: s.sides,
        'media-top-margin': String(m[0]),
        'media-right-margin': String(m[1]),
        'media-bottom-margin': String(m[2]),
        'media-left-margin': String(m[3])
    };
}

/** Whether the printer refuses these settings together (same rule as the server). */
export function refused(caps, s) {
    if (!caps) return false;
    const job = jobValues(caps, s);
    return (caps.constraints || []).some((c) => Object.entries(c).every(([name, values]) => job[name] !== undefined && values.includes(job[name])));
}

/**
 * After the paper size or type changes, turn off what the printer cannot do
 * with it. Returns the settings and a sentence saying what was changed, or ''.
 */
export function fitToPaper(caps, s) {
    const out = { ...s };
    const notes = [];
    const size = caps.sizes.find((z) => z.key === out.media);
    if (out.borderless && (!size?.borderless || refused(caps, out))) {
        out.borderless = false;
        notes.push(`${size?.name || 'This paper'} cannot be printed borderless`);
    }
    if (out.sides !== 'one-sided' && refused(caps, out)) {
        out.sides = 'one-sided';
        notes.push('two-sided printing is not available for this paper');
    }
    const note = notes.join(', and ');
    return [out, note ? note.charAt(0).toUpperCase() + note.slice(1) + ', so it was turned off.' : ''];
}

/** The settings as the server takes them, for one kind of document. */
export function forServer(s, photo) {
    const out = { ...s, copies: Number(s.copies) || 1, scale_percent: Number(s.scale_percent) || 0 };
    if (out.page_set !== 'range') out.pages = '';
    if (out.scale !== 'custom') out.scale_percent = 0;
    if (photo) {
        Object.assign(out, { page_set: 'all', pages: '', reverse: false, number_up: 1, borders: false, sides: 'one-sided' });
    }
    if (out.copies === 1) out.collate = true;
    return out;
}

/** What changes the drawing (not copies, collation, quality or paper type): the image cache key. */
export function drawKey(s) {
    const { copies, collate, quality, media_type, ...rest } = s;
    return JSON.stringify(rest);
}

/** "1-4, 7": whether it reads as page ranges (the server says what is wrong otherwise). */
export function rangeOk(text) {
    return /^\s*\d+(\s*-\s*\d+)?(\s*,\s*\d+(\s*-\s*\d+)?)*\s*$/.test(text || '');
}

export function plural(n, word, many = word + 's') {
    return `${n} ${n === 1 ? word : many}`;
}
