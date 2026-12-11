<script>
    // The training someone needs to borrow (or take) an item.
    //
    //     <TrainingRequirementControl itemId={item.ID} value={item.requires_training_id} onchange={reload} />
    //
    // Training and inventory managers get a picker that saves straight away
    // (PUT /api/training/requirements/items/:id, logged in the item's
    // history); everyone else sees a line saying which training it needs, or
    // nothing when it needs none. The server enforces it when borrowing and
    // taking. On the item page it is the "Training" line of the details
    // (lib/items/TrainingFact.svelte, registered in lib/items/sections.js).
    import { onMount } from 'svelte';
    import { api, can, getUser, loginUrl } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { errorOf } from '$lib/labcare.js';
    import IconCertificate from '@tabler/icons-svelte-runes/icons/certificate';

    /** @type {number} */
    export let itemId;
    /** @type {number|null} The item's requires_training_id */
    export let value = null;
    /** 'borrow' for equipment, 'take' for consumables */
    export let action = 'borrow';
    /** Hide the picker's own label (when the page labels it already) */
    export let bare = false;
    /** @type {((id: number|null) => void) | null} called after a change is saved */
    export let onchange = null;

    let user = null;
    let trainings = [];
    let loaded = false;
    let busy = false;

    $: canEdit = can(user, 'manage_training') || can(user, 'manage_inventory');
    $: current = trainings.find((t) => t.ID === value);

    onMount(async () => {
        user = getUser();
        if (!user) {
            loaded = true;
            return; // the list needs an account
        }
        try {
            const response = await api('/api/trainings');
            if (response.ok) trainings = await response.json();
        } catch {
            // offline: the picker stays empty
        }
        loaded = true;
    });

    async function save(event) {
        const select = event.currentTarget; // gone once the handler awaits
        const picked = select.value ? Number(select.value) : null;
        busy = true;
        try {
            const response = await api(`/api/training/requirements/items/${itemId}`, {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ training_id: picked })
            });
            if (!response.ok) {
                toast.error(await errorOf(response));
                select.value = value ?? '';
                return;
            }
            value = picked;
            toast.success('Saved');
            onchange?.(picked);
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }
</script>

{#if canEdit}
    <div>
        {#if !bare}<label class="form-label" for="item-training-{itemId}">Training needed to {action}</label>{/if}
        <select id="item-training-{itemId}" class="form-select form-select-sm" value={value ?? ''} on:change={save} disabled={busy}
            aria-label={bare ? `Training needed to ${action}` : undefined}>
            <option value="">None</option>
            {#each trainings as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
        </select>
        <div class="form-hint">People without it can't {action} this item. <a href="/training">Manage trainings</a></div>
    </div>
{:else if value && loaded}
    <div class="d-flex align-items-center gap-2">
        <IconCertificate size={18} class="icon text-secondary flex-shrink-0" />
        {#if current}
            <span>Needs the '{current.name}' training to {action}. <a href="/training">Your training</a></span>
        {:else if !user}
            <span>Needs a training to {action}. <a href={loginUrl()}>Log in</a> to see which.</span>
        {:else}
            <span>Needs a training to {action}. <a href="/training">Your training</a></span>
        {/if}
    </div>
{/if}
