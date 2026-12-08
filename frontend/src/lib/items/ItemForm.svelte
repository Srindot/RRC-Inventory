<script>
    // The Add Item / Edit Item dialog (manage_inventory):
    //
    //     <ItemForm bind:open item={null} on:saved={(e) => goto(itemHref(e.detail))} />
    //
    // `item` null adds a new item. Saving calls POST or PUT
    // /api/catalogue/items; the server checks everything again.
    import { createEventDispatcher } from 'svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import { toast } from '$lib/toast.js';
    import LocationSelect from './LocationSelect.svelte';
    import { CATALOGUE_API, ITEM_STATUSES, KINDS, call } from './catalogue.js';

    export let open = false;
    /** @type {any} */
    export let item = null;
    /** @type {any[] | null} */
    export let locations = null;
    /** @type {string[]} */
    export let categories = [];

    const dispatch = createEventDispatcher();
    const LABS = ['Main Lab', 'Mech Lab', 'Control Lab'];
    let f = blank();
    let saving = false;
    let error = '';
    let wasOpen = false;

    $: if (open && !wasOpen) {
        f = item ? fromItem(item) : blank();
        error = '';
    }
    $: wasOpen = open;

    function blank() {
        return {
            name: '', asset_tag: '', kind: 'equipment', category: '', location_id: 0, status: 'working',
            manufacturer: '', model_number: '', serial_number: '', cost: '', purchase_date: '', funding_source: '',
            unit: '', stock_level: 0, reorder_level: 0, total_quantity: 0, home_lab: '', notes: '',
            tracked: false, lab_only: false, needs_approval: false
        };
    }

    function fromItem(it) {
        return {
            ...blank(),
            ...Object.fromEntries(Object.keys(blank()).filter((k) => it[k] !== undefined && it[k] !== null).map((k) => [k, it[k]])),
            location_id: it.location_id || 0,
            cost: it.purchase_cost_paise ? (it.purchase_cost_paise / 100).toFixed(2) : '',
            purchase_date: it.purchase_date ? String(it.purchase_date).slice(0, 10) : ''
        };
    }

    async function save() {
        error = '';
        const cost = String(f.cost).trim();
        if (cost && !/^\d+(\.\d{1,2})?$/.test(cost)) {
            error = 'Give the cost in rupees, e.g. 32000 or 32000.50.';
            return;
        }
        const body = {
            name: f.name, asset_tag: f.asset_tag || '', kind: f.kind, category: f.category, location_id: Number(f.location_id) || 0,
            status: f.status, manufacturer: f.manufacturer, model_number: f.model_number, serial_number: f.serial_number,
            purchase_cost_paise: cost ? Math.round(Number(cost) * 100) : 0, purchase_date: f.purchase_date || '',
            funding_source: f.funding_source, unit: f.unit, reorder_level: Number(f.reorder_level) || 0,
            total_quantity: Number(f.total_quantity) || 0, home_lab: f.home_lab, notes: f.notes,
            tracked: f.tracked, lab_only: f.lab_only, needs_approval: f.needs_approval
        };
        if (!item) body.stock_level = Number(f.stock_level) || 0;
        saving = true;
        const { ok, data } = await call(item ? `${CATALOGUE_API}/items/${item.ID}` : `${CATALOGUE_API}/items`, {
            method: item ? 'PUT' : 'POST',
            json: body
        });
        saving = false;
        if (!ok) {
            error = data.error;
            return;
        }
        toast.success(data.message || 'Saved');
        open = false;
        dispatch('saved', data.item);
    }
</script>

