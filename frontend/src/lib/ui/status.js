// The badge colour and wording for every status string the site shows, so a
// status looks the same on every page. ui/StatusBadge.svelte draws them; use
// statusLabel() where a badge is not wanted (a select, a sentence).
//
// Colours follow what the pages already used: yellow for waiting, blue for
// out / in progress, green for done or fine, orange for late or running low,
// red for missing or broken, grey for closed or retired.

/** @type {Record<string, [string, string]>} status -> [badge class, label] */
export const STATUS = {
    // Loans
    pending: ['bg-warning-lt', 'Pending'],
    active: ['bg-blue-lt', 'Borrowed'],
    borrowed: ['bg-blue-lt', 'Borrowed'],
    returned: ['bg-green-lt', 'Returned'],
    overdue: ['bg-orange-lt', 'Overdue'],
    not_found: ['bg-red-lt', 'Missing'],
    missing: ['bg-red-lt', 'Missing'],
    denied: ['bg-secondary-lt', 'Declined'],
    withdrawn: ['bg-secondary-lt', 'Withdrawn'],

    // Sign-offs and bookings
    waiting: ['bg-warning-lt', 'Waiting for sign-off'],
    approved: ['bg-success-lt', 'Approved'],
    rejected: ['bg-danger-lt', 'Declined'],
    declined: ['bg-danger-lt', 'Declined'],
    no_show: ['bg-danger-lt', 'No-show'],

    // Equipment (Item.status)
    working: ['bg-green-lt', 'Working'],
    needs_repair: ['bg-yellow-lt', 'Needs repair'],
    out_of_service: ['bg-red-lt', 'Out of service'],
    retired: ['bg-secondary-lt', 'Retired'],

    // Consumable stock
    in_stock: ['bg-green-lt', 'In stock'],
    low_stock: ['bg-orange-lt', 'Low stock'],
    out_of_stock: ['bg-red-lt', 'Out of stock'],

    // Stock-takes and their lines
    open: ['bg-blue-lt', 'In progress'],
    applied: ['bg-green-lt', 'Applied'],
    found: ['bg-green-lt', 'Found'],
    unexpected: ['bg-orange-lt', 'Belongs elsewhere'],
    on_loan: ['bg-blue-lt', 'On loan'],
    counted: ['bg-green-lt', 'Counted'],
    moved: ['bg-blue-lt', 'Moved here'],

    // Purchase requests
    requested: ['bg-warning-lt', 'Requested'],
    ordered: ['bg-blue-lt', 'Ordered'],
    received: ['bg-green-lt', 'Received'],
    cancelled: ['bg-secondary-lt', 'Cancelled'],
    draft: ['bg-secondary-lt', 'Draft'],
    submitted: ['bg-warning-lt', 'Waiting for approval'],
    partially_received: ['bg-orange-lt', 'Partly received'],
    closed: ['bg-secondary-lt', 'Closed'],

    // Training and service dates
    current: ['bg-green-lt', 'Current'],
    expiring: ['bg-yellow-lt', 'Expiring soon'],
    due: ['bg-yellow-lt', 'Due soon'],
    expired: ['bg-red-lt', 'Expired'],
    not_done: ['bg-secondary-lt', 'Not done'],
    revoked: ['bg-secondary-lt', 'Revoked'],

    // Catalogue import rows (/items/import)
    import_create: ['bg-green-lt', 'New item'],
    import_update: ['bg-blue-lt', 'Update'],
    import_unchanged: ['bg-secondary-lt', 'No change'],
    import_error: ['bg-red-lt', 'Error'],

    // Paper printer jobs
    queued: ['bg-warning-lt', 'Waiting'],
    printing: ['bg-blue-lt', 'Printing'],
    done: ['bg-green-lt', 'Printed'],
    failed: ['bg-red-lt', 'Failed'],

    // Robots with walk-in use (RobotStatus.svelte) and their bookings
    turn_now: ['bg-yellow-lt', 'Goes next'],
    turn_here: ['bg-green-lt', 'Here'],
    in_queue: ['bg-secondary-lt', 'Waiting'],
    released: ['bg-secondary-lt', 'Released'],

    // Generic
    inactive: ['bg-secondary-lt', 'Inactive']
};

/** "needs_repair" -> "Needs repair", for statuses not in the table. */
function humanise(status) {
    const s = String(status || '').replace(/[_-]+/g, ' ').trim();
    return s ? s.charAt(0).toUpperCase() + s.slice(1) : 'Unknown';
}

export function statusClass(status) {
    return STATUS[status]?.[0] || 'bg-secondary-lt';
}

export function statusLabel(status) {
    return STATUS[status]?.[1] || humanise(status);
}
