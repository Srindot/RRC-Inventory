<script>
    // Maintenance for one item or one 3D printer: its status (items only),
    // recurring tasks and the work done on it. For staff with
    // manage_maintenance; it draws nothing for anyone else.
    //
    //     <MaintenancePanel itemId={item.ID} on:change={reloadItem} />
    //
    // On the item page it is mounted through lib/items/MaintenanceCard.svelte
    // (registered in lib/items/sections.js).
    //     <MaintenancePanel printerId="p1s-1" />
    //
    // `change` fires after the item's status changes, so the page can reload.
    import { createEventDispatcher, onMount } from 'svelte';
    import { api, can, getUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { MAINT_KINDS, errorOf, every, kindLabel, rupees, shortDate, todayISO } from '$lib/labcare.js';
    import { statusLabel } from '$lib/ui/status.js';
    import Modal from '$lib/ui/Modal.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import IconTool from '@tabler/icons-svelte-runes/icons/tool';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconAlert from '@tabler/icons-svelte-runes/icons/alert-triangle';

    /** @type {number|null} */
    export let itemId = null;
    /** @type {string|null} */
    export let printerId = null;

    const dispatch = createEventDispatcher();
    const STATUSES = ['working', 'needs_repair', 'out_of_service', 'retired'];

    let user = null;
    let data = null;
    let error = '';
    let busy = false;

    // Modals
    let statusOpen = false;
    let statusForm = { status: 'needs_repair', reason: '' };
    let recordOpen = false;
    let recordForm = {};
    let scheduleOpen = false;
    let scheduleForm = {};
    let editingSchedule = null;

    $: allowed = can(user, 'manage_maintenance');
    $: item = data?.item || null;
    $: broken = item && (item.status === 'needs_repair' || item.status === 'out_of_service');
    $: base = itemId ? `/api/maintenance/items/${itemId}` : `/api/maintenance/printers/${encodeURIComponent(printerId || '')}`;
    $: target = itemId ? { item_id: Number(itemId) } : { printer_id: printerId };

    onMount(() => {
        user = getUser();
        // `allowed` is reactive and not updated yet here, so ask directly.
        if (can(user, 'manage_maintenance')) load();
    });

    // Reload when the page passes a different item or printer.
    let loadedFor = '';
    $: if (allowed && base !== loadedFor && loadedFor) load();

    export async function load() {
        loadedFor = base;
        try {
            const response = await api(base);
            if (!response.ok) {
                error = await errorOf(response, 'Could not load the maintenance details.');
                return;
            }
            data = await response.json();
            error = '';
        } catch {
            error = 'Could not reach the server. Check your connection.';
        }
    }

    async function send(method, path, body, done) {
        if (busy) return false;
        busy = true;
        try {
            const response = await api(path, {
                method,
                headers: { 'Content-Type': 'application/json' },
                body: body ? JSON.stringify(body) : undefined
            });
            if (!response.ok) {
                toast.error(await errorOf(response));
                return false;
            }
            toast.success(done);
            await load();
            return true;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
            return false;
        } finally {
            busy = false;
        }
    }

    function openStatus() {
        statusForm = { status: item.status === 'working' ? 'needs_repair' : 'working', reason: '' };
        statusOpen = true;
    }

    async function saveStatus() {
        if (await send('POST', `${base}/status`, statusForm, 'Status changed')) {
            statusOpen = false;
            dispatch('change');
        }
    }

    async function markFromIssue() {
        if (await send('POST', `${base}/status`, { status: 'needs_repair', from_issue: true }, 'Marked as needs repair')) dispatch('change');
    }

    function openRecord(schedule = null) {
        recordForm = {
            schedule_id: schedule?.ID || null,
            kind: schedule?.kind || (broken ? 'repair' : 'service'),
            done_on: todayISO(),
            done_by: user?.name || '',
            cost: '',
            notes: '',
            set_working: !!broken
        };
        recordOpen = true;
    }

    async function saveRecord() {
        const cost = Math.round(Number(String(recordForm.cost || '0').replace(/,/g, '')) * 100);
        if (!Number.isFinite(cost) || cost < 0) {
            toast.error('Give the cost in rupees, or leave it empty.');
            return;
        }
        const { cost: _, ...rest } = recordForm;
        const wasBroken = broken;
        if (await send('POST', '/api/maintenance/records', { ...target, ...rest, cost_paise: cost }, 'Saved')) {
            recordOpen = false;
            if (wasBroken && rest.kind === 'repair' && rest.set_working) dispatch('change');
        }
    }

    function openSchedule(schedule = null) {
        editingSchedule = schedule;
        scheduleForm = schedule
            ? { task: schedule.task, kind: schedule.kind, interval_value: schedule.interval_value, interval_unit: schedule.interval_unit, next_due_on: schedule.next_due_on.slice(0, 10), notes: schedule.notes }
            : { task: '', kind: 'service', interval_value: 6, interval_unit: 'months', next_due_on: '', notes: '' };
        scheduleOpen = true;
    }

    async function saveSchedule() {
        const body = { ...target, ...scheduleForm, interval_value: Number(scheduleForm.interval_value) };
        const ok = editingSchedule
            ? await send('PUT', `/api/maintenance/schedules/${editingSchedule.ID}`, body, 'Saved')
            : await send('POST', '/api/maintenance/schedules', body, 'Schedule added');
        if (ok) scheduleOpen = false;
    }

    async function deleteSchedule() {
        if (!confirm(`Delete the schedule "${editingSchedule.task}"? Work already logged stays.`)) return;
        if (await send('DELETE', `/api/maintenance/schedules/${editingSchedule.ID}`, null, 'Schedule deleted')) scheduleOpen = false;
    }

    async function deleteRecord(record) {
        const note = record.schedule_id ? ' If it moved a schedule on, the schedule goes back to its earlier due date.' : '';
        if (!confirm(`Delete this ${kindLabel(record.kind).toLowerCase()} record from ${shortDate(record.done_on)}?${note}`)) return;
        await send('DELETE', `/api/maintenance/records/${record.ID}`, null, 'Record deleted');
    }
</script>

{#if allowed}
    <div class="card">
        <div class="card-header flex-wrap gap-2">
            <h3 class="card-title d-flex align-items-center gap-2">
                <IconTool size={18} class="icon" />Maintenance
            </h3>
            <div class="card-actions btn-list ms-auto">
                {#if item}
                    <button class="btn btn-sm" type="button" on:click={openStatus} disabled={busy}>Change status</button>
                {/if}
                <button class="btn btn-sm" type="button" on:click={() => openSchedule()} disabled={!data}>Add schedule</button>
                <button class="btn btn-sm btn-primary" type="button" on:click={() => openRecord()} disabled={!data}>
                    <IconPlus size={16} class="icon" />Log maintenance
                </button>
            </div>
        </div>

        {#if error}
            <div class="card-body"><div class="alert alert-danger mb-0" role="alert">{error}</div></div>
        {:else if !data}
            <div class="card-body text-secondary">Loading…</div>
        {:else}
            {#if item}
                <div class="card-body border-bottom">
                    <div class="d-flex align-items-center flex-wrap gap-2">
                        <span class="text-secondary">Status</span>
                        <StatusBadge status={item.status} />
                    </div>
                    {#if item.issue}
                        <div class="alert alert-warning mt-3 mb-0" role="status">
                            <div class="d-flex align-items-start flex-wrap gap-2">
                                <IconAlert size={20} class="icon alert-icon" />
                                <div class="me-auto">
                                    <div>Reported problem: {item.issue}</div>
                                    {#if item.issue_reported_by}<div class="text-secondary small">Reported by {item.issue_reported_by}</div>{/if}
                                </div>
                                {#if item.status === 'working'}
                                    <button class="btn btn-sm btn-warning" type="button" on:click={markFromIssue} disabled={busy}>Mark as needs repair</button>
                                {/if}
                            </div>
                        </div>
                    {/if}
                    {#if data.status_history?.length}
                        <details class="mt-3">
                            <summary class="text-secondary small">Status history</summary>
                            <ul class="list-unstyled small mt-2 mb-0">
                                {#each data.status_history as ev (ev.id)}
                                    <li class="mb-1"><span class="text-secondary">{shortDate(ev.created_at)} · {ev.actor}:</span> {ev.detail}</li>
                                {/each}
                            </ul>
                        </details>
                    {/if}
                </div>
            {/if}

            <div class="card-body border-bottom">
                <h4 class="subheader mb-2">Schedules</h4>
                {#if data.schedules.length === 0}
                    <p class="text-secondary mb-0">No recurring tasks. Add one for regular servicing or calibration.</p>
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter table-sm mb-0">
                            <thead><tr><th>Task</th><th>How often</th><th>Next due</th><th></th></tr></thead>
                            <tbody>
                                {#each data.schedules as s (s.ID)}
                                    <tr>
                                        <td>
                                            <div>{s.task}</div>
                                            <div class="text-secondary small">{kindLabel(s.kind)}{s.last_done_on ? ` · last done ${shortDate(s.last_done_on)}` : ''}</div>
                                        </td>
                                        <td class="text-nowrap">{every(s.interval_value, s.interval_unit)}</td>
                                        <td class="text-nowrap">
                                            {shortDate(s.next_due_on)}
                                            {#if s.status !== 'current'}<StatusBadge status={s.status} />{/if}
                                        </td>
                                        <td>
                                            <div class="btn-list flex-nowrap justify-content-end">
                                                <button class="btn btn-sm" type="button" on:click={() => openSchedule(s)}>Edit</button>
                                                <button class="btn btn-sm btn-primary" type="button" on:click={() => openRecord(s)}>Log as done</button>
                                            </div>
                                        </td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>

            <div class="card-body">
                <h4 class="subheader mb-2">Work Done</h4>
                {#if data.records.length === 0}
                    <EmptyState title="No maintenance logged" subtitle="Repairs, servicing, calibration and inspections show here once logged." />
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter table-sm mb-0">
                            <thead><tr><th>Date</th><th>Kind</th><th>Notes</th><th class="text-end">Cost</th><th></th></tr></thead>
                            <tbody>
                                {#each data.records as r (r.ID)}
                                    <tr>
                                        <td class="text-nowrap">{shortDate(r.done_on)}</td>
                                        <td>
                                            <div>{kindLabel(r.kind)}</div>
                                            <div class="text-secondary small">by {r.done_by}</div>
                                        </td>
                                        <td class="text-break">
                                            {#if r.task}<div class="text-secondary small">{r.task}</div>{/if}
                                            {r.notes}
                                        </td>
                                        <td class="text-end tabular text-nowrap">{r.cost_paise ? rupees(r.cost_paise) : ''}</td>
                                        <td class="text-end">
                                            <button class="btn btn-sm btn-ghost-danger" type="button" on:click={() => deleteRecord(r)} aria-label="Delete this record">Delete</button>
                                        </td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>
        {/if}
    </div>

    <Modal bind:open={statusOpen} title="Change Status">
        <form id="maint-status" on:submit|preventDefault={saveStatus}>
            <div class="mb-3">
                <label class="form-label" for="maint-status-select">Status</label>
                <select id="maint-status-select" class="form-select" bind:value={statusForm.status}>
                    {#each STATUSES as s}<option value={s}>{statusLabel(s)}</option>{/each}
                </select>
            </div>
            <div>
                <label class="form-label" for="maint-status-reason">Reason {#if statusForm.status === 'working'}<span class="text-secondary fw-normal">(optional)</span>{/if}</label>
                <textarea id="maint-status-reason" class="form-control" rows="3" maxlength="300" bind:value={statusForm.reason} placeholder="What is wrong, or what changed" required={statusForm.status !== 'working'}></textarea>
            </div>
        </form>
        <svelte:fragment slot="footer" let:close>
            <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
            <button class="btn btn-primary" type="submit" form="maint-status" disabled={busy}>Change status</button>
        </svelte:fragment>
    </Modal>

    <Modal bind:open={recordOpen} title="Log Maintenance">
        <form id="maint-record" on:submit|preventDefault={saveRecord}>
            <div class="row g-3">
                <div class="col-sm-6">
                    <label class="form-label" for="maint-kind">Kind</label>
                    <select id="maint-kind" class="form-select" bind:value={recordForm.kind}>
                        {#each MAINT_KINDS as [k, label]}<option value={k}>{label}</option>{/each}
                    </select>
                </div>
                <div class="col-sm-6">
                    <label class="form-label" for="maint-date">Date</label>
                    <input id="maint-date" class="form-control" type="date" max={todayISO()} bind:value={recordForm.done_on} required />
                </div>
                {#if data?.schedules?.length}
                    <div class="col-12">
                        <label class="form-label" for="maint-schedule">For the schedule <span class="text-secondary fw-normal">(optional)</span></label>
                        <select id="maint-schedule" class="form-select" bind:value={recordForm.schedule_id}>
                            <option value={null}>None</option>
                            {#each data.schedules as s (s.ID)}<option value={s.ID}>{s.task}</option>{/each}
                        </select>
                        <div class="form-hint">Logging it against a schedule moves its next due date on.</div>
                    </div>
                {/if}
                <div class="col-sm-6">
                    <label class="form-label" for="maint-by">Done by</label>
                    <input id="maint-by" class="form-control" maxlength="100" bind:value={recordForm.done_by} placeholder="A person or a vendor" />
                </div>
                <div class="col-sm-6">
                    <label class="form-label" for="maint-cost">Cost in rupees <span class="text-secondary fw-normal">(optional)</span></label>
                    <input id="maint-cost" class="form-control" inputmode="decimal" bind:value={recordForm.cost} placeholder="0" />
                </div>
                <div class="col-12">
                    <label class="form-label" for="maint-notes">Notes</label>
                    <textarea id="maint-notes" class="form-control" rows="3" maxlength="2000" bind:value={recordForm.notes} placeholder="What was done, parts replaced"></textarea>
                </div>
                {#if broken && recordForm.kind === 'repair'}
                    <div class="col-12">
                        <label class="form-check mb-0">
                            <input class="form-check-input" type="checkbox" bind:checked={recordForm.set_working} />
                            <span class="form-check-label">It works again: set the status to working</span>
                        </label>
                    </div>
                {/if}
            </div>
        </form>
        <svelte:fragment slot="footer" let:close>
            <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
            <button class="btn btn-primary" type="submit" form="maint-record" disabled={busy}>Save</button>
        </svelte:fragment>
    </Modal>

    <Modal bind:open={scheduleOpen} title={editingSchedule ? 'Edit Schedule' : 'Add a Schedule'}>
        <form id="maint-schedule-form" on:submit|preventDefault={saveSchedule}>
            <div class="row g-3">
                <div class="col-12">
                    <label class="form-label" for="sch-task">Task</label>
                    <input id="sch-task" class="form-control" maxlength="200" bind:value={scheduleForm.task} placeholder="Calibrate the force sensor" required />
                </div>
                <div class="col-sm-4">
                    <label class="form-label" for="sch-kind">Kind</label>
                    <select id="sch-kind" class="form-select" bind:value={scheduleForm.kind}>
                        {#each MAINT_KINDS as [k, label]}<option value={k}>{label}</option>{/each}
                    </select>
                </div>
                <div class="col-6 col-sm-4">
                    <label class="form-label" for="sch-every">Every</label>
                    <input id="sch-every" class="form-control" type="number" min="1" max="3650" bind:value={scheduleForm.interval_value} required />
                </div>
                <div class="col-6 col-sm-4">
                    <label class="form-label" for="sch-unit">Unit</label>
                    <select id="sch-unit" class="form-select" bind:value={scheduleForm.interval_unit}>
                        <option value="days">Days</option>
                        <option value="weeks">Weeks</option>
                        <option value="months">Months</option>
                    </select>
                </div>
                <div class="col-12">
                    <label class="form-label" for="sch-due">Next due <span class="text-secondary fw-normal">(optional)</span></label>
                    <input id="sch-due" class="form-control" type="date" bind:value={scheduleForm.next_due_on} />
                    <div class="form-hint">Leave it empty to count one interval from today.</div>
                </div>
                <div class="col-12">
                    <label class="form-label" for="sch-notes">Notes <span class="text-secondary fw-normal">(optional)</span></label>
                    <textarea id="sch-notes" class="form-control" rows="2" maxlength="2000" bind:value={scheduleForm.notes}></textarea>
                </div>
            </div>
        </form>
        <svelte:fragment slot="footer" let:close>
            <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
            {#if editingSchedule}
                <button class="btn btn-outline-danger" type="button" on:click={deleteSchedule} disabled={busy}>Delete schedule</button>
            {/if}
            <button class="btn btn-primary" type="submit" form="maint-schedule-form" disabled={busy}>Save</button>
        </svelte:fragment>
    </Modal>
{/if}
