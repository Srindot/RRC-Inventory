// The site map, as data. The top menu (Shell.svelte), the home page tiles,
// quick jump (QuickJump.svelte) and page headers (ui/PageHeader.svelte) are
// all built from this file, so a page is named the same way everywhere and
// a new page shows up everywhere at once.
//
// To add a page: add an entry to PAGES with `ready: false`, build the route,
// then flip `ready` to true (or delete the line) in the same change that
// ships the page. Pages that are not ready are hidden everywhere.
//
// Labels are Title Case ("Research Threads"); descriptions are sentence case
// with no trailing period ("Book a slot, see the calendar"). See docs/STYLE.md.

import { can } from '$lib/auth.js';
import IconHome from '@tabler/icons-svelte-runes/icons/home';
import IconPackage from '@tabler/icons-svelte-runes/icons/package';
import IconBorrow from '@tabler/icons-svelte-runes/icons/package-export';
import IconReturn from '@tabler/icons-svelte-runes/icons/package-import';
import IconItems from '@tabler/icons-svelte-runes/icons/list-search';
import IconBasket from '@tabler/icons-svelte-runes/icons/basket';
import IconQrcode from '@tabler/icons-svelte-runes/icons/qrcode';
import IconClipboardCheck from '@tabler/icons-svelte-runes/icons/clipboard-check';
import IconSitemap from '@tabler/icons-svelte-runes/icons/sitemap';
import IconTag from '@tabler/icons-svelte-runes/icons/tag';
import IconFileUpload from '@tabler/icons-svelte-runes/icons/file-upload';
import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
import IconFileText from '@tabler/icons-svelte-runes/icons/file-text';
import IconBook from '@tabler/icons-svelte-runes/icons/book';
import IconBuilding from '@tabler/icons-svelte-runes/icons/building';
import IconVideo from '@tabler/icons-svelte-runes/icons/video';
import IconRobot from '@tabler/icons-svelte-runes/icons/robot';
import IconDoorEnter from '@tabler/icons-svelte-runes/icons/door-enter';
import IconSpeakerphone from '@tabler/icons-svelte-runes/icons/speakerphone';
import IconFlask from '@tabler/icons-svelte-runes/icons/flask';
import IconDashboard from '@tabler/icons-svelte-runes/icons/layout-dashboard';
import IconCertificate from '@tabler/icons-svelte-runes/icons/certificate';
import IconTool from '@tabler/icons-svelte-runes/icons/tool';
import IconCart from '@tabler/icons-svelte-runes/icons/shopping-cart';
import IconChart from '@tabler/icons-svelte-runes/icons/chart-bar';
import IconShield from '@tabler/icons-svelte-runes/icons/shield-lock';
import IconUser from '@tabler/icons-svelte-runes/icons/user';

// --- Who may see a page -------------------------------------------------

// Permissions that open the Admin page (it has a tab for each of them).
export const ADMIN_PERMS = [
    'manage_inventory',
    'manage_printers',
    'manage_bookings',
    'manage_users',
    'approve_mech_bookings',
    'approve_loans',
    'approve_signups'
];

// Every permission only staff hold: the admin ones plus those of the
// lab-management features. "Any staff permission" pages use this list.
export const STAFF_PERMS = [
    ...ADMIN_PERMS,
    'manage_maintenance',
    'manage_training',
    'approve_purchases',
    'post_announcements',
    'view_reports'
];

/** Anyone, logged in or not. */
export const PUBLIC = { kind: 'public' };
/** Any logged-in account. */
export const LOGGED_IN = { kind: 'user' };
/** Anyone holding at least one staff permission (STAFF_PERMS). */
export const STAFF = { kind: 'any', perms: STAFF_PERMS };
/** Anyone with an Admin tab (ADMIN_PERMS). */
export const ADMIN = { kind: 'any', perms: ADMIN_PERMS };
/** Holders of one permission. */
export const perm = (p) => ({ kind: 'any', perms: [p] });
/** Holders of any of these permissions. */
export const anyPerm = (...perms) => ({ kind: 'any', perms });

// --- Sections -----------------------------------------------------------

