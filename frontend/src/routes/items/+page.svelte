<script>
    // The catalogue: every item, where it lives, its status, who has it right
    // now and any reported problem. Search by name, asset tag, serial number
    // or category; filter by category, location, status and kind. Each item
    // opens its own page (/items/[ref]). Inventory managers add items and
    // reach the locations, labels and import pages from here.
    import { onMount } from 'svelte';
    import { browser } from '$app/environment';
    import { goto } from '$app/navigation';
    import { page } from '$app/stores';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { handoverRequest } from '$lib/handover.js';
    import { cleanTag } from '$lib/qr.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import ItemForm from '$lib/items/ItemForm.svelte';
    import LocationSelect from '$lib/items/LocationSelect.svelte';
    import { CATALOGUE_API, ITEM_STATUSES, KINDS, call, itemHref, itemKey, outCount } from '$lib/items/catalogue.js';
    import IconBorrow from '@tabler/icons-svelte-runes/icons/package-export';
    import IconOut from '@tabler/icons-svelte-runes/icons/arrow-up-right';
    import IconHourglass from '@tabler/icons-svelte-runes/icons/hourglass';
    import IconSearch from '@tabler/icons-svelte-runes/icons/search';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconCheck from '@tabler/icons-svelte-runes/icons/check';
    import IconAlert from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconFlag from '@tabler/icons-svelte-runes/icons/flag';
    import IconBox from '@tabler/icons-svelte-runes/icons/box';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconHome from '@tabler/icons-svelte-runes/icons/home';
    import IconHand from '@tabler/icons-svelte-runes/icons/hand-stop';
    import IconHandoff from '@tabler/icons-svelte-runes/icons/arrows-exchange';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconPin from '@tabler/icons-svelte-runes/icons/map-pin';
    import IconQrcode from '@tabler/icons-svelte-runes/icons/qrcode';
    import IconUpload from '@tabler/icons-svelte-runes/icons/file-upload';
    import IconSitemap from '@tabler/icons-svelte-runes/icons/sitemap';

    let user = null;
    let items = [];
    let locations = [];
    let pendingLoans = [];
    let query = '';
    let category = '';
    let locationId = 0;
    let status = 'in_use'; // in_use (everything but retired), '' (all) or a status
    let kind = '';
    let show_ = 'all'; // all | free | out | issues
    let loading = true;
    let issueFor = null;
    let issueText = '';
    let adding = false;

    $: manager = can(user, 'manage_inventory');
    $: categories = [...new Set(items.map((i) => i.category).filter(Boolean))].sort((a, b) => a.localeCompare(b));
    $: insideLocation = locationId ? within(locationId) : null;

    const freeOf = (i) => (i.total_quantity ? (i.free ?? Math.max(i.total_quantity - outCount(i), 0)) : outCount(i) ? 0 : 1);

    // A location and everything inside it
    function within(id) {
        const set = new Set([Number(id)]);
        let grew = true;
        while (grew) {
            grew = false;
            for (const l of locations) if (l.parent_id && set.has(l.parent_id) && !set.has(l.ID)) (set.add(l.ID), (grew = true));
        }
        return set;
    }

    function matchesQuery(i, q) {
        if (!q) return true;
        const tag = cleanTag(q);
        if (tag && i.asset_tag === tag) return true;
        const lower = q.toLowerCase();
        const key = itemKey(q);
        return (
            [i.name, i.asset_tag, i.serial_number, i.category, i.manufacturer, i.model_number, i.location_path, i.home_lab, i.notes]
                .some((f) => (f || '').toLowerCase().includes(lower)) ||
            (key && itemKey(i.name).includes(key)) ||
            i.out.some((l) => (l.borrower_name || '').toLowerCase().includes(lower))
        );
    }

    // Everything but the free / out / problems toggle, so its counts follow the other filters
    $: base = items.filter((i) => {
        if (category && i.category !== category) return false;
        if (kind && i.kind !== kind) return false;
        if (status === 'in_use' ? i.status === 'retired' : status && i.status !== status) return false;
        if (insideLocation && !insideLocation.has(i.location_id)) return false;
        return matchesQuery(i, query.trim());
    });
    $: counts = {
        all: base.length,
        free: base.filter((i) => freeOf(i) > 0).length,
        out: base.filter((i) => outCount(i) > 0).length,
        issues: base.filter((i) => i.issue || i.status === 'needs_repair' || i.status === 'out_of_service').length
    };
    $: shown = base.filter((i) => {
        if (show_ === 'free') return freeOf(i) > 0;
        if (show_ === 'out') return outCount(i) > 0;
        if (show_ === 'issues') return i.issue || i.status === 'needs_repair' || i.status === 'out_of_service';
        return true;
    });
    $: filtered = query.trim() || category || locationId || status !== 'in_use' || kind || show_ !== 'all';

    // /items?q=…&category=…&location=…&status=…&kind=… opens the list already filtered
    let readUrl = false;
    $: if (browser && !readUrl) {
        const p = $page.url.searchParams;
        query = p.get('q') ?? '';
        category = p.get('category') ?? '';
        locationId = Number(p.get('location')) || 0;
        status = p.get('status') ?? 'in_use';
        kind = p.get('kind') ?? '';
        readUrl = true;
    }

    onMount(async () => {
        user = getUser();
        load();
        user = await refreshUser();
        if (can(user, 'approve_loans')) loadPending();
    });

    async function load() {
        loading = true;
        const [itemsRes, locRes] = await Promise.all([call(`${CATALOGUE_API}/items`), call(`${CATALOGUE_API}/locations`)]);
        if (itemsRes.ok) items = itemsRes.data;
        else toast.error('Could not load the catalogue. Please refresh the page.');
        if (locRes.ok) locations = locRes.data;
        loading = false;
    }

    async function loadPending() {
        const response = await api('/api/loans/pending').catch(() => null);
        if (response?.ok) pendingLoans = await response.json();
    }

    async function post(path, body, after) {
        if (!user) {
            location.href = loginUrl();
            return;
        }
        const { ok, status: code, data } = await call(path, { json: body || {} });
        if (code === 401) {
            location.href = loginUrl();
            return;
        }
        if (ok) {
            toast.success(data.message || 'Saved');
            after?.();
        } else toast.error(data.error);
    }

    function takeOver(item, loan) {
        if (!user) {
            location.href = loginUrl();
            return;
        }
        const body = handoverRequest(user, loan, item.name);
        if (body) post(`/api/loans/${loan.ID}/handover`, body, load);
    }

    function saveIssue(item, text) {
        post(`/api/items/${item.ID}/issue`, { issue: text }, () => {
            issueFor = null;
            load();
        });
    }

    function decide(loan, decision) {
        post(`/api/loans/${loan.ID}/${decision}`, {}, () => {
            loadPending();
            load();
        });
    }

    function clearFilters() {
        query = '';
        category = '';
        locationId = 0;
        status = 'in_use';
        kind = '';
        show_ = 'all';
    }

    const since = (d) => new Date(d).toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
    const borrowable = (item) => !['retired', 'out_of_service'].includes(item.status);
