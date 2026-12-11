<script>
    // Print Labels (manage_inventory): an A4 sheet of QR labels, each with
    // the asset tag and a short name. The code encodes /scan?tag=RRC-0142,
    // so any phone camera opens the item. Pick items, a location, or every
    // item whose label has not been printed yet; /labels?items=4,7 and
    // /labels?location=3 arrive with them chosen (the item and locations
    // pages link here).
    import { onMount, tick } from 'svelte';
    import { page } from '$app/stores';
    import { can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { qrSvg, tagUrl } from '$lib/qr.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import ItemPicker from '$lib/items/ItemPicker.svelte';
    import LocationSelect from '$lib/items/LocationSelect.svelte';
    import { CATALOGUE_API, call } from '$lib/items/catalogue.js';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconTag from '@tabler/icons-svelte-runes/icons/tag';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconCheck from '@tabler/icons-svelte-runes/icons/check';

    // Common A4 label sheets. Sizes and margins in mm.
    const LAYOUTS = {
        '3x8': { cols: 3, rows: 8, w: 70, h: 37, top: 0.5, left: 0, gap: 0, label: '24 per sheet, 70 × 37 mm' },
        '2x7': { cols: 2, rows: 7, w: 99.1, h: 38.1, top: 15.15, left: 4.65, gap: 2.5, label: '14 per sheet, 99.1 × 38.1 mm' },
        '4x10': { cols: 4, rows: 10, w: 48.5, h: 25.4, top: 21.5, left: 8, gap: 0, label: '40 per sheet, 48.5 × 25.4 mm' }
    };

    let user = null;
    let ready = false;
    let items = [];
    let chosen = []; // item IDs, in print order
    let source = 'pick'; // pick | location | unprinted | all
    let locationId = 0;
    let layoutKey = '3x8';
    let skip = 0;
    let codes = {}; // asset tag -> svg
    let picked = null;
    let pickText = '';
    let askPrinted = false;
    let loaded = false;
    let lastLocation = null;
    // The address labels open: SITE_URL from the server, or this page's own
    // address. A label for localhost or plain http won't work on phones.
    let siteUrl = '';
    let siteChecked = false;
    $: labelOrigin = siteUrl || (typeof location !== 'undefined' ? location.origin : '');
    $: originWarning = siteChecked && !siteUrl && /^http:|\/\/(localhost|127\.|\[::1\])/i.test(labelOrigin);

    $: manager = can(user, 'manage_inventory');
    $: layout = LAYOUTS[layoutKey];
    $: perSheet = layout.cols * layout.rows;
    $: byId = new Map(items.map((i) => [i.ID, i]));
    $: labels = chosen.map((id) => byId.get(id)).filter((i) => i && i.asset_tag);
    $: skipped = Math.max(0, Math.min(Number(skip) || 0, perSheet - 1));
    $: cells = [...Array(skipped).fill(null), ...labels];
    $: sheets = Array.from({ length: Math.ceil(cells.length / perSheet) }, (_, i) => cells.slice(i * perSheet, (i + 1) * perSheet));
    $: loadCodes(labels, siteChecked);
    // Choosing a location picks what is in it
    $: if (loaded && source === 'location' && locationId !== lastLocation) {
        lastLocation = locationId;
        choose();
    }

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        ready = true;
        if (!can(user, 'manage_inventory')) return;
        const site = await call(`${CATALOGUE_API}/site`);
        siteUrl = site.ok ? site.data.site_url || '' : '';
        siteChecked = true;
        const { ok, data } = await call(`${CATALOGUE_API}/items`);
        if (!ok) return toast.error('Could not load the catalogue. Please refresh the page.');
        items = data.filter((i) => i.status !== 'retired');
        loaded = true;
        const p = $page.url.searchParams;
        if (p.get('items')) {
            chosen = p.get('items').split(',').map(Number).filter((id) => byId.has(id));
        } else if (p.get('location')) {
            source = 'location';
            locationId = Number(p.get('location')) || 0;
        } else {
            source = 'unprinted';
            choose();
        }
    });

    async function choose() {
        if (source === 'unprinted') chosen = items.filter((i) => !i.label_printed_at).map((i) => i.ID);
        else if (source === 'all') chosen = items.map((i) => i.ID);
        else if (source === 'location') {
            if (!locationId) return (chosen = []);
            const r = await call(`${CATALOGUE_API}/items?location_id=${locationId}`);
            chosen = r.ok ? r.data.filter((i) => i.status !== 'retired').map((i) => i.ID) : [];
        }
    }

    async function loadCodes(list) {
        if (!siteChecked) return;
        const missing = list.filter((i) => !codes[i.asset_tag]);
        if (!missing.length) return;
        const next = { ...codes };
        for (const i of missing) next[i.asset_tag] = await qrSvg(tagUrl(i.asset_tag, labelOrigin), { margin: 0 });
        codes = next;
    }

    function add(it) {
        if (it && !chosen.includes(it.ID)) chosen = [...chosen, it.ID];
        picked = null;
        pickText = '';
    }

    async function print() {
        await loadCodes(labels);
        await tick();
        window.print();
        askPrinted = true;
    }

    async function markPrinted() {
        const { ok, data } = await call(`${CATALOGUE_API}/labels/printed`, { json: { item_ids: labels.map((i) => i.ID) } });
        if (!ok) return toast.error(data.error);
        toast.success('Marked as printed');
        askPrinted = false;
        const now = new Date().toISOString();
        const done = new Set(labels.map((i) => i.ID));
        items = items.map((i) => (done.has(i.ID) ? { ...i, label_printed_at: now } : i));
    }

    // Short enough for two lines on the smallest label
    const shortName = (name) => (name.length > 40 ? name.slice(0, 38) + '…' : name);
