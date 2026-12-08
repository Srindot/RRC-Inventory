<script>
    // Quick jump: one search box for the whole site. Opens from the search
    // button in the top bar, Ctrl+K / Cmd+K, or "/" when not typing in a
    // field. It finds pages (their label, description and keywords in
    // lib/nav.js) and items in the catalogue (by name or asset tag).
    //
    // Keyboard: Up/Down move, Enter opens, Esc closes. The input is a
    // combobox over a listbox, so screen readers follow the highlighted
    // result.
    import { tick } from 'svelte';
    import { goto } from '$app/navigation';
    import { visiblePages, sectionByKey } from '$lib/nav.js';
    import { normaliseTag } from '$lib/qr.js';
    import IconSearch from '@tabler/icons-svelte-runes/icons/search';
    import IconBox from '@tabler/icons-svelte-runes/icons/box';
    import IconCornerDownLeft from '@tabler/icons-svelte-runes/icons/corner-down-left';

    export let open = false;
    export let user = null;

    let query = '';
    let active = 0;
    let input;
    let dialog;
    let returnFocus = null;
    let items = null; // loaded the first time quick jump opens
    let itemsFailed = false;

    const MAX_ITEMS = 8;

    // Same rule as the borrow form: case, spaces and punctuation don't matter
    const fold = (s) => (s || '').toLowerCase().replace(/[^\p{L}\p{N}]/gu, '');

    function scorePage(p, q) {
        if (!q) return 1;
        const label = p.label.toLowerCase();
        const needle = q.toLowerCase();
        if (label.startsWith(needle)) return 4;
        if (label.includes(needle)) return 3;
        if ((p.keywords || []).some((k) => k.toLowerCase().includes(needle))) return 2;
        if (p.description.toLowerCase().includes(needle)) return 1;
        return 0;
    }

    $: q = query.trim();
    $: pageResults = visiblePages(user)
        .map((p) => ({ p, s: scorePage(p, q) }))
        .filter((r) => r.s > 0)
        .sort((a, b) => b.s - a.s)
        .map(({ p }) => ({
            type: 'page',
            id: `qj-page-${p.key}`,
            href: p.href,
            label: p.label,
            detail: p.description,
            section: sectionByKey(p.section)?.label || '',
            icon: p.icon
        }));
    $: itemResults = q && items ? matchItems(q) : [];
    /** @type {any[]} */
    let results = [];
    $: results = [...pageResults, ...itemResults];
    $: if (active >= results.length) active = Math.max(0, results.length - 1);
    $: activeId = results[active]?.id;

    function matchItems(text) {
        const tag = normaliseTag(text);
        const key = fold(text);
        if (!key) return [];
        const out = [];
        for (const it of items) {
            const byTag = tag && it.asset_tag === tag;
            if (byTag || fold(it.name).includes(key) || fold(it.asset_tag).includes(key)) {
                out.push({
                    type: 'item',
                    id: `qj-item-${it.ID}`,
                    // Until items have their own page, the catalogue opens filtered to it
                    href: `/items?q=${encodeURIComponent(it.name)}`,
                    label: it.name,
                    detail: [it.asset_tag, it.home_lab].filter(Boolean).join(' · '),
                    exact: byTag
                });
            }
            if (out.length >= MAX_ITEMS * 3) break;
        }
        return out.sort((a, b) => Number(b.exact) - Number(a.exact)).slice(0, MAX_ITEMS);
    }

    async function loadItems() {
        if (items) return;
        try {
            const response = await fetch('/api/items');
            if (!response.ok) throw new Error();
            items = (await response.json()).map(({ ID, name, asset_tag, home_lab }) => ({ ID, name, asset_tag, home_lab }));
            itemsFailed = false;
        } catch {
            itemsFailed = true;
        }
    }

    let wasOpen = false;
    $: if (open !== wasOpen) {
        wasOpen = open;
        if (open) opened();
        else closed();
    }

    async function opened() {
        returnFocus = document.activeElement;
        query = '';
        active = 0;
        document.body.classList.add('modal-open');
        loadItems();
        await tick();
        input?.focus();
    }

    function closed() {
        document.body.classList.remove('modal-open');
        if (returnFocus && document.contains(returnFocus)) returnFocus.focus?.();
        returnFocus = null;
    }

    function close() {
        open = false;
    }

    async function choose(result) {
        if (!result) return;
        close();
        await goto(result.href);
    }

    function scrollActive() {
        tick().then(() => document.getElementById(activeId)?.scrollIntoView({ block: 'nearest' }));
    }

    function onInputKey(e) {
        if (e.key === 'ArrowDown') {
            e.preventDefault();
            active = results.length ? (active + 1) % results.length : 0;
            scrollActive();
        } else if (e.key === 'ArrowUp') {
            e.preventDefault();
            active = results.length ? (active - 1 + results.length) % results.length : 0;
            scrollActive();
        } else if (e.key === 'Enter') {
            e.preventDefault();
            choose(results[active]);
        }
    }

    function onDialogKey(e) {
        if (e.key === 'Escape') {
            e.preventDefault();
            close();
        } else if (e.key === 'Tab') {
            // Only the box and the close button take focus; the results are
            // reached with the arrow keys.
            const stops = [...dialog.querySelectorAll('input, button')];
            const i = stops.indexOf(document.activeElement);
            e.preventDefault();
            stops[(i + (e.shiftKey ? -1 : 1) + stops.length) % stops.length]?.focus();
        }
    }

    // Ctrl+K / Cmd+K anywhere; "/" when not typing somewhere
    function onWindowKey(e) {
        if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'k') {
            e.preventDefault();
            open = !open;
            return;
        }
        if (open || e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey) return;
        const t = e.target;
        if (t?.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(t?.tagName)) return;
        e.preventDefault();
        open = true;
    }
