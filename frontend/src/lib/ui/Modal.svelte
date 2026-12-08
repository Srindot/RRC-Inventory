<script module>
    let counter = 0;
</script>

<script>
    // A dialog over the page, in Tabler's modal style:
    //
    //     <Modal bind:open title="Edit Item" on:close={reset}>
    //         ...form fields...
    //         <svelte:fragment slot="footer">
    //             <button class="btn me-auto" type="button" on:click={() => (open = false)}>Cancel</button>
    //             <button class="btn btn-primary" type="submit" form="edit-form">Save</button>
    //         </svelte:fragment>
    //     </Modal>
    //
    // Esc, the close button and a click outside close it (set
    // dismissible={false} for a step that must be answered). Focus moves into
    // the dialog when it opens (to an [autofocus] field if there is one),
    // Tab stays inside it, and focus goes back to where it was on close.
    // Runes pages can pass onclose={...} instead of on:close.
    import { createEventDispatcher } from 'svelte';

    export let open = false;
    /** Title Case, e.g. "Start a Print" */
    export let title = '';
    /** '', 'sm', 'lg' or 'xl' */
    export let size = '';
    /** A colour bar along the top: 'danger', 'warning', 'success', ... */
    export let tone = '';
    /** 'alertdialog' for confirmations that interrupt */
    export let role = 'dialog';
    export let dismissible = true;
    export let scrollable = true;
    /** Called on close, for runes pages */
    export let onclose = null;

    const dispatch = createEventDispatcher();
    const titleId = `modal-title-${++counter}`;

    function close() {
        if (!open) return;
        open = false;
        dispatch('close');
        onclose?.();
    }

    function onKeydown(e) {
        if (e.key === 'Escape' && dismissible) {
            e.stopPropagation();
            close();
        }
    }

    const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

    // Moves focus in on open, keeps Tab inside, puts focus back on close.
    /** @param {HTMLElement} node */
    function trap(node) {
        const before = document.activeElement;
        document.body.classList.add('modal-open');
        const list = () => [.../** @type {NodeListOf<HTMLElement>} */ (node.querySelectorAll(FOCUSABLE))].filter((el) => el.offsetParent !== null || el === document.activeElement);
        /** @type {HTMLElement | null | undefined} */
        const first = node.querySelector('[autofocus]') || list().find((el) => !el.classList.contains('btn-close')) || node.querySelector('.modal-content');
        first?.focus();

        function onTab(e) {
            if (e.key !== 'Tab') return;
            const els = list();
            if (!els.length) {
                e.preventDefault();
                return;
            }
            const i = els.indexOf(document.activeElement);
            if (e.shiftKey && i <= 0) {
                e.preventDefault();
                els[els.length - 1].focus();
            } else if (!e.shiftKey && i === els.length - 1) {
                e.preventDefault();
                els[0].focus();
            }
        }
        node.addEventListener('keydown', onTab);
        return {
            destroy() {
                node.removeEventListener('keydown', onTab);
                document.body.classList.remove('modal-open');
                if (before && typeof before.focus === 'function' && document.contains(before)) before.focus();
            }
        };
    }
</script>

{#if open}
    <!-- svelte-ignore a11y_click_events_have_key_events a11y_no_noninteractive_element_interactions -->
    <div
        class="modal d-block"
        tabindex="-1"
        {role}
        aria-modal="true"
        aria-labelledby={title ? titleId : undefined}
        on:click|self={() => dismissible && close()}
        on:keydown={onKeydown}
        use:trap
    >
        <div class="modal-dialog modal-dialog-centered {size ? `modal-${size}` : ''}" class:modal-dialog-scrollable={scrollable} role="document">
            <div class="modal-content" tabindex="-1">
                {#if tone}<div class="modal-status bg-{tone}"></div>{/if}
                {#if title || $$slots.header}
                    <div class="modal-header">
                        <h2 class="modal-title" id={titleId}>
                            <slot name="header">{title}</slot>
                        </h2>
                        {#if dismissible}<button type="button" class="btn-close" aria-label="Close" on:click={close}></button>{/if}
                    </div>
                {/if}
                <div class="modal-body">
                    <slot {close} />
                </div>
                {#if $$slots.footer}
                    <div class="modal-footer">
                        <slot name="footer" {close} />
                    </div>
                {/if}
            </div>
        </div>
    </div>
    <div class="modal-backdrop show"></div>
{/if}

<style>
    /* Tabler sizes .modal-title for an h5; keep that size on the h2 */
    .modal-title {
        font-size: 1rem;
    }
</style>