</script>

<svelte:head><title>Print Labels · RRC</title></svelte:head>

<PageHeader page="labels" subtitle="QR labels for asset tags, on an A4 sheet of stickers. A phone camera opens the item from the label." back={{ href: '/items', label: 'Inventory' }}>
    <svelte:fragment slot="actions">
        {#if manager}
            <button class="btn btn-primary w-100" type="button" disabled={!labels.length} on:click={print}>
                <IconPrinter size={18} class="icon" /> Print {labels.length} {labels.length === 1 ? 'label' : 'labels'}
            </button>
        {/if}
    </svelte:fragment>
</PageHeader>

{#if !ready}
    <div class="text-secondary">Loading…</div>
{:else if !user}
    <EmptyState card icon={IconLock} title="Log in to print labels" subtitle="Labels are printed by staff who look after the inventory.">
        <a slot="action" class="btn btn-primary" href={loginUrl()}>Log in</a>
    </EmptyState>
{:else if !manager}
    <EmptyState card icon={IconLock} title="Only inventory staff can print labels" subtitle="Ask a staff member if an item's label is missing or damaged." />
{:else}
    {#if originWarning}
        <div class="alert alert-warning d-print-none" role="note">
            These labels will open <span class="font-monospace">{labelOrigin}</span>, which phones may not reach. Set SITE_URL to the site's public address
            (see .env.example) before printing labels to stick on things.
        </div>
    {/if}
    {#if askPrinted}
        <div class="alert alert-info d-print-none" role="status">
            <div class="d-flex flex-wrap align-items-center gap-2">
                <div class="flex-fill">Did the labels print properly? Marking them as printed takes them off the "Not printed yet" list.</div>
                <div class="btn-list">
                    <button class="btn btn-primary" type="button" on:click={markPrinted}><IconCheck size={18} class="icon" /> Mark as printed</button>
                    <button class="btn" type="button" on:click={() => (askPrinted = false)}>Not yet</button>
                </div>
            </div>
        </div>
    {/if}

    <div class="row row-cards d-print-none mb-3">
        <div class="col-12 col-lg-7">
            <div class="card">
                <div class="card-header"><h2 class="card-title">Which Items</h2></div>
                <div class="card-body">
                    <div class="filter-scroll mb-3">
                        <div class="nav nav-segmented" role="group" aria-label="Which items">
                            {#each [['unprinted', 'Not printed yet'], ['location', 'A location'], ['pick', 'Pick items'], ['all', 'Everything']] as [key, text]}
                                <button class="nav-link" class:active={source === key} aria-pressed={source === key} type="button" on:click={() => { source = key; if (key !== 'pick') choose(); }}>{text}</button>
                            {/each}
                        </div>
                    </div>
                    {#if source === 'location'}
                        <label class="form-label" for="lbl-location">Location</label>
                        <LocationSelect id="lbl-location" bind:value={locationId} none="Choose a location" />
                        <div class="form-hint">Includes everything inside it.</div>
                    {/if}
                    <div class="mt-3">
                        <label class="form-label" for="lbl-add">Add an item</label>
                        <ItemPicker id="lbl-add" {items} bind:value={picked} bind:text={pickText} onselect={(it) => setTimeout(() => add(it))} />
                    </div>
                </div>
                {#if labels.length}
                    <div class="list-group list-group-flush chosen">
                        {#each labels as it (it.ID)}
                            <div class="list-group-item d-flex align-items-center gap-2 py-2">
                                <span class="font-monospace small">{it.asset_tag}</span>
                                <span class="flex-fill text-truncate">{it.name}</span>
                                {#if it.label_printed_at}<span class="badge bg-secondary-lt">Printed before</span>{/if}
                                <button class="btn btn-sm btn-ghost-secondary btn-icon" type="button" aria-label="Leave out {it.name}" on:click={() => (chosen = chosen.filter((id) => id !== it.ID))}>
                                    <IconX size={16} class="icon" />
                                </button>
                            </div>
                        {/each}
                    </div>
                {:else}
                    <EmptyState icon={IconTag} title="No labels to print" subtitle="Pick items, a location, or everything not printed yet." />
                {/if}
            </div>
        </div>
        <div class="col-12 col-lg-5">
            <div class="card">
                <div class="card-header"><h2 class="card-title">Sheet</h2></div>
                <div class="card-body">
                    <label class="form-label" for="lbl-layout">Label sheet</label>
                    <select id="lbl-layout" class="form-select mb-3" bind:value={layoutKey}>
                        {#each Object.entries(LAYOUTS) as [key, l]}<option value={key}>{l.label}</option>{/each}
                    </select>
                    <label class="form-label" for="lbl-skip">Skip labels already used</label>
                    <input id="lbl-skip" class="form-control" type="number" min="0" max={perSheet - 1} bind:value={skip} />
                    <div class="form-hint">To use up a part-used sheet, start after this many labels.</div>
                    <div class="mt-3 text-secondary small">
                        <span class="tabular">{labels.length}</span> labels on <span class="tabular">{sheets.length}</span> {sheets.length === 1 ? 'sheet' : 'sheets'}.
                        Print at 100% (actual size), with no margins or headers.
                    </div>
                </div>
            </div>
        </div>
    </div>

    <!-- The sheets themselves: a preview on screen, the only thing printed -->
    <div class="sheets-scroll">
        {#each sheets as sheet, s}
            <div
                class="sheet"
                style="--cols: {layout.cols}; --w: {layout.w}mm; --h: {layout.h}mm; --top: {layout.top}mm; --left: {layout.left}mm; --gap: {layout.gap}mm"
                aria-label="Sheet {s + 1}"
            >
                {#each sheet as it, i (it ? it.ID : `skip-${i}`)}
                    {#if it}
                        <div class="label">
                            <div class="code">{@html codes[it.asset_tag] || ''}</div>
                            <div class="text">
                                <div class="tag">{it.asset_tag}</div>
                                <div class="name">{shortName(it.name)}</div>
                            </div>
                        </div>
                    {:else}
                        <div class="label blank"></div>
                    {/if}
                {/each}
            </div>
        {/each}
    </div>
{/if}

<style>
    .filter-scroll {
        max-width: 100%;
        overflow-x: auto;
    }

    .filter-scroll .nav-link {
        white-space: nowrap;
    }

    .chosen {
        max-height: 20rem;
        overflow-y: auto;
    }

    .sheets-scroll {
        max-width: 100%;
        overflow-x: auto;
    }

    /* A sheet of stickers is white paper with black print, whatever the
       site's theme, so these colours are literal on purpose. */
    .sheet {
        width: 210mm;
        height: 297mm;
        box-sizing: border-box;
        padding: var(--top) 0 0 var(--left);
        display: grid;
        grid-template-columns: repeat(var(--cols), var(--w));
        grid-auto-rows: var(--h);
        column-gap: var(--gap);
        align-content: start;
        background: #fff;
        color: #000;
        margin: 0 auto 1.5rem;
        box-shadow: 0 1px 4px rgba(0, 0, 0, 0.2);
        overflow: hidden;
    }

    .label {
        box-sizing: border-box;
        display: flex;
        align-items: center;
        gap: 2.5mm;
        padding: 2.5mm 3mm;
        overflow: hidden;
        outline: 1px dashed #ccc; /* screen only: shows the sticker edges */
    }

    .code {
        height: calc(var(--h) - 5mm);
        aspect-ratio: 1;
        flex-shrink: 0;
    }

    .code :global(svg) {
        width: 100%;
        height: 100%;
        display: block;
    }

    .text {
        min-width: 0;
        line-height: 1.15;
    }

    .tag {
        font-family: var(--tblr-font-monospace, monospace);
        font-weight: 700;
        font-size: 11pt;
        white-space: nowrap;
    }

    .name {
        font-size: 8pt;
        margin-top: 1mm;
        display: -webkit-box;
        -webkit-line-clamp: 2;
        line-clamp: 2;
        -webkit-box-orient: vertical;
        overflow: hidden;
        word-break: break-word;
    }

    @media print {
        @page {
            size: A4;
            margin: 0;
        }

        :global(body),
        :global(.page),
        :global(.page-wrapper),
        :global(.page-body),
        :global(.container-xl) {
            background: #fff !important;
            margin: 0 !important;
            padding: 0 !important;
            max-width: none !important;
        }

        :global(.page-header) {
            display: none !important;
        }

        .sheets-scroll {
            overflow: visible;
        }

        .sheet {
            margin: 0;
            box-shadow: none;
            break-after: page;
        }

        .sheet:last-child {
            break-after: auto;
        }

        .label {
            outline: none;
        }
    }
</style>