/**
 * @typedef {object} Section
 * @property {string} key
 * @property {string} label    Title Case, the menu heading
 * @property {any} icon        a Tabler icon component (icons-svelte-runes)
 */

/** @type {Section[]} The top menu, in order. */
export const SECTIONS = [
    { key: 'home', label: 'Home', icon: IconHome },
    // One page, shown as a plain link next to Home once logged in
    { key: 'dashboard', label: 'Dashboard', icon: IconDashboard },
    { key: 'equipment', label: 'Equipment', icon: IconPackage },
    { key: 'printing', label: 'Printing', icon: IconPrinter },
    { key: 'labs', label: 'Labs', icon: IconBuilding },
    { key: 'research', label: 'Research', icon: IconFlask },
    { key: 'reports', label: 'Reports', icon: IconChart },
    { key: 'admin', label: 'Admin', icon: IconShield }
];

// --- Pages --------------------------------------------------------------

/**
 * @typedef {object} Page
 * @property {string} key          stable id, used by PageHeader and tests
 * @property {string} href         where it lives ('/?view=borrow' for the home page's in-place views)
 * @property {string} label        Title Case: menu entry, tile title, default page title
 * @property {string} description  sentence case, no full stop: tile line and search text
 * @property {any} icon            a Tabler icon component (icons-svelte-runes)
 * @property {string|null} section a SECTIONS key; null keeps it out of the menu (still searchable)
 * @property {{kind: string, perms?: string[]}} access  PUBLIC, LOGGED_IN, STAFF, ADMIN, perm(), anyPerm()
 * @property {boolean} [ready]     false hides the page everywhere until it is built (default true)
 * @property {string} [color]      Tabler colour of the home tile's icon (bg-<color>-lt)
 * @property {string} [img]        picture for the home tile instead of the icon
 * @property {string} [view]       home page view opened in place (?view=)
 * @property {boolean} [tile]      false keeps it off the home page (default true)
 * @property {string[]} [keywords] extra words quick jump matches
 */

