// Small helpers for the inventory catalogue pages (/items, /items/[ref],
// /locations, /labels, /scan, /items/import) and for other features that
// show items. The API is /api/catalogue (backend/catalogue.go).

import { api } from '$lib/auth.js';

export const CATALOGUE_API = '/api/catalogue';

/** The labs, for "home lab" choices. Same list as defaultLabs in backend/presence.go. */
export const LABS = ['Main Lab', 'Mech Lab', 'MoCap Lab', 'Control Lab'];

/** Kinds of item, for selects. */
export const KINDS = [
    { value: 'equipment', label: 'Equipment' },
    { value: 'consumable', label: 'Consumable' }
];

/** Item statuses, for selects (badges use ui/status.js). */
export const ITEM_STATUSES = [
    { value: 'working', label: 'Working' },
    { value: 'needs_repair', label: 'Needs repair' },
    { value: 'out_of_service', label: 'Out of service' },
    { value: 'retired', label: 'Retired' }
];

/** Location kinds, top to bottom. */
export const LOCATION_KINDS = [
    { value: 'lab', label: 'Lab' },
    { value: 'room', label: 'Room' },
    { value: 'shelf', label: 'Shelf' },
    { value: 'bin', label: 'Bin' }
];

/** What each kind of history line is called (ItemEvent.kind). */
export const EVENT_LABELS = {
    created: 'Added',
    edited: 'Edited',
    requested: 'Requested',
    approved: 'Approved',
    declined: 'Declined',
    withdrawn: 'Request withdrawn',
    borrowed: 'Borrowed',
    returned: 'Returned',
    extended: 'Extended',
    handed_over: 'Handed over',
    missing: 'Marked missing',
    found: 'Found',
    issue_reported: 'Problem reported',
    issue_cleared: 'Problem fixed',
    verified: 'Checked by custodian',
    merged: 'Merged',
    deleted: 'Deleted',
    moved: 'Moved',
    counted: 'Counted',
    repaired: 'Repaired',
    status_changed: 'Status changed',
    restocked: 'Restocked',
    taken: 'Taken',
    written_off: 'Written off',
    doc_added: 'Document added'
};

/** The page of an item. Links use the ID; /items/RRC-0142 works too. */
export const itemHref = (item) => `/items/${item.ID ?? item.id}`;

/** The URL of an item's photo, or ''. */
export const photoUrl = (item) => (item?.photo_filename ? `/api/photos/${encodeURIComponent(item.photo_filename)}` : '');

/** Paise as rupees: 3200050 -> "₹32,000.50"; 0 -> "". */
export function formatRupees(paise) {
    if (!paise) return '';
    return (paise / 100).toLocaleString('en-IN', { style: 'currency', currency: 'INR', minimumFractionDigits: 2 });
}

/** "12 Mar 2026" */
export const shortDate = (d) => (d ? new Date(d).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }) : '');

/** "12 Mar 2026, 14:05" */
export const dateTime = (d) =>
    d ? new Date(d).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' }) : '';

/** How many of an item are out on active loans. */
export const outCount = (item) => (item?.out || []).filter((l) => l.status === 'active').reduce((n, l) => n + (l.quantity_borrowed || 0), 0);

/** Same rule as the server: case, spaces and punctuation don't matter. */
export const itemKey = (name) => (name || '').toLowerCase().replace(/[^\p{L}\p{N}]/gu, '');

/** Items whose status means they can't be borrowed (catalogue_borrow.go has the full rule). */
export const UNBORROWABLE = ['retired', 'out_of_service'];

/**
 * Reads a JSON response, returning { ok, status, data }. data.error is set
 * to a readable message when the request failed.
 */
export async function call(path, options = {}) {
    let response;
    try {
        const opts = { ...options };
        if (opts.json !== undefined) {
            opts.method ||= 'POST';
            opts.headers = { 'Content-Type': 'application/json', ...(opts.headers || {}) };
            opts.body = JSON.stringify(opts.json);
            delete opts.json;
        }
        response = await api(path, opts);
    } catch {
        return { ok: false, status: 0, data: { error: 'Could not reach the server. Check your connection.' } };
    }
    const data = await response.json().catch(() => ({}));
    if (!response.ok && !data.error) {
        data.error =
            response.status === 401
                ? 'Please log in again.'
                : response.status === 403
                  ? "You don't have permission to do this."
                  : response.status === 413
                    ? 'That file is too large.'
                    : 'Something went wrong. Please try again.';
    }
    return { ok: response.ok, status: response.status, data };
}

/** Downloads a file from an API route that needs the session token. */
export async function downloadFile(path, filename) {
    const response = await api(path).catch(() => null);
    if (!response?.ok) return false;
    const url = URL.createObjectURL(await response.blob());
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    return true;
}

/** Locations as a tree in display order: [{ ...location, depth }]. */
export function locationTree(locations) {
    const children = new Map();
    for (const l of locations) {
        const key = l.parent_id ?? 0;
        if (!children.has(key)) children.set(key, []);
        children.get(key).push(l);
    }
    const ids = new Set(locations.map((l) => l.ID));
    const out = [];
    const seen = new Set();
    const walk = (parent, depth) => {
        for (const l of (children.get(parent) || []).sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }))) {
            if (seen.has(l.ID)) continue;
            seen.add(l.ID);
            out.push({ ...l, depth });
            walk(l.ID, depth + 1);
        }
    };
    walk(0, 0);
    // Orphans (a parent that was deleted) go last, at the top level.
    for (const l of locations) if (!seen.has(l.ID) && !ids.has(l.parent_id)) walk(l.parent_id, 0);
    // Anything still unseen is in a loop (A inside B inside A): show it at
    // the top level too, so it can be opened and moved somewhere sensible.
    for (const l of locations) {
        if (seen.has(l.ID)) continue;
        seen.add(l.ID);
        out.push({ ...l, depth: 0, loop: true });
        walk(l.ID, 1);
    }
    return out;
}
