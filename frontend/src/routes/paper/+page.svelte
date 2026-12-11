<script>
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import PrintDialog from '$lib/paper/PrintDialog.svelte';
    import { toast } from '$lib/toast.js';
    import { onMount, onDestroy } from 'svelte';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconUpload from '@tabler/icons-svelte-runes/icons/cloud-upload';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconWarn from '@tabler/icons-svelte-runes/icons/alert-circle';

    const STATUS_INTERVAL = 10000;
    const JOBS_BUSY_INTERVAL = 4000; // while something of yours is printing
    const JOBS_IDLE_INTERVAL = 20000;
    const MAX_MB = 25;
    const ACCEPT = '.pdf,.png,.jpg,.jpeg,application/pdf,image/png,image/jpeg';

    let ready = false;
    let user = null;
    let status = null;
    let caps = null;
    let jobs = [];
    let showAll = false;

    // The document in the print dialog
    let file = null;
    let upload = null;
    let uploading = false;
    let dragOver = false;
    let fileInput;

    let statusTimer;
    let jobsTimer;

    $: canPrint = can(user, 'print_paper');
    $: canManage = can(user, 'manage_printers');
    $: busy = jobs.some((j) => j.state === 'queued' || j.state === 'printing');

    async function loadStatus() {
        try {
            const res = await api('/api/paper');
            if (res.status === 401) return signedOut();
            if (res.ok) status = await res.json();
        } catch {
            // offline: keep the last status
        }
    }

    async function loadCaps() {
        try {
            const res = await api('/api/paper/options');
            if (res.ok) caps = await res.json();
        } catch {
            // the dialog waits for them
        }
    }

    async function loadJobs() {
        if (!user) return;
        try {
            const res = await api(`/api/paper/jobs${showAll ? '?all=1' : ''}`);
            if (res.status === 401) return signedOut();
            if (res.ok) jobs = await res.json();
        } catch {
            // try again next round
        }
    }

    // The session ended while the page was open
    function signedOut() {
        user = null;
        stopPolling();
    }

    function scheduleJobs() {
        clearTimeout(jobsTimer);
        if (document.hidden || !user) return;
        jobsTimer = setTimeout(async () => {
            await loadJobs();
            scheduleJobs();
        }, busy ? JOBS_BUSY_INTERVAL : JOBS_IDLE_INTERVAL);
    }

    function startPolling() {
        clearInterval(statusTimer);
        statusTimer = setInterval(loadStatus, STATUS_INTERVAL);
        scheduleJobs();
    }

    function stopPolling() {
        clearInterval(statusTimer);
        clearTimeout(jobsTimer);
    }

    function onVisible() {
        if (document.hidden || !user) {
            stopPolling();
        } else {
            loadStatus();
            loadJobs();
            startPolling();
        }
    }

    onMount(async () => {
        user = getUser();
        user = (await refreshUser()) ?? null;
        ready = true;
        // Everything here needs an account: no requests at all without one
        if (!user) return;
        await Promise.all([loadStatus(), loadJobs()]);
        if (status?.configured && canPrint) loadCaps();
        startPolling();
        document.addEventListener('visibilitychange', onVisible);
    });

    onDestroy(() => {
        stopPolling();
        if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisible);
    });

    async function choose(f) {
        if (!f || uploading) return;
        if (!/\.(pdf|png|jpe?g)$/i.test(f.name)) {
            toast.error('Only PDF, PNG and JPEG files can be printed. Save other documents as PDF first.');
            return;
        }
        if (f.size > MAX_MB * 1024 * 1024) {
            toast.error(`Files can be at most ${MAX_MB} MB.`);
            return;
        }
        if (!caps) await loadCaps();
        uploading = true;
        const form = new FormData();
        form.append('file', f);
        try {
            const res = await api('/api/paper/uploads', { method: 'POST', body: form });
            const body = await res.json().catch(() => ({}));
            if (!res.ok) {
                toast.error(body.error || 'Could not read this file. Please try again.');
                return;
            }
            file = f;
            upload = body;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            uploading = false;
            if (fileInput) fileInput.value = '';
        }
    }

    function closeDialog() {
        file = null;
        upload = null;
    }

    async function printed() {
        closeDialog();
        await loadJobs();
        scheduleJobs();
    }

    function onDrop(e) {
        dragOver = false;
        choose(e.dataTransfer?.files?.[0]);
    }

    async function cancel(job) {
        try {
            const res = await api(`/api/paper/jobs/${job.id}/cancel`, { method: 'POST' });
            const body = await res.json().catch(() => ({}));
            if (!res.ok) toast.error(body.error || 'Could not cancel. Please try again.');
            else toast.success(`Cancelled ${job.file_name}`);
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        }
        loadJobs();
    }

    function toggleAll() {
        showAll = !showAll;
        loadJobs();
    }

    const STATE_LABEL = { idle: 'Ready', printing: 'Printing', stopped: 'Needs attention', offline: 'Offline', asleep: 'Asleep, waking up', checking: 'Checking' };
    const STATE_CHIP = { idle: 'bg-green-lt', printing: 'bg-blue-lt', stopped: 'bg-red-lt', offline: 'bg-secondary-lt', asleep: 'bg-yellow-lt', checking: 'bg-secondary-lt' };

    // The printer's IPP state keywords, in words
    const REASONS = {
        'media-empty': 'Out of paper',
        'media-needed': 'Out of paper',
        'media-jam': 'Paper jam',
        'marker-supply-empty': 'Out of ink',
        'marker-supply-low': 'Ink is low',
        'door-open': 'A cover is open',
        'cover-open': 'A cover is open',
        'input-tray-missing': 'Paper tray is out',
        'toner-low': 'Ink is low',
        'toner-empty': 'Out of ink'
    };
    function reasonText(r) {
        const base = r.replace(/-(error|warning|report)$/, '');
        return REASONS[base] || base.replace(/-/g, ' ');
    }
    $: reasons = [...new Set((status?.reasons || []).map(reasonText))];

    function when(iso) {
        const d = new Date(iso);
        const today = new Date().toDateString() === d.toDateString();
        return today
            ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
            : d.toLocaleDateString([], { day: 'numeric', month: 'short' }) +
                  ' ' +
                  d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    }

    function settingsText(job) {
        const parts = [`${job.copies} ${job.copies === 1 ? 'copy' : 'copies'}`, job.color ? 'colour' : 'black and white'];
        if (job.sides === 'two-sided-long-edge') parts.push('two-sided');
        if (job.sides === 'two-sided-short-edge') parts.push('two-sided, flip on short edge');
        if (job.pages && job.pages !== 'odd' && job.pages !== 'even') parts.push(`pages ${job.pages}`);
        if (job.summary) parts.push(job.summary);
        return parts.join(', ');
    }
