<script>
    // The heading at the top of every page:
    //
    //     <PageHeader page="threads" subtitle="A thread is a project.">
    //         <a slot="actions" class="btn btn-primary w-100" href="/mechlab">Book a robot</a>
    //     </PageHeader>
    //
    // With `page` (a key from lib/nav.js) the small line above the title is
    // the page's section ("Research") and the title defaults to the page's
    // menu label, so the menu, the home tile and the page agree.
    //
    // Slots: `actions` (buttons on the right; full width on phones),
    // `before` (an avatar left of the title), `pretitle` and `subtitle` (when
    // plain text is not enough), and `title` (e.g. an icon before the text).
    import { pageByKey, sectionLabel } from '$lib/nav.js';
    import IconArrowLeft from '@tabler/icons-svelte-runes/icons/arrow-left';

    /** Key of this page in lib/nav.js */
    export let page = '';
    /** Title Case. Defaults to the page's label in lib/nav.js */
    export let title = '';
    /** The small line above the title. Defaults to the page's section */
    export let pretitle = '';
    /** One sentence under the title */
    export let subtitle = '';
    /** @type {{ href: string, label: string } | null} Optional link back up, e.g. { href: '/items', label: 'Inventory' } */
    export let back = null;
    /** Spacing below the header */
    export let spacing = 'mb-3';
    /** Grid classes of the actions column: full width on phones by default */
    export let actionsClass = 'col-12 col-sm-auto ms-auto';

    $: entry = page ? pageByKey(page) : null;
    $: shownTitle = title || entry?.label || '';
    $: shownPretitle = pretitle || (page ? sectionLabel(page) : '');
</script>

<div class="page-header d-print-none mt-0 {spacing}">
    {#if back}
        <a class="back-link text-secondary small d-inline-flex align-items-center gap-1 mb-2" href={back.href}>
            <IconArrowLeft size={16} class="icon" />{back.label}
        </a>
    {/if}
    <div class="row g-3 align-items-center">
        {#if $$slots.before}
            <div class="col-auto"><slot name="before" /></div>
        {/if}
        <div class="col min-w-0">
            {#if $$slots.pretitle}
                <div class="page-pretitle"><slot name="pretitle" /></div>
            {:else if shownPretitle}
                <div class="page-pretitle">{shownPretitle}</div>
            {/if}
            <h1 class="page-title text-break">
                <slot name="title">{shownTitle}</slot>
            </h1>
            {#if $$slots.subtitle}
                <div class="text-secondary mt-1"><slot name="subtitle" /></div>
            {:else if subtitle}
                <div class="text-secondary mt-1">{subtitle}</div>
            {/if}
        </div>
        {#if $$slots.actions}
            <div class={actionsClass}>
                <slot name="actions" />
            </div>
        {/if}
    </div>
</div>

<style>
    .min-w-0 {
        min-width: 0;
    }

    .back-link {
        text-decoration: none;
    }

    .back-link:hover {
        color: var(--tblr-body-color) !important;
    }
</style>
