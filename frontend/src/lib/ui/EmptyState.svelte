<script>
    // "Nothing here" inside a card or list, in Tabler's .empty style:
    //
    //     <EmptyState card icon={IconInbox} title="No items found"
    //         subtitle="Try different search terms or clear the search." />
    //
    // The title is sentence case without a full stop; the subtitle is a full
    // sentence that says what to do next. Put buttons in the `action` slot;
    // the default slot replaces the subtitle when it needs markup.
    /** @type {any} Optional Tabler icon component */
    export let icon = null;
    export let title = '';
    export let subtitle = '';
    /** Wrap it in its own card (when it is not already inside one) */
    export let card = false;
</script>

{#if card}
    <div class="card">
        <div class="empty">
            {#if icon}<div class="empty-icon"><svelte:component this={icon} size={48} class="icon" /></div>{/if}
            {#if title}<p class="empty-title">{title}</p>{/if}
            {#if $$slots.default}
                <div class="empty-subtitle text-secondary"><slot /></div>
            {:else if subtitle}
                <p class="empty-subtitle text-secondary">{subtitle}</p>
            {/if}
            {#if $$slots.action}<div class="empty-action btn-list justify-content-center"><slot name="action" /></div>{/if}
        </div>
    </div>
{:else}
    <div class="empty">
        {#if icon}<div class="empty-icon"><svelte:component this={icon} size={48} class="icon" /></div>{/if}
        {#if title}<p class="empty-title">{title}</p>{/if}
        {#if $$slots.default}
            <div class="empty-subtitle text-secondary"><slot /></div>
        {:else if subtitle}
            <p class="empty-subtitle text-secondary">{subtitle}</p>
        {/if}
        {#if $$slots.action}<div class="empty-action btn-list justify-content-center"><slot name="action" /></div>{/if}
    </div>
{/if}