</script>

<svelte:head><title>Paper Printer · RRC</title></svelte:head>

<PageHeader page="paper">
    <svelte:fragment slot="subtitle">
        {#if user}
            Print documents and photos on {status?.name || "the lab's printer"}{status?.model ? ` (${status.model})` : ''}.
        {:else}
            Print documents and photos on the lab's printer.
        {/if}
    </svelte:fragment>
</PageHeader>

{#if !ready}
    <div class="text-secondary">Loading…</div>
{:else if !user}
    <EmptyState card icon={IconLock} title="Log in to use the Paper Printer" subtitle="Printing needs an account, so every print is logged against the person who sent it.">
        <a slot="action" class="btn btn-primary" href={loginUrl()}>Log in</a>
    </EmptyState>
{:else if !status}
    <div class="card"><div class="card-body text-secondary">Loading the printer…</div></div>
{:else if !status.configured}
    <EmptyState card icon={IconPrinter} title="No paper printer is set up yet" subtitle="A staff member adds it in the server's settings." />
{:else}
    <div class="row row-cards">
        {#if upload && caps}
            <div class="col-12">
                <PrintDialog {caps} {status} {upload} {file} on:printed={printed} on:cancel={closeDialog} />
            </div>
        {/if}

        {#if !upload || !caps}
            <div class="col-lg-7">
                <div class="card">
                    <div class="card-header"><h2 class="card-title">Print a Document</h2></div>
                    <div class="card-body">
                        {#if !canPrint}
                            <div class="d-flex align-items-center gap-2 text-secondary">
                                <IconLock size={18} class="icon" />
                                <span>Your account is not allowed to print documents. Ask a staff member.</span>
                            </div>
                        {:else}
                            <input
                                bind:this={fileInput}
                                type="file"
                                accept={ACCEPT}
                                class="d-none"
                                tabindex="-1"
                                on:change={(e) => choose(e.currentTarget.files?.[0])}
                            />
                            <div
                                class="dropzone"
                                class:over={dragOver}
                                role="button"
                                tabindex="0"
                                aria-busy={uploading}
                                aria-label="Choose a file to print"
                                on:click={() => fileInput.click()}
                                on:keydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), fileInput.click())}
                                on:dragover|preventDefault={() => (dragOver = true)}
                                on:dragleave={() => (dragOver = false)}
                                on:drop|preventDefault={onDrop}
                            >
                                {#if uploading}
                                    <div class="spinner-border text-secondary" aria-hidden="true"></div>
                                    <div class="fw-medium">Reading the file…</div>
                                {:else}
                                    <IconUpload size={28} class="icon text-secondary" />
                                    <div class="fw-medium">Drop a file here or click to choose</div>
                                    <div class="text-secondary small">PDF, PNG or JPEG, up to {MAX_MB} MB. Save Word or slides as PDF first.</div>
                                {/if}
                            </div>
                            <p class="text-secondary small mt-3 mb-0">
                                You see every sheet before it prints, and can choose copies, pages, paper, two-sided, colour, quality and pages per sheet.
                            </p>
                        {/if}
                    </div>
                </div>
            </div>
        {/if}

        <div class={upload && caps ? 'col-lg-4' : 'col-lg-5'}>
            <div class="card">
                <div class="card-header">
                    <h2 class="card-title">Printer</h2>
                    <div class="card-actions">
                        <span class="badge {STATE_CHIP[status.state] || 'bg-secondary-lt'}">{STATE_LABEL[status.state] || status.state}</span>
                    </div>
                </div>
                <div class="card-body">
                    {#if reasons.length}
                        <div class="d-flex flex-column gap-1 mb-3">
                            {#each reasons as r (r)}
                                <div class="d-flex align-items-center gap-2 text-warning"><IconWarn size={18} class="icon" />{r}</div>
                            {/each}
                        </div>
                    {/if}
                    {#if status.queued > 0}
                        <div class="mb-3"><span class="tabular">{status.queued}</span> document{status.queued === 1 ? '' : 's'} waiting</div>
                    {/if}
                    {#if status.inks.length}
                        <div class="small text-secondary mb-2">Ink</div>
                        {#each status.inks as ink (ink.name)}
                            <div class="mb-2">
                                <div class="d-flex justify-content-between small">
                                    <span>{ink.name}</span>
                                    <span class="tabular text-secondary">{ink.level >= 0 ? `${ink.level}%` : 'unknown'}</span>
                                </div>
                                <div class="progress progress-sm" role="progressbar" aria-label="{ink.name} ink" aria-valuenow={Math.max(ink.level, 0)} aria-valuemin="0" aria-valuemax="100">
                                    <div
                                        class="progress-bar"
                                        style="width: {Math.max(ink.level, 0)}%; background-color: {/^#[0-9a-f]{6}$/i.test(ink.color) ? ink.color : 'var(--tblr-secondary)'}"
                                    ></div>
                                </div>
                            </div>
                        {/each}
                    {:else}
                        <div class="text-secondary small">
                            {status.online ? 'The printer does not report its ink levels.' : 'Ink levels show when the printer is on.'}
                        </div>
                    {/if}
                </div>
            </div>
        </div>

        <div class={upload && caps ? 'col-lg-8' : 'col-12'}>
            <div class="card">
                <div class="card-header">
                    <h2 class="card-title">{showAll ? 'All Prints' : 'Your Prints'}</h2>
                    {#if canManage}
                        <div class="card-actions">
                            <button class="btn btn-sm" on:click={toggleAll}>{showAll ? 'Show only mine' : 'Show everyone'}</button>
                        </div>
                    {/if}
                </div>
                {#if jobs.length === 0}
                    <EmptyState title="Nothing printed yet" subtitle="Documents you print show here, and you can cancel one until it prints." />
                {:else}
                    <div class="table-responsive">
                        <table class="table table-vcenter card-table">
                            <thead>
                                <tr>
                                    <th>File</th>
                                    {#if showAll}<th>By</th>{/if}
                                    <th>Sent</th>
                                    <th>Settings</th>
                                    <th>Sheets</th>
                                    <th>Status</th>
                                    <th><span class="visually-hidden">Actions</span></th>
                                </tr>
                            </thead>
                            <tbody>
                                {#each jobs as job (job.id)}
                                    <tr>
                                        <td class="text-break">{job.file_name}</td>
                                        {#if showAll}<td>{job.user_name}</td>{/if}
                                        <td class="tabular text-nowrap">{when(job.created_at)}</td>
                                        <td class="text-secondary small">{settingsText(job)}</td>
                                        <td class="tabular">{job.sheets || job.planned}</td>
                                        <td>
                                            <StatusBadge status={job.state} />
                                            {#if job.detail}<div class="small text-secondary mt-1">{job.detail}</div>{/if}
                                        </td>
                                        <td class="text-end">
                                            {#if job.state === 'queued' || job.state === 'printing'}
                                                <button class="btn btn-sm btn-ghost-danger" on:click={() => cancel(job)} aria-label="Cancel {job.file_name}">
                                                    <IconX size={16} class="icon" /> Cancel
                                                </button>
                                            {/if}
                                        </td>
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
    .dropzone {
        display: flex;
        flex-direction: column;
        align-items: center;
        gap: 0.15rem;
        padding: 2rem 1rem;
        border: 2px dashed var(--tblr-border-color);
        border-radius: var(--tblr-border-radius-lg, 8px);
        text-align: center;
        cursor: pointer;
        transition:
            border-color 0.15s,
            background-color 0.15s;
    }

    .dropzone:hover,
    .dropzone:focus-visible,
    .dropzone.over {
        border-color: var(--tblr-primary);
        background: color-mix(in srgb, var(--tblr-primary) 8%, transparent);
        outline: none;
    }
</style>
