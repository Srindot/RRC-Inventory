# Style guide

How pages on this site are built and worded, so several people can add
features without the site drifting apart. Read it before adding a page.
[DESIGN.md](DESIGN.md) has the look (colour, layout, what not to do); where
the two disagree, this file wins.

- [Words](#words): capitalisation, punctuation, tone, terms
- [Building blocks](#building-blocks): nav.js, PageHeader, EmptyState, Modal, StatusBadge, toast, QR
- [Backend conventions](#backend-conventions)
- [How to add a feature](#how-to-add-a-feature): the checklist

## Words

### Capitalisation

**Title Case** for names of things: anything that names a place on the site
or labels a block of content.

| Where | Example |
|---|---|
| Menu sections and menu items (`label` in `lib/nav.js`) | Equipment, Scan a Tag, Research Threads, Who's In |
| Page titles (`PageHeader`) and the browser tab (`<title>`) | Return Equipment, Paper Printer, Your Account |
| Home tile titles (they are the nav labels) | Printer Guidelines, MoCap Lab |
| Card titles and section headings (`.card-title`, `h2`, `h3`) | Waiting for Your Approval, Start a New Thread |
| Modal titles | Start a Print on P1S-1, Edit Item |
| Links that name a page | Your Account (in the account menu) |

Title Case here means: capitalise every word except articles (a, an, the),
short conjunctions (and, but, or, nor) and short prepositions (at, by, for,
in, of, on, to, up), unless the word comes first or last. Capitalise both
halves of a hyphenated word (Stock-Takes, Sign-Ups). Keep names spelled as
they are: MoCap, 3D, P1S, Bambu Studio, RRC-0142.

**Sentence case** for everything people act on or read through: only the
first word and proper nouns are capitalised.

| Where | Example |
|---|---|
| Buttons and links inside text | Borrow something, Book a robot, Log out, Mark as found |
| Form labels, placeholders and help text | Return date, Name or item, Your name is shown to the lab |
| Table headers | Borrowed by, Due back |
| Badges and statuses | Needs repair, Waiting for sign-off, Low stock |
| Toasts and errors | Saved, Could not reach the server. Check your connection. |
| Empty-state titles | No items found |
| Home tile descriptions and page subtitles | Book a slot, see the calendar |
| Pretitles (the small line over a page title) | come from the section name, so they read as Title Case |

Lab and group names are proper nouns and keep their capitals everywhere:
Main Lab, Mech Lab, MoCap Lab, Control Lab, Lab Admin, Server Admin.

### Punctuation and tone

- No full stop on anything that is not a sentence: titles, labels, buttons,
  badges, menu items, table headers, tile descriptions, empty-state titles.
- Full sentences end with a full stop: page subtitles, help text, error
  messages, empty-state subtitles, confirmation text. A toast that is only
  a word or two ("Saved", "Request withdrawn") has none.
- Talk to the reader as "you", plainly: "You have 2 loans due tomorrow", not
  "The user has…". Say what to do next in errors: "Could not save. Please
  try again." beats "Error 500".
- No exclamation marks, no emoji, no ALL CAPS (the CSS may uppercase a
  `.subheader`, the text itself stays normal).
- Contractions are fine (can't, don't, it's). Prefer two short sentences to
  one long one with a dash.
- Numbers as digits ("3 items out"), in `.tabular` when they line up or
  change. Counts agree: "1 item", "2 items".
- Buttons say what happens, as a verb: "Return", "Approve", "Start print",
  not "OK" or "Submit". Destructive actions name the thing: "Delete item".

### Terms

Use one word for one thing. When in doubt, match these.

| Use | Not | Notes |
|---|---|---|
| log in, log out | sign in, login (as a verb) | Getting into the website. "Your account", not "your login". |
| sign up, sign-up | register, registration | "Sign up" is the action; "a sign-up" is the request an admin approves. |
| sign in, sign out | check in, clock in | Only for being physically in the lab (Who's In). Never for the website. |
| item | product, thing, asset | One entry in the catalogue, equipment or consumable. "3 items out". |
| equipment | gear, hardware | The section name and items that are borrowed and returned (`kind` equipment). |
| consumable | supply, stock item | Items that are taken, not returned (`kind` consumable). |
| asset tag | ID, barcode, label number | RRC-0142. The printed sticker is a "label". |
| borrow, return, loan | check out, issue, lend | "Borrow" and "return" are what people do; a "loan" is the record. |
| hand over, hand-over | transfer | Passing a borrowed item to someone else. |
| missing | lost, not found | The status. "Reported lost" is fine when quoting the borrower. |
| 3D printer, 3D Printers | 3d printer, Bambu, printer (alone, when ambiguous) | "Paper printer" for the document printer. |
| MoCap Lab | Mocap Lab, mocap lab | Spell out "Motion Capture Lab" once in explanatory text if needed. |
| Mech Lab | mech lab, Mechanical Lab | |
| research thread, Research Threads | project (in UI), Thread (mid-sentence) | "thread" alone is fine after the first mention. |
| staff member | admin (for a person), moderator | Anyone with a staff permission. Group names stay as they are. |
| stock-take, Stock-Takes | stocktake, audit | |
| purchase request | order (for the request), requisition | It becomes an order once approved and ordered. |
| training record | certificate, qualification | "Trained on the UR5 until 3 Mar 2027". |
| announcement | notice, broadcast | |

## Building blocks

All shared pieces are in `frontend/src/lib/`. Use them instead of copying
markup; they are what keeps pages looking the same. Pages are Svelte 5 in the
legacy syntax (`export let`, `$:`, `on:click`, slots), and the shared
components follow it; runes pages can use them too (pass `onclose`/`onscan`
props instead of `on:` events).

### The site map: `lib/nav.js`

Every page is one entry in `PAGES`:

```js
{
    key: 'threads',                 // stable id
    href: '/threads',
    label: 'Research Threads',      // Title Case: menu, tile, default page title
    description: 'Your projects and robot access', // sentence case, no full stop
    icon: IconFlask,                // from @tabler/icons-svelte-runes
    color: 'green',                 // home tile icon: bg-green-lt
    section: 'research',            // a SECTIONS key; null keeps it out of the menu
    access: LOGGED_IN,              // PUBLIC, LOGGED_IN, STAFF, ADMIN, perm('x'), anyPerm('x', 'y')
    ready: false,                   // hidden everywhere until the page ships
    keywords: ['projects']          // extra words quick jump matches
}
```

The menu (`Shell.svelte`), the home tiles, quick jump and `PageHeader` all
read it, so never hard-code a page's name or link in those places. To ship a
page, delete its `ready: false` in the same change that adds the route. Use
`tile: false` to keep a page off the home page and `view` for the home page's
in-place views (Borrow, Return, Printer Guidelines). `canSee(page, user)`
answers "may this person see it" the same way the menu does; the server
still checks permissions on every request.

Keep the menu to about six sections. A new page goes into an existing
section unless it truly fits none.

### `PageHeader`

Every page starts with one.

```svelte
<PageHeader page="threads" subtitle="A thread is a project. Its members book robots for it.">
    <a slot="actions" class="btn btn-primary w-100" href="/mechlab">Book a robot</a>
</PageHeader>
```

| Prop | |
|---|---|
| `page` | nav.js key. Gives the pretitle (the section, "Research") and the default title (the label). |
| `title` | Title Case. Defaults to the nav label; set it when the page needs more ("Return Equipment"). |
| `pretitle` | Overrides the section name. |
| `subtitle` | One full sentence, with a full stop. |
| `back` | `{ href, label }` for a "← Inventory" link on detail pages (`/items/42`). |
| `spacing` | Margin below, default `mb-3`. |
| `actionsClass` | Grid classes of the actions column, default `col-12 col-sm-auto ms-auto`. |

Slots: `actions` (buttons; make them `w-100` so they fill the width on
phones), `before` (an avatar), `title`, `pretitle`, `subtitle` (when the text
needs markup). It renders an `h1`; card headings below it are `h2`/`h3`.

### `EmptyState`

```svelte
<EmptyState card icon={IconInbox} title="No items found" subtitle="Try different search terms or clear the search.">
    <a slot="action" class="btn btn-primary" href="/?view=borrow">Borrow something</a>
</EmptyState>
```

`card` wraps it in its own card; leave it off inside a card that already
exists. Title: sentence case, no full stop. Subtitle: a sentence saying what
to do or why it is empty. The default slot replaces the subtitle when it
needs markup.

### `Modal`

```svelte
<Modal bind:open={editing} title="Edit Item" on:close={reset}>
    <form id="edit-item" on:submit|preventDefault={save}>…</form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="edit-item">Save</button>
    </svelte:fragment>
</Modal>
```

| Prop | |
|---|---|
| `open` | Bind it. |
| `title` | Title Case. |
| `size` | `''`, `sm`, `lg`, `xl`. |
| `tone` | Colour bar on top: `danger` for destructive confirmations. |
| `role` | `alertdialog` for confirmations that interrupt. |
| `dismissible` | `false` hides the close button and ignores Esc and outside clicks. |
| `scrollable` | Body scrolls instead of the page (default true). |
| `onclose` | Callback, for runes pages; legacy pages use `on:close`. |

It moves focus in when it opens (`autofocus` on a field picks where), keeps
Tab inside, closes on Esc, and puts focus back where it was. Put the main
action last in the footer and Cancel first with `me-auto`.

### `StatusBadge`

```svelte
<StatusBadge status={item.status} />            <!-- "needs_repair" → yellow "Needs repair" -->
<StatusBadge status="overdue" label="Overdue 3d" />
```

Colours and words live in `lib/ui/status.js` (`STATUS`, `statusLabel`,
`statusClass`): yellow waiting, blue out or in progress, green fine or done,
orange late or low, red missing or broken, grey closed. Add a new status
there rather than picking a colour on the page.

### Toasts: `lib/toast.js`

```js
import { toast } from '$lib/toast.js';
toast.success('Saved');
toast.error(result.error || 'Could not save. Please try again.');
```

The shell draws one toast for the whole site (`ui/Toast.svelte`, the
`.toast-msg` style). Older pages still draw their own `<div class="toast-msg">`;
new pages use `toast`.

### QR codes: `lib/QrScanner.svelte`, `lib/qr.js`

```svelte
<QrScanner on:scan={(e) => openItem(tagFromScan(e.detail.text))} />
```

Props: `active` (pause and release the camera with `false`), `continuous`
(keep scanning; a code held in view counts once), `onscan` (callback),
`label` (for screen readers). It uses the browser's BarcodeDetector and
falls back to jsQR. The camera needs HTTPS (or localhost), so always offer a
field to type the tag as well.

`lib/qr.js`: a label encodes `tagUrl(tag)` (`https://<site>/scan?tag=RRC-0142`,
so a phone's own camera app opens it); `tagFromScan(text)` reads a tag back
from that link or a bare tag; `normaliseTag('rrc-142')` gives `RRC-0142`;
`qrSvg(text)` and `qrDataUrl(text)` draw a code for labels.

### Items: `lib/items/`

For anything that shows or picks catalogue items:

- `ItemPicker.svelte`: search box that picks an item by name, asset tag,
  serial number or category. `bind:value` is the picked item, `bind:text`
  what is typed (so a form can still take a name that is not listed);
  `filter` limits the choice (e.g. only consumables).
- `LocationSelect.svelte`: a select of the location tree (`bind:value` is a
  location ID, 0 for none).
- `ItemForm.svelte`: the Add Item / Edit Item dialog.
- `sections.js`: add a card (`ITEM_CARDS`) or a details line (`ITEM_FACTS`)
  to the item page, `/items/[ref]`, without editing the page.
- `catalogue.js`: `itemHref`, `photoUrl`, `formatRupees`, `EVENT_LABELS` for
  history lines, and `call()` for JSON requests with readable errors.

Link to an item with `itemHref(item)` (`/items/42`); `/items/RRC-0042` works
too. Borrowing a known item is `/?view=borrow&item=42`.

### Search

Quick jump (`lib/QuickJump.svelte`, Ctrl+K, Cmd+K or `/`) searches nav.js and
the items from `GET /api/items`. A new page is found once it is in nav.js
with good `keywords`. Items open their page, `/items/<id>`.

## Backend conventions

- One file per feature (`consumables.go`, `training.go`, …) with a
  `registerXRoutes(api, db, requireLogin)` called next to the others in
  `newRouter` (`main.go`), and its models added to the `AutoMigrate` list in
  `main()` and in `newLabTest` (`loans_db_test.go`).
- Permissions are constants in `accounts.go` (`Perm…`), listed in `allPerms`
  and given defaults in `studentPerms`/`labAdminPerms`. A permission added
  after launch also needs a `permRollouts` entry so existing groups get it
  once, and a label in the two permission maps on the frontend
  (`routes/account/+page.svelte` `PERMS`, `routes/admin/+page.svelte`
  `PERM_LABELS`). Guard routes with `requirePerm(...)`.
- Every change to an item writes a line to its history in the same
  transaction: `logItemEvent(tx, item.ID, actorFor(me), EventRestocked,
  "Restocked from order #12", +50)`, or `logLoanEvent` for a loan. Kinds are
  the `Event…` constants in `catalogue_models.go`; add new ones there.
  `QuantityDelta` is the change in how many are in the lab.
- New items get an asset tag automatically (`Item.BeforeCreate` calls
  `nextAssetTag` inside the create's transaction). Never build tags by hand.
- Money is integer paise (`PurchaseCostPaise`); format as rupees only in the
  UI.
- Never pass `c.Param(...)` as a bare condition (`First(&x, c.Param("id"))`);
  write `First(&x, "id = ?", c.Param("id"))`. `TestNoRawPathParamsInQueries`
  enforces it.
- Error messages go straight to the page: write them as full sentences for
  the person reading them.

## How to add a feature

1. **nav.js**: add the page with `ready: false`, a Title Case `label`, a
   sentence-case `description`, `access` and `keywords`.
2. **Route**: `frontend/src/routes/<name>/+page.svelte`, starting with
   `<svelte:head><title>Label · RRC</title></svelte:head>` and
   `<PageHeader page="<key>" …/>`.
3. **UI**: build from Tabler cards plus `EmptyState`, `Modal`,
   `StatusBadge` and `toast`. No new colours or one-off styles (see
   DESIGN.md). Check it on a phone width and in both themes.
4. **Backend**: `backend/<feature>.go` with `registerXRoutes`, models added
   to `AutoMigrate` (in `main.go` and the test helper), item changes logged
   with `logItemEvent`.
5. **Permission**: a `Perm…` constant, `allPerms`, group defaults, a
   `permRollouts` entry, and labels in the account and admin pages.
6. **Tests**: Go tests for the rules, and `_db_test.go` tests through the
   real routes for the flows (they need `TEST_DATABASE_URL`; see CLAUDE.md).
7. **README**: a short section on what the feature does and who can use it.
8. **Ship**: flip `ready` (delete `ready: false`), make sure the frontend
   builds and every Go test passes.
