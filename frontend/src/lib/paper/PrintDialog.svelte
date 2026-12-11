<script>
    // The paper printer's print dialog: a large preview of each sheet as it
    // will come out on the left (drawn by the server from the same layout it
    // prints), settings on the right, and the sheet count with Print and
    // Cancel at the bottom. On phones the preview sits above the settings.
    //
    //     <PrintDialog {caps} {status} upload={…} file={…} on:printed on:cancel />
    //
    // `upload` is what POST /api/paper/uploads returned for `file`; if the
    // server has forgotten it (410), the dialog uploads `file` again.
    import { createEventDispatcher, onDestroy, tick } from 'svelte';
    import { api } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { QUALITY, NUMBER_UP, defaultSettings, refused, fitToPaper, forServer, drawKey, rangeOk, plural } from './options.js';
    import CollateIcon from './CollateIcon.svelte';
    import IconChevronLeft from '@tabler/icons-svelte-runes/icons/chevron-left';
    import IconChevronRight from '@tabler/icons-svelte-runes/icons/chevron-right';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconWarn from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconFile from '@tabler/icons-svelte-runes/icons/file-text';
    import IconPhoto from '@tabler/icons-svelte-runes/icons/photo';

    /** GET /api/paper/options */
    export let caps;
    /** GET /api/paper (for whether the queue is ready) */
    export let status = null;
    /** @type {{id: string, name: string, photo: boolean, pages: number, landscape: boolean}} */
    export let upload;
    /** @type {File} the file behind upload, for uploading again */
    export let file;

    const dispatch = createEventDispatcher();
    const DEBOUNCE = 350;
    const THUMB_WINDOW = 6;

    let s = defaultSettings(caps, upload.photo);
    let paperNote = '';
    let preview = null; // the last good answer: counts, paper size, margins
    let previewError = '';
    let loading = false;
    let sending = false;
    let current = 0; // sheet on show, 0-based
    let seq = 0;
    let timer;
    let stripEl;

    // Pictures: `${drawKey}|${sheet}|L` or `|T` -> the sides of that sheet
    let pictures = new Map();

    $: photo = upload.photo;
    $: size = caps.sizes.find((z) => z.key === s.media) || caps.sizes[0];
    $: copiesOk = Number.isInteger(Number(s.copies)) && Number(s.copies) >= 1 && Number(s.copies) <= caps.max_copies;
    $: rangeValid = s.page_set !== 'range' || rangeOk(s.pages);
    $: scaleValid = s.scale !== 'custom' || (Number(s.scale_percent) >= 25 && Number(s.scale_percent) <= 400);
    $: valid = copiesOk && rangeValid && scaleValid;
    $: sent = forServer(s, photo);
    $: key = drawKey(sent);
    $: sheetCount = preview?.sheets || 0;
    $: total = preview?.total_sheets || 0;
    $: overJob = preview && preview.max_per_job > 0 && total > preview.max_per_job;
    $: overDay = preview && preview.max_per_job > 0 && total > preview.day_left;
    $: shown = pictures.get(`${key}|${current}|L`);
    $: canPrint = valid && preview && !previewError && !overJob && !overDay && !sending && status?.queue_ready !== false;

    // Ask for a new preview whenever a setting changes (debounced)
    $: if (sent) schedule(sent);

    function schedule() {
        clearTimeout(timer);
        if (!valid) return;
        timer = setTimeout(() => refresh(), DEBOUNCE);
    }

    onDestroy(() => clearTimeout(timer));

    async function post(body) {
        let res = await api('/api/paper/preview', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ upload: upload.id, ...body })
        });
        if (res.status === 410 && (await reupload())) {
            res = await api('/api/paper/preview', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ upload: upload.id, ...body })
            });
        }
        return res;
    }

    // The server forgets uploads after a while; send the file again.
    async function reupload() {
        const form = new FormData();
        form.append('file', file);
        try {
            const res = await api('/api/paper/uploads', { method: 'POST', body: form });
            if (!res.ok) return false;
            upload = { ...upload, ...(await res.json()) };
            return true;
        } catch {
            return false;
        }
    }

    function store(k, sides) {
        const bySheet = {};
        for (const side of sides || []) {
            if (!side.image) continue;
            (bySheet[side.sheet] ||= []).push(side);
        }
        for (const [sheet, list] of Object.entries(bySheet)) {
            pictures.set(`${k}|${sheet}|${list[0].thumb ? 'T' : 'L'}`, list.sort((a, b) => Number(a.back) - Number(b.back)));
        }
        pictures = pictures;
    }

    // Counts and the sheet on show, then thumbnails round it.
    async function refresh() {
        const mySeq = ++seq;
        const k = key;
        const body = { settings: sent };
        const needLarge = !pictures.has(`${k}|${current}|L`);
        loading = true;
        try {
            const res = await post({ ...body, sheets: needLarge ? [current] : [] });
            const data = await res.json().catch(() => ({}));
            if (mySeq !== seq) return;
            if (!res.ok) {
                previewError = data.error || 'Could not draw the preview. Try again.';
                if (data.preview?.total_pages) preview = { ...preview, ...data.preview, sheets: 0, total_sheets: 0 };
                return;
            }
            previewError = '';
            preview = data;
            if (current >= data.sheets) {
                current = Math.max(0, data.sheets - 1);
                if (!pictures.has(`${k}|${current}|L`)) {
                    queueMicrotask(() => refresh());
                    return;
                }
            }
            store(k, data.sides);
            loadThumbs(mySeq, k);
        } catch {
            if (mySeq === seq) previewError = 'Could not reach the server for a preview.';
        } finally {
            if (mySeq === seq) loading = false;
        }
    }

    async function loadThumbs(mySeq, k) {
        const want = [];
        for (let i = Math.max(0, current - THUMB_WINDOW); i < Math.min(sheetCount, current + THUMB_WINDOW + 1); i++) {
            if (!pictures.has(`${k}|${i}|T`)) want.push(i);
        }
        if (!want.length) return;
        try {
            const res = await post({ settings: sent, sheets: want.slice(0, 12), thumb: true });
            if (!res.ok || mySeq !== seq) return;
            const data = await res.json();
            store(k, (data.sides || []).map((side) => ({ ...side, thumb: true })));
        } catch {
            // thumbnails are a nicety
        }
    }

    async function go(sheet) {
        if (sheet < 0 || sheet >= sheetCount || sheet === current) return;
        current = sheet;
        await tick();
        stripEl?.querySelector(`[data-sheet="${sheet}"]`)?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        if (!pictures.has(`${key}|${current}|L`)) {
            clearTimeout(timer);
            refresh();
        } else {
            loadThumbs(seq, key);
        }
    }

    // Arrow keys, Home and End move between sheets from the sheet buttons;
    // from a thumbnail, focus follows to the new one.
    function previewKeys(e) {
        const to = { ArrowRight: current + 1, PageDown: current + 1, ArrowLeft: current - 1, PageUp: current - 1, Home: 0, End: sheetCount - 1 }[e.key];
        if (to === undefined) return;
        e.preventDefault();
        const fromThumb = e.currentTarget.classList?.contains('thumb');
        go(Math.min(Math.max(to, 0), sheetCount - 1)).then(() => {
            if (fromThumb) stripEl?.querySelector(`[data-sheet="${current}"]`)?.focus();
        });
    }

    function paperChanged() {
        [s, paperNote] = fitToPaper(caps, s);
    }

    function sideAllowed(sides, settings = s) {
        return !refused(caps, { ...settings, sides });
    }
    // Why two-sided is off the menu, if it is
    $: duplexHint = sideAllowed('two-sided-long-edge', s)
        ? ''
        : !refused(caps, { ...s, media_type: caps.default_type, borderless: false, sides: 'two-sided-long-edge' })
          ? `Only on ${caps.types.find((t) => t.key === caps.default_type)?.name.toLowerCase() || 'plain paper'}, without borderless.`
          : `Not available for ${size?.name}.`;
    $: borderlessAllowed = size?.borderless && !refused(caps, { ...s, borderless: true });

    async function print() {
        if (!canPrint) return;
        sending = true;
        try {
            let res = await sendJob();
            if (res.status === 410 && (await reupload())) res = await sendJob();
            const body = await res.json().catch(() => ({}));
            if (!res.ok) {
                toast.error(body.error || 'The printer did not take the document. Please try again.');
                return;
            }
            toast.success(`Sent ${body.file_name} to the printer`);
            dispatch('printed', body);
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            sending = false;
        }
    }

    function sendJob() {
        return api('/api/paper/jobs', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ upload: upload.id, settings: sent })
        });
    }

    // Shape of a side on screen: the paper, turned for landscape sides
    function aspect(side) {
        const w = preview?.width || size.width;
        const h = preview?.height || size.height;
        return side?.landscape ? `${h} / ${w}` : `${w} / ${h}`;
    }

    // The printable area, as percentages of the side on screen
    function inset(side) {
        const m = preview?.margins || size.margins;
        const w = preview?.width || size.width;
        const h = preview?.height || size.height;
        // top, right, bottom, left of the paper; a landscape side is the
        // paper turned a quarter anticlockwise
        const [t, r, b, l] = side?.landscape ? [m[3], m[0], m[1], m[2]] : m;
        const [W, H] = side?.landscape ? [h, w] : [w, h];
        return `top:${(t / H) * 100}%;right:${(r / W) * 100}%;bottom:${(b / H) * 100}%;left:${(l / W) * 100}%`;
    }

    $: summary = summarise(preview, sent);
    function summarise(p, st) {
        if (!p || !p.sheets) return '';
        const parts = [];
        if (!photo) parts.push(plural(p.selected, 'page'));
        if (st.number_up > 1) parts.push(`${st.number_up} per sheet`);
        if (st.sides !== 'one-sided') parts.push('two-sided');
        if (st.copies > 1) parts.push(plural(st.copies, 'copy', 'copies'));
        return parts.join(', ');
    }
