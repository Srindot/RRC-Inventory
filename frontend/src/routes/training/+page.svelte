<script>
    // Training: everyone sees their own training records and what each one
    // unlocks. Training managers also add trainings, record completions for
    // several people at once, see who is expiring, revoke records, export
    // them, and choose which labs, robots and printing need which training.
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import { onMount } from 'svelte';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { errorOf, shortDate, todayISO } from '$lib/labcare.js';
    import IconCertificate from '@tabler/icons-svelte-runes/icons/certificate';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';
    import IconUserPlus from '@tabler/icons-svelte-runes/icons/user-plus';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconLink from '@tabler/icons-svelte-runes/icons/external-link';

    let user = null;
    let mine = null;
    let error = '';
    let busy = false;

    // Staff
    let trainings = [];
    let records = [];
    let people = [];
    let reqs = null;
    let filterTraining = '';
    let filterStatus = '';
    let query = '';

    let recordOpen = false;
    let recordForm = { training_id: '', completed_on: todayISO(), notes: '' };
    let picked = new Set();
    let peopleQuery = '';

    let trainingOpen = false;
    let editing = null;
    let trainingForm = {};

    let revokeOpen = false;
    let revoking = null;
    let revokeReason = '';

    $: staff = can(user, 'manage_training');
    $: shownRecords = records.filter(
        (r) =>
            (!filterTraining || String(r.training_id) === String(filterTraining)) &&
            (!filterStatus || r.status === filterStatus) &&
            (!query.trim() || `${r.user_name} ${r.user_email}`.toLowerCase().includes(query.trim().toLowerCase()))
    );
    $: shownPeople = people.filter((p) => !peopleQuery.trim() || `${p.name} ${p.email} ${p.group || ''}`.toLowerCase().includes(peopleQuery.trim().toLowerCase()));
    $: attention = records.filter((r) => r.status === 'expiring' || r.status === 'expired').length;
    $: trainingName = (id) => trainings.find((t) => t.ID === id)?.name || '';

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        loadMine();
        if (can(user, 'manage_training')) loadStaff();
    });

    async function getJSON(path) {
        const response = await api(path);
        if (!response.ok) throw new Error(await errorOf(response, 'Could not load. Please try again.'));
        return response.json();
    }

    async function loadMine() {
        try {
            mine = await getJSON('/api/training/mine');
        } catch (e) {
            error = e instanceof TypeError ? 'Could not reach the server. Check your connection.' : e.message;
        }
    }

    async function loadStaff() {
        try {
            [trainings, records, people, reqs] = await Promise.all([
                getJSON('/api/trainings'),
                getJSON('/api/training/records'),
                getJSON('/api/training/users'),
                getJSON('/api/training/requirements')
            ]);
        } catch (e) {
            toast.error(e instanceof TypeError ? 'Could not reach the server. Check your connection.' : e.message);
        }
    }

    async function send(method, path, body, done) {
        if (busy) return false;
        busy = true;
        try {
            const response = await api(path, {
                method,
                headers: { 'Content-Type': 'application/json' },
                body: body === undefined ? undefined : JSON.stringify(body)
            });
            if (!response.ok) {
                toast.error(await errorOf(response));
                return false;
            }
            const result = await response.json().catch(() => ({}));
            toast.success(result.message || done);
            loadMine();
            loadStaff();
            return true;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
            return false;
        } finally {
            busy = false;
        }
    }

    // --- Recording completions ---

    function openRecord(trainingID = '') {
        recordForm = { training_id: trainingID || trainings[0]?.ID || '', completed_on: todayISO(), notes: '' };
        picked = new Set();
        peopleQuery = '';
        recordOpen = true;
    }

    function toggle(id) {
        picked.has(id) ? picked.delete(id) : picked.add(id);
        picked = picked;
    }

    async function saveRecord() {
        if (!picked.size) {
            toast.error('Pick who completed the training.');
            return;
        }
        const body = { ...recordForm, training_id: Number(recordForm.training_id), user_ids: [...picked] };
        if (await send('POST', '/api/training/records', body, 'Recorded')) recordOpen = false;
    }

    // --- Trainings ---

    function openTraining(t = null) {
        editing = t;
        trainingForm = t
            ? { name: t.name, description: t.description, validity_months: t.validity_months, link: t.link }
            : { name: '', description: '', validity_months: 12, link: '' };
        trainingOpen = true;
    }

    async function saveTraining() {
        const body = { ...trainingForm, validity_months: Number(trainingForm.validity_months) || 0 };
        const ok = editing ? await send('PUT', `/api/trainings/${editing.ID}`, body, 'Saved') : await send('POST', '/api/trainings', body, 'Training added');
        if (ok) trainingOpen = false;
    }

    async function deleteTraining() {
        if (!confirm(`Delete the '${editing.name}' training? Anything that needs it stops needing it. Records are kept.`)) return;
        if (await send('DELETE', `/api/trainings/${editing.ID}`, undefined, 'Training deleted')) trainingOpen = false;
    }

    // --- Revoking ---

    function openRevoke(r) {
        revoking = r;
        revokeReason = '';
        revokeOpen = true;
    }

    async function saveRevoke() {
        if (await send('POST', `/api/training/records/${revoking.ID}/revoke`, { reason: revokeReason }, 'Training revoked')) revokeOpen = false;
    }

    // --- Requirements ---

    async function setRequirement(path, event) {
        const v = event.currentTarget.value;
        await send('PUT', path, { training_id: v ? Number(v) : null }, 'Saved');
    }

    async function exportCSV() {
        try {
            const response = await api('/api/training/export.csv');
            if (!response.ok) {
                toast.error(await errorOf(response, 'Could not export. Please try again.'));
                return;
            }
            const url = URL.createObjectURL(await response.blob());
            const a = document.createElement('a');
            a.href = url;
            a.download = `training-records-${todayISO()}.csv`;
            a.click();
            setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        }
    }

    const validity = (months) => (months ? (months === 1 ? 'Valid for 1 month' : `Valid for ${months} months`) : 'Never expires');
    // Only links to the web or to this site are followed.
    const safeLink = (link) => (typeof link === 'string' && (/^https?:\/\//i.test(link) || /^\/(?![\/\\])/.test(link)) ? link : null);
</script>

<svelte:head><title>Training · RRC</title></svelte:head>

<PageHeader page="training" subtitle="Some labs, robots, printers and items need a training first. Staff record it once you've done it.">
    <svelte:fragment slot="actions">
        {#if staff}
            <button class="btn btn-primary w-100" type="button" on:click={() => openRecord()} disabled={!trainings.length}>
                <IconUserPlus size={18} class="icon" />Record training
            </button>
        {/if}
    </svelte:fragment>
</PageHeader>

{#if error}
    <div class="alert alert-danger" role="alert">{error}</div>
{:else if !mine}
    <p class="text-secondary">Loading…</p>
{:else}
    <h2 class="h3 mb-2">Your Training</h2>
    {#if mine.trainings.length === 0}
        <EmptyState card icon={IconCertificate} title="No trainings yet" subtitle="When the lab adds trainings, you'll see here which ones you have." />
    {:else}
        <div class="row row-cards mb-4">
            {#each mine.trainings as row (row.training.ID)}
                <div class="col-md-6 col-xl-4">
                    <div class="card h-100">
                        <div class="card-body">
                            <div class="d-flex align-items-start gap-2 mb-2">
                                <h3 class="card-title mb-0 me-auto text-break">{row.training.name}</h3>
                                <StatusBadge status={row.status} />
                            </div>
                            {#if row.training.description}<p class="text-secondary mb-2">{row.training.description}</p>{/if}
                            <div class="small">
                                {#if row.record && row.status !== 'not_done'}
                                    <div>Completed {shortDate(row.record.completed_on)}</div>
                                    <div class="text-secondary">
                                        {#if row.record.expires_at}{row.status === 'expired' ? 'Expired' : 'Valid until'} {shortDate(row.record.expires_at)}{:else}Never expires{/if}
                                    </div>
                                {:else}
                                    <div class="text-secondary">{validity(row.training.validity_months)}. Ask a staff member to arrange it.</div>
                                {/if}
                            </div>
                            {#if row.unlocks.length}
                                <div class="mt-2 small">
                                    <span class="text-secondary">Needed for:</span>
                                    {row.unlocks.join(', ')}
                                </div>
                            {/if}
                            {#if safeLink(row.training.link)}
                                <a class="d-inline-flex align-items-center gap-1 mt-2 small" href={safeLink(row.training.link)} target="_blank" rel="noopener noreferrer">
                                    <IconLink size={14} class="icon" />Training material
                                </a>
                            {/if}
                        </div>
                    </div>
                </div>
            {/each}
        </div>
    {/if}

    {#if staff}
        <div class="row row-cards">
            <div class="col-12">
                <div class="card">
                    <div class="card-header flex-wrap gap-2">
                        <h2 class="card-title">Who Is Trained</h2>
                        {#if attention}<StatusBadge status="expiring" label="{attention} expiring or expired" />{/if}
                        <div class="card-actions ms-auto">
                            <button class="btn btn-sm" type="button" on:click={exportCSV}><IconDownload size={16} class="icon" />Export CSV</button>
                        </div>
                    </div>
                    <div class="card-body border-bottom">
                        <div class="row g-2">
                            <div class="col-sm-4">
                                <input class="form-control" type="search" bind:value={query} placeholder="Name or email" aria-label="Search people" />
                            </div>
                            <div class="col-sm-4">
                                <select class="form-select" bind:value={filterTraining} aria-label="Filter by training">
                                    <option value="">All trainings</option>
                                    {#each trainings as t (t.ID)}<option value={String(t.ID)}>{t.name}</option>{/each}
                                </select>
                            </div>
                            <div class="col-sm-4">
                                <select class="form-select" bind:value={filterStatus} aria-label="Filter by status">
                                    <option value="">Any status</option>
                                    <option value="current">Current</option>
                                    <option value="expiring">Expiring soon</option>
                                    <option value="expired">Expired</option>
                                </select>
                            </div>
                        </div>
                    </div>
                    {#if shownRecords.length === 0}
                        <EmptyState title="No training records found" subtitle={records.length ? 'Try a different search or filter.' : 'Record a training to see who holds it.'} />
                    {:else}
                        <div class="table-responsive">
                            <table class="table table-vcenter card-table">
                                <thead><tr><th>Person</th><th>Training</th><th>Completed</th><th>Expires</th><th>Status</th><th></th></tr></thead>
                                <tbody>
                                    {#each shownRecords as r (r.ID)}
                                        <tr>
                                            <td><div>{r.user_name}</div><div class="text-secondary small">{r.user_email}</div></td>
                                            <td>{r.training_name}</td>
                                            <td class="text-nowrap">{shortDate(r.completed_on)}</td>
                                            <td class="text-nowrap">{r.expires_at ? shortDate(r.expires_at) : 'Never'}</td>
                                            <td><StatusBadge status={r.status} /></td>
                                            <td class="text-end"><button class="btn btn-sm btn-ghost-danger" type="button" on:click={() => openRevoke(r)}>Revoke</button></td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                        </div>
                    {/if}
                </div>
            </div>

            <div class="col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Trainings</h2>
                        <div class="card-actions">
                            <button class="btn btn-sm" type="button" on:click={() => openTraining()}><IconPlus size={16} class="icon" />Add training</button>
                        </div>
                    </div>
                    {#if trainings.length === 0}
                        <EmptyState icon={IconCertificate} title="No trainings yet" subtitle="Add a training, such as robot safety, then record who has done it." />
                    {:else}
                        <div class="list-group list-group-flush">
                            {#each trainings as t (t.ID)}
                                <div class="list-group-item d-flex align-items-center gap-2">
                                    <div class="me-auto min-w-0">
                                        <div class="text-break">{t.name}</div>
                                        <div class="text-secondary small">{validity(t.validity_months)}</div>
                                    </div>
                                    <button class="btn btn-sm" type="button" on:click={() => openRecord(t.ID)}>Record</button>
                                    <button class="btn btn-sm" type="button" on:click={() => openTraining(t)}>Edit</button>
                                </div>
                            {/each}
                        </div>
                    {/if}
                </div>
            </div>

            <div class="col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">What Needs Training</h2>
                    </div>
                    {#if reqs}
                        <div class="card-body">
                            <p class="text-secondary">People without the training are turned away when they book, send a print or borrow. Staff who run that area are not.</p>
                            <div class="mb-3">
                                <label class="form-label" for="req-printing">Sending 3D prints</label>
                                <div class="form-hint mt-n1 mb-2">Checked when a print is sent from this site. Printer admins don't need it, and starting a print on the printer's own screen isn't checked.</div>
                                <select id="req-printing" class="form-select" value={reqs.print_training_id ?? ''} on:change={(e) => setRequirement('/api/training/requirements/printing', e)} disabled={busy}>
                                    <option value="">No training needed</option>
                                    {#each trainings as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
                                </select>
                            </div>
                            {#each reqs.resources as r (r.id)}
                                <div class="mb-3">
                                    <label class="form-label" for="req-res-{r.id}">Booking {r.lab === 'mocap' ? 'the MoCap Lab' : r.name}{#if !r.active}<span class="text-secondary fw-normal"> (inactive)</span>{/if}</label>
                                    <select id="req-res-{r.id}" class="form-select" value={r.required_training_id ?? ''} on:change={(e) => setRequirement(`/api/training/requirements/resources/${r.id}`, e)} disabled={busy}>
                                        <option value="">No training needed</option>
                                        {#each trainings as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
                                    </select>
                                </div>
                            {/each}
                            <h3 class="subheader mt-4 mb-2">Items</h3>
                            {#if reqs.items.length === 0}
                                <p class="text-secondary mb-0">No item needs a training. Set it on the item's page.</p>
                            {:else}
                                <ul class="list-unstyled mb-0">
                                    {#each reqs.items as it (it.id)}
                                        <li>{it.name}{#if it.asset_tag}<span class="text-secondary"> · {it.asset_tag}</span>{/if}: <span class="text-secondary">{trainingName(it.requires_training_id)}</span></li>
                                    {/each}
                                </ul>
                            {/if}
                        </div>
                    {/if}
                </div>
            </div>
        </div>
    {/if}
{/if}

<Modal bind:open={recordOpen} title="Record Training" size="lg">
    <form id="training-record" on:submit|preventDefault={saveRecord}>
        <div class="row g-3">
            <div class="col-sm-6">
                <label class="form-label" for="rec-training">Training</label>
                <select id="rec-training" class="form-select" bind:value={recordForm.training_id} required>
                    {#each trainings as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
                </select>
            </div>
            <div class="col-sm-6">
                <label class="form-label" for="rec-date">Completed on</label>
                <input id="rec-date" class="form-control" type="date" max={todayISO()} bind:value={recordForm.completed_on} required />
            </div>
            <div class="col-12">
                <label class="form-label" for="rec-people">Who completed it <span class="text-secondary fw-normal">({picked.size} picked)</span></label>
                <input id="rec-people" class="form-control mb-2" type="search" bind:value={peopleQuery} placeholder="Name, email or group" />
                <div class="people border rounded">
                    {#each shownPeople as p (p.id)}
                        <label class="form-check d-flex align-items-center gap-2 px-3 py-2 mb-0 border-bottom">
                            <input class="form-check-input m-0" type="checkbox" checked={picked.has(p.id)} on:change={() => toggle(p.id)} />
                            <span class="me-auto">{p.name} <span class="text-secondary small">{p.email}</span></span>
                            {#if p.group}<span class="text-secondary small">{p.group}</span>{/if}
                        </label>
                    {:else}
                        <p class="text-secondary p-3 mb-0">Nobody matches that search.</p>
                    {/each}
                </div>
            </div>
            <div class="col-12">
                <label class="form-label" for="rec-notes">Notes <span class="text-secondary fw-normal">(optional)</span></label>
                <textarea id="rec-notes" class="form-control" rows="2" maxlength="1000" bind:value={recordForm.notes} placeholder="Session, trainer"></textarea>
            </div>
        </div>
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="training-record" disabled={busy || !picked.size}>
            Record for {picked.size === 1 ? '1 person' : `${picked.size} people`}
        </button>
    </svelte:fragment>
</Modal>

<Modal bind:open={trainingOpen} title={editing ? 'Edit Training' : 'Add a Training'}>
    <form id="training-form" on:submit|preventDefault={saveTraining}>
        <div class="mb-3">
            <label class="form-label" for="tr-name">Name</label>
            <input id="tr-name" class="form-control" maxlength="100" bind:value={trainingForm.name} placeholder="Robot safety" required />
        </div>
        <div class="mb-3">
            <label class="form-label" for="tr-desc">Description <span class="text-secondary fw-normal">(optional)</span></label>
            <textarea id="tr-desc" class="form-control" rows="3" maxlength="2000" bind:value={trainingForm.description}></textarea>
        </div>
        <div class="mb-3">
            <label class="form-label" for="tr-valid">Valid for, in months</label>
            <input id="tr-valid" class="form-control" type="number" min="0" max="120" bind:value={trainingForm.validity_months} />
            <div class="form-hint">0 means it never expires. Changing it only affects records added from now on.</div>
        </div>
        <div>
            <label class="form-label" for="tr-link">Link to the material <span class="text-secondary fw-normal">(optional)</span></label>
            <input id="tr-link" class="form-control" maxlength="500" bind:value={trainingForm.link} placeholder="https://" />
        </div>
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        {#if editing}<button class="btn btn-outline-danger" type="button" on:click={deleteTraining} disabled={busy}>Delete training</button>{/if}
        <button class="btn btn-primary" type="submit" form="training-form" disabled={busy}>Save</button>
    </svelte:fragment>
</Modal>

<Modal bind:open={revokeOpen} title="Revoke This Training" tone="danger" role="alertdialog">
    {#if revoking}
        <form id="training-revoke" on:submit|preventDefault={saveRevoke}>
            <p>
                {revoking.user_name} will no longer count as trained on '{revoking.training_name}': every record they have for it is revoked,
                not just this one. They'll be told, and the booking managers are told about any upcoming bookings that need it.
            </p>
            <label class="form-label" for="rev-reason">Reason <span class="text-secondary fw-normal">(optional)</span></label>
            <input id="rev-reason" class="form-control" maxlength="300" bind:value={revokeReason} />
        </form>
    {/if}
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-danger" type="submit" form="training-revoke" disabled={busy}>Revoke training</button>
    </svelte:fragment>
</Modal>

<style>
    .min-w-0 {
        min-width: 0;
    }

    .people {
        max-height: 16rem;
        overflow-y: auto;
    }
</style>
