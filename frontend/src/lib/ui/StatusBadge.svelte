<script>
    // A status as a badge, coloured and worded the same everywhere:
    //     <StatusBadge status={loan.status} />
    //     <StatusBadge status="overdue" label="Overdue 3d" />
    // The mapping is in ui/status.js; add new statuses there.
    import { statusClass, statusLabel } from './status.js';

    /** The status string the server sends, e.g. 'needs_repair' */
    export let status = '';
    /** Wording to use instead of the standard one */
    export let label = '';
    /** @type {any} Optional Tabler icon component shown before the label */
    export let icon = null;
</script>

<span class="badge {statusClass(status)} text-nowrap">
    {#if icon}<svelte:component this={icon} size={14} class="icon me-1" />{/if}{label || statusLabel(status)}
</span>
