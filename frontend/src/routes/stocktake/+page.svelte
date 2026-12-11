<script>
    // Stock-takes. Without ?id: start one for a location and see past ones.
    // With ?id: count it. Scan labels (continuous camera or typed tags) or
    // tick items, enter counts for consumables, see what is found, not found
    // yet and belongs elsewhere. Every scan is saved on the server, so a
    // stock-take can be carried on from another device; finishing applies
    // the results once, after one confirmation.
    import { onDestroy, onMount } from 'svelte';
    import { goto } from '$app/navigation';
    import { page } from '$app/stores';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { normaliseTag, tagFromScan } from '$lib/qr.js';
    import QrScanner from '$lib/QrScanner.svelte';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import IconClipboard from '@tabler/icons-svelte-runes/icons/clipboard-check';
    import IconCamera from '@tabler/icons-svelte-runes/icons/camera';
    import IconCameraOff from '@tabler/icons-svelte-runes/icons/camera-off';
    import IconChecks from '@tabler/icons-svelte-runes/icons/checks';

    let user = null;
    let ready = false; // logged in as an inventory manager
    let loadError = '';
    let shownId = -1; // the stock-take (0: the list) the page last loaded

    // ?id= picks the stock-take, so the back link, the menu and the browser's
    // back button all work.
    $: takeId = Number($page.url.searchParams.get('id')) || 0;
    $: if (ready && takeId !== shownId) route(takeId);

    // --- The list --------------------------------------------------------

    let takes = [];
    let locations = [];
    let locationId = '';
    let starting = false;

    // --- One stock-take --------------------------------------------------

    let take = null;
    let lines = [];
    let tab = 'pending';
    let camera = false;
    let manualTag = '';
    let lastScan = null; // { text, tone }
    let counts = {}; // item_id -> typed count
    let refreshTimer;

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        if (!can(user, 'manage_inventory')) {
            loadError = 'Stock-takes are for inventory managers.';
            return;
        }
        ready = true;
    });
    onDestroy(() => clearInterval(refreshTimer));

    function route(id) {
        shownId = id;
        loadError = '';
        clearInterval(refreshTimer);
        camera = false;
        lastScan = null;
        if (id) {
            take = null;
            lines = [];
            counts = {};
            tab = 'pending';
            loadTake();
            // Someone else may be counting the same place on another phone.
            refreshTimer = setInterval(() => take?.status === 'open' && !document.hidden && loadTake(true), 20000);
        } else {
            take = null;
            loadList();
        }
    }

    function go(id) {
        goto(id ? `/stocktake?id=${id}` : '/stocktake');
    }

    async function getJson(path) {
        const response = await api(path);
        const body = await response.json().catch(() => ({}));
        if (!response.ok) throw new Error(body.error || 'Could not load. Please try again.');
        return body;
    }

    async function post(path, body) {
        try {
            const response = await api(path, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body || {})
            });
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                return null;
            }
            return result;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
            return null;
        }
    }

    async function loadList() {
        loadError = '';
        try {
            [takes, locations] = await Promise.all([getJson('/api/stocktakes'), getJson('/api/stocktakes/locations')]);
        } catch (e) {
            loadError = e.message;
        }
    }

    async function start() {
        if (!locationId || starting) return;
        starting = true;
        const result = await post('/api/stocktakes', { location_id: Number(locationId) });
        starting = false;
        if (!result) return;
        if (result.resumed) toast.success('Carrying on with the stock-take already in progress there');
        go(result.id);
    }

    async function loadTake(quiet = false) {
        if (!quiet) loadError = '';
        try {
            const body = await getJson(`/api/stocktakes/${takeId}`);
            take = body.stock_take;
            lines = body.lines || [];
        } catch (e) {
            if (!quiet) loadError = e.message;
        }
    }

    // --- Recording ---------------------------------------------------------

    // Put the server's answer into the list: the new state of the line, or,
    // when the item no longer has a line (removed), drop it.
    function merge(result) {
        if (!result) return null;
        const line = result.line;
        if (result.removed || !line) {
            if (result.item_id) lines = lines.filter((l) => l.item_id !== result.item_id);
            return null;
        }
        const i = lines.findIndex((l) => l.item_id === line.item_id);
        lines = i >= 0 ? lines.map((l, j) => (j === i ? line : l)) : [...lines, line];
        return line;
    }

    async function record(body) {
        return merge(await post(`/api/stocktakes/${takeId}/scan`, body));
    }

    async function scanTag(text) {
        const tag = tagFromScan(text) || normaliseTag(text) || String(text || '').trim();
        if (!tag) return;
        const line = await record({ tag });
        if (!line) {
            lastScan = { text: `${tag} was not recorded.`, tone: 'danger' };
            return;
        }
        if (line.state === 'unexpected') {
            lastScan = { text: `${line.name} belongs in ${line.location_path || 'no location yet'}.`, tone: 'warning' };
        } else if (line.kind === 'consumable' && line.counted_qty === null) {
            lastScan = { text: `Found ${line.name}. Enter how many there are.`, tone: 'info' };
            tab = 'found';
        } else {
            lastScan = { text: `Found ${line.name}.`, tone: 'success' };
        }
    }

    async function submitManual() {
        const text = manualTag;
        manualTag = '';
        await scanTag(text);
    }

    const tick = (line, found) => record({ item_id: line.item_id, found });

    async function saveCount(line) {
        // An emptied number field binds as null (or ''), which Number() would turn into 0.
        const value = counts[line.item_id];
        const n = value === null || value === undefined || value === '' ? NaN : Number(value);
        if (!Number.isInteger(n) || n < 0) {
            toast.error('Enter how many there are, as a whole number.');
            return;
        }
        if (await record({ item_id: line.item_id, count: n })) {
            counts = { ...counts, [line.item_id]: undefined };
            toast.success(`Counted ${line.name}`);
        }
    }

    // --- Finishing ---------------------------------------------------------

    let finishing = false;
    let applying = false;
    let move = {};
    let flag = {};

    function openFinish() {
        move = Object.fromEntries(byState.unexpected.map((l) => [l.item_id, true]));
        flag = Object.fromEntries(missingEquipment.map((l) => [l.item_id, true]));
        finishing = true;
    }

    async function apply() {
        applying = true;
        const result = await post(`/api/stocktakes/${takeId}/apply`, {
            move_item_ids: Object.keys(move).filter((k) => move[k]).map(Number),
            missing_item_ids: Object.keys(flag).filter((k) => flag[k]).map(Number)
        });
        applying = false;
        if (!result) return;
        finishing = false;
        camera = false;
        toast.success('Stock-take applied');
        loadTake();
    }

    let cancelling = false;
    async function cancelTake() {
        if (await post(`/api/stocktakes/${takeId}/cancel`)) {
            cancelling = false;
            toast.success('Stock-take cancelled');
            go(0);
        }
    }

    // --- Derived -----------------------------------------------------------

    $: open = take?.status === 'open';
    $: byState = {
        pending: lines.filter((l) => l.state === 'pending' || l.state === 'missing'),
        found: lines.filter((l) => l.state === 'found'),
        unexpected: lines.filter((l) => l.state === 'unexpected'),
        on_loan: lines.filter((l) => l.state === 'on_loan')
    };
    $: missingEquipment = byState.pending.filter((l) => l.kind !== 'consumable');
    $: uncounted = lines.filter((l) => l.kind === 'consumable' && l.expected && l.counted_qty === null);
    $: countedLines = lines.filter((l) => l.kind === 'consumable' && l.counted_qty !== null);
    $: tabs = [
        ['pending', open ? 'Not found yet' : 'Not found'],
        ['found', 'Found'],
        ['unexpected', 'Belongs elsewhere'],
        ['on_loan', 'On loan']
    ];
    $: shown = byState[tab] || [];
    $: openTakes = takes.filter((t) => t.status === 'open');
    $: pastTakes = takes.filter((t) => t.status !== 'open');

    // The badge words. Once applied, a line keeps what happened to it:
    // flagged as missing, or just not found (or not counted) and left alone.
    function stateLabel(line) {
        if (line.state !== 'pending') return '';
        if (open) return 'Not found yet';
        return line.kind === 'consumable' ? 'Not counted' : 'Not found';
    }

    const amount = (n, unit) => (unit ? `${n} ${unit}` : `${n}`);
    const when = (d) => (d ? new Date(d).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' }) : '');
    const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
</script>

<svelte:head><title>Stock-Takes · RRC</title></svelte:head>

{#if takeId}
    <PageHeader
        page="stocktake"
        title={take ? `Stock-Take of ${take.location_name}` : 'Stock-Take'}
        subtitle={take ? `Started by ${take.started_by} on ${when(take.CreatedAt)}.` : ''}
        back={{ href: '/stocktake', label: 'Stock-Takes' }}
    >
        <svelte:fragment slot="actions">
            {#if open}
                <button class="btn btn-primary w-100" type="button" on:click={openFinish}>Finish stock-take</button>
            {:else if take}
                <StatusBadge status={take.status} />
            {/if}
        </svelte:fragment>
    </PageHeader>
{:else}
    <PageHeader page="stocktake" subtitle="Count a location by scanning what is there. Progress is saved as you go, so you can carry on from your phone." />
{/if}

{#if loadError}
    <div class="alert alert-danger" role="alert">{loadError}</div>
{/if}

{#if !takeId && !loadError}
    <div class="row row-cards">
        <div class="col-12 col-lg-4">
            <div class="card">
                <div class="card-header"><h2 class="card-title">Start a Stock-Take</h2></div>
                <div class="card-body">
                    {#if locations.length}
                        <form on:submit|preventDefault={start}>
                            <label class="form-label" for="st-location">Location</label>
                            <select id="st-location" class="form-select mb-2" bind:value={locationId} required>
                                <option value="" disabled>Choose a location</option>
                                {#each locations as l}<option value={String(l.id)}>{l.path}</option>{/each}
                            </select>
                            <div class="form-hint mb-3">Everything inside it is counted too: a room's shelves and bins.</div>
                            <button class="btn btn-primary w-100" type="submit" disabled={!locationId || starting}>Start stock-take</button>
                        </form>
                    {:else}
                        <p class="text-secondary mb-0">
                            No locations yet. Add the lab's rooms and shelves on the <a href="/locations">Locations</a> page,
                            then give items a location on the <a href="/items">Inventory</a> page.
                        </p>
                    {/if}
                </div>
            </div>
        </div>
        <div class="col-12 col-lg-8">
            {#if openTakes.length}
                <div class="card mb-3">
                    <div class="card-header"><h2 class="card-title">In Progress</h2></div>
                    <div class="list-group list-group-flush">
                        {#each openTakes as t (t.ID)}
                            <a class="list-group-item list-group-item-action d-flex align-items-center gap-2" href="/stocktake?id={t.ID}" on:click|preventDefault={() => go(t.ID)}>
                                <div class="flex-fill">
                                    <div class="fw-medium">{t.location_name}</div>
                                    <div class="text-secondary small">Started by {t.started_by} on {when(t.CreatedAt)}</div>
                                </div>
                                <span class="text-secondary small tabular">{t.done} of {plural(t.lines, 'item')}</span>
                                <StatusBadge status="open" />
                            </a>
                        {/each}
                    </div>
                </div>
            {/if}
            <div class="card">
                <div class="card-header"><h2 class="card-title">Past Stock-Takes</h2></div>
                {#if !pastTakes.length}
                    <EmptyState icon={IconClipboard} title="No stock-takes yet" subtitle="Finished stock-takes and their results are listed here." />
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter card-table">
                            <thead>
                                <tr>
                                    <th>Location</th>
                                    <th>Finished</th>
                                    <th class="text-end">Found</th>
                                    <th class="text-end">Not found</th>
                                    <th class="text-end">Belonged elsewhere</th>
                                    <th class="text-end">Counted</th>
                                    <th>Status</th>
                                </tr>
                            </thead>
                            <tbody>
                                {#each pastTakes as t (t.ID)}
                                    <tr>
                                        <td><a href="/stocktake?id={t.ID}" on:click|preventDefault={() => go(t.ID)}>{t.location_name}</a></td>
                                        <td class="text-secondary">{when(t.finished_at)}{t.finished_by ? ` · ${t.finished_by}` : ''}</td>
                                        <td class="text-end tabular">{t.status === 'applied' ? t.found : '—'}</td>
                                        <td class="text-end tabular">{t.status === 'applied' ? t.missing : '—'}</td>
                                        <td class="text-end tabular">{t.status === 'applied' ? t.unexpected : '—'}</td>
                                        <td class="text-end tabular">{t.status === 'applied' ? t.counted : '—'}</td>
                                        <td><StatusBadge status={t.status} /></td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>
        </div>
    </div>
{:else if take}
    {#if open}
        <div class="card mb-3">
            <div class="card-body">
                <div class="row g-2 align-items-center">
                    <div class="col-12 col-md">
                        <form class="input-group" on:submit|preventDefault={submitManual}>
                            <input class="form-control" bind:value={manualTag} placeholder="Type an asset tag, e.g. RRC-0142" aria-label="Asset tag" autocomplete="off" />
                            <button class="btn" type="submit" disabled={!manualTag.trim()}>Add</button>
                        </form>
                    </div>
                    <div class="col-12 col-md-auto">
                        <button class="btn w-100" type="button" on:click={() => (camera = !camera)}>
                            {#if camera}<IconCameraOff size={18} class="icon" />Stop camera{:else}<IconCamera size={18} class="icon" />Scan with camera{/if}
                        </button>
                    </div>
                </div>
                {#if camera}
                    <div class="mt-3 mx-auto" style="max-width: 420px">
                        <QrScanner continuous active={camera} on:scan={(e) => scanTag(e.detail.text)} label="Camera view for scanning asset tags" />
                    </div>
                {/if}
                {#if lastScan}
                    <div class="alert alert-{lastScan.tone} mt-3 mb-0" role="status">{lastScan.text}</div>
                {/if}
            </div>
        </div>
    {:else if take.status === 'applied'}
        <div class="alert alert-success" role="status">
            Applied by {take.finished_by} on {when(take.finished_at)}: {take.found} found, {take.missing} not found,
            {take.unexpected} belonging elsewhere, {plural(take.counted, 'count')} saved.
        </div>
    {:else}
        <div class="alert alert-secondary" role="status">Cancelled by {take.finished_by} on {when(take.finished_at)}. Nothing was changed.</div>
    {/if}

    <div class="card">
        <div class="card-header">
            <div class="overflow-auto">
                <div class="nav nav-segmented" role="group" aria-label="Show">
                    {#each tabs as [key, label]}
                        <button class="nav-link text-nowrap" class:active={tab === key} aria-pressed={tab === key} type="button" on:click={() => (tab = key)}>
                            {label} <span class="badge bg-secondary-lt ms-1 tabular">{byState[key].length}</span>
                        </button>
                    {/each}
                </div>
            </div>
        </div>
        {#if !shown.length}
            <EmptyState
                icon={IconChecks}
                title={tab === 'pending' ? (lines.length ? 'Everything is found' : 'Nothing is recorded here') : 'Nothing here'}
                subtitle={tab === 'pending' && !lines.length ? (open ? 'No items in the catalogue live at this location. Scan what you find here to list it.' : 'No items were listed here.') : ''}
            >
                <svelte:fragment slot="action">
                    {#if tab === 'pending' && !lines.length && open}<a class="btn" href="/items">Give items a location</a>{/if}
                </svelte:fragment>
            </EmptyState>
        {:else}
            <div class="list-group list-group-flush">
                {#each shown as line (line.item_id)}
                    <div class="list-group-item">
                        <div class="row g-2 align-items-center">
                            {#if open && line.kind !== 'consumable' && line.state !== 'on_loan'}
                                <div class="col-auto">
                                    <input class="form-check-input m-0" type="checkbox" checked={line.found}
                                        aria-label="Found {line.name}" on:change={(e) => tick(line, e.currentTarget.checked)} />
                                </div>
                            {/if}
                            <div class="col">
                                <div class="fw-medium">
                                    <a href="/items/{line.item_id}" class="text-reset">{line.name || 'Deleted item'}</a>
                                </div>
                                <div class="text-secondary small">
                                    {line.asset_tag || ''}
                                    {#if line.state === 'unexpected'} · lives in {line.location_path || 'no location yet'}{/if}
                                    {#if line.state === 'on_loan'} · {line.on_loan} out on loan{/if}
                                    {#if line.kind === 'consumable'} · expected {amount(line.expected_qty, line.unit)}{/if}
                                    {#if line.counted_by} · {line.counted_by}{/if}
                                </div>
                            </div>
                            {#if line.kind === 'consumable' && open}
                                <div class="col-12 col-sm-auto">
                                    <form class="input-group input-group-sm" on:submit|preventDefault={() => saveCount(line)}>
                                        <input class="form-control tabular" style="max-width: 7rem" type="number" min="0" step="1" inputmode="numeric" required
                                            placeholder={line.counted_qty ?? 'Count'} aria-label="How many {line.name}"
                                            bind:value={counts[line.item_id]} />
                                        {#if line.unit}<span class="input-group-text">{line.unit}</span>{/if}
                                        <button class="btn" type="submit">Save</button>
                                    </form>
                                </div>
                            {/if}
                            <div class="col-auto text-end">
                                {#if line.counted_qty !== null}
                                    <span class="tabular fw-medium me-1">{amount(line.counted_qty, line.unit)}</span>
                                {/if}
                                <!-- Applied and left alone: grey (no status of that name, so the default colour) -->
                                <StatusBadge status={line.state === 'pending' && !open ? 'left_as_is' : line.outcome || line.state} label={stateLabel(line)} />
                                {#if open && line.state === 'unexpected'}
                                    <button class="btn btn-sm btn-ghost-secondary ms-1" type="button" on:click={() => tick(line, false)}>Remove</button>
                                {/if}
                            </div>
                        </div>
                    </div>
                {/each}
            </div>
        {/if}
        {#if open}
            <div class="card-footer d-flex">
                <button class="btn btn-ghost-danger ms-auto" type="button" on:click={() => (cancelling = true)}>Cancel stock-take</button>
            </div>
        {/if}
    </div>
{/if}

<Modal bind:open={finishing} title="Finish the Stock-Take" size="lg">
    <p>
        {byState.found.length} found, {byState.pending.length} not found, {byState.unexpected.length} belonging elsewhere,
        {byState.on_loan.length} out on loan.
    </p>
    {#if countedLines.length}
        <h3>Counts to Save</h3>
        <p class="text-secondary">The stock level of each becomes what you counted. Anything taken or restocked since you counted it is kept.</p>
        <ul class="mb-3">
            {#each countedLines as l (l.item_id)}
                <li>{l.name}: {amount(l.counted_qty, l.unit)} <span class="text-secondary">(was {amount(l.stock_at_count, l.unit)})</span></li>
            {/each}
        </ul>
    {/if}
    {#if uncounted.length}
        <div class="alert alert-warning">{plural(uncounted.length, 'consumable')} not counted: {uncounted.map((l) => l.name).join(', ')}. Their stock levels stay as they are.</div>
    {/if}
    {#if byState.unexpected.length}
        <h3>Move Here</h3>
        <p class="text-secondary">These were found here but belong elsewhere. Ticked ones are moved to {take?.location_name}.</p>
        {#each byState.unexpected as l (l.item_id)}
            <label class="form-check">
                <input class="form-check-input" type="checkbox" bind:checked={move[l.item_id]} />
                <span class="form-check-label">{l.name} <span class="text-secondary">· from {l.location_path || 'no location'}</span></span>
            </label>
        {/each}
    {/if}
    {#if missingEquipment.length}
        <h3 class="mt-3">Mark as Missing</h3>
        <p class="text-secondary">These were not found. Ticked ones are marked missing, and the inventory managers see it on the item.</p>
        {#each missingEquipment as l (l.item_id)}
            <label class="form-check">
                <input class="form-check-input" type="checkbox" bind:checked={flag[l.item_id]} />
                <span class="form-check-label">{l.name} <span class="text-secondary">· {l.asset_tag || ''}</span></span>
            </label>
        {/each}
    {/if}
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Keep counting</button>
        <button class="btn btn-primary" type="button" on:click={apply} disabled={applying}>Apply results</button>
    </svelte:fragment>
</Modal>

<Modal bind:open={cancelling} title="Cancel the Stock-Take" tone="danger" role="alertdialog" size="sm">
    <p class="mb-0">Nothing you counted is saved to the items. You can start a new stock-take of this location later.</p>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Keep it</button>
        <button class="btn btn-danger" type="button" on:click={cancelTake}>Cancel stock-take</button>
    </svelte:fragment>
</Modal>