/** @type {Page[]} */
export const PAGES = [
    {
        key: 'home',
        href: '/',
        label: 'Home',
        description: 'Borrow and return equipment, book the labs and check on the printers',
        icon: IconHome,
        section: 'home',
        access: PUBLIC,
        tile: false,
        keywords: ['start', 'welcome']
    },

    // Equipment
    {
        key: 'borrow',
        href: '/?view=borrow',
        view: 'borrow',
        label: 'Borrow',
        description: 'Take equipment from the lab',
        icon: IconBorrow,
        color: 'pink',
        section: 'equipment',
        access: PUBLIC,
        keywords: ['loan', 'take', 'check out', 'checkout']
    },
    {
        key: 'return',
        href: '/?view=return',
        view: 'return',
        label: 'Return',
        description: 'Give equipment back',
        icon: IconReturn,
        color: 'azure',
        section: 'equipment',
        access: PUBLIC,
        keywords: ['give back', 'loans', 'check in']
    },
    {
        key: 'inventory',
        href: '/items',
        label: 'Inventory',
        description: "What's in the lab, who has it and any reported problem",
        icon: IconItems,
        color: 'teal',
        section: 'equipment',
        access: PUBLIC,
        keywords: ['items', 'catalogue', 'catalog', 'equipment', "what's in the lab", 'report a problem']
    },
    {
        key: 'consumables',
        href: '/consumables',
        label: 'Consumables',
        description: 'Stock levels, take or restock supplies',
        icon: IconBasket,
        color: 'lime',
        section: 'equipment',
        access: LOGGED_IN,
        keywords: ['stock', 'supplies', 'restock', 'reorder', 'low stock']
    },
    {
        key: 'scan',
        href: '/scan',
        label: 'Scan a Tag',
        description: 'Scan an asset tag to open its item',
        icon: IconQrcode,
        color: 'blue',
        section: 'equipment',
        access: PUBLIC,
        keywords: ['qr', 'code', 'camera', 'asset tag', 'label']
    },
    {
        key: 'locations',
        href: '/locations',
        label: 'Locations',
        description: 'Labs, rooms, shelves and bins, and what is in them',
        icon: IconSitemap,
        color: 'teal',
        section: 'equipment',
        access: perm('manage_inventory'),
        tile: false,
        keywords: ['shelf', 'room', 'bin', 'where', 'move items']
    },
    {
        key: 'labels',
        href: '/labels',
        label: 'Print Labels',
        description: 'QR labels with asset tags, on an A4 sheet',
        icon: IconTag,
        color: 'blue',
        section: 'equipment',
        access: perm('manage_inventory'),
        tile: false,
        keywords: ['qr', 'sticker', 'asset tag', 'print']
    },
    {
        key: 'catalogue-import',
        href: '/items/import',
        label: 'Import Items',
        description: 'Add or update items from a spreadsheet, or export them',
        icon: IconFileUpload,
        color: 'teal',
        section: 'equipment',
        access: perm('manage_inventory'),
        tile: false,
        keywords: ['csv', 'spreadsheet', 'excel', 'export', 'bulk']
    },
    {
        key: 'stocktake',
        href: '/stocktake',
        label: 'Stock-Takes',
        description: 'Count a shelf by scanning what is on it',
        icon: IconClipboardCheck,
        color: 'green',
        section: 'equipment',
        access: perm('manage_inventory'),
        keywords: ['count', 'audit', 'stocktake', 'shelf']
    },
    {
        key: 'maintenance',
        href: '/maintenance',
        label: 'Maintenance',
        description: 'Repairs, servicing and what is due',
        icon: IconTool,
        color: 'orange',
        section: 'equipment',
        access: perm('manage_maintenance'),
        keywords: ['repair', 'broken', 'needs repair', 'out of service', 'service', 'calibration', 'inspection', 'schedule']
    },

    // Printing
    {
        key: 'printers',
        href: '/printers',
        label: '3D Printers',
        description: 'See which printers are free',
        icon: IconPrinter,
        img: '/P1S.png',
        color: 'yellow',
        section: 'printing',
        access: PUBLIC,
        keywords: ['bambu', 'p1s', 'print', '3d']
    },
    {
        key: 'paper',
        href: '/paper',
        label: 'Paper Printer',
        description: 'Print documents in the lab',
        icon: IconFileText,
        color: 'cyan',
        section: 'printing',
        access: LOGGED_IN,
        keywords: ['print', 'document', 'pdf', 'photo', 'brother', 'two-sided', 'duplex']
    },
    {
        key: 'printer-guide',
        href: '/?view=printer-guide',
        view: 'printer-guide',
        label: 'Printer Guidelines',
        description: 'How to print, safely',
        icon: IconBook,
        color: 'orange',
        section: 'printing',
        access: PUBLIC,
        keywords: ['guide', 'help', 'how to', 'rules', 'safety', 'bambu studio']
    },

    // Labs
    {
        key: 'mocap',
        href: '/mocap',
        label: 'MoCap Lab',
        description: 'Book a slot, see the calendar',
        icon: IconVideo,
        color: 'purple',
        section: 'labs',
        access: PUBLIC,
        keywords: ['motion capture', 'booking', 'calendar']
    },
    {
        key: 'mechlab',
        href: '/mechlab',
        label: 'Mech Lab',
        description: 'Book a robot',
        icon: IconRobot,
        color: 'red',
        section: 'labs',
        access: PUBLIC,
        keywords: ['robot', 'booking', 'arm', 'calendar']
    },
    {
        key: 'presence',
        href: '/presence',
        label: "Who's In",
        description: "Sign in and out, see who's in the lab",
        icon: IconDoorEnter,
        color: 'green',
        section: 'labs',
        access: LOGGED_IN,
        keywords: ['presence', 'sign in', 'sign out', 'after hours', 'emergency contacts']
    },
    {
        key: 'announcements',
        href: '/announcements',
        label: 'Announcements',
        description: 'News and notices for the whole lab',
        icon: IconSpeakerphone,
        color: 'orange',
        section: 'labs',
        access: LOGGED_IN,
        keywords: ['news', 'notice', 'banner']
    },

    // Dashboard: what needs you, right next to Home
    {
        key: 'dashboard',
        href: '/dashboard',
        label: 'Dashboard',
        description: 'What needs you, your bookings',
        icon: IconDashboard,
        color: 'indigo',
        section: 'dashboard',
        access: LOGGED_IN,
        keywords: ['overview', 'today', 'needs you', 'to do', 'approvals']
    },

    // Research
    {
        key: 'threads',
        href: '/threads',
        label: 'Research Threads',
        description: 'Your projects and robot access',
        icon: IconFlask,
        color: 'green',
        section: 'research',
        access: LOGGED_IN,
        keywords: ['projects', 'thread', 'robot access']
    },
    {
        key: 'training',
        href: '/training',
        label: 'Training',
        description: 'Your training records and what they unlock',
        icon: IconCertificate,
        color: 'blue',
        section: 'research',
        access: LOGGED_IN,
        keywords: ['induction', 'certificate', 'safety', 'expiry', 'training record']
    },
    {
        key: 'purchases',
        href: '/purchases',
        label: 'Purchase Requests',
        description: 'Ask the lab to buy something and follow its order',
        icon: IconCart,
        color: 'pink',
        section: 'research',
        access: anyPerm('request_purchases', 'approve_purchases'),
        keywords: ['buy', 'order', 'grant', 'procurement']
    },

    // Reports
    {
        key: 'reports',
        href: '/reports',
        label: 'Reports',
        description: 'How the equipment, printers and labs are used',
        icon: IconChart,
        color: 'indigo',
        section: 'reports',
        access: perm('view_reports'),
        ready: false,
        keywords: ['usage', 'statistics', 'export']
    },

    // Admin
    {
        key: 'admin',
        href: '/admin',
        label: 'Admin',
        description: 'Users, sign-ups, inventory, printers and bookings',
        icon: IconShield,
        color: 'red',
        section: 'admin',
        access: ADMIN,
        tile: false,
        keywords: ['manage', 'users', 'groups', 'permissions', 'sign-ups', 'settings']
    },

    // Not in the menu (the account menu links it), but searchable
    {
        key: 'account',
        href: '/account',
        label: 'Your Account',
        description: 'Your loans, bookings, password and permissions',
        icon: IconUser,
        section: null,
        access: LOGGED_IN,
        tile: false,
        keywords: ['profile', 'password', 'my loans', 'permissions']
    }
];

