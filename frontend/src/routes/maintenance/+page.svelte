<script>
    // Maintenance for staff: what is broken, what has been reported, which
    // recurring tasks are due, the 3D printers' upkeep and the work done
    // lately. Picking an item or printer opens its MaintenancePanel here.
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import MaintenancePanel from '$lib/MaintenancePanel.svelte';
    import { onMount, tick } from 'svelte';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { errorOf, every, kindLabel, rupees, shortDate } from '$lib/labcare.js';
    import IconCheck from '@tabler/icons-svelte-runes/icons/check';
    import IconCalendar from '@tabler/icons-svelte-runes/icons/calendar-due';
    import IconHistory from '@tabler/icons-svelte-runes/icons/history';
    import IconX from '@tabler/icons-svelte-runes/icons/x';

    let user = null;
    let data = null;
    let items = [];
    let error = '';
    let busy = false;
    /** @type {{itemId?: number, printerId?: string, name: string} | null} */
    let selected = null;
    let pickItem = '';
    let panelEl;

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        if (!can(user, 'manage_maintenance')) {
            error = "You don't have permission to see maintenance. Ask a staff member if you need it.";
            return;
        }
        load();
        fetch('/api/items')
            .then((r) => (r.ok ? r.json() : []))
            .then((list) => (items = list.filter((i) => i.kind !== 'consumable')))
            .catch(() => {});
    });

    async function load() {
        try {
            const response = await api('/api/maintenance/overview');
            if (!response.ok) {
                error = await errorOf(response, 'Could not load maintenance. Please try again.');
                return;
            }
            data = await response.json();
            error = '';
        } catch {
            error = 'Could not reach the server. Check your connection.';
        }
    }

    async function open(sel) {
        selected = sel;
        await tick();
        panelEl?.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }

    function openPicked() {
        const it = items.find((i) => String(i.ID) === String(pickItem));
        if (it) open({ itemId: it.ID, name: it.name });
        pickItem = '';
    }

    async function markNeedsRepair(item) {
        if (busy) return;
        busy = true;
        try {
            const response = await api(`/api/maintenance/items/${item.ID}/status`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ status: 'needs_repair', from_issue: true })
            });
            if (!response.ok) toast.error(await errorOf(response));
            else {
                toast.success(`${item.name} marked as needs repair`);
                load();
            }
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }

    // Any schedule can be deleted from here, including those of deleted items
    // and printers that are gone (their panels can't be opened).
    async function deleteSchedule(s) {
        if (busy || !confirm(`Delete the schedule "${s.task}" for ${targetName(s)}? Work already logged stays.`)) return;
        busy = true;
        try {
            const response = await api(`/api/maintenance/schedules/${s.ID}`, { method: 'DELETE' });
            if (!response.ok) toast.error(await errorOf(response));
            else {
                toast.success('Schedule deleted');
                load();
            }
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }

    const tag = (it) => (it.asset_tag ? ` · ${it.asset_tag}` : '');
    const targetName = (x) => x.item_name || x.printer_name || x.printer_id || 'Unknown';
    const targetOf = (x) => (x.item_id ? { itemId: x.item_id, name: x.item_name } : { printerId: x.printer_id, name: x.printer_name || x.printer_id });
    $: nextByPrinter = Object.fromEntries((data?.printers || []).map((p) => [p.id, (data.printer_schedules || []).filter((s) => s.printer_id === p.id)]));
    $: overdue = (data?.schedules || []).filter((s) => s.status === 'overdue').length;
</script>

<svelte:head><title>Maintenance · RRC</title></svelte:head>

<PageHeader page="maintenance" subtitle="Broken equipment, reported problems and the servicing that is due.">
    <div slot="actions" class="d-flex gap-2">
        <select class="form-select" bind:value={pickItem} on:change={openPicked} aria-label="Open an item's maintenance" disabled={!items.length}>
            <option value="">Open an item…</option>
            {#each items as it (it.ID)}<option value={it.ID}>{it.name}{tag(it)}</option>{/each}
        </select>
    </div>
</PageHeader>

{#if error}
    <div class="alert alert-danger" role="alert">{error}</div>
{:else if !data}
    <p class="text-secondary">Loading…</p>
{:else}
    {#if selected}
        <div class="mb-3" bind:this={panelEl}>
            <div class="d-flex align-items-center gap-2 mb-2">
                <h2 class="h3 mb-0 me-auto text-break">{selected.name}</h2>
                <button class="btn btn-sm" type="button" on:click={() => (selected = null)}><IconX size={16} class="icon" />Close</button>
            </div>
            {#key selected}
                <MaintenancePanel itemId={selected.itemId || null} printerId={selected.printerId || null} on:change={load} />
            {/key}
        </div>
    {/if}

    <div class="row row-cards">
        <div class="col-lg-6">
            <div class="card h-100">
                <div class="card-header">
                    <h2 class="card-title">Needs Repair or Out of Service</h2>
                </div>
                {#if data.broken.length === 0}
                    <EmptyState icon={IconCheck} title="Nothing broken" subtitle="Items marked as needs repair or out of service show here." />
                {:else}
                    <div class="list-group list-group-flush">
                        {#each data.broken as it (it.ID)}
                            <div class="list-group-item d-flex align-items-center gap-2">
                                <div class="me-auto min-w-0">
                                    <div class="text-break">{it.name}<span class="text-secondary">{tag(it)}</span></div>
                                    {#if it.issue}<div class="text-secondary small text-break">{it.issue}</div>{/if}
                                </div>
                                <StatusBadge status={it.status} />
                                <button class="btn btn-sm" type="button" on:click={() => open({ itemId: it.ID, name: it.name })}>Open</button>
                            </div>
                        {/each}
                    </div>
                {/if}
            </div>
        </div>

        <div class="col-lg-6">
            <div class="card h-100">
                <div class="card-header">
                    <h2 class="card-title">Reported Problems</h2>
                </div>
                {#if data.issues.length === 0}
                    <EmptyState icon={IconCheck} title="No problems reported" subtitle="When someone reports a problem with a working item, it shows here." />
                {:else}
                    <div class="list-group list-group-flush">
                        {#each data.issues as it (it.ID)}
                            <div class="list-group-item">
                                <div class="d-flex align-items-start flex-wrap gap-2">
                                    <div class="me-auto min-w-0">
                                        <div class="text-break">{it.name}<span class="text-secondary">{tag(it)}</span></div>
                                        <div class="text-secondary small text-break">{it.issue}{it.issue_reported_by ? ` (${it.issue_reported_by})` : ''}</div>
                                    </div>
                                    <div class="btn-list flex-nowrap">
                                        <button class="btn btn-sm" type="button" on:click={() => open({ itemId: it.ID, name: it.name })}>Open</button>
                                        <button class="btn btn-sm btn-warning" type="button" on:click={() => markNeedsRepair(it)} disabled={busy}>Mark as needs repair</button>
                                    </div>
                                </div>
                            </div>
                        {/each}
                    </div>
                {/if}
            </div>
        </div>

        <div class="col-12">
            <div class="card">
                <div class="card-header">
                    <h2 class="card-title d-flex align-items-center gap-2"><IconCalendar size={18} class="icon" />Due and Overdue</h2>
                    {#if overdue}<div class="card-actions"><StatusBadge status="overdue" label="{overdue} overdue" /></div>{/if}
                </div>
                {#if data.schedules.length === 0}
                    <EmptyState title="Nothing due in the next two weeks" subtitle="Recurring tasks show here two weeks before they are due." />
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter card-table">
                            <thead><tr><th>Task</th><th>For</th><th>How often</th><th>Due</th><th></th></tr></thead>
                            <tbody>
                                {#each data.schedules as s (s.ID)}
                                    <tr>
                                        <td><div>{s.task}</div><div class="text-secondary small">{kindLabel(s.kind)}</div></td>
                                        <td class="text-break">
                                            {targetName(s)}{#if s.asset_tag}<span class="text-secondary"> · {s.asset_tag}</span>{/if}
                                            {#if s.gone}<div class="text-secondary small">{s.item_id ? 'Item deleted' : 'Printer removed'}, so nobody is reminded</div>{/if}
                                        </td>
                                        <td class="text-nowrap">{every(s.interval_value, s.interval_unit)}</td>
                                        <td class="text-nowrap">{shortDate(s.next_due_on)} <StatusBadge status={s.status} /></td>
                                        <td class="text-end">
                                            <div class="btn-list flex-nowrap justify-content-end">
                                                {#if !s.gone}<button class="btn btn-sm" type="button" on:click={() => open(targetOf(s))}>Open</button>{/if}
                                                <button class="btn btn-sm btn-ghost-danger" type="button" on:click={() => deleteSchedule(s)} disabled={busy}>Delete</button>
                                            </div>
                                        </td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>
        </div>

        <div class="col-lg-5">
            <div class="card h-100">
                <div class="card-header">
                    <h2 class="card-title">3D Printers</h2>
                </div>
                {#if data.printers.length === 0}
                    <EmptyState title="No 3D printers set up" subtitle="Printers added on the server show here for their upkeep." />
                {:else}
                    <div class="list-group list-group-flush">
                        {#each data.printers as p (p.id)}
                            {@const next = nextByPrinter[p.id]?.[0]}
                            <div class="list-group-item d-flex align-items-center gap-2">
                                <div class="me-auto min-w-0">
                                    <div>{p.name}</div>
                                    <div class="text-secondary small">
                                        {#if next}{next.task}, due {shortDate(next.next_due_on)}{:else}No recurring tasks{/if}
                                    </div>
                                </div>
                                {#if next && next.status !== 'current'}<StatusBadge status={next.status} />{/if}
                                <button class="btn btn-sm" type="button" on:click={() => open({ printerId: p.id, name: p.name })}>Open</button>
                            </div>
                        {/each}
                    </div>
                {/if}
            </div>
        </div>

        <div class="col-lg-7">
            <div class="card h-100">
                <div class="card-header">
                    <h2 class="card-title d-flex align-items-center gap-2"><IconHistory size={18} class="icon" />Recent Work</h2>
                </div>
                {#if data.records.length === 0}
                    <EmptyState title="No maintenance logged yet" subtitle="Open an item or printer to log a repair, service, calibration or inspection." />
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter card-table">
                            <thead><tr><th>Date</th><th>For</th><th>Kind</th><th class="text-end">Cost</th></tr></thead>
                            <tbody>
                                {#each data.records as r (r.ID)}
                                    <tr>
                                        <td class="text-nowrap">{shortDate(r.done_on)}</td>
                                        <td class="text-break">
                                            <button class="btn btn-link p-0 text-start" type="button" on:click={() => open(targetOf(r))}>{targetName(r)}</button>
                                            {#if r.notes}<div class="text-secondary small text-break">{r.notes}</div>{/if}
                                        </td>
                                        <td><div>{kindLabel(r.kind)}</div><div class="text-secondary small">by {r.done_by}</div></td>
                                        <td class="text-end tabular text-nowrap">{r.cost_paise ? rupees(r.cost_paise) : ''}</td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>
        </div>
    </div>
{/if}

<style>
    .min-w-0 {
        min-width: 0;
    }
</style>
