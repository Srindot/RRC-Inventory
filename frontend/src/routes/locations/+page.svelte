<script>
    // Locations (manage_inventory): the lab › room › shelf › bin tree. Add,
    // rename, move and delete places (delete only once empty), see what is
    // in each one and move items between them. Moves are logged in each
    // item's history.
    import { onMount } from 'svelte';
    import { can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import ItemPicker from '$lib/items/ItemPicker.svelte';
    import LocationSelect from '$lib/items/LocationSelect.svelte';
    import { CATALOGUE_API, LOCATION_KINDS, call, itemHref, locationTree } from '$lib/items/catalogue.js';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconPencil from '@tabler/icons-svelte-runes/icons/pencil';
    import IconTrash from '@tabler/icons-svelte-runes/icons/trash';
    import IconSitemap from '@tabler/icons-svelte-runes/icons/sitemap';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconBox from '@tabler/icons-svelte-runes/icons/box';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';

    let user = null;
    let ready = false;
    let locations = [];
    let items = [];
    let selectedId = 0;
    let checked = new Set();
    let moveTo = 0;
    let editing = null; // { ID?, name, kind, parent_id, notes }
    let editOpen = false;
    let saving = false;
    let picked = null;
    let pickText = '';

    $: manager = can(user, 'manage_inventory');
    $: tree = locationTree(locations);
    $: selected = locations.find((l) => l.ID === selectedId) || null;
    // Ticked items belong to the location on show: picking another clears them
    let shownId = 0;
    $: if (selectedId !== shownId) {
        shownId = selectedId;
        checked = new Set();
    }
    $: inside = selectedId ? insideOf(selectedId) : new Set();
    $: here = items.filter((i) => inside.has(i.location_id));
    $: unplaced = items.filter((i) => !i.location_id && i.status !== 'retired').length;

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        ready = true;
        if (can(user, 'manage_inventory')) load();
    });

    async function load() {
        const [l, i] = await Promise.all([call(`${CATALOGUE_API}/locations`), call(`${CATALOGUE_API}/items`)]);
        if (l.ok) locations = l.data;
        if (i.ok) items = i.data;
        if (!l.ok || !i.ok) toast.error('Could not load the locations. Please refresh the page.');
        if (selectedId && !locations.some((x) => x.ID === selectedId)) selectedId = 0;
        checked = new Set();
    }

    function insideOf(id) {
        const set = new Set([id]);
        let grew = true;
        while (grew) {
            grew = false;
            for (const l of locations) if (l.parent_id && set.has(l.parent_id) && !set.has(l.ID)) (set.add(l.ID), (grew = true));
        }
        return set;
    }

    const kindLabel = (k) => LOCATION_KINDS.find((x) => x.value === k)?.label || k;
    const childKind = (k) => ({ lab: 'room', room: 'shelf' })[k] || (k ? 'bin' : 'lab');

    function startAdd(parent) {
        editing = { name: '', kind: childKind(parent?.kind), parent_id: parent?.ID || 0, notes: '' };
        editOpen = true;
    }

    function startEdit(loc) {
        editing = { ID: loc.ID, name: loc.name, kind: loc.kind, parent_id: loc.parent_id || 0, notes: loc.notes || '' };
        editOpen = true;
    }

    async function save() {
        saving = true;
        const body = { name: editing.name, kind: editing.kind, parent_id: Number(editing.parent_id) || 0, notes: editing.notes };
        const { ok, data } = await call(editing.ID ? `${CATALOGUE_API}/locations/${editing.ID}` : `${CATALOGUE_API}/locations`, {
            method: editing.ID ? 'PUT' : 'POST',
            json: body
        });
        saving = false;
        if (!ok) return toast.error(data.error);
        toast.success(data.message || 'Saved');
        editOpen = false;
        if (!editing.ID && data.location) selectedId = data.location.ID;
        load();
    }

    async function remove(loc) {
        if (!confirm(`Delete ${loc.name}?`)) return;
        const { ok, data } = await call(`${CATALOGUE_API}/locations/${loc.ID}`, { method: 'DELETE' });
        ok ? toast.success('Location deleted') : toast.error(data.error);
        if (ok) load();
    }

    async function move(ids, to) {
        const { ok, data } = await call(`${CATALOGUE_API}/move`, { json: { item_ids: ids, location_id: Number(to) || 0 } });
        ok ? toast.success(data.message) : toast.error(data.error);
        if (ok) load();
        return ok;
    }

    function toggle(id) {
        checked.has(id) ? checked.delete(id) : checked.add(id);
        checked = checked;
    }

    async function addHere() {
        if (!picked) return;
        if (await move([picked.ID], selectedId)) {
            picked = null;
            pickText = '';
        }
    }