// --- Helpers ------------------------------------------------------------

/** Whether user (from getUser/refreshUser, or null) may see page. */
export function canSee(page, user) {
    if (!page || page.ready === false) return false;
    const a = page.access || PUBLIC;
    if (a.kind === 'public') return true;
    if (!user) return false;
    if (a.kind === 'user') return true;
    return (a.perms || []).some((p) => can(user, p));
}

/** The pages user may see, in menu order. */
export function visiblePages(user) {
    return PAGES.filter((p) => canSee(p, user));
}

/** The menu: each section with the pages user may see in it; empty sections are left out. */
export function navSections(user) {
    return SECTIONS.map((s) => ({ ...s, pages: PAGES.filter((p) => p.section === s.key && canSee(p, user)) })).filter(
        (s) => s.pages.length > 0
    );
}

/** The page with this key, ready or not. */
export function pageByKey(key) {
    return PAGES.find((p) => p.key === key) || null;
}

/** The section with this key. */
export function sectionByKey(key) {
    return SECTIONS.find((s) => s.key === key) || null;
}

/** The section label a page belongs to ('' for none), for PageHeader's pretitle. */
export function sectionLabel(pageKey) {
    const page = pageByKey(pageKey);
    return (page && sectionByKey(page.section)?.label) || '';
}

/**
 * The page the browser is on, from the path and the home page's view
 * (?view= or shallow-routing state). Longest matching href wins, so
 * /items/42 is still Inventory.
 */
export function currentPage(pathname, view = '') {
    if (pathname === '/' || pathname === '') {
        return PAGES.find((p) => p.view && p.view === view) || pageByKey('home');
    }
    let best = null;
    for (const p of PAGES) {
        if (p.view || p.href === '/') continue;
        if ((pathname === p.href || pathname.startsWith(p.href + '/')) && (!best || p.href.length > best.href.length)) best = p;
    }
    return best;
}