<Modal bind:open title={item ? 'Edit Item' : 'Add Item'} size="lg">
    <form id="item-form" on:submit|preventDefault={save}>
        {#if error}<div class="alert alert-danger" role="alert">{error}</div>{/if}
        <div class="row g-3">
            <div class="col-12 col-md-8">
                <label class="form-label required" for="if-name">Name</label>
                <!-- svelte-ignore a11y_autofocus -->
                <input id="if-name" class="form-control" bind:value={f.name} maxlength="100" required autofocus />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-kind">Kind</label>
                <select id="if-kind" class="form-select" bind:value={f.kind}>
                    {#each KINDS as k}<option value={k.value}>{k.label}</option>{/each}
                </select>
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-tag">Asset tag</label>
                <input id="if-tag" class="form-control" bind:value={f.asset_tag} maxlength="32" placeholder={item ? '' : 'Given automatically'} />
                <div class="form-hint">Only change it to match a label already on the item.</div>
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-category">Category</label>
                <input id="if-category" class="form-control" list="if-categories" bind:value={f.category} maxlength="60" placeholder="e.g. Cameras" />
                <datalist id="if-categories">{#each categories as c}<option value={c}></option>{/each}</datalist>
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-status">Status</label>
                <select id="if-status" class="form-select" bind:value={f.status}>
                    {#each ITEM_STATUSES as s}<option value={s.value}>{s.label}</option>{/each}
                </select>
            </div>
            <div class="col-12 col-md-8">
                <label class="form-label" for="if-location">Location</label>
                <LocationSelect id="if-location" bind:value={f.location_id} {locations} />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-lab">Home lab</label>
                <select id="if-lab" class="form-select" bind:value={f.home_lab}>
                    <option value="">Not set</option>
                    {#each LABS as lab}<option value={lab}>{lab}</option>{/each}
                    {#if f.home_lab && !LABS.includes(f.home_lab)}<option value={f.home_lab}>{f.home_lab}</option>{/if}
                </select>
            </div>

            {#if f.kind === 'consumable'}
                <div class="col-6 col-md-4">
                    <label class="form-label" for="if-unit">Unit</label>
                    <input id="if-unit" class="form-control" bind:value={f.unit} maxlength="20" placeholder="pcs, m, g" />
                </div>
                <div class="col-6 col-md-4">
                    <label class="form-label" for="if-stock">Stock level</label>
                    <input id="if-stock" type="number" min="0" class="form-control" bind:value={f.stock_level} disabled={!!item} />
                    {#if item}<div class="form-hint">Change stock from the Consumables page, so it is logged.</div>{/if}
                </div>
                <div class="col-6 col-md-4">
                    <label class="form-label" for="if-reorder">Reorder level</label>
                    <input id="if-reorder" type="number" min="0" class="form-control" bind:value={f.reorder_level} />
                    <div class="form-hint">Low on stock at or below this. 0 for no alert.</div>
                </div>
            {:else}
                <div class="col-6 col-md-4">
                    <label class="form-label" for="if-qty">Total quantity</label>
                    <input id="if-qty" type="number" min="0" class="form-control" bind:value={f.total_quantity} />
                    <div class="form-hint">0 if nobody has counted.</div>
                </div>
            {/if}

            <div class="col-12"><div class="hr-text my-1">Details</div></div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-make">Manufacturer</label>
                <input id="if-make" class="form-control" bind:value={f.manufacturer} maxlength="100" />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-model">Model number</label>
                <input id="if-model" class="form-control" bind:value={f.model_number} maxlength="100" />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-serial">Serial number</label>
                <input id="if-serial" class="form-control" bind:value={f.serial_number} maxlength="100" />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-cost">Purchase cost (₹)</label>
                <input id="if-cost" class="form-control tabular" inputmode="decimal" bind:value={f.cost} placeholder="0.00" />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-date">Purchase date</label>
                <input id="if-date" type="date" class="form-control" bind:value={f.purchase_date} />
            </div>
            <div class="col-12 col-md-4">
                <label class="form-label" for="if-funding">Funding source</label>
                <input id="if-funding" class="form-control" bind:value={f.funding_source} maxlength="100" placeholder="Grant or budget" />
            </div>
            <div class="col-12">
                <label class="form-label" for="if-notes">Notes</label>
                <textarea id="if-notes" class="form-control" rows="2" bind:value={f.notes} maxlength="500" placeholder="e.g. comes with a USB-C cable and a tripod plate"></textarea>
            </div>
            <div class="col-12">
                <label class="form-check">
                    <input class="form-check-input" type="checkbox" bind:checked={f.tracked} />
                    <span class="form-check-label">Tracked: valuable, borrowers take responsibility for it</span>
                </label>
                <label class="form-check">
                    <input class="form-check-input" type="checkbox" bind:checked={f.lab_only} />
                    <span class="form-check-label">Lab only: not to be taken out of the lab</span>
                </label>
                <label class="form-check mb-0">
                    <input class="form-check-input" type="checkbox" bind:checked={f.needs_approval} />
                    <span class="form-check-label">Needs approval before it is borrowed</span>
                </label>
            </div>
        </div>
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="item-form" disabled={saving}>{saving ? 'Saving…' : item ? 'Save' : 'Add item'}</button>
    </svelte:fragment>
</Modal>
