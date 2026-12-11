<script>
    // Consumables: what is in stock, taking some, and (for inventory
    // managers) restocking, writing off, correcting counts and the reorder
    // list. The server checks every permission; the page only hides buttons.
    import { onMount } from 'svelte';
    import { goto } from '$app/navigation';
    import { page } from '$app/stores';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import IconSearch from '@tabler/icons-svelte-runes/icons/search';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconBasket from '@tabler/icons-svelte-runes/icons/basket';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';
    import IconChecks from '@tabler/icons-svelte-runes/icons/checks';

    let user = null;
    let items = [];
    let reorder = [];
    let threads = [];
    let loaded = false;
    let loadError = '';

    let query = '';
    let stockFilter = 'all'; // all, in_stock, low_stock, out_of_stock
    let locationFilter = '';
    let categoryFilter = '';

    $: staff = can(user, 'manage_inventory');
    $: canTake = can(user, 'borrow_items');
    // all or reorder, from ?view= so the back button and links work
    $: view = staff && $page.url.searchParams.get('view') === 'reorder' ? 'reorder' : 'all';

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        load();
        api('/api/threads')
            .then((r) => (r.ok ? r.json() : []))
            .then((list) => (threads = (list || []).filter((t) => t.mine && t.active)))
            .catch(() => {});
    });

    async function load() {
        loadError = '';
        try {
            const response = await api('/api/consumables');
            if (!response.ok) throw new Error((await response.json().catch(() => ({}))).error);
            items = await response.json();
            if (staff) {
                const r = await api('/api/consumables/reorder');
                if (r.ok) reorder = await r.json();
            }
        } catch (e) {
            loadError = e?.message || 'Could not reach the server. Check your connection.';
        }
        loaded = true;
    }

    function setView(v) {
        const url = new URL($page.url);
        if (v === 'reorder') url.searchParams.set('view', 'reorder');
        else url.searchParams.delete('view');
        goto(url.pathname + url.search, { keepFocus: true, noScroll: true });
    }

    const amount = (n, unit) => (unit ? `${n} ${unit}` : `${n}`);
    const shortDate = (d) => (d ? new Date(d).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }) : '');

    $: locations = [...new Set(items.map((i) => i.location_path).filter(Boolean))].sort();
    $: categories = [...new Set(items.map((i) => i.category).filter(Boolean))].sort();
    $: counts = {
        all: items.length,
        in_stock: items.filter((i) => i.stock_status === 'in_stock').length,
        low_stock: items.filter((i) => i.stock_status === 'low_stock').length,
        out_of_stock: items.filter((i) => i.stock_status === 'out_of_stock').length
    };
    $: needle = query.trim().toLowerCase();
    $: shown = items.filter(
        (i) =>
            (stockFilter === 'all' || i.stock_status === stockFilter) &&
            (!locationFilter || i.location_path === locationFilter || i.location_path?.startsWith(locationFilter + ' › ')) &&
            (!categoryFilter || i.category === categoryFilter) &&
            (!needle ||
                [i.name, i.asset_tag, i.category, i.location_path, i.notes].some((f) => (f || '').toLowerCase().includes(needle)))
    );

    // Replace one item after a change, and refresh the reorder list.
    function updated(item) {
        items = items.map((i) => (i.id === item.id ? item : i));
        if (staff) api('/api/consumables/reorder').then((r) => (r.ok ? r.json() : reorder)).then((list) => (reorder = list));
    }

    // --- Take, restock, adjust ---------------------------------------------

    let action = ''; // take, restock, adjust
    let target = null;
    let modalOpen = false;
    let busy = false;
    let quantity = '';
    let note = '';
    let threadId = '';
    let cost = '';
    let mode = 'write_off';

    function open(kind, item) {
        action = kind;
        target = item;
        quantity = kind === 'adjust' && mode === 'count' ? String(item.stock_level) : '';
        note = '';
        cost = '';
        threadId = '';
        modalOpen = true;
    }

    $: modalTitle = target
        ? { take: `Take ${target.name}`, restock: `Restock ${target.name}`, adjust: `Adjust ${target.name}` }[action]
        : '';

    async function submit() {
        if (busy || !target) return;
        const qty = Number(quantity);
        let body;
        if (action === 'take') body = { quantity: qty, purpose: note, thread_id: threadId ? Number(threadId) : null };
        if (action === 'restock') {
            const paise = cost === '' ? 0 : Math.round(Number(cost) * 100);
            if (!Number.isFinite(paise) || paise < 0) {
                toast.error('Enter the cost in rupees, or leave it empty.');
                return;
            }
            body = { quantity: qty, note, cost_paise: paise };
        }
        if (action === 'adjust') body = { mode, quantity: qty, reason: note };
        busy = true;
        try {
            const response = await api(`/api/consumables/${target.id}/${action}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body)
            });
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                if (result.stock_level !== undefined) updated({ ...target, stock_level: result.stock_level });
                return;
            }
            updated(result.item);
            toast.success(result.message || 'Saved');
            modalOpen = false;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }

    // The export needs the session token, so it is fetched, not linked.
    async function downloadCsv() {
        try {
            const response = await api('/api/consumables/reorder.csv');
            if (!response.ok) throw new Error();
            const url = URL.createObjectURL(await response.blob());
            const a = Object.assign(document.createElement('a'), {
                href: url,
                download: `reorder-list-${new Date().toISOString().slice(0, 10)}.csv`
            });
            a.click();
            setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch {
            toast.error('Could not download the list. Please try again.');
        }
    }
</script>

<svelte:head><title>Consumables · RRC</title></svelte:head>

<PageHeader page="consumables" subtitle="Take what you need. Inventory managers are told when something runs low.">
    <svelte:fragment slot="actions">
        {#if staff}
            <div class="nav nav-segmented w-100" role="group" aria-label="Show">
                <button class="nav-link" class:active={view === 'all'} aria-pressed={view === 'all'} type="button" on:click={() => setView('all')}>
                    All consumables
                </button>
                <button class="nav-link" class:active={view === 'reorder'} aria-pressed={view === 'reorder'} type="button" on:click={() => setView('reorder')}>
                    Needs reordering <span class="badge bg-orange-lt ms-1 tabular">{reorder.length}</span>
                </button>
            </div>
        {/if}
    </svelte:fragment>
</PageHeader>

{#if loadError}
    <div class="alert alert-danger" role="alert">
        <div class="d-flex align-items-center flex-wrap gap-2">
            <div class="flex-fill">{loadError}</div>
            <button class="btn btn-sm btn-outline-danger" type="button" on:click={load}>Try again</button>
        </div>
    </div>
{/if}

{#if view === 'reorder' && staff}
    <div class="card">
        <div class="card-header">
            <h2 class="card-title">Needs Reordering</h2>
            <div class="card-actions btn-list">
                <!-- HOOK(purchase requests): a "Create purchase request" button for the
                     selected rows goes here; the backend hook is in backend/stock.go. -->
                <button class="btn" type="button" on:click={downloadCsv} disabled={!reorder.length}>
                    <IconDownload size={18} class="icon" />Download CSV
                </button>
            </div>
        </div>
        {#if !reorder.length}
            <EmptyState icon={IconChecks} title="Nothing needs reordering">
                Every consumable with a reorder level is above it. Set an item's reorder level when you edit it on the
                <a href="/items?kind=consumable">Inventory</a> page.
            </EmptyState>
        {:else}
            <div class="table-responsive">
                <table class="table table-vcenter card-table">
                    <thead>
                        <tr>
                            <th>Item</th>
                            <th>Location</th>
                            <th class="text-end">In stock</th>
                            <th class="text-end">Reorder level</th>
                            <th class="text-end">Suggested quantity</th>
                            <th>Last restocked</th>
                            <th></th>
                        </tr>
                    </thead>
                    <tbody>
                        {#each reorder as r (r.id)}
                            <tr>
                                <td>
                                    <div class="fw-medium">{r.name}</div>
                                    <div class="text-secondary small">{r.asset_tag || ''}{r.category ? ` · ${r.category}` : ''}</div>
                                </td>
                                <td class="text-secondary">{r.location_path || '—'}</td>
                                <td class="text-end tabular"><StatusBadge status={r.stock_status} label={amount(r.stock_level, r.unit)} /></td>
                                <td class="text-end tabular">{amount(r.reorder_level, r.unit)}</td>
                                <td class="text-end tabular fw-medium">{amount(r.suggested_quantity, r.unit)}</td>
                                <td class="text-secondary">{shortDate(r.last_restocked_at) || 'Never'}</td>
                                <td class="text-end">
                                    <button class="btn btn-sm" type="button" on:click={() => open('restock', r)}>Restock</button>
                                </td>
                            </tr>
                        {/each}
                    </tbody>
                </table>
            </div>
        {/if}
    </div>
{:else}
    <div class="card">
        <div class="card-header flex-column align-items-stretch gap-3">
            <div class="input-icon">
                <span class="input-icon-addon"><IconSearch size={18} class="icon" /></span>
                <input type="search" class="form-control" bind:value={query} placeholder="Name, asset tag, category or location" aria-label="Search" />
                {#if query}
                    <button class="input-icon-addon btn btn-link p-0" type="button" on:click={() => (query = '')} aria-label="Clear search">
                        <IconX size={18} class="icon" />
                    </button>
                {/if}
            </div>
            <div class="d-flex flex-wrap gap-2">
                <div class="overflow-auto">
                    <div class="nav nav-segmented" role="group" aria-label="Stock">
                        {#each [['all', 'All'], ['in_stock', 'In stock'], ['low_stock', 'Low stock'], ['out_of_stock', 'Out of stock']] as [key, label]}
                            <button class="nav-link text-nowrap" class:active={stockFilter === key} aria-pressed={stockFilter === key} type="button" on:click={() => (stockFilter = key)}>
                                {label} <span class="badge bg-secondary-lt ms-1 tabular">{counts[key]}</span>
                            </button>
                        {/each}
                    </div>
                </div>
                {#if locations.length}
                    <select class="form-select w-auto" bind:value={locationFilter} aria-label="Location">
                        <option value="">All locations</option>
                        {#each locations as l}<option value={l}>{l}</option>{/each}
                    </select>
                {/if}
                {#if categories.length}
                    <select class="form-select w-auto" bind:value={categoryFilter} aria-label="Category">
                        <option value="">All categories</option>
                        {#each categories as c}<option value={c}>{c}</option>{/each}
                    </select>
                {/if}
            </div>
        </div>
        {#if !loaded}
            <div class="card-body text-secondary">Loading…</div>
        {:else if !items.length}
            {#if staff}
                <EmptyState icon={IconBasket} title="No consumables yet">
                    Add one on the <a href="/items">Inventory</a> page with the kind Consumable, a unit and a reorder level.
                    <a slot="action" class="btn btn-primary" href="/items">Go to Inventory</a>
                </EmptyState>
            {:else}
                <EmptyState icon={IconBasket} title="No consumables yet" subtitle="The inventory managers haven't added any consumables yet." />
            {/if}
        {:else if !shown.length}
            <EmptyState icon={IconSearch} title="No consumables found" subtitle="Try different search terms or clear the filters." />
        {:else}
            <div class="table-responsive">
                <table class="table table-vcenter card-table">
                    <thead>
                        <tr>
                            <th>Item</th>
                            <th>Location</th>
                            <th class="text-end">In stock</th>
                            <th class="text-end">Reorder level</th>
                            <th>Status</th>
                            <th></th>
                        </tr>
                    </thead>
                    <tbody>
                        {#each shown as item (item.id)}
                            <tr class:table-warning={item.stock_status === 'low_stock'} class:table-danger={item.stock_status === 'out_of_stock'}>
                                <td>
                                    <div class="fw-medium">{item.name}</div>
                                    <div class="text-secondary small">{item.asset_tag || ''}{item.category ? ` · ${item.category}` : ''}</div>
                                </td>
                                <td class="text-secondary">{item.location_path || '—'}</td>
                                <td class="text-end tabular fw-medium">{amount(item.stock_level, item.unit)}</td>
                                <td class="text-end tabular text-secondary">{item.reorder_level ? amount(item.reorder_level, item.unit) : '—'}</td>
                                <td><StatusBadge status={item.stock_status} /></td>
                                <td class="text-end">
                                    <div class="btn-list flex-nowrap justify-content-end">
                                        {#if canTake}
                                            <button class="btn btn-sm btn-primary" type="button" disabled={item.stock_level <= 0} on:click={() => open('take', item)}>Take</button>
                                        {/if}
                                        {#if staff}
                                            <button class="btn btn-sm" type="button" on:click={() => open('restock', item)}>Restock</button>
                                            <button class="btn btn-sm" type="button" on:click={() => open('adjust', item)}>Adjust</button>
                                        {/if}
                                    </div>
                                </td>
                            </tr>
                        {/each}
                    </tbody>
                </table>
            </div>
        {/if}
    </div>
{/if}

<Modal bind:open={modalOpen} title={modalTitle} size="sm">
    {#if target}
        <form id="stock-form" on:submit|preventDefault={submit}>
            <p class="text-secondary">
                In stock: <span class="tabular fw-medium">{amount(target.stock_level, target.unit)}</span>{target.location_path ? ` · ${target.location_path}` : ''}
            </p>
            {#if action === 'adjust'}
                <div class="mb-3">
                    <div class="form-selectgroup w-100">
                        <label class="form-selectgroup-item flex-fill">
                            <input type="radio" class="form-selectgroup-input" bind:group={mode} value="write_off" on:change={() => (quantity = '')} />
                            <span class="form-selectgroup-label">Write off</span>
                        </label>
                        <label class="form-selectgroup-item flex-fill">
                            <input type="radio" class="form-selectgroup-input" bind:group={mode} value="count" on:change={() => (quantity = String(target.stock_level))} />
                            <span class="form-selectgroup-label">Set the count</span>
                        </label>
                    </div>
                </div>
            {/if}
            <div class="mb-3">
                <label class="form-label required" for="stock-qty">
                    {action === 'take' ? 'How many' : action === 'restock' ? 'How many arrived' : mode === 'count' ? 'How many there are' : 'How many to write off'}
                </label>
                <div class="input-group">
                    <!-- svelte-ignore a11y_autofocus (Modal moves focus here when it opens) -->
                    <input id="stock-qty" class="form-control tabular" type="number" inputmode="numeric" required autofocus
                        min={action === 'adjust' && mode === 'count' ? 0 : 1}
                        max={action === 'take' || (action === 'adjust' && mode === 'write_off') ? target.stock_level : undefined}
                        bind:value={quantity} />
                    {#if target.unit}<span class="input-group-text">{target.unit}</span>{/if}
                </div>
            </div>
            {#if action === 'take' && threads.length}
                <div class="mb-3">
                    <label class="form-label" for="stock-thread">Research thread</label>
                    <select id="stock-thread" class="form-select" bind:value={threadId}>
                        <option value="">None</option>
                        {#each threads as t}<option value={String(t.ID)}>{t.name}</option>{/each}
                    </select>
                </div>
            {/if}
            {#if action === 'restock'}
                <div class="mb-3">
                    <label class="form-label" for="stock-cost">Cost</label>
                    <div class="input-group">
                        <span class="input-group-text">₹</span>
                        <input id="stock-cost" class="form-control tabular" type="number" min="0" step="0.01" inputmode="decimal" bind:value={cost} />
                    </div>
                    <div class="form-hint">Optional. What this delivery cost in total.</div>
                </div>
            {/if}
            <div class="mb-0">
                <label class="form-label" class:required={action === 'adjust' && mode === 'write_off'} for="stock-note">
                    {action === 'take' ? 'What it is for' : action === 'restock' ? 'Note' : 'Reason'}
                </label>
                <input id="stock-note" class="form-control" maxlength="300" bind:value={note}
                    required={action === 'adjust' && mode === 'write_off'}
                    placeholder={action === 'take' ? 'Optional' : action === 'restock' ? 'Optional, e.g. the order number' : mode === 'write_off' ? 'e.g. broken, expired' : 'Optional'} />
            </div>
        </form>
    {/if}
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="stock-form" disabled={busy}>
            {action === 'take' ? 'Take' : action === 'restock' ? 'Restock' : mode === 'count' ? 'Save count' : 'Write off'}
        </button>
    </svelte:fragment>
</Modal>