</script>

<div class="card print-dialog">
    <div class="card-header">
        <div class="d-flex align-items-center gap-2 min-w-0">
            <svelte:component this={photo ? IconPhoto : IconFile} size={20} class="icon text-secondary flex-shrink-0" />
            <h2 class="card-title text-truncate mb-0" title={upload.name}>{upload.name}</h2>
            {#if !photo}<span class="text-secondary small text-nowrap">{plural(upload.pages, 'page')}</span>{/if}
        </div>
    </div>
    <div class="row g-0">
        <!-- Preview -->
        <div class="col-lg-7 preview-col">
            <div
                class="preview-area"
                class:duplex={preview?.duplex}
                role="group"
                aria-label={sheetCount ? `Preview of sheet ${current + 1} of ${sheetCount}` : 'Preview'}
            >
                {#if shown}
                    {#each shown as side (side.back)}
                        <figure class="sheet-wrap" style="--ar: {aspect(side)}">
                            <div class="sheet">
                                <img src={side.image} alt={side.blank ? 'Blank back' : `Sheet ${current + 1}, ${side.back ? 'back' : 'front'}`} />
                                {#if !sent.borderless}<div class="printable" style={inset(side)} aria-hidden="true"></div>{/if}
                            </div>
                            {#if preview?.duplex}<figcaption class="small text-secondary">{side.back ? 'Back' : 'Front'}{side.blank ? ' (blank)' : ''}</figcaption>{/if}
                        </figure>
                    {/each}
                {:else}
                    <figure class="sheet-wrap" style="--ar: {aspect({ landscape: upload.landscape && s.orientation !== 'portrait' })}">
                        <div class="sheet"></div>
                    </figure>
                {/if}
                {#if loading}
                    <div class="busy" role="status" aria-live="polite">
                        <div class="spinner-border text-secondary" aria-hidden="true"></div>
                        <span class="visually-hidden">Drawing the preview</span>
                    </div>
                {/if}
                {#if previewError}
                    <div class="preview-error" role="alert">
                        <IconWarn size={20} class="icon text-warning" />
                        <span>{previewError}</span>
                    </div>
                {/if}
            </div>

            {#if sheetCount > 0}
                <div class="d-flex align-items-center justify-content-center gap-2 mt-2">
                    <button class="btn btn-icon btn-ghost-secondary" type="button" on:click={() => go(current - 1)} on:keydown={previewKeys} disabled={current === 0} aria-label="Previous sheet">
                        <IconChevronLeft size={20} class="icon" />
                    </button>
                    <span class="tabular small" aria-live="polite">Sheet {current + 1} of {sheetCount}</span>
                    <button class="btn btn-icon btn-ghost-secondary" type="button" on:click={() => go(current + 1)} on:keydown={previewKeys} disabled={current >= sheetCount - 1} aria-label="Next sheet">
                        <IconChevronRight size={20} class="icon" />
                    </button>
                </div>
                {#if sheetCount > 1}
                    <div class="strip" bind:this={stripEl} role="list" aria-label="Sheets">
                        {#each Array(sheetCount) as _, i (i)}
                            {@const thumb = pictures.get(`${key}|${i}|T`)?.[0]}
                            <div role="listitem">
                                <button
                                    type="button"
                                    class="thumb"
                                    class:active={i === current}
                                    data-sheet={i}
                                    aria-label="Sheet {i + 1}"
                                    aria-current={i === current ? 'true' : undefined}
                                    on:click={() => go(i)}
                                    on:keydown={previewKeys}
                                >
                                    <span class="thumb-paper" style="--ar: {aspect(thumb || { landscape: false })}">
                                        {#if thumb}<img src={thumb.image} alt="" loading="lazy" />{/if}
                                    </span>
                                    <span class="tabular">{i + 1}</span>
                                </button>
                            </div>
                        {/each}
                    </div>
                {/if}
            {/if}
        </div>

        <!-- Settings -->
        <div class="col-lg-5 settings-col">
            <form class="settings" on:submit|preventDefault={print} id="print-settings">
                <div class="mb-3">
                    <div class="row g-2 align-items-end">
                        <div class="col-5">
                            <label class="form-label" for="pd-copies">Copies</label>
                            <input id="pd-copies" class="form-control tabular" class:is-invalid={!copiesOk} type="number" min="1" max={caps.max_copies} bind:value={s.copies} />
                        </div>
                        <div class="col-7">
                            <label class="form-check mb-2" class:text-secondary={Number(s.copies) <= 1}>
                                <input class="form-check-input" type="checkbox" bind:checked={s.collate} disabled={Number(s.copies) <= 1} />
                                <span class="form-check-label d-inline-flex align-items-center gap-2">
                                    Collate <CollateIcon collate={s.collate} />
                                </span>
                            </label>
                        </div>
                    </div>
                    {#if !copiesOk}<div class="invalid-feedback d-block">Choose 1 to {caps.max_copies} copies</div>{/if}
                </div>

                {#if !photo}
                    <fieldset class="mb-3">
                        <legend class="form-label">Pages</legend>
                        <div class="row g-1">
                            {#each [['all', 'All'], ['odd', 'Odd pages only'], ['even', 'Even pages only'], ['range', 'Custom']] as [value, label] (value)}
                                <div class="col-6">
                                    <label class="form-check mb-1">
                                        <input class="form-check-input" type="radio" name="pd-pageset" {value} bind:group={s.page_set} disabled={value === 'even' && upload.pages < 2} />
                                        <span class="form-check-label">{label}</span>
                                    </label>
                                </div>
                            {/each}
                        </div>
                        {#if s.page_set === 'range'}
                            <input
                                class="form-control mt-1"
                                class:is-invalid={!rangeValid}
                                placeholder="For example 1-4, 7"
                                aria-label="Pages to print"
                                aria-describedby="pd-range-help"
                                bind:value={s.pages}
                            />
                            <div id="pd-range-help" class="form-hint">Page numbers and ranges, separated by commas.</div>
                        {/if}
                        <label class="form-check mt-2 mb-0">
                            <input class="form-check-input" type="checkbox" bind:checked={s.reverse} />
                            <span class="form-check-label">Reverse order (last page first)</span>
                        </label>
                    </fieldset>
                {/if}

                <div class="row g-2 mb-3">
                    <div class="col-sm-6">
                        <label class="form-label" for="pd-media">Paper size</label>
                        <select id="pd-media" class="form-select" bind:value={s.media} on:change={paperChanged}>
                            {#each caps.sizes as z (z.key)}
                                <option value={z.key}>{z.name} ({z.dims})</option>
                            {/each}
                        </select>
                    </div>
                    <div class="col-sm-6">
                        <label class="form-label" for="pd-type">Paper type</label>
                        <select id="pd-type" class="form-select" bind:value={s.media_type} on:change={paperChanged} disabled={caps.types.length < 2}>
                            {#each caps.types as t (t.key)}
                                <option value={t.key}>{t.name}</option>
                            {/each}
                        </select>
                    </div>
                    {#if caps.sizes.some((z) => z.borderless)}
                        <div class="col-12">
                            <label class="form-check mb-0" class:text-secondary={!borderlessAllowed && !s.borderless}>
                                <input class="form-check-input" type="checkbox" bind:checked={s.borderless} on:change={paperChanged} disabled={!borderlessAllowed && !s.borderless} />
                                <span class="form-check-label">Borderless (no margins)</span>
                            </label>
                            {#if !size?.borderless}<div class="form-hint">Not available for {size?.name}.</div>{/if}
                        </div>
                    {/if}
                    {#if paperNote}<div class="col-12"><div class="form-hint text-warning" role="status">{paperNote}</div></div>{/if}
                </div>

                <div class="row g-2 mb-3">
                    <div class="col-sm-6">
                        <label class="form-label" for="pd-orientation">Orientation</label>
                        <select id="pd-orientation" class="form-select" bind:value={s.orientation}>
                            <option value="auto">Automatic</option>
                            <option value="portrait">Portrait</option>
                            <option value="landscape">Landscape</option>
                        </select>
                    </div>
                    {#if !photo && caps.duplex}
                        <div class="col-sm-6">
                            <label class="form-label" for="pd-sides">Print on both sides</label>
                            <select id="pd-sides" class="form-select" bind:value={s.sides}>
                                <option value="one-sided">Off</option>
                                <option value="two-sided-long-edge" disabled={!sideAllowed('two-sided-long-edge', s)}>Flip on long edge</option>
                                <option value="two-sided-short-edge" disabled={!sideAllowed('two-sided-short-edge', s)}>Flip on short edge</option>
                            </select>
                            {#if duplexHint}<div class="form-hint">{duplexHint}</div>{/if}
                        </div>
                    {/if}
                </div>

                <div class="row g-2 mb-3">
                    {#if caps.color}
                        <div class="col-sm-6">
                            <span class="form-label" id="pd-colour-label">Colour</span>
                            <div class="btn-group w-100" role="radiogroup" aria-labelledby="pd-colour-label">
                                <input type="radio" class="btn-check" name="pd-colour" id="pd-colour-on" value={true} bind:group={s.color} />
                                <label class="btn" for="pd-colour-on">Colour</label>
                                <input type="radio" class="btn-check" name="pd-colour" id="pd-colour-off" value={false} bind:group={s.color} />
                                <label class="btn" for="pd-colour-off">Black and white</label>
                            </div>
                        </div>
                    {/if}
                    {#if caps.qualities.length > 1}
                        <div class="col-sm-6">
                            <label class="form-label" for="pd-quality">Quality</label>
                            <select id="pd-quality" class="form-select" bind:value={s.quality}>
                                {#each caps.qualities as q (q)}
                                    <option value={q}>{QUALITY[q] || q}</option>
                                {/each}
                            </select>
                        </div>
                    {/if}
                </div>

                {#if !photo}
                    <div class="row g-2 mb-3">
                        <div class="col-sm-6">
                            <label class="form-label" for="pd-nup">Pages per sheet</label>
                            <select id="pd-nup" class="form-select" bind:value={s.number_up}>
                                {#each NUMBER_UP as n (n)}<option value={n}>{n}</option>{/each}
                            </select>
                        </div>
                        {#if s.number_up > 1}
                            <div class="col-sm-6">
                                <label class="form-label" for="pd-layout">Page order</label>
                                <select id="pd-layout" class="form-select" bind:value={s.layout}>
                                    <option value="horizontal">Across, then down</option>
                                    <option value="vertical">Down, then across</option>
                                </select>
                            </div>
                            <div class="col-12">
                                <label class="form-check mb-0">
                                    <input class="form-check-input" type="checkbox" bind:checked={s.borders} />
                                    <span class="form-check-label">Print page borders</span>
                                </label>
                            </div>
                        {/if}
                    </div>
                {/if}

                <div class="mb-1">
                    <label class="form-label" for="pd-scale">Scale</label>
                    {#if photo}
                        <select id="pd-scale" class="form-select" bind:value={s.scale}>
                            <option value="fit">Fit the whole photo on the paper</option>
                            <option value="fill">Fill the paper (trims the edges)</option>
                        </select>
                    {:else}
                        <div class="row g-2">
                            <div class={s.scale === 'custom' ? 'col-7' : 'col-12'}>
                                <select id="pd-scale" class="form-select" bind:value={s.scale} disabled={s.number_up > 1} aria-describedby={s.number_up > 1 ? 'pd-scale-help' : undefined}>
                                    <option value="fit">Fit to printable area</option>
                                    <option value="actual">Actual size (100%)</option>
                                    <option value="custom">Custom</option>
                                </select>
                            </div>
                            {#if s.scale === 'custom'}
                                <div class="col-5">
                                    <div class="input-group">
                                        <input class="form-control tabular" class:is-invalid={!scaleValid} type="number" min="25" max="400" step="5" aria-label="Scale in per cent" bind:value={s.scale_percent} />
                                        <span class="input-group-text">%</span>
                                    </div>
                                </div>
                            {/if}
                        </div>
                        {#if s.number_up > 1}<div id="pd-scale-help" class="form-hint">Pages are fitted to their place on the sheet.</div>{/if}
                        {#if !scaleValid}<div class="invalid-feedback d-block">Choose 25% to 400%</div>{/if}
                    {/if}
                </div>
            </form>
        </div>
    </div>

    <div class="card-footer">
        <div class="d-flex flex-wrap align-items-center gap-2">
            <div class="me-auto" aria-live="polite">
                {#if total}
                    <div><strong class="tabular">{plural(total, 'sheet')}</strong> of paper{#if summary}{' '}<span class="text-secondary">({summary})</span>{/if}</div>
                {/if}
                {#if overJob}
                    <div class="small text-danger">One print can be at most {preview.max_per_job} sheets. Choose fewer pages or copies, or ask a staff member.</div>
                {:else if overDay}
                    <div class="small text-danger">You have {plural(preview.day_left, 'sheet')} left for today. Ask a staff member if you need more.</div>
                {:else if preview?.max_per_job && total > preview.max_per_job * 0.75}
                    <div class="small text-warning">Close to the limit of {preview.max_per_job} sheets for one print.</div>
                {:else if preview?.max_per_job && preview.day_left - total < 20}
                    <div class="small text-secondary">{plural(Math.max(preview.day_left - total, 0), 'sheet')} left for today after this.</div>
                {/if}
                {#if status && !status.queue_ready}
                    <div class="small text-secondary">The print queue is starting up. Try again in a minute.</div>
                {:else if status?.state === 'asleep'}
                    <div class="small text-secondary">The printer is waking up. Your document will print once it's ready.</div>
                {:else if status && !status.online}
                    <div class="small text-secondary">The printer is offline. Your document will wait in the queue until it is back.</div>
                {/if}
            </div>
            <button class="btn" type="button" on:click={() => dispatch('cancel')}>Cancel</button>
            <button class="btn btn-primary" type="submit" form="print-settings" disabled={!canPrint}>
                <IconPrinter size={18} class="icon" />
                {sending ? 'Sending…' : 'Print'}
            </button>
        </div>
    </div>
</div>

<style>
    .print-dialog {
        --preview-h: 28rem;
    }

    .preview-col {
        padding: 1rem;
        background: var(--tblr-bg-surface-secondary);
        border-bottom: 1px solid var(--tblr-border-color);
    }

    @media (min-width: 992px) {
        .preview-col {
            border-bottom: 0;
            border-right: 1px solid var(--tblr-border-color);
        }
    }

    @media (max-width: 575.98px) {
        .print-dialog {
            --preview-h: 22rem;
        }
    }

    .preview-area {
        position: relative;
        display: flex;
        align-items: center;
        justify-content: center;
        gap: 1rem;
        height: var(--preview-h);
        border-radius: var(--tblr-border-radius);
    }

    .sheet-wrap {
        display: flex;
        flex-direction: column;
        align-items: center;
        gap: 0.35rem;
        margin: 0;
        /* As large as fits: the height of the area (less the caption), and
           the width it has (half each when front and back show) */
        width: min(100%, calc((var(--preview-h) - 1.75rem) * (var(--ar))));
    }

    .duplex .sheet-wrap {
        width: min(calc(50% - 0.5rem), calc((var(--preview-h) - 1.75rem) * (var(--ar))));
    }

    .sheet {
        position: relative;
        width: 100%;
        aspect-ratio: var(--ar);
        background: #fff;
        box-shadow:
            0 1px 2px rgba(0, 0, 0, 0.2),
            0 4px 12px rgba(0, 0, 0, 0.12);
    }

    .sheet img {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
    }

    .printable {
        position: absolute;
        border: 1px dashed rgba(0, 0, 0, 0.18);
        pointer-events: none;
    }

    .busy {
        position: absolute;
        inset: 0;
        display: flex;
        align-items: center;
        justify-content: center;
        background: color-mix(in srgb, var(--tblr-bg-surface-secondary) 45%, transparent);
    }

    .preview-error {
        position: absolute;
        left: 1rem;
        right: 1rem;
        bottom: 1rem;
        display: flex;
        gap: 0.5rem;
        align-items: flex-start;
        padding: 0.6rem 0.75rem;
        border-radius: var(--tblr-border-radius);
        background: var(--tblr-bg-surface);
        border: 1px solid var(--tblr-border-color);
    }

    .strip {
        display: flex;
        gap: 0.5rem;
        overflow-x: auto;
        padding: 0.5rem 0.25rem 0.25rem;
        margin-top: 0.25rem;
    }

    .thumb {
        display: flex;
        flex-direction: column;
        align-items: center;
        gap: 0.2rem;
        padding: 0.25rem;
        border: 2px solid transparent;
        border-radius: var(--tblr-border-radius);
        background: transparent;
        color: inherit;
        font-size: 0.75rem;
    }

    .thumb.active {
        border-color: var(--tblr-primary);
    }

    .thumb:focus-visible {
        outline: 2px solid var(--tblr-primary);
        outline-offset: 1px;
    }

    .thumb-paper {
        display: block;
        position: relative;
        height: 4.5rem;
        aspect-ratio: var(--ar);
        background: #fff;
        box-shadow: 0 1px 2px rgba(0, 0, 0, 0.2);
    }

    .thumb-paper img {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
    }

    .settings-col {
        padding: 1rem 1.25rem;
    }

    @media (min-width: 992px) {
        .settings-col {
            max-height: calc(var(--preview-h) + 9rem);
            overflow-y: auto;
        }
    }

    fieldset legend.form-label {
        font-size: inherit;
        float: none;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
