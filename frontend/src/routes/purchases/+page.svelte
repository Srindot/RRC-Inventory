<script>
    // Purchase requests: ask the lab to buy something, and follow it through
    // approval, ordering and arrival. Staff with approve_purchases decide,
    // order and receive; receiving restocks a consumable or adds the new
    // items to the inventory. /purchases?id=12 opens one request.
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import { statusLabel } from '$lib/ui/status.js';
    import { onMount } from 'svelte';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { itemHref } from '$lib/items/catalogue.js';
    import IconCart from '@tabler/icons-svelte-runes/icons/shopping-cart';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconTrash from '@tabler/icons-svelte-runes/icons/trash';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';
    import IconExternalLink from '@tabler/icons-svelte-runes/icons/external-link';

    let user = null;
    let tab = 'mine';
    let list = [];
    let loading = true;
    let busy = false;
    let options = { threads: [], all_threads: [], funding_sources: [] };
    let items = []; // the catalogue, to pick what a line restocks
    let filters = { status: '', thread_id: '', funding_source: '' };
    let spending = null;
    let spendRange = { from: '', to: '' };

    // The request form (new or editing a draft)
    let formOpen = false;
    let editingId = 0;
    let form = blankForm();

    // One request in detail
    let detail = null; // { request, actions }
    let detailOpen = false;
    let step = ''; // the action being filled in: approve, reject, order, receive, cancel
    let comment = '';
    let order = { order_ref: '', vendor: '', actual_cost: '' };
    let receipt = {}; // line id -> { quantity, cost }
    let created = []; // items the last receipt made

    const STATUSES = ['submitted', 'approved', 'rejected', 'ordered', 'partially_received', 'received', 'closed', 'withdrawn', 'cancelled'];
    const URGENCY = { low: 'Low', normal: 'Normal', urgent: 'Urgent' };

    $: approver = can(user, 'approve_purchases');
    $: seesAll = approver || can(user, 'view_reports');
    $: requester = can(user, 'request_purchases');
    $: estimate = form.lines.reduce((sum, l) => sum + (Number(l.quantity) || 0) * toPaise(l.unit_cost), 0);
    $: restockable = items.filter((i) => i.kind === 'consumable' || i.kind === 'equipment');

    function blankLine() {
        return { description: '', link: '', vendor: '', quantity: 1, unit_cost: '', item_id: '', into: '' };
    }

    function blankForm() {
        return { reason: '', thread_id: '', funding_source: '', urgency: 'normal', lines: [blankLine()] };
    }

    function toPaise(rupees) {
        const n = parseFloat(String(rupees).replace(/,/g, ''));
        return Number.isFinite(n) ? Math.round(n * 100) : 0;
    }

    function money(paise) {
        return '₹' + ((paise || 0) / 100).toLocaleString('en-IN', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
    }

    function when(iso) {
        return iso ? new Date(iso).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' }) : '';
    }

    function summary(r) {
        const lines = r.lines || [];
        if (!lines.length) return 'Purchase request';
        return lines.length === 1 ? lines[0].description : `${lines[0].description} and ${lines.length - 1} more`;
    }

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        const params = new URLSearchParams(location.search);
        tab = params.get('tab') || (requester ? 'mine' : 'approvals');
        api('/api/purchases/options').then((r) => (r.ok ? r.json() : null)).then((o) => o && (options = o)).catch(() => {});
        fetch('/api/items').then((r) => (r.ok ? r.json() : [])).then((i) => (items = i || [])).catch(() => {});
        await openTab(tab);
        const id = Number(params.get('id'));
        if (id) openDetail(id);
    });

    async function openTab(t) {
        tab = t;
        if (t === 'spending') return loadSpending();
        loading = true;
        const q = new URLSearchParams({ scope: t === 'approvals' ? 'approvals' : t === 'all' ? 'all' : 'mine' });
        if (t === 'all') for (const [k, v] of Object.entries(filters)) if (v) q.set(k, v);
        try {
            const response = await api(`/api/purchases?${q}`);
            const result = await response.json().catch(() => []);
            if (!response.ok) throw new Error(result.error);
            list = result;
        } catch (e) {
            list = [];
            toast.error(e.message || 'Could not load purchase requests. Please try again.');
        } finally {
            loading = false;
        }
    }

    async function loadSpending() {
        const q = new URLSearchParams();
        if (spendRange.from) q.set('from', spendRange.from);
        if (spendRange.to) q.set('to', spendRange.to);
        try {
            const response = await api(`/api/purchases/spending?${q}`);
            const result = await response.json();
            if (!response.ok) throw new Error(result.error);
            spending = result;
        } catch (e) {
            toast.error(e.message || 'Could not add up the spending. Please try again.');
        }
    }

    async function exportCsv() {
        const q = new URLSearchParams();
        for (const [k, v] of Object.entries(filters)) if (v) q.set(k, v);
        try {
            const response = await api(`/api/purchases/export.csv?${q}`);
            if (!response.ok) throw new Error();
            const url = URL.createObjectURL(await response.blob());
            const a = document.createElement('a');
            a.href = url;
            a.download = 'purchase-requests.csv';
            a.click();
            setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch {
            toast.error('Could not export. Please try again.');
        }
    }

    // --- The request form ---

    function newRequest() {
        editingId = 0;
        form = blankForm();
        formOpen = true;
    }

    function editDraft(r) {
        editingId = r.id;
        form = {
            reason: r.reason,
            thread_id: r.thread_id || '',
            funding_source: r.funding_source,
            urgency: r.urgency,
            lines: r.lines.map((l) => ({
                description: l.description,
                link: l.link,
                vendor: l.vendor,
                quantity: l.quantity,
                unit_cost: l.unit_cost_paise ? String(l.unit_cost_paise / 100) : '',
                item_id: l.item_id || '',
                into: l.into
            }))
        };
        detailOpen = false;
        formOpen = true;
    }

    function pickItem(line) {
        const it = items.find((i) => i.ID === Number(line.item_id));
        if (it && !line.description) line.description = it.name;
        form = form;
    }

    async function saveRequest(submit) {
        if (busy) return;
        busy = true;
        const body = {
            reason: form.reason,
            thread_id: form.thread_id ? Number(form.thread_id) : null,
            funding_source: form.funding_source,
            urgency: form.urgency,
            submit,
            lines: form.lines.map((l) => ({
                description: l.description,
                link: l.link,
                vendor: l.vendor,
                quantity: Number(l.quantity) || 0,
                unit_cost_paise: toPaise(l.unit_cost),
                item_id: l.item_id ? Number(l.item_id) : null,
                into: l.item_id ? '' : l.into
            }))
        };
        try {
            const response = await api(editingId ? `/api/purchases/${editingId}` : '/api/purchases', {
                method: editingId ? 'PUT' : 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body)
            });
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                return;
            }
            toast.success(result.message || 'Saved');
            formOpen = false;
            openTab('mine');
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }

    // --- One request ---

    async function openDetail(id) {
        try {
            const response = await api(`/api/purchases/${id}`);
            const result = await response.json().catch(() => ({}));
            if (!response.ok) throw new Error(result.error);
            detail = result;
            step = '';
            comment = '';
            created = [];
            const r = detail.request;
            order = { order_ref: r.order_ref || '', vendor: r.vendor || '', actual_cost: r.actual_cost_paise ? String(r.actual_cost_paise / 100) : '' };
            receipt = {};
            for (const l of r.lines) receipt[l.id] = { quantity: 0, cost: l.actual_unit_cost_paise ? String(l.actual_unit_cost_paise / 100) : '' };
            detailOpen = true;
        } catch (e) {
            toast.error(e.message || 'Could not open the request.');
        }
    }

    async function act(action, body) {
        if (busy) return;
        busy = true;
        const id = detail.request.id;
        try {
            const response = await api(`/api/purchases/${id}/${action}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body || {})
            });
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                return;
            }
            toast.success(result.message || 'Saved');
            const made = result.created_items || [];
            await openDetail(id);
            created = made;
            openTab(tab);
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }

    function sendOrder() {
        act('order', { order_ref: order.order_ref, vendor: order.vendor, actual_cost_paise: order.actual_cost ? toPaise(order.actual_cost) : 0 });
    }

    function sendReceipt() {
        const lines = detail.request.lines
            .map((l) => ({ line_id: l.id, quantity: Number(receipt[l.id]?.quantity) || 0, actual_unit_cost_paise: toPaise(receipt[l.id]?.cost || '') }))
            .filter((l) => l.quantity > 0);
        act('receive', { lines });
    }

    // Why it was cancelled: the comment on the step that cancelled it.
    function cancelReason(r) {
        const e = (r.events || []).filter((x) => x.to === 'cancelled').pop();
        return e?.comment || '';
    }

    function intoLabel(l) {
        if (l.item_id) {
            const it = items.find((i) => i.ID === l.item_id);
            const name = it ? `${it.name}${it.asset_tag ? ` (${it.asset_tag})` : ''}` : `item ${l.item_id}`;
            return it?.kind === 'consumable' ? `Restocks ${name}` : `More of ${name}`;
        }
        return l.into === 'equipment' ? 'New equipment, one asset tag each' : l.into === 'consumable' ? 'New consumable' : 'Not added to the inventory';
    }

    const has = (a) => detail?.actions?.includes(a);
</script>

<svelte:head><title>Purchase Requests · RRC</title></svelte:head>

<PageHeader page="purchases" subtitle="Ask the lab to buy something, then follow it from approval to arrival.">
    <svelte:fragment slot="actions">
        {#if requester}
            <button class="btn btn-primary w-100" type="button" on:click={newRequest}><IconPlus size={18} class="icon" />Ask to buy something</button>
        {/if}
    </svelte:fragment>
</PageHeader>

<ul class="nav nav-tabs mb-3" role="tablist">
    {#each [['mine', 'Your Requests', requester], ['approvals', 'Waiting for You', approver], ['all', 'All Requests', seesAll], ['spending', 'Spending', seesAll]] as [key, label, shown]}
        {#if shown}
            <li class="nav-item" role="presentation">
                <button class="nav-link" class:active={tab === key} type="button" role="tab" aria-selected={tab === key} on:click={() => openTab(key)}>{label}</button>
            </li>
        {/if}
    {/each}
</ul>

{#if tab === 'spending'}
    <div class="card mb-3">
        <div class="card-body">
            <form class="row g-2 align-items-end" on:submit|preventDefault={loadSpending}>
                <div class="col-6 col-md-auto">
                    <label class="form-label" for="sp-from">Approved from</label>
                    <input id="sp-from" class="form-control" type="date" bind:value={spendRange.from} />
                </div>
                <div class="col-6 col-md-auto">
                    <label class="form-label" for="sp-to">To</label>
                    <input id="sp-to" class="form-control" type="date" bind:value={spendRange.to} />
                </div>
                <div class="col-12 col-md-auto"><button class="btn btn-primary w-100" type="submit">Show</button></div>
            </form>
            <div class="form-hint mt-2">Approved counts the actual cost where it is known, otherwise the estimate. Spent counts actual costs only.</div>
        </div>
    </div>
    {#if spending}
        <div class="row row-cards">
            {#each [['By Research Thread', spending.by_thread, 'No research thread'], ['By Funding Source', spending.by_funding, 'No funding source given']] as [title, rows, none]}
                <div class="col-12 col-lg-6">
                    <div class="card">
                        <div class="card-header"><h3 class="card-title">{title}</h3></div>
                        {#if rows.length}
                            <div class="table-responsive">
                                <table class="table table-vcenter card-table">
                                    <thead><tr><th></th><th class="text-end">Requests</th><th class="text-end">Approved</th><th class="text-end">Spent</th></tr></thead>
                                    <tbody>
                                        {#each rows as r}
                                            <tr>
                                                <td>{r.name || none}</td>
                                                <td class="text-end tabular">{r.requests}</td>
                                                <td class="text-end tabular">{money(r.approved_paise)}</td>
                                                <td class="text-end tabular">{money(r.spent_paise)}</td>
                                            </tr>
                                        {/each}
                                    </tbody>
                                    <tfoot>
                                        <tr class="fw-bold">
                                            <td>Total</td><td></td>
                                            <td class="text-end tabular">{money(spending.approved_paise)}</td>
                                            <td class="text-end tabular">{money(spending.spent_paise)}</td>
                                        </tr>
                                    </tfoot>
                                </table>
                            </div>
                        {:else}
                            <EmptyState icon={IconCart} title="Nothing approved in this period" subtitle="Try a wider date range." />
                        {/if}
                    </div>
                </div>
            {/each}
        </div>
    {/if}
{:else}
    {#if tab === 'all'}
        <div class="card mb-3">
            <div class="card-body">
                <form class="row g-2 align-items-end" on:submit|preventDefault={() => openTab('all')}>
                    <div class="col-12 col-sm-6 col-lg">
                        <label class="form-label" for="f-status">Status</label>
                        <select id="f-status" class="form-select" bind:value={filters.status}>
                            <option value="">Any status</option>
                            {#each STATUSES as s}<option value={s}>{statusLabel(s)}</option>{/each}
                        </select>
                    </div>
                    <div class="col-12 col-sm-6 col-lg">
                        <label class="form-label" for="f-thread">Research thread</label>
                        <select id="f-thread" class="form-select" bind:value={filters.thread_id}>
                            <option value="">Any thread</option>
                            <option value="none">No thread</option>
                            {#each options.all_threads as t}<option value={String(t.id)}>{t.name}</option>{/each}
                        </select>
                    </div>
                    <div class="col-12 col-sm-6 col-lg">
                        <label class="form-label" for="f-funding">Funding source</label>
                        <select id="f-funding" class="form-select" bind:value={filters.funding_source}>
                            <option value="">Any funding source</option>
                            {#each options.funding_sources as f}<option value={f}>{f}</option>{/each}
                        </select>
                    </div>
                    <div class="col-12 col-sm-6 col-lg-auto btn-list">
                        <button class="btn btn-primary" type="submit">Filter</button>
                        <button class="btn" type="button" on:click={exportCsv}><IconDownload size={18} class="icon" />Export CSV</button>
                    </div>
                </form>
            </div>
        </div>
    {/if}

    {#if loading}
        <div class="empty"><p class="empty-title">Loading…</p></div>
    {:else if !list.length}
        <EmptyState
            card
            icon={IconCart}
            title={tab === 'approvals' ? 'Nothing waiting for you' : tab === 'all' ? 'No purchase requests found' : 'No purchase requests yet'}
            subtitle={tab === 'mine' ? 'Ask the lab to buy something and it will show here.' : tab === 'all' ? 'Try other filters.' : 'New requests show here when they are sent for approval.'}
        />
    {:else}
        <div class="card">
            <div class="list-group list-group-flush">
                {#each list as r (r.id)}
                    <button class="list-group-item list-group-item-action text-start" type="button" on:click={() => openDetail(r.id)}>
                        <div class="row g-2 align-items-center">
                            <div class="col min-w-0">
                                <div class="text-truncate fw-medium">#{r.id} {summary(r)}</div>
                                <div class="small text-secondary text-truncate">
                                    {#if tab !== 'mine'}{r.requester_name} · {/if}{when(r.created_at)}{#if r.thread_name} · {r.thread_name}{/if}{#if r.funding_source} · {r.funding_source}{/if}
                                </div>
                            </div>
                            <div class="col-auto text-end">
                                <div class="tabular">{money(r.actual_cost_paise || r.estimated_paise)}</div>
                                <div class="d-flex gap-1 justify-content-end mt-1">
                                    {#if r.urgency === 'urgent'}<span class="badge bg-red-lt">Urgent</span>{/if}
                                    <StatusBadge status={r.status} />
                                </div>
                            </div>
                        </div>
                    </button>
                {/each}
            </div>
        </div>
    {/if}
{/if}

<Modal bind:open={formOpen} title={editingId ? `Edit Purchase Request #${editingId}` : 'Ask to Buy Something'} size="xl">
    <form id="purchase-form" on:submit|preventDefault={() => saveRequest(true)}>
        <h3 class="h4">What to Buy</h3>
        {#each form.lines as line, i}
            <div class="border rounded p-3 mb-2">
                <div class="row g-2">
                    <div class="col-12 col-md-6">
                        <label class="form-label required" for="l-desc-{i}">Description</label>
                        <input id="l-desc-{i}" class="form-control" bind:value={line.description} maxlength="200" required placeholder="Arduino Uno R3" />
                    </div>
                    <div class="col-6 col-md-2">
                        <label class="form-label required" for="l-qty-{i}">Quantity</label>
                        <input id="l-qty-{i}" class="form-control" type="number" min="1" max="10000" bind:value={line.quantity} required />
                    </div>
                    <div class="col-6 col-md-4">
                        <label class="form-label" for="l-cost-{i}">Estimated cost each (₹)</label>
                        <input id="l-cost-{i}" class="form-control" inputmode="decimal" bind:value={line.unit_cost} placeholder="1500" />
                    </div>
                    <div class="col-12 col-md-6">
                        <label class="form-label" for="l-link-{i}">Link</label>
                        <input id="l-link-{i}" class="form-control" type="url" bind:value={line.link} maxlength="500" placeholder="https://" />
                    </div>
                    <div class="col-12 col-md-6">
                        <label class="form-label" for="l-vendor-{i}">Vendor</label>
                        <input id="l-vendor-{i}" class="form-control" bind:value={line.vendor} maxlength="200" />
                    </div>
                    <div class="col-12 col-md-6">
                        <label class="form-label" for="l-item-{i}">Restock or add to an item</label>
                        <select id="l-item-{i}" class="form-select" bind:value={line.item_id} on:change={() => pickItem(line)}>
                            <option value="">None: it's something new</option>
                            {#each restockable as it}
                                <option value={it.ID}>{it.name}{it.asset_tag ? ` (${it.asset_tag})` : ''}{it.kind === 'consumable' ? ', consumable' : ''}</option>
                            {/each}
                        </select>
                    </div>
                    {#if !line.item_id}
                        <div class="col-12 col-md-6">
                            <label class="form-label" for="l-into-{i}">When it arrives</label>
                            <select id="l-into-{i}" class="form-select" bind:value={line.into}>
                                <option value="">Don't add it to the inventory</option>
                                <option value="equipment">Add as equipment (an asset tag each)</option>
                                <option value="consumable">Add as a consumable</option>
                            </select>
                        </div>
                    {/if}
                </div>
                {#if form.lines.length > 1}
                    <button class="btn btn-sm btn-ghost-danger mt-2" type="button" on:click={() => (form.lines = form.lines.filter((_, j) => j !== i))}>
                        <IconTrash size={16} class="icon" />Remove line
                    </button>
                {/if}
            </div>
        {/each}
        <button class="btn btn-sm mb-3" type="button" on:click={() => (form.lines = [...form.lines, blankLine()])} disabled={form.lines.length >= 50}>
            <IconPlus size={16} class="icon" />Add another line
        </button>
        <div class="mb-3 text-secondary">Estimated total: <strong class="tabular">{money(estimate)}</strong></div>

        <h3 class="h4">Why and Who Pays</h3>
        <div class="mb-3">
            <label class="form-label required" for="p-reason">Why the lab needs it</label>
            <textarea id="p-reason" class="form-control" rows="3" bind:value={form.reason} maxlength="2000" required></textarea>
        </div>
        <div class="row g-2">
            <div class="col-12 col-md-4">
                <label class="form-label" for="p-thread">Research thread</label>
                <select id="p-thread" class="form-select" bind:value={form.thread_id}>
                    <option value="">None</option>
                    {#each options.threads as t}<option value={t.id}>{t.name}</option>{/each}
                </select>
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="p-funding">Funding source or grant</label>
                <input id="p-funding" class="form-control" list="funding-sources" bind:value={form.funding_source} maxlength="200" />
                <datalist id="funding-sources">
                    {#each options.funding_sources as f}<option value={f}></option>{/each}
                </datalist>
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="p-urgency">Urgency</label>
                <select id="p-urgency" class="form-select" bind:value={form.urgency}>
                    {#each Object.entries(URGENCY) as [value, label]}<option {value}>{label}</option>{/each}
                </select>
            </div>
        </div>
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn" type="button" on:click={() => saveRequest(false)} disabled={busy}>Save draft</button>
        <button class="btn btn-primary" type="submit" form="purchase-form" disabled={busy}>Send for approval</button>
    </svelte:fragment>
</Modal>

<Modal bind:open={detailOpen} title={detail ? `Purchase Request #${detail.request.id}` : 'Purchase Request'} size="lg">
    {#if detail}
        {@const r = detail.request}
        <div class="d-flex flex-wrap gap-2 align-items-center mb-3">
            <StatusBadge status={r.status} />
            {#if r.urgency !== 'normal'}<span class="badge {r.urgency === 'urgent' ? 'bg-red-lt' : 'bg-secondary-lt'}">{URGENCY[r.urgency]}</span>{/if}
            <span class="text-secondary small">Asked by {r.requester_name} on {when(r.created_at)}</span>
        </div>
        <dl class="row mb-3">
            <dt class="col-sm-4">Why</dt>
            <dd class="col-sm-8 pre-line">{r.reason}</dd>
            <dt class="col-sm-4">Research thread</dt>
            <dd class="col-sm-8">{r.thread_name || 'None'}</dd>
            <dt class="col-sm-4">Funding source</dt>
            <dd class="col-sm-8">{r.funding_source || 'Not given'}</dd>
            <dt class="col-sm-4">Estimate</dt>
            <dd class="col-sm-8 tabular">{money(r.estimated_paise)}</dd>
            {#if r.order_ref || r.vendor || r.actual_cost_paise}
                <dt class="col-sm-4">Order</dt>
                <dd class="col-sm-8">
                    {r.order_ref || 'No reference'}{r.vendor ? `, ${r.vendor}` : ''}{#if r.actual_cost_paise}, <span class="tabular">{money(r.actual_cost_paise)}</span>{/if}
                    {#if r.cost_from_receipts}<div class="small text-secondary">Added up from the actual costs entered when things arrived.</div>{/if}
                </dd>
            {/if}
            {#if r.status === 'cancelled' && cancelReason(r)}
                <dt class="col-sm-4">Cancelled because</dt>
                <dd class="col-sm-8 pre-line">{cancelReason(r)}</dd>
            {/if}
            {#if r.decision_comment}
                <dt class="col-sm-4">{r.status === 'rejected' ? 'Declined because' : 'Comment'}</dt>
                <dd class="col-sm-8 pre-line">{r.decision_comment}</dd>
            {/if}
        </dl>

        <div class="table-responsive mb-3">
            <table class="table table-vcenter table-sm">
                <thead>
                    <tr><th>Item</th><th class="text-end">Quantity</th><th class="text-end">Each</th>{#if step === 'receive'}<th>Arrived now</th>{:else}<th class="text-end">Received</th>{/if}</tr>
                </thead>
                <tbody>
                    {#each r.lines as l (l.id)}
                        <tr>
                            <td>
                                <div>
                                    {l.description}
                                    {#if l.link}<a href={l.link} target="_blank" rel="noopener noreferrer nofollow" aria-label="Open the product page"><IconExternalLink size={14} class="icon" /></a>{/if}
                                </div>
                                <div class="small text-secondary">{intoLabel(l)}{l.vendor ? ` · ${l.vendor}` : ''}</div>
                            </td>
                            <td class="text-end tabular">{l.quantity}</td>
                            <td class="text-end tabular">{money(l.actual_unit_cost_paise || l.unit_cost_paise)}</td>
                            {#if step === 'receive'}
                                <td class="receive-cell">
                                    <input class="form-control form-control-sm mb-1" type="number" min="0" max={l.quantity - l.quantity_received}
                                        bind:value={receipt[l.id].quantity} aria-label="How many of {l.description} arrived" disabled={l.quantity_received >= l.quantity} />
                                    <input class="form-control form-control-sm" inputmode="decimal" placeholder="Actual ₹ each" bind:value={receipt[l.id].cost} aria-label="Actual cost each of {l.description}" />
                                </td>
                            {:else}
                                <td class="text-end tabular">{l.quantity_received} of {l.quantity}</td>
                            {/if}
                        </tr>
                    {/each}
                </tbody>
            </table>
        </div>

        {#if created.length}
            <div class="alert alert-success">
                Added to the inventory:
                {#each created as it, i}{i ? ', ' : ' '}<a href={itemHref(it)}>{it.name}{it.asset_tag && !it.name.endsWith(`(${it.asset_tag})`) ? ` (${it.asset_tag})` : ''}</a>{/each}.
                Open each one to add its location and details.
            </div>
        {/if}

        {#if step === 'approve' || step === 'reject' || step === 'cancel'}
            <label class="form-label" for="decision-comment">{step === 'reject' ? 'Why it is declined' : step === 'cancel' ? 'Why it is cancelled' : 'Comment for the requester (optional)'}</label>
            <textarea id="decision-comment" class="form-control mb-2" rows="2" bind:value={comment} maxlength="2000" required={step !== 'approve'}></textarea>
            {#if step === 'cancel'}<div class="form-hint mb-2">The requester is told why. A cancelled request no longer counts towards spending.</div>{/if}
        {:else if step === 'order'}
            <div class="row g-2 mb-2">
                <div class="col-12 col-sm-4">
                    <label class="form-label" for="o-ref">Order reference</label>
                    <input id="o-ref" class="form-control" bind:value={order.order_ref} maxlength="200" />
                </div>
                <div class="col-12 col-sm-4">
                    <label class="form-label" for="o-vendor">Vendor</label>
                    <input id="o-vendor" class="form-control" bind:value={order.vendor} maxlength="200" />
                </div>
                <div class="col-12 col-sm-4">
                    <label class="form-label" for="o-cost">Actual total (₹)</label>
                    <input id="o-cost" class="form-control" inputmode="decimal" bind:value={order.actual_cost} />
                </div>
            </div>
        {/if}

        <details>
            <summary class="text-secondary small">History</summary>
            <ul class="list-unstyled small mt-2 mb-0">
                {#each r.events || [] as e (e.id)}
                    <li class="mb-1">
                        <span class="tabular text-secondary">{when(e.created_at)}</span>
                        {e.actor}: {e.from ? `${e.from.replace(/_/g, ' ')} → ` : ''}{e.to.replace(/_/g, ' ')}{e.comment ? `. ${e.comment}` : ''}
                    </li>
                {/each}
            </ul>
        </details>
    {/if}
    <svelte:fragment slot="footer" let:close>
        {#if step}
            <button class="btn me-auto" type="button" on:click={() => (step = '')}>Back</button>
            {#if step === 'approve'}
                <button class="btn btn-success" type="button" on:click={() => act('approve', { comment })} disabled={busy}>Approve</button>
            {:else if step === 'reject'}
                <button class="btn btn-danger" type="button" on:click={() => act('reject', { comment })} disabled={busy || !comment.trim()}>Decline request</button>
            {:else if step === 'order'}
                <button class="btn btn-primary" type="button" on:click={sendOrder} disabled={busy}>Mark as ordered</button>
            {:else if step === 'receive'}
                <button class="btn btn-primary" type="button" on:click={sendReceipt} disabled={busy}>Record what arrived</button>
            {:else if step === 'cancel'}
                <button class="btn btn-danger" type="button" on:click={() => act('cancel', { comment })} disabled={busy || !comment.trim()}>Cancel request</button>
            {/if}
        {:else}
            <button class="btn me-auto" type="button" on:click={close}>Close</button>
            {#if has('withdraw')}<button class="btn btn-outline-danger" type="button" on:click={() => act('withdraw')} disabled={busy}>Withdraw request</button>{/if}
            {#if has('edit')}<button class="btn" type="button" on:click={() => editDraft(detail.request)}>Edit</button>{/if}
            {#if has('submit')}<button class="btn btn-primary" type="button" on:click={() => act('submit')} disabled={busy}>Send for approval</button>{/if}
            {#if has('reject')}<button class="btn btn-outline-danger" type="button" on:click={() => (step = 'reject')}>Decline</button>{/if}
            {#if has('approve')}<button class="btn btn-success" type="button" on:click={() => (step = 'approve')}>Approve</button>{/if}
            {#if has('order')}<button class="btn btn-primary" type="button" on:click={() => (step = 'order')}>Mark as ordered</button>{/if}
            {#if has('receive')}<button class="btn btn-primary" type="button" on:click={() => (step = 'receive')}>Record what arrived</button>{/if}
            {#if has('cancel')}<button class="btn btn-outline-danger" type="button" on:click={() => (step = 'cancel')}>Cancel request</button>{/if}
            {#if has('close')}<button class="btn" type="button" on:click={() => act('close')} disabled={busy}>Close request</button>{/if}
        {/if}
    </svelte:fragment>
</Modal>

<style>
    .pre-line {
        white-space: pre-line;
        overflow-wrap: anywhere;
    }

    .min-w-0 {
        min-width: 0;
    }

    .receive-cell {
        min-width: 8rem;
    }
</style>
