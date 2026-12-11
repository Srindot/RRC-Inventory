<script>
    // One item: photo, details, where it lives, who has it, documents and its
    // history. /items/42 and /items/RRC-0042 both work; quick jump and QR
    // scans land here.
    //
    // Other features add cards and detail lines through lib/items/sections.js
    // (ITEM_CARDS, ITEM_FACTS) rather than by editing this page.
    import { onMount } from 'svelte';
    import { goto } from '$app/navigation';
    import { page } from '$app/stores';
    import { can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { qrSvg, tagUrl } from '$lib/qr.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import ItemForm from '$lib/items/ItemForm.svelte';
    import { cardsFor, facts } from '$lib/items/sections.js';
    import { CATALOGUE_API, EVENT_LABELS, KINDS, call, dateTime, downloadFile, formatRupees, outCount, photoUrl, shortDate } from '$lib/items/catalogue.js';
    import { handoverRequest } from '$lib/handover.js';
    import IconBorrow from '@tabler/icons-svelte-runes/icons/package-export';
    import IconReturn from '@tabler/icons-svelte-runes/icons/package-import';
    import IconPencil from '@tabler/icons-svelte-runes/icons/pencil';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconArchive from '@tabler/icons-svelte-runes/icons/archive';
    import IconPhoto from '@tabler/icons-svelte-runes/icons/photo';
    import IconUpload from '@tabler/icons-svelte-runes/icons/upload';
    import IconTrash from '@tabler/icons-svelte-runes/icons/trash';
    import IconFile from '@tabler/icons-svelte-runes/icons/file-text';
    import IconLink from '@tabler/icons-svelte-runes/icons/link';
    import IconHistory from '@tabler/icons-svelte-runes/icons/history';
    import IconAlert from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconBan from '@tabler/icons-svelte-runes/icons/ban';
    import IconFlag from '@tabler/icons-svelte-runes/icons/flag';
    import IconPin from '@tabler/icons-svelte-runes/icons/map-pin';
    import IconHandoff from '@tabler/icons-svelte-runes/icons/arrows-exchange';
    import IconQuestion from '@tabler/icons-svelte-runes/icons/help-circle';
    import IconChevron from '@tabler/icons-svelte-runes/icons/chevron-right';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconEye from '@tabler/icons-svelte-runes/icons/eye';

    let user = null;
    let detail = null;
    let notFound = false;
    let loading = true;
    let editing = false;
    let qr = '';
    let events = [];
    let historyPage = 0;
    let historyTotal = 0;
    let historyLoading = false;
    let issueText = '';
    let reporting = false;
    let addingDoc = false;
    let docMode = 'file';
    let docTitle = '';
    let docUrl = '';
    let docFile = null;
    let docStaffOnly = true;
    let docSaving = false;
    let photoInput;
    let loadedRef = null;

    // /items/42 is an ID (links on the site use IDs), /items/RRC-0042 a tag;
    // /items/tag?tag=LAB/7 opens a tag holding a "/", which no path can carry.
    $: ref = $page.params.ref;
    $: tagParam = $page.url.searchParams.get('tag') || '';
    $: lookup = tagParam
        ? `${CATALOGUE_API}/items/tag?tag=${encodeURIComponent(tagParam)}`
        : `${CATALOGUE_API}/items/${encodeURIComponent(ref)}${/^\d+$/.test(ref) ? '?by=id' : ''}`;
    $: if (ref && lookup !== loadedRef) {
        loadedRef = lookup;
        load(true);
    }
    $: item = detail?.item;
    $: manager = can(user, 'manage_inventory');
    $: mine = item && user ? item.out.filter((l) => l.user_id === user.id && l.status === 'active') : [];
    $: active = item ? item.out.filter((l) => l.status === 'active') : [];
    $: pending = item ? item.out.filter((l) => l.status === 'pending') : [];
    $: blocked = detail?.borrow?.blocked || '';
    $: warning = detail?.borrow?.warning || '';

    // Built-in cards and any added through sections.js, in one order
    const MAIN = [{ key: 'documents', order: 10 }, { key: 'history', order: 20 }];
    $: mainCards = [...MAIN, ...cardsFor('main')].sort((a, b) => (a.order ?? 50) - (b.order ?? 50));
    $: sideCards = cardsFor('side');
    const extraFacts = facts();

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        // Borrow availability can depend on who is asking
        if (user && detail) load(false);
    });

    async function load(resetHistory) {
        loading = !detail || resetHistory;
        const { ok, status, data } = await call(lookup);
        loading = false;
        if (!ok) {
            notFound = status === 404;
            if (!notFound) toast.error(data.error);
            detail = null;
            return;
        }
        notFound = false;
        detail = data;
        qr = data.item.asset_tag ? await qrSvg(tagUrl(data.item.asset_tag)) : '';
        if (resetHistory) {
            events = [];
            historyPage = 0;
            moreHistory();
        }
    }

    async function reload() {
        await load(false);
        events = [];
        historyPage = 0;
        await moreHistory();
    }

    async function moreHistory() {
        if (!detail) return;
        historyLoading = true;
        const next = historyPage + 1;
        const { ok, data } = await call(`${CATALOGUE_API}/items/${detail.item.ID}/history?by=id&page=${next}&per=15`);
        historyLoading = false;
        if (!ok) return;
        events = [...events, ...data.events];
        historyTotal = data.total;
        historyPage = next;
    }

    function needLogin() {
        if (user) return false;
        location.href = loginUrl();
        return true;
    }

    async function returnLoan(loan) {
        if (needLogin()) return;
        if (!confirm(`Return ${loan.quantity_borrowed > 1 ? `${loan.quantity_borrowed} × ` : ''}${item.name}?`)) return;
        const { ok, data } = await call(`/api/return/${loan.ID}`, { json: {} });
        ok ? toast.success(data.message || 'Returned') : toast.error(data.error);
        if (ok) reload();
    }

    async function takeOver(loan) {
        if (needLogin()) return;
        const body = handoverRequest(user, loan, item.name);
        if (!body) return;
        const { ok, data } = await call(`/api/loans/${loan.ID}/handover`, { json: body });
        ok ? toast.success(data.message || 'Saved') : toast.error(data.error);
        if (ok) reload();
    }

    async function saveIssue(text) {
        if (needLogin()) return;
        const { ok, data } = await call(`/api/items/${item.ID}/issue`, { json: { issue: text } });
        if (!ok) return toast.error(data.error);
        toast.success(text ? 'Problem reported' : 'Marked as fixed');
        reporting = false;
        issueText = '';
        reload();
    }

    async function retire() {
        if (!confirm(`Retire ${item.name}? It stays in the catalogue with its history, but can't be borrowed.`)) return;
        const { ok, data } = await call(`${CATALOGUE_API}/items/${item.ID}/retire`, { json: {} });
        ok ? toast.success('Retired') : toast.error(data.error);
        if (ok) reload();
    }

    async function uploadPhoto(e) {
        const file = e.target.files?.[0];
        e.target.value = '';
        if (!file) return;
        if (file.size > 10 * 1024 * 1024) return toast.error('That photo is too large. Photos can be up to 10MB.');
        const body = new FormData();
        body.append('photo', file);
        const { ok, data } = await call(`${CATALOGUE_API}/items/${item.ID}/photo`, { method: 'POST', body });
        ok ? toast.success('Photo saved') : toast.error(data.error);
        if (ok) reload();
    }

    async function removePhoto() {
        if (!confirm('Remove the photo?')) return;
        const { ok, data } = await call(`${CATALOGUE_API}/items/${item.ID}/photo`, { method: 'DELETE' });
        ok ? toast.success('Photo removed') : toast.error(data.error);
        if (ok) reload();
    }

    async function addDoc() {
        let opts;
        if (docMode === 'file') {
            if (!docFile) return toast.error('Choose a file to attach.');
            if (docFile.size > 10 * 1024 * 1024) return toast.error('That file is too large. Documents can be up to 10MB.');
            const body = new FormData();
            body.append('file', docFile);
            body.append('title', docTitle);
            body.append('staff_only', String(docStaffOnly));
            opts = { method: 'POST', body };
        } else {
            opts = { json: { title: docTitle, url: docUrl, staff_only: docStaffOnly } };
        }
        docSaving = true;
        const { ok, data } = await call(`${CATALOGUE_API}/items/${item.ID}/documents`, opts);
        docSaving = false;
        if (!ok) return toast.error(data.error);
        toast.success(data.message || 'Attached');
        addingDoc = false;
        docTitle = docUrl = '';
        docFile = null;
        reload();
    }

    // Document files need the session, so they are fetched rather than linked.
    async function openDoc(doc) {
        if (needLogin()) return;
        const name = doc.original_name || doc.title;
        if (!(await downloadFile(`${CATALOGUE_API}/documents/${doc.id}`, name))) toast.error('Could not open the document. Please try again.');
    }

    async function setStaffOnly(doc, staffOnly) {
        const { ok, data } = await call(`${CATALOGUE_API}/documents/${doc.id}`, { method: 'PUT', json: { staff_only: staffOnly } });
        ok ? toast.success(staffOnly ? 'Only staff can see it now' : 'Everyone logged in can see it now') : toast.error(data.error);
        if (ok) reload();
    }

    async function removeDoc(doc) {
        if (!confirm(`Remove ${doc.title}?`)) return;
        const { ok, data } = await call(`${CATALOGUE_API}/documents/${doc.id}`, { method: 'DELETE' });
        ok ? toast.success('Document removed') : toast.error(data.error);
        if (ok) reload();
    }

    const kindLabel = (k) => KINDS.find((x) => x.value === k)?.label || k;
    const size = (b) => (b > 1024 * 1024 ? `${(b / 1024 / 1024).toFixed(1)} MB` : `${Math.max(1, Math.round(b / 1024))} KB`);
    const delta = (n) => (n > 0 ? `+${n}` : String(n));
