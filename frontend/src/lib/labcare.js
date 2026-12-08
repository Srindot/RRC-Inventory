// Small helpers shared by the maintenance and training pages and panels.

/** Today as YYYY-MM-DD in the browser's timezone, for date inputs. */
export function todayISO() {
    const d = new Date();
    return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

/** "3 Mar 2027", or '' for no date. */
export function shortDate(value) {
    if (!value) return '';
    return new Date(value).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
}

/** Paise as rupees: 45000 -> "₹450". */
export function rupees(paise) {
    return `₹${(Number(paise || 0) / 100).toLocaleString('en-IN', { maximumFractionDigits: 2 })}`;
}

/** "Every 6 months", "Every week". */
export function every(value, unit) {
    const one = { days: 'day', weeks: 'week', months: 'month' }[unit] || unit;
    return value === 1 ? `Every ${one}` : `Every ${value} ${unit}`;
}

export const MAINT_KINDS = [
    ['repair', 'Repair'],
    ['service', 'Service'],
    ['calibration', 'Calibration'],
    ['inspection', 'Inspection']
];

export const kindLabel = (kind) => MAINT_KINDS.find(([k]) => k === kind)?.[1] || kind;

/** The error a failed response carries, or fallback. */
export async function errorOf(response, fallback = 'Could not save. Please try again.') {
    try {
        const body = await response.json();
        return body.error || fallback;
    } catch {
        return fallback;
    }
}
