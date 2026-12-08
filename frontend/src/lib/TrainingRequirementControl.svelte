<script>
    // The training someone needs to borrow an item.
    //
    //     <TrainingRequirementControl itemId={item.id} bind:value={item.requires_training_id} />
    //
    // Training and inventory managers get a picker that saves straight away
    // (PUT /api/training/requirements/items/:id, logged in the item's
    // history); everyone else sees a line saying which training it needs, or
    // nothing when it needs none. The server enforces it when borrowing.
    import { onMount } from 'svelte';
    import { api, can, getUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { errorOf } from '$lib/labcare.js';
    import IconCertificate from '@tabler/icons-svelte-runes/icons/certificate';

    /** @type {number} */
    export let itemId;
    /** @type {number|null} The item's requires_training_id */
    export let value = null;

    let user = null;
    let trainings = [];
    let busy = false;

    $: canEdit = can(user, 'manage_training') || can(user, 'manage_inventory');
    $: current = trainings.find((t) => t.ID === value);

    onMount(async () => {
        user = getUser();
        if (!user) return; // the list needs an account; anonymous visitors see nothing
        try {
            const response = await api('/api/trainings');
            if (response.ok) trainings = await response.json();
        } catch {
            // offline: the picker stays empty
        }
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
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }
</script>

{#if canEdit}
    <div>
        <label class="form-label" for="item-training-{itemId}">Training needed to borrow</label>
        <select id="item-training-{itemId}" class="form-select" value={value ?? ''} on:change={save} disabled={busy}>
            <option value="">None</option>
            {#each trainings as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
        </select>
        <div class="form-hint">People without it can't borrow this item. <a href="/training">Manage trainings</a></div>
    </div>
{:else if current}
    <div class="d-flex align-items-center gap-2 text-secondary">
        <IconCertificate size={18} class="icon" />
        <span>Needs the '{current.name}' training to borrow. <a href="/training">Your training</a></span>
    </div>
{/if}