</script>

<svelte:head><title>Locations · RRC</title></svelte:head>

<PageHeader page="locations" subtitle="Where things are kept. Labs hold rooms, rooms hold shelves, shelves hold bins." back={{ href: '/items', label: 'Inventory' }}>
    <svelte:fragment slot="actions">
        {#if manager}<button class="btn btn-primary w-100" type="button" on:click={() => startAdd(null)}><IconPlus size={18} class="icon" /> Add a lab</button>{/if}
    </svelte:fragment>
</PageHeader>

{#if !ready}
    <div class="text-secondary">Loading…</div>
{:else if !user}
    <EmptyState card icon={IconLock} title="Log in to manage locations" subtitle="Locations are managed by staff who look after the inventory.">
        <a slot="action" class="btn btn-primary" href={loginUrl()}>Log in</a>
    </EmptyState>
{:else if !manager}
    <EmptyState card icon={IconLock} title="Only inventory staff can manage locations" subtitle="You can still browse items by location from the Inventory page.">
        <a slot="action" class="btn btn-primary" href="/items">Open Inventory</a>
    </EmptyState>
{:else}
    <div class="row row-cards">
        <div class="col-12 col-lg-5">
            <div class="card">
                <div class="card-header">
                    <h2 class="card-title">All Locations</h2>
                    {#if unplaced}<div class="card-actions small text-secondary"><span class="tabular">{unplaced}</span> {unplaced === 1 ? 'item has' : 'items have'} no location</div>{/if}
                </div>
                {#if tree.length}
                    <div class="list-group list-group-flush">
                        {#each tree as loc (loc.ID)}
                            <div class="list-group-item py-2" class:active={loc.ID === selectedId}>
                                <div class="d-flex align-items-center gap-2" style="padding-left: {loc.depth * 1.25}rem">
                                    <button class="btn btn-link p-0 text-reset text-start flex-fill min-w-0 text-truncate" type="button" on:click={() => (selectedId = loc.ID)}>
                                        <span class="fw-medium">{loc.name}</span>
                                        <span class="text-secondary small ms-1">{kindLabel(loc.kind)}</span>
                                    </button>
                                    {#if loc.item_count}<span class="badge bg-secondary-lt tabular">{loc.item_count}</span>{/if}
                                    <div class="btn-list flex-nowrap">
                                        <button class="btn btn-sm btn-ghost-secondary btn-icon" type="button" on:click={() => startAdd(loc)} aria-label="Add a place inside {loc.name}" title="Add inside"><IconPlus size={16} class="icon" /></button>
                                        <button class="btn btn-sm btn-ghost-secondary btn-icon" type="button" on:click={() => startEdit(loc)} aria-label="Edit {loc.name}" title="Rename or move"><IconPencil size={16} class="icon" /></button>
                                        <button class="btn btn-sm btn-ghost-danger btn-icon" type="button" on:click={() => remove(loc)} aria-label="Delete {loc.name}" title="Delete"><IconTrash size={16} class="icon" /></button>
                                    </div>
                                </div>
                            </div>
                        {/each}
                    </div>
                {:else}
                    <EmptyState icon={IconSitemap} title="No locations yet" subtitle="Start with a lab, then add its rooms, shelves and bins.">
                        <button slot="action" class="btn btn-primary" type="button" on:click={() => startAdd(null)}>Add a lab</button>
                    </EmptyState>
                {/if}
            </div>
        </div>

        <div class="col-12 col-lg-7">
            {#if selected}
                <div class="card">
                    <div class="card-header">
                        <div>
                            <h2 class="card-title">{selected.name}</h2>
                            <div class="small text-secondary">{selected.path}</div>
                        </div>
                        <div class="card-actions btn-list">
                            <a class="btn btn-sm" href="/labels?location={selected.ID}"><IconPrinter size={16} class="icon" /> Labels</a>
                            <a class="btn btn-sm" href="/items?location={selected.ID}">Open in Inventory</a>
                        </div>
                    </div>
                    {#if selected.notes}<div class="card-body border-bottom text-secondary">{selected.notes}</div>{/if}
                    <div class="card-body border-bottom">
                        <label class="form-label" for="add-here">Put an item here</label>
                        <form class="d-flex gap-2" on:submit|preventDefault={addHere}>
                            <div class="flex-fill"><ItemPicker id="add-here" {items} bind:value={picked} bind:text={pickText} /></div>
                            <button class="btn btn-primary" type="submit" disabled={!picked}>Move here</button>
                        </form>
                    </div>
                    {#if here.length}
                        <div class="list-group list-group-flush">
                            {#each here as it (it.ID)}
                                <label class="list-group-item d-flex align-items-center gap-3">
                                    <input class="form-check-input m-0" type="checkbox" checked={checked.has(it.ID)} on:change={() => toggle(it.ID)} />
                                    <div class="flex-fill min-w-0">
                                        <a class="fw-medium text-reset" href={itemHref(it)}>{it.name}</a>
                                        <div class="small text-secondary text-truncate">
                                            <span class="font-monospace">{it.asset_tag}</span>{#if it.location_id !== selectedId} · {it.location_path}{/if}
                                        </div>
                                    </div>
                                    {#if it.status !== 'working'}<StatusBadge status={it.status} />{/if}
                                </label>
                            {/each}
                        </div>
                        <div class="card-footer">
                            <div class="row g-2 align-items-center">
                                <div class="col-12 col-sm"><LocationSelect bind:value={moveTo} {locations} none="Take off any shelf" /></div>
                                <div class="col-12 col-sm-auto">
                                    <button class="btn btn-primary w-100" type="button" disabled={!checked.size} on:click={() => move([...checked], moveTo)}>
                                        Move {checked.size || ''} {checked.size === 1 ? 'item' : 'items'}
                                    </button>
                                </div>
                            </div>
                        </div>
                    {:else}
                        <EmptyState icon={IconBox} title="Nothing here yet" subtitle="Put items here with the search above, or from an item's Edit dialog." />
                    {/if}
                </div>
            {:else}
                <EmptyState card icon={IconSitemap} title="Pick a location" subtitle="Choose a location on the left to see and move what is kept there." />
            {/if}
        </div>
    </div>

    <Modal bind:open={editOpen} title={editing?.ID ? 'Edit Location' : 'Add a Location'}>
        {#if editing}
            <form id="loc-form" on:submit|preventDefault={save}>
                <div class="mb-3">
                    <label class="form-label required" for="loc-name">Name</label>
                    <!-- svelte-ignore a11y_autofocus -->
                    <input id="loc-name" class="form-control" bind:value={editing.name} maxlength="60" required autofocus placeholder="e.g. Shelf B" />
                </div>
                <div class="row g-3 mb-3">
                    <div class="col-12 col-sm-5">
                        <label class="form-label" for="loc-kind">Kind</label>
                        <select id="loc-kind" class="form-select" bind:value={editing.kind}>
                            {#each LOCATION_KINDS as k}<option value={k.value}>{k.label}</option>{/each}
                        </select>
                    </div>
                    <div class="col-12 col-sm-7">
                        <label class="form-label" for="loc-parent">Inside</label>
                        <LocationSelect id="loc-parent" bind:value={editing.parent_id} {locations} none="Nothing (a lab)" exclude={editing.ID ? [editing.ID] : []} />
                    </div>
                </div>
                <div>
                    <label class="form-label" for="loc-notes">Notes</label>
                    <textarea id="loc-notes" class="form-control" rows="2" maxlength="300" bind:value={editing.notes} placeholder="e.g. key with the lab manager"></textarea>
                </div>
            </form>
        {/if}
        <svelte:fragment slot="footer" let:close>
            <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
            <button class="btn btn-primary" type="submit" form="loc-form" disabled={saving}>{editing?.ID ? 'Save' : 'Add location'}</button>
        </svelte:fragment>
    </Modal>
{/if}

<style>
    .min-w-0 {
        min-width: 0;
    }
</style>