</script>

<svelte:window on:keydown={onWindowKey} />

{#if open}
    <!-- svelte-ignore a11y_click_events_have_key_events a11y_no_noninteractive_element_interactions -->
    <div
        class="modal d-block quick-jump"
        role="dialog"
        aria-modal="true"
        aria-labelledby="qj-title"
        tabindex="-1"
        bind:this={dialog}
        on:keydown={onDialogKey}
        on:click|self={close}
    >
        <div class="modal-dialog modal-lg modal-fullscreen-sm-down" role="document">
            <div class="modal-content">
                <h2 id="qj-title" class="visually-hidden">Search the site</h2>
                <div class="modal-header gap-2">
                    <IconSearch size={20} class="icon text-secondary flex-shrink-0" />
                    <input
                        bind:this={input}
                        bind:value={query}
                        on:keydown={onInputKey}
                        on:input={() => (active = 0)}
                        class="form-control form-control-flush qj-input"
                        type="text"
                        placeholder="Search pages and items"
                        autocomplete="off"
                        spellcheck="false"
                        role="combobox"
                        aria-label="Search pages and items"
                        aria-expanded="true"
                        aria-controls="qj-list"
                        aria-autocomplete="list"
                        aria-activedescendant={activeId}
                    />
                    <button type="button" class="btn-close" aria-label="Close search" on:click={close}></button>
                </div>
                <div class="modal-body p-0">
                    <ul id="qj-list" class="list-group list-group-flush qj-list" role="listbox" aria-label="Results">
                        {#each results as r, i (r.id)}
                            {#if i === 0 || results[i - 1].type !== r.type}
                                <li class="list-group-item qj-heading subheader py-2" role="presentation">
                                    {r.type === 'page' ? 'Pages' : 'Items'}
                                </li>
                            {/if}
                            <!-- svelte-ignore a11y_click_events_have_key_events -->
                            <li
                                id={r.id}
                                class="list-group-item list-group-item-action d-flex align-items-center gap-3 qj-option"
                                class:active={i === active}
                                role="option"
                                aria-selected={i === active}
                                on:mousemove={() => (active = i)}
                                on:click={() => choose(r)}
                            >
                                <span class="avatar avatar-sm bg-secondary-lt flex-shrink-0">
                                    {#if r.type === 'page'}<svelte:component this={r.icon} size={18} class="icon" />{:else}<IconBox size={18} class="icon" />{/if}
                                </span>
                                <span class="flex-fill min-w-0">
                                    <span class="d-block fw-medium text-truncate">
                                        {r.label}{#if r.section && r.section !== r.label}<span class="text-secondary fw-normal small"> · {r.section}</span>{/if}
                                    </span>
                                    {#if r.detail}<span class="d-block text-secondary small text-truncate">{r.detail}</span>{/if}
                                </span>
                                {#if i === active}<IconCornerDownLeft size={16} class="icon text-secondary flex-shrink-0 d-none d-sm-inline" />{/if}
                            </li>
                        {:else}
                            <li class="list-group-item text-secondary py-4 text-center" role="presentation">
                                No pages or items match "{q}".
                            </li>
                        {/each}
                    </ul>
                    {#if q && itemsFailed}
                        <div class="text-secondary small px-3 py-2">Items could not be loaded, so only pages are shown.</div>
                    {/if}
                </div>
                <div class="modal-footer justify-content-start gap-3 text-secondary small py-2 d-none d-sm-flex">
                    <span><kbd>↑</kbd> <kbd>↓</kbd> to move</span>
                    <span><kbd>Enter</kbd> to open</span>
                    <span><kbd>Esc</kbd> to close</span>
                </div>
            </div>
        </div>
    </div>
    <div class="modal-backdrop show"></div>
{/if}

<style>
    .quick-jump .modal-dialog {
        margin-top: 10vh;
    }

    @media (max-width: 575.98px) {
        .quick-jump .modal-dialog {
            margin-top: 0;
        }
    }

    .qj-input {
        font-size: 1rem;
        box-shadow: none;
    }

    .qj-list {
        max-height: min(60vh, 32rem);
        overflow-y: auto;
    }

    @media (max-width: 575.98px) {
        .qj-list {
            max-height: none;
        }
    }

    .qj-option {
        cursor: pointer;
    }

    .qj-option.active {
        background: var(--tblr-bg-surface-secondary);
        color: inherit;
        border-color: var(--tblr-border-color);
    }

    .qj-heading {
        background: transparent;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