</script>

<svelte:head><title>Inventory · RRC</title></svelte:head>

{#snippet availability(item)}
    {@const out = outCount(item)}
    {#if item.kind === 'consumable'}
        <span class="badge text-nowrap {item.reorder_level && item.stock_level <= item.reorder_level ? 'bg-orange-lt' : 'bg-secondary-lt'}">
            {item.stock_level} {item.unit || 'in stock'}
        </span>
    {:else if item.total_quantity}
        {@const free = item.free ?? Math.max(item.total_quantity - out, 0)}
        <span class="badge text-nowrap {free > 0 ? 'bg-success-lt' : 'bg-danger-lt'}">{free} of {item.total_quantity} free</span>
    {:else}
        <span class="badge text-nowrap {out ? 'bg-danger-lt' : 'bg-success-lt'}">{out ? `${out} out` : 'In the lab'}</span>
    {/if}
{/snippet}

{#snippet where(item)}
    <div class="d-flex align-items-center gap-1 small text-secondary mt-1 text-break">
        <IconPin size={14} class="icon flex-shrink-0" />{item.location_path || item.home_lab || 'Location not set'}
    </div>
{/snippet}

{#snippet title(item)}
    <a class="fw-medium text-break text-reset" href={itemHref(item)}>{item.name}</a>
    <div class="d-flex flex-wrap align-items-center gap-1 mt-1">
        {#if item.asset_tag}<span class="badge bg-secondary-lt font-monospace">{item.asset_tag}</span>{/if}
        {#if item.category}<span class="badge bg-azure-lt">{item.category}</span>{/if}
        {#if item.status && item.status !== 'working'}<StatusBadge status={item.status} />{/if}
        {#if item.tracked}<span class="badge bg-primary-lt"><IconLock size={12} class="icon me-1" />Tracked</span>{/if}
        {#if item.lab_only}<span class="badge bg-warning-lt"><IconHome size={12} class="icon me-1" />Lab only</span>{/if}
        {#if item.needs_approval}<span class="badge bg-pink-lt"><IconHand size={12} class="icon me-1" />Needs approval</span>{/if}
    </div>
{/snippet}

{#snippet issueBlock(item)}
    {#if item.issue}
        <div class="alert alert-warning py-2 px-3 mb-0 mt-2">
            <div class="d-flex align-items-start gap-2">
                <IconAlert size={18} class="icon alert-icon flex-shrink-0 mt-1" />
                <div class="flex-fill min-w-0">
                    <div class="fw-bold small">Reported problem</div>
                    <div class="small text-break">{item.issue} <span class="text-secondary">· {item.issue_reported_by}</span></div>
                </div>
                {#if user}
                    <button
                        class="btn btn-sm btn-outline-secondary flex-shrink-0"
                        type="button"
                        on:click={() => confirm(`Mark the problem with ${item.name} as fixed?`) && saveIssue(item, '')}
                    >Mark as fixed</button>
                {/if}
            </div>
        </div>
    {/if}
{/snippet}

{#snippet holders(item)}
    {#each item.out as loan (loan.ID)}
        <div class="d-flex flex-wrap align-items-center justify-content-between gap-2 py-1">
            <div class="min-w-0">
                <div class="d-flex flex-wrap align-items-center gap-1">
                    <strong>{loan.borrower_name || 'Someone'}</strong>
                    {#if loan.quantity_borrowed > 1}<span class="tabular text-secondary">({loan.quantity_borrowed})</span>{/if}
                    {#if loan.status === 'pending'}<StatusBadge status="pending" />{/if}
                    {#if loan.overdue}<StatusBadge status="overdue" label="Overdue{loan.days_overdue ? ` ${loan.days_overdue}d` : ''}" />{/if}
                </div>
                <div class="small text-secondary tabular">since {since(loan.CreatedAt)}, due {loan.expected_return_date}</div>
            </div>
            {#if loan.status === 'active' && (!user || loan.user_id !== user.id)}
                <button class="btn btn-sm btn-outline-secondary" type="button" on:click={() => takeOver(item, loan)}>
                    <IconHandoff size={16} class="icon" /> I have this now
                </button>
            {/if}
        </div>
    {/each}
{/snippet}

{#snippet actions(item)}
    {#if issueFor === item.ID}
        <form class="d-flex flex-wrap gap-2" on:submit|preventDefault={() => saveIssue(item, issueText)}>
            <input
                class="form-control flex-fill issue-input"
                bind:value={issueText}
                maxlength="300"
                placeholder="What's wrong? e.g. USB port loose"
                required
                aria-label="Describe the problem"
            />
            <div class="btn-list flex-nowrap">
                <button class="btn btn-primary" type="submit">Report</button>
                <button class="btn btn-outline-secondary" type="button" on:click={() => (issueFor = null)}>Cancel</button>
            </div>
        </form>
    {:else}
        <div class="btn-list flex-nowrap justify-content-md-end">
            {#if borrowable(item) && item.kind !== 'consumable'}
                <a class="btn btn-primary" href="/?view=borrow&item={item.ID}">
                    <IconBorrow size={18} class="icon" /> Borrow
                </a>
            {/if}
            <button class="btn btn-outline-secondary" type="button" on:click={() => { issueFor = item.ID; issueText = ''; }}>
                <IconFlag size={18} class="icon" /> Report a problem
            </button>
        </div>
    {/if}
{/snippet}

<PageHeader page="inventory" subtitle="Every item in the lab, where it lives, who has it right now and any reported problem." actionsClass="col-12 col-md-auto ms-auto">
    <div slot="actions" class="btn-list">
        {#if manager}
            <button class="btn btn-primary flex-fill" type="button" on:click={() => (adding = true)}>
                <IconPlus size={18} class="icon" /> Add item
            </button>
            <a class="btn flex-fill" href="/locations"><IconSitemap size={18} class="icon" /> Locations</a>
            <a class="btn flex-fill" href="/labels"><IconQrcode size={18} class="icon" /> Labels</a>
            <a class="btn flex-fill" href="/items/import"><IconUpload size={18} class="icon" /> Import</a>
        {:else}
            <a class="btn btn-primary w-100" href="/?view=borrow">
                <IconBorrow size={18} class="icon" /> Borrow something
            </a>
        {/if}
    </div>
</PageHeader>

{#if pendingLoans.length}
    <section class="card mb-3">
        <div class="card-status-top bg-warning"></div>
        <div class="card-header">
            <h3 class="card-title d-flex align-items-center gap-2">
                <IconHourglass size={18} class="icon text-warning" /> Waiting for Your Approval
            </h3>
            <div class="card-actions"><span class="badge bg-warning-lt">{pendingLoans.length}</span></div>
        </div>
        <div class="list-group list-group-flush">
            {#each pendingLoans as loan (loan.ID)}
                <div class="list-group-item">
                    <div class="row g-2 align-items-center">
                        <div class="col-12 col-md">
                            <strong>{loan.borrower_name || 'Someone'}</strong>
                            <span class="text-secondary">wants</span>
                            <span class="tabular">{loan.quantity_borrowed} ×</span>
                            {loan.item_name}
                            <span class="text-secondary">until</span>
                            <span class="tabular">{loan.expected_return_date}</span>
                        </div>
                        <div class="col-12 col-md-auto">
                            <div class="btn-list">
                                {#if loan.user_id !== user?.id}
                                    <button class="btn btn-success" type="button" on:click={() => decide(loan, 'approve')}>Approve</button>
                                {/if}
                                <button class="btn btn-outline-danger" type="button" on:click={() => decide(loan, 'reject')}>Decline</button>
                            </div>
                        </div>
                    </div>
                </div>
            {/each}
        </div>
    </section>
{/if}

<div class="card">
    <div class="card-header flex-column align-items-stretch gap-3">
        <div class="input-icon">
            <span class="input-icon-addon"><IconSearch size={18} class="icon" /></span>
            <input
                type="search"
                class="form-control"
                bind:value={query}
                placeholder="Search names, asset tags, serial numbers, categories or people"
                aria-label="Search"
            />
            {#if query}
                <button class="input-icon-addon clear-btn btn btn-link p-0" type="button" on:click={() => (query = '')} aria-label="Clear search">
                    <IconX size={18} class="icon" />
                </button>
            {/if}
        </div>
        <div class="row g-2">
            <div class="col-6 col-lg-3">
                <label class="visually-hidden" for="f-category">Category</label>
                <select id="f-category" class="form-select" bind:value={category}>
                    <option value="">Every category</option>
                    {#each categories as c}<option value={c}>{c}</option>{/each}
                </select>
            </div>
            <div class="col-6 col-lg-3">
                <label class="visually-hidden" for="f-location">Location</label>
                <LocationSelect id="f-location" bind:value={locationId} {locations} none="Every location" />
            </div>
            <div class="col-6 col-lg-3">
                <label class="visually-hidden" for="f-status">Status</label>
                <select id="f-status" class="form-select" bind:value={status}>
                    <option value="in_use">In use (not retired)</option>
                    <option value="">Every status</option>
                    {#each ITEM_STATUSES as s}<option value={s.value}>{s.label}</option>{/each}
                </select>
            </div>
            <div class="col-6 col-lg-3">
                <label class="visually-hidden" for="f-kind">Kind</label>
                <select id="f-kind" class="form-select" bind:value={kind}>
                    <option value="">Equipment and consumables</option>
                    {#each KINDS as k}<option value={k.value}>{k.label}</option>{/each}
                </select>
            </div>
        </div>
        <div class="filter-scroll">
            <div class="nav nav-segmented" role="group" aria-label="Show">
                <button class="nav-link" class:active={show_ === 'all'} aria-pressed={show_ === 'all'} type="button" on:click={() => (show_ = 'all')}>
                    All <span class="badge bg-secondary-lt ms-1 tabular">{counts.all}</span>
                </button>
                <button class="nav-link" class:active={show_ === 'free'} aria-pressed={show_ === 'free'} type="button" on:click={() => (show_ = 'free')}>
                    <IconCheck size={16} class="icon me-1 text-success" />Available <span class="badge bg-secondary-lt ms-1 tabular">{counts.free}</span>
                </button>
                <button class="nav-link" class:active={show_ === 'out'} aria-pressed={show_ === 'out'} type="button" on:click={() => (show_ = 'out')}>
                    <IconOut size={16} class="icon me-1 text-info" />Borrowed <span class="badge bg-secondary-lt ms-1 tabular">{counts.out}</span>
                </button>
                <button class="nav-link" class:active={show_ === 'issues'} aria-pressed={show_ === 'issues'} type="button" on:click={() => (show_ = 'issues')}>
                    <IconAlert size={16} class="icon me-1 text-warning" />Problems <span class="badge bg-secondary-lt ms-1 tabular">{counts.issues}</span>
                </button>
            </div>
        </div>
    </div>

    {#if loading}
        <div class="card-body text-secondary">Loading…</div>
    {:else if items.length === 0}
        <EmptyState icon={IconBox} title="No items yet" subtitle="Items appear here as people borrow them or staff add them." />
    {:else if shown.length === 0}
        <EmptyState icon={IconSearch} title="No items found" subtitle="Try different search terms or clear the filters.">
            <button slot="action" class="btn btn-outline-primary" type="button" on:click={clearFilters}>Clear filters</button>
        </EmptyState>
    {:else}
        {#if filtered}
            <div class="card-body border-bottom py-2 small text-secondary">
                Showing <span class="tabular">{shown.length}</span> of <span class="tabular">{items.length}</span> items ·
                <button class="btn btn-link btn-sm p-0 align-baseline" type="button" on:click={clearFilters}>Clear filters</button>
            </div>
        {/if}

        <!-- Desktop: one table row per item -->
        <div class="table-responsive d-none d-md-block">
            <table class="table table-vcenter card-table">
                <thead>
                    <tr>
                        <th>Item</th>
                        <th>Available</th>
                        <th>Who has it</th>
                        <th class="w-1"><span class="visually-hidden">Actions</span></th>
                    </tr>
                </thead>
                <tbody>
                    {#each shown as item (item.ID)}
                        <tr class="align-top">
                            <td class="item-col">
                                {@render title(item)}
                                {@render where(item)}
                                {@render issueBlock(item)}
                            </td>
                            <td>{@render availability(item)}</td>
                            <td class="holders-col">
                                {#if item.out.length}
                                    {@render holders(item)}
                                {:else}
                                    <span class="text-secondary">-</span>
                                {/if}
                            </td>
                            <td class="text-end">
                                {#if issueFor !== item.ID}{@render actions(item)}{/if}
                            </td>
                        </tr>
                        {#if issueFor === item.ID}
                            <tr>
                                <td colspan="4" class="bg-surface-secondary">{@render actions(item)}</td>
                            </tr>
                        {/if}
                    {/each}
                </tbody>
            </table>
        </div>

        <!-- Phones: one stacked card per item -->
        <div class="list-group list-group-flush d-md-none">
            {#each shown as item (item.ID)}
                <div class="list-group-item">
                    <div class="d-flex align-items-start justify-content-between gap-2">
                        <div class="min-w-0">{@render title(item)}</div>
                        {@render availability(item)}
                    </div>
                    {@render where(item)}
                    {@render issueBlock(item)}
                    {#if item.out.length}
                        <div class="subheader mt-3 mb-1">Who has it</div>
                        {@render holders(item)}
                    {/if}
                    <div class="mt-3 phone-actions">{@render actions(item)}</div>
                </div>
            {/each}
        </div>
    {/if}
</div>

{#if manager}
    <ItemForm bind:open={adding} {locations} {categories} on:saved={(e) => goto(itemHref(e.detail))} />
{/if}

<style>
    .filter-scroll {
        max-width: 100%;
        overflow-x: auto;
    }

    .filter-scroll .nav-link {
        white-space: nowrap;
    }

    .clear-btn {
        left: auto;
        right: 0;
        pointer-events: auto;
        color: var(--tblr-secondary-color);
    }

    .item-col {
        min-width: 16rem;
    }

    .holders-col {
        min-width: 14rem;
    }

    .issue-input {
        min-width: 12rem;
    }

    .min-w-0 {
        min-width: 0;
    }

    .phone-actions :global(.btn-list) {
        flex-wrap: wrap !important;
    }

    .phone-actions :global(.btn-list .btn) {
        flex: 1 1 auto;
    }
</style>
