<script module>
    let counter = 0;
</script>

<script>
    // A search box that picks an item from the catalogue, by name, asset tag,
    // serial number or category:
    //
    //     <ItemPicker bind:value={item} bind:text on:select={(e) => use(e.detail)} />
    //
    // `value` is the picked item (null until one is picked); `text` is what
    // is typed, so a form can still take a name that is not in the list
    // (the borrow form does). Typing clears `value` unless the text still
    // names the picked item. Pass `items` if the page has them already;
    // otherwise they are loaded from /api/catalogue/items.
    import { createEventDispatcher, onMount } from 'svelte';
    import { api } from '$lib/auth.js';
    import { normaliseTag } from '$lib/qr.js';
    import { statusLabel, statusClass } from '$lib/ui/status.js';
    import { CATALOGUE_API, itemKey, outCount } from './catalogue.js';
    import IconSearch from '@tabler/icons-svelte-runes/icons/search';

    /** @type {any[] | null} */
    export let items = null;
    /** @type {any} the picked item */
    export let value = null;
    export let text = '';
    export let id = `item-picker-${++counter}`;
    export let placeholder = 'Name or asset tag, e.g. RealSense or RRC-0142';
    export let required = false;
    /** Leave out retired items */
    export let hideRetired = true;
    /** @type {(item: any) => boolean} only offer items this accepts */
    export let filter = () => true;
    /** Called with the picked item, for runes pages (or use on:select) */
    export let onselect = null;

    const dispatch = createEventDispatcher();
    const MAX = 8;
    let open = false;
    let active = 0;
    // Enter picks the highlighted item only once someone has moved to it
    // (arrow keys or the mouse), or when it is an exact match (its tag or
    // its whole name): never a partial match they may not have noticed.
    let navigated = false;
    let loaded = items;

    onMount(async () => {
        if (items) return;
        try {
            // With the session, so staff can search by serial number too
            const r = await api(`${CATALOGUE_API}/items`);
            if (r.ok) loaded = await r.json();
        } catch {
            loaded = [];
        }
    });
    $: if (items) loaded = items;

    const fold = (s) => itemKey(s);

    $: pool = (loaded || []).filter((i) => (!hideRetired || i.status !== 'retired') && filter(i));
    $: matches = search(text, pool);
    $: if (active >= matches.length) active = 0;
    // Typing something else un-picks the item
    $: if (value && itemKey(text) !== itemKey(value.name) && normaliseTag(text) !== value.asset_tag) value = null;

    function search(q, list) {
        const tag = normaliseTag(q);
        const key = fold(q);
        if (!key) return [];
        const scored = [];
        for (const it of list) {
            let score = 0;
            if (tag && it.asset_tag === tag) score = 100;
            else if (it.asset_tag && fold(it.asset_tag) === key) score = 90;
            else if (fold(it.name) === key) score = 80;
            else if (fold(it.name).startsWith(key)) score = 60;
            else if (fold(it.name).includes(key)) score = 40;
            else if ([it.asset_tag, it.serial_number, it.category, it.manufacturer, it.model_number].some((f) => fold(f).includes(key))) score = 20;
            if (score) scored.push([score, it]);
        }
        return scored
            .sort((a, b) => b[0] - a[0] || a[1].name.localeCompare(b[1].name))
            .slice(0, MAX)
            .map(([, it]) => it);
    }

    function exact(it) {
        if (!it) return false;
        const typed = String(text || '').trim().toUpperCase();
        return (!!it.asset_tag && (it.asset_tag === normaliseTag(typed) || it.asset_tag === typed)) || fold(it.name) === fold(text);
    }

    function pick(it) {
        value = it;
        text = it.name;
        open = false;
        dispatch('select', it);
        onselect?.(it);
    }

    function onKeydown(e) {
        if (!matches.length) return;
        if (e.key === 'ArrowDown') {
            e.preventDefault();
            open = true;
            navigated = true;
            active = (active + 1) % matches.length;
        } else if (e.key === 'ArrowUp') {
            e.preventDefault();
            open = true;
            navigated = true;
            active = (active - 1 + matches.length) % matches.length;
        } else if (e.key === 'Enter' && open && !(value && matches.length === 1 && matches[0].ID === value.ID)) {
            // Half a name doesn't submit the form either: the list stays open.
            e.preventDefault();
            if (navigated || exact(matches[active])) pick(matches[active]);
        } else if (e.key === 'Escape') {
            open = false;
        }
    }

    const availability = (it) => {
        const out = outCount(it);
        if (it.kind === 'consumable') return `${it.stock_level ?? 0} ${it.unit || 'in stock'}`;
        if (it.total_quantity) return `${it.free ?? Math.max(it.total_quantity - out, 0)} of ${it.total_quantity} free`;
        return out ? `${out} out` : 'In the lab';
    };
</script>

<div class="position-relative">
    <div class="input-icon">
        <span class="input-icon-addon"><IconSearch size={18} class="icon" /></span>
        <input
            {id}
            type="text"
            class="form-control"
            bind:value={text}
            {placeholder}
            {required}
            autocomplete="off"
            role="combobox"
            aria-expanded={open && matches.length > 0}
            aria-controls="{id}-list"
            aria-autocomplete="list"
            aria-activedescendant={open && matches.length ? `${id}-opt-${active}` : undefined}
            on:input={() => {
                open = true;
                navigated = false;
            }}
            on:focus={() => (open = true)}
            on:blur={() => setTimeout(() => (open = false), 150)}
            on:keydown={onKeydown}
        />
    </div>
    {#if open && matches.length && !(value && matches.length === 1 && matches[0].ID === value.ID)}
        <div class="dropdown-menu show w-100 picker-menu" id="{id}-list" role="listbox">
            {#each matches as it, i (it.ID)}
                <button
                    type="button"
                    id="{id}-opt-{i}"
                    role="option"
                    aria-selected={i === active}
                    class="dropdown-item d-flex align-items-start gap-2"
                    class:active={i === active}
                    on:mousedown|preventDefault={() => pick(it)}
                    on:mouseenter={() => {
                        active = i;
                        navigated = true;
                    }}
                >
                    <div class="flex-fill min-w-0">
                        <div class="text-truncate fw-medium">{it.name}</div>
                        <div class="small text-secondary text-truncate">
                            {[it.asset_tag, it.location_path || it.home_lab].filter(Boolean).join(' · ')}
                        </div>
                    </div>
                    <div class="d-flex flex-column align-items-end gap-1 flex-shrink-0">
                        {#if it.status && it.status !== 'working'}
                            <span class="badge {statusClass(it.status)}">{statusLabel(it.status)}</span>
                        {/if}
                        <span class="small text-secondary tabular">{availability(it)}</span>
                    </div>
                </button>
            {/each}
        </div>
    {/if}
</div>

<style>
    .picker-menu {
        max-height: 22rem;
        overflow-y: auto;
        z-index: 1050;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
