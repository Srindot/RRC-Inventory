<script>
    // A select of locations, indented as a tree:
    //
    //     <LocationSelect bind:value={locationId} locations={locs} none="No location" />
    //
    // value is a location ID, 0 for none. Pass `locations` (GET
    // /api/catalogue/locations) or let it load them; `exclude` leaves out
    // locations (and everything inside them), e.g. a location being moved.
    import { onMount } from 'svelte';
    import { CATALOGUE_API, locationTree } from './catalogue.js';

    export let value = 0;
    /** @type {any[] | null} */
    export let locations = null;
    export let id = '';
    export let none = 'No location';
    /** @type {number[]} */
    export let exclude = [];
    export let disabled = false;

    let loaded = locations;
    onMount(async () => {
        if (locations) return;
        const r = await fetch(`${CATALOGUE_API}/locations`).catch(() => null);
        loaded = r?.ok ? await r.json() : [];
    });
    $: if (locations) loaded = locations;

    $: tree = locationTree(loaded || []);
    $: hidden = hiddenIds(tree, exclude);

    function hiddenIds(rows, roots) {
        const out = new Set(roots);
        // rows are in tree order: anything deeper right after a hidden row is inside it
        let depth = -1;
        for (const r of rows) {
            if (depth >= 0 && r.depth > depth) out.add(r.ID);
            else depth = out.has(r.ID) ? r.depth : -1;
        }
        return out;
    }
</script>

<select {id} class="form-select" bind:value {disabled}>
    <option value={0}>{none}</option>
    {#each tree as l (l.ID)}
        {#if !hidden.has(l.ID)}
            <option value={l.ID}>{'   '.repeat(l.depth)}{l.name}</option>
        {/if}
    {/each}
</select>
