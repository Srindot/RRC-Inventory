<script>
    // The item page's maintenance card (ITEM_CARDS in sections.js): status,
    // schedules and work done, for staff with manage_maintenance. Draws
    // nothing for anyone else.
    import { can } from '$lib/auth.js';
    import MaintenancePanel from '$lib/MaintenancePanel.svelte';

    export let item;
    export let user = null;
    export let reload = () => {};
</script>

{#if item && can(user, 'manage_maintenance')}
    <div class="mb-3">
        {#key item.ID}
            <MaintenancePanel itemId={item.ID} on:change={reload} />
        {/key}
    </div>
{/if}
