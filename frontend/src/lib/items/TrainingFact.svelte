<script>
    // The "Training" line of the item page's details (ITEM_FACTS in
    // sections.js): which training borrowing (or taking) the item needs.
    // Everyone who may see it is told; training and inventory managers can
    // change it here.
    import { can } from '$lib/auth.js';
    import TrainingRequirementControl from '$lib/TrainingRequirementControl.svelte';

    export let item;
    export let user = null;
    export let reload = () => {};

    $: editor = can(user, 'manage_training') || can(user, 'manage_inventory');
</script>

{#if item && (item.requires_training_id || editor)}
    <dt class="col-5 col-sm-4">Training</dt>
    <dd class="col-7 col-sm-8">
        {#key `${item.ID}-${item.requires_training_id}-${editor}`}
            <TrainingRequirementControl itemId={item.ID} value={item.requires_training_id} bare
                action={item.kind === 'consumable' ? 'take' : 'borrow'} onchange={reload} />
        {/key}
    </dd>
{/if}