</script>

<svelte:head><title>{item ? `${item.name} · RRC` : 'Item · RRC'}</title></svelte:head>

{#if loading && !detail}
    <div class="text-secondary py-5 text-center">Loading…</div>
{:else if notFound || !item}
    <PageHeader page="inventory" title="Item Not Found" back={{ href: '/items', label: 'Inventory' }} />
    <EmptyState card icon={IconQuestion} title="No item with that ID or asset tag" subtitle="Check the tag on the label, or search the catalogue.">
        <a slot="action" class="btn btn-primary" href="/items">Search the catalogue</a>
    </EmptyState>
{:else}
    <PageHeader page="inventory" title={item.name} back={{ href: '/items', label: 'Inventory' }} actionsClass="col-12 col-md-auto ms-auto">
        <svelte:fragment slot="pretitle">
            {#if item.asset_tag}<span class="font-monospace">{item.asset_tag}</span> · {/if}{item.category || kindLabel(item.kind)}
        </svelte:fragment>
        <div slot="subtitle" class="d-flex flex-wrap align-items-center gap-2">
            <StatusBadge status={item.status} />
            {#if detail.location_chain.length}
                <span class="d-inline-flex flex-wrap align-items-center gap-1">
                    <IconPin size={16} class="icon" />
                    {#each detail.location_chain as step, i (step.id)}
                        {#if i}<IconChevron size={14} class="icon text-secondary" />{/if}
                        <a class="text-reset" href="/items?location={step.id}">{step.name}</a>
                    {/each}
                </span>
            {:else if item.home_lab}
                <span><IconPin size={16} class="icon" /> {item.home_lab}</span>
            {/if}
        </div>
        <div slot="actions" class="btn-list">
            {#if mine.length}
                <button class="btn btn-primary flex-fill" type="button" on:click={() => returnLoan(mine[0])}>
                    <IconReturn size={18} class="icon" /> Return
                </button>
            {:else if !blocked && item.kind !== 'consumable'}
                <a class="btn btn-primary flex-fill" href="/?view=borrow&item={item.ID}"><IconBorrow size={18} class="icon" /> Borrow</a>
            {/if}
            {#if manager}
                <button class="btn flex-fill" type="button" on:click={() => (editing = true)}><IconPencil size={18} class="icon" /> Edit</button>
                <a class="btn flex-fill" href="/labels?items={item.ID}"><IconPrinter size={18} class="icon" /> Print label</a>
            {/if}
        </div>
    </PageHeader>

    {#if blocked}
        <div class="alert alert-danger" role="note">
            <div class="d-flex gap-2"><IconBan size={20} class="icon alert-icon flex-shrink-0" /><div>{blocked}</div></div>
        </div>
    {:else if warning}
        <div class="alert alert-warning" role="note">
            <div class="d-flex gap-2"><IconAlert size={20} class="icon alert-icon flex-shrink-0" /><div>{warning}</div></div>
        </div>
    {/if}

    <div class="row row-cards">
        <!-- Side column: photo, label, and cards added in sections.js ('side') -->
        <div class="col-12 col-lg-4">
            <div class="card mb-3">
                {#if item.photo_filename}
                    <img class="card-img-top item-photo" src={photoUrl(item)} alt={item.name} />
                {:else}
                    <div class="card-body text-center text-secondary py-5">
                        <IconPhoto size={48} class="icon mb-2" />
                        <div>No photo yet</div>
                    </div>
                {/if}
                {#if manager}
                    <div class="card-footer d-flex gap-2">
                        <input bind:this={photoInput} class="d-none" type="file" accept="image/jpeg,image/png,image/webp,image/gif" on:change={uploadPhoto} />
                        <button class="btn btn-sm flex-fill" type="button" on:click={() => photoInput.click()}>
                            <IconUpload size={16} class="icon" /> {item.photo_filename ? 'Replace photo' : 'Add a photo'}
                        </button>
                        {#if item.photo_filename}
                            <button class="btn btn-sm btn-ghost-danger" type="button" on:click={removePhoto} aria-label="Remove photo"><IconTrash size={16} class="icon" /></button>
                        {/if}
                    </div>
                {/if}
            </div>

            {#if item.asset_tag}
                <div class="card mb-3">
                    <div class="card-body d-flex align-items-center gap-3">
                        <div class="qr flex-shrink-0" aria-hidden="true">{@html qr}</div>
                        <div class="min-w-0">
                            <div class="subheader">Asset tag</div>
                            <div class="h2 mb-1 font-monospace">{item.asset_tag}</div>
                            <div class="small text-secondary">
                                {#if item.label_printed_at}Label printed {shortDate(item.label_printed_at)}{:else}No label printed yet{/if}
                            </div>
                        </div>
                    </div>
                </div>
            {/if}

            {#each sideCards as c (c.key)}
                <svelte:component this={c.component} {item} {detail} {user} {reload} />
            {/each}
        </div>

        <!-- Main column -->
        <div class="col-12 col-lg-8">
            <div class="card mb-3">
                <div class="card-header"><h2 class="card-title">Who Has It</h2>
                    <div class="card-actions">
                        {#if item.kind === 'consumable'}
                            <span class="badge {item.reorder_level && item.stock_level <= item.reorder_level ? 'bg-orange-lt' : 'bg-secondary-lt'}">
                                {item.stock_level} {item.unit || 'in stock'}
                            </span>
                        {:else if detail.free !== null}
                            <span class="badge {detail.free > 0 ? 'bg-green-lt' : 'bg-red-lt'}"><span class="tabular">{detail.free}</span> of <span class="tabular">{item.total_quantity}</span> free</span>
                        {:else}
                            <span class="badge {outCount(item) ? 'bg-blue-lt' : 'bg-green-lt'}">{outCount(item) ? `${outCount(item)} out` : 'In the lab'}</span>
                        {/if}
                    </div>
                </div>
                {#if active.length || pending.length}
                    <div class="list-group list-group-flush">
                        {#each [...active, ...pending] as loan (loan.ID)}
                            <div class="list-group-item d-flex flex-wrap align-items-center justify-content-between gap-2">
                                <div class="min-w-0">
                                    <div class="d-flex flex-wrap align-items-center gap-1">
                                        <strong>{loan.borrower_name || 'Someone'}</strong>
                                        {#if loan.quantity_borrowed > 1}<span class="tabular text-secondary">({loan.quantity_borrowed})</span>{/if}
                                        <StatusBadge status={loan.status} />
                                        {#if loan.overdue}<StatusBadge status="overdue" label="Overdue{loan.days_overdue ? ` ${loan.days_overdue}d` : ''}" />{/if}
                                    </div>
                                    <div class="small text-secondary tabular">since {shortDate(loan.CreatedAt)}, due {loan.expected_return_date}</div>
                                </div>
                                {#if loan.status === 'active'}
                                    {#if user && loan.user_id === user.id}
                                        <button class="btn btn-sm" type="button" on:click={() => returnLoan(loan)}><IconReturn size={16} class="icon" /> Return</button>
                                    {:else}
                                        <button class="btn btn-sm btn-outline-secondary" type="button" on:click={() => takeOver(loan)}>
                                            <IconHandoff size={16} class="icon" /> I have this now
                                        </button>
                                    {/if}
                                {/if}
                            </div>
                        {/each}
                    </div>
                {:else}
                    <div class="card-body text-secondary">Nobody has it out. {#if !blocked && item.kind !== 'consumable'}<a href="/?view=borrow&item={item.ID}">Borrow it</a>{/if}</div>
                {/if}
            </div>

            <div class="card mb-3">
                <div class="card-header"><h2 class="card-title">Details</h2></div>
                <div class="card-body">
                    <dl class="row mb-0 details">
                        <dt class="col-5 col-sm-4">Kind</dt><dd class="col-7 col-sm-8">{kindLabel(item.kind)}</dd>
                        {#if item.category}<dt class="col-5 col-sm-4">Category</dt><dd class="col-7 col-sm-8"><a href="/items?category={encodeURIComponent(item.category)}">{item.category}</a></dd>{/if}
                        <dt class="col-5 col-sm-4">Location</dt>
                        <dd class="col-7 col-sm-8">{item.location_path || 'Not set'}</dd>
                        {#if item.home_lab}<dt class="col-5 col-sm-4">Home lab</dt><dd class="col-7 col-sm-8">{item.home_lab}</dd>{/if}
                        {#if item.manufacturer}<dt class="col-5 col-sm-4">Manufacturer</dt><dd class="col-7 col-sm-8">{item.manufacturer}</dd>{/if}
                        {#if item.model_number}<dt class="col-5 col-sm-4">Model number</dt><dd class="col-7 col-sm-8">{item.model_number}</dd>{/if}
                        {#if item.serial_number}<dt class="col-5 col-sm-4">Serial number</dt><dd class="col-7 col-sm-8 font-monospace text-break">{item.serial_number}</dd>{/if}
                        {#if item.kind === 'consumable'}
                            <dt class="col-5 col-sm-4">Stock</dt><dd class="col-7 col-sm-8 tabular">{item.stock_level} {item.unit}{#if item.reorder_level} (reorder at {item.reorder_level}){/if}</dd>
                        {:else if item.total_quantity}
                            <dt class="col-5 col-sm-4">Total quantity</dt><dd class="col-7 col-sm-8 tabular">{item.total_quantity}</dd>
                        {/if}
                        {#if item.purchase_cost_paise}<dt class="col-5 col-sm-4">Purchase cost</dt><dd class="col-7 col-sm-8 tabular">{formatRupees(item.purchase_cost_paise)}</dd>{/if}
                        {#if item.purchase_date}<dt class="col-5 col-sm-4">Purchase date</dt><dd class="col-7 col-sm-8 tabular">{shortDate(item.purchase_date)}</dd>{/if}
                        {#if item.funding_source}<dt class="col-5 col-sm-4">Funding source</dt><dd class="col-7 col-sm-8">{item.funding_source}</dd>{/if}
                        {#if item.tracked || item.lab_only || item.needs_approval}
                            <dt class="col-5 col-sm-4">Rules</dt>
                            <dd class="col-7 col-sm-8">
                                {[item.tracked && 'Tracked', item.lab_only && 'Lab only', item.needs_approval && 'Needs approval'].filter(Boolean).join(', ')}
                            </dd>
                        {/if}
                        <!-- Lines added in sections.js (ITEM_FACTS), e.g. "Requires training" -->
                        {#each extraFacts as f (f.key)}
                            <svelte:component this={f.component} {item} {detail} {user} {reload} />
                        {/each}
                        {#if item.notes}<dt class="col-5 col-sm-4">Notes</dt><dd class="col-7 col-sm-8 text-break">{item.notes}</dd>{/if}
                    </dl>
                </div>
                <div class="card-footer">
                    {#if item.issue}
                        <div class="d-flex flex-wrap align-items-start gap-2">
                            <IconAlert size={18} class="icon text-warning flex-shrink-0 mt-1" />
                            <div class="flex-fill min-w-0">
                                <div class="fw-bold">Reported problem</div>
                                <div class="text-break">{item.issue} <span class="text-secondary">· {item.issue_reported_by}</span></div>
                            </div>
                            {#if user}
                                <button class="btn btn-sm btn-outline-secondary" type="button" on:click={() => confirm(`Mark the problem with ${item.name} as fixed?`) && saveIssue('')}>Mark as fixed</button>
                            {/if}
                        </div>
                    {:else if reporting}
                        <form class="d-flex flex-wrap gap-2" on:submit|preventDefault={() => saveIssue(issueText.trim())}>
                            <input class="form-control flex-fill issue-input" bind:value={issueText} maxlength="300" placeholder="What's wrong? e.g. USB port loose" required aria-label="Describe the problem" />
                            <div class="btn-list flex-nowrap">
                                <button class="btn btn-primary" type="submit">Report</button>
                                <button class="btn" type="button" on:click={() => (reporting = false)}>Cancel</button>
                            </div>
                        </form>
                    {:else}
                        <div class="d-flex flex-wrap gap-2">
                            <button class="btn btn-sm btn-outline-secondary" type="button" on:click={() => (needLogin() ? null : (reporting = true))}>
                                <IconFlag size={16} class="icon" /> Report a problem
                            </button>
                            {#if manager && item.status !== 'retired'}
                                <button class="btn btn-sm btn-ghost-danger ms-auto" type="button" on:click={retire}><IconArchive size={16} class="icon" /> Retire item</button>
                            {/if}
                        </div>
                    {/if}
                </div>
            </div>

            {#each mainCards as c (c.key)}
                {#if c.key === 'documents' && !c.component}
                    <div class="card mb-3">
                        <div class="card-header">
                            <h2 class="card-title">Documents</h2>
                            {#if manager}
                                <div class="card-actions"><button class="btn btn-sm" type="button" on:click={() => (addingDoc = true)}>Attach a document</button></div>
                            {/if}
                        </div>
                        {#if detail.documents.length}
                            <div class="list-group list-group-flush">
                                {#each detail.documents as doc (doc.id)}
                                    <div class="list-group-item d-flex align-items-center gap-3">
                                        {#if doc.kind === 'link'}
                                            <IconLink size={20} class="icon text-secondary flex-shrink-0" />
                                            <a class="flex-fill text-break" href={doc.url} target="_blank" rel="noopener noreferrer">{doc.title}</a>
                                        {:else}
                                            <IconFile size={20} class="icon text-secondary flex-shrink-0" />
                                            <button class="btn btn-link p-0 flex-fill text-start text-break" type="button" on:click={() => openDoc(doc)}>{doc.title}</button>
                                            <span class="small text-secondary tabular text-nowrap">{size(doc.size_bytes)}</span>
                                        {/if}
                                        {#if manager}
                                            <button
                                                class="btn btn-sm {doc.staff_only ? 'btn-outline-secondary' : 'btn-ghost-secondary'}"
                                                type="button"
                                                title={doc.staff_only ? 'Only staff can see it. Click to show it to everyone logged in.' : 'Everyone logged in can see it. Click to keep it to staff.'}
                                                on:click={() => setStaffOnly(doc, !doc.staff_only)}
                                            >
                                                {#if doc.staff_only}<IconLock size={16} class="icon" /> Staff only{:else}<IconEye size={16} class="icon" /> Everyone{/if}
                                            </button>
                                            <button class="btn btn-sm btn-ghost-danger" type="button" on:click={() => removeDoc(doc)} aria-label="Remove {doc.title}"><IconTrash size={16} class="icon" /></button>
                                        {/if}
                                    </div>
                                {/each}
                            </div>
                        {:else}
                            <div class="card-body text-secondary">{user ? 'No manuals or datasheets yet.' : 'No manuals or datasheets yet. Log in to see documents only staff have opened up.'}</div>
                        {/if}
                    </div>
                {:else if c.key === 'history' && !c.component}
                    <div class="card mb-3">
                        <div class="card-header">
                            <h2 class="card-title d-flex align-items-center gap-2"><IconHistory size={18} class="icon" /> History</h2>
                            <div class="card-actions small text-secondary tabular">{historyTotal} {historyTotal === 1 ? 'entry' : 'entries'}</div>
                        </div>
                        {#if events.length}
                            <div class="card-body">
                                <ul class="timeline mb-0">
                                    {#each events as ev (ev.id)}
                                        <li class="timeline-event">
                                            <div class="timeline-event-icon bg-secondary-lt"><span class="dot"></span></div>
                                            <div class="card timeline-event-card">
                                                <div class="card-body py-2">
                                                    <div class="text-secondary float-end small tabular">{dateTime(ev.created_at)}</div>
                                                    <div class="fw-medium">
                                                        {EVENT_LABELS[ev.kind] || ev.kind}
                                                        {#if ev.quantity_delta}<span class="text-secondary tabular">({delta(ev.quantity_delta)})</span>{/if}
                                                    </div>
                                                    {#if ev.detail}<div class="text-secondary text-break">{ev.detail}</div>{/if}
                                                    {#if ev.actor}<div class="small text-secondary">by {ev.actor}</div>{/if}
                                                </div>
                                            </div>
                                        </li>
                                    {/each}
                                </ul>
                                {#if events.length < historyTotal}
                                    <button class="btn w-100 mt-3" type="button" on:click={moreHistory} disabled={historyLoading}>
                                        {historyLoading ? 'Loading…' : 'Show older entries'}
                                    </button>
                                {/if}
                            </div>
                        {:else}
                            <div class="card-body text-secondary">{historyLoading ? 'Loading…' : 'Nothing recorded yet.'}</div>
                        {/if}
                    </div>
                {:else if c.component}
                    <svelte:component this={c.component} {item} {detail} {user} {reload} />
                {/if}
            {/each}
        </div>
    </div>

    {#if manager}
        <ItemForm bind:open={editing} {item} on:saved={() => (/^\d+$/.test(ref) ? reload() : goto(`/items/${item.ID}`, { replaceState: true }))} />

        <Modal bind:open={addingDoc} title="Attach a Document">
            <form id="doc-form" on:submit|preventDefault={addDoc}>
                <div class="btn-group w-100 mb-3" role="group" aria-label="Kind of document">
                    <button type="button" class="btn" class:active={docMode === 'file'} aria-pressed={docMode === 'file'} on:click={() => ((docMode = 'file'), (docStaffOnly = true))}>
                        <IconFile size={16} class="icon" /> File
                    </button>
                    <button type="button" class="btn" class:active={docMode === 'link'} aria-pressed={docMode === 'link'} on:click={() => ((docMode = 'link'), (docStaffOnly = false))}>
                        <IconLink size={16} class="icon" /> Link
                    </button>
                </div>
                <div class="mb-3">
                    <label class="form-label" for="doc-title">Title</label>
                    <input id="doc-title" class="form-control" bind:value={docTitle} maxlength="120" placeholder="e.g. User manual" />
                </div>
                {#if docMode === 'file'}
                    <div class="mb-0">
                        <label class="form-label required" for="doc-file">File</label>
                        <input id="doc-file" class="form-control" type="file" accept="application/pdf,image/jpeg,image/png,image/webp,image/gif" required on:change={(e) => (docFile = e.target.files?.[0] || null)} />
                        <div class="form-hint">A PDF or a picture, up to 10MB.</div>
                    </div>
                {:else}
                    <div class="mb-0">
                        <label class="form-label required" for="doc-url">Web address</label>
                        <input id="doc-url" class="form-control" type="url" bind:value={docUrl} required placeholder="https://" />
                    </div>
                {/if}
                <label class="form-check mt-3 mb-0">
                    <input class="form-check-input" type="checkbox" bind:checked={docStaffOnly} />
                    <span class="form-check-label">Staff only</span>
                    <span class="form-check-description">Invoices, quotes and warranty papers. Leave it off for manuals everyone logged in may read.</span>
                </label>
            </form>
            <svelte:fragment slot="footer" let:close>
                <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
                <button class="btn btn-primary" type="submit" form="doc-form" disabled={docSaving}>{docSaving ? 'Attaching…' : 'Attach'}</button>
            </svelte:fragment>
        </Modal>
    {/if}
{/if}

<style>
    .item-photo {
        max-height: 22rem;
        object-fit: contain;
        background: var(--tblr-bg-surface-secondary);
    }

    /* A QR code needs dark on light to scan, whatever the theme */
    .qr {
        width: 6rem;
        height: 6rem;
        background: #fff;
        padding: 0.25rem;
        border-radius: var(--tblr-border-radius);
    }

    .qr :global(svg) {
        width: 100%;
        height: 100%;
        display: block;
    }

    .min-w-0 {
        min-width: 0;
    }

    .issue-input {
        min-width: 12rem;
    }

    .details dd {
        margin-bottom: 0.5rem;
    }

    .timeline-event-icon .dot {
        width: 0.5rem;
        height: 0.5rem;
        border-radius: 50%;
        background: currentColor;
        display: inline-block;
    }
</style>
