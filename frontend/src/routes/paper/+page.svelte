<script>
    import { onMount, onDestroy } from 'svelte';
    import { api, can, getUser, refreshUser } from '$lib/auth.js';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconUpload from '@tabler/icons-svelte-runes/icons/cloud-upload';
    import IconFile from '@tabler/icons-svelte-runes/icons/file-text';
    import IconX from '@tabler/icons-svelte-runes/icons/x';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconWarn from '@tabler/icons-svelte-runes/icons/alert-circle';

    const STATUS_INTERVAL = 10000;
    const JOBS_BUSY_INTERVAL = 4000; // while something of yours is printing
    const JOBS_IDLE_INTERVAL = 20000;
    const MAX_MB = 25;
    const ACCEPT = '.pdf,.png,.jpg,.jpeg,application/pdf,image/png,image/jpeg';

    let user = null;
    let status = null;
    let jobs = [];
    let showAll = false;
    let error = '';
    let notice = '';

    // The form
    let file = null;
    let copies = 1;
    let color = false;
    let sides = 'one-sided';
    let pages = '';
    let sending = false;
    let dragOver = false;
    let fileInput;

    let statusTimer;
    let jobsTimer;

    $: loggedIn = !!user;
    $: canPrint = can(user, 'print_paper');
    $: canManage = can(user, 'manage_printers');
    $: isPdf = !!file && (file.type === 'application/pdf' || /\.pdf$/i.test(file.name));
    $: busy = jobs.some((j) => j.state === 'queued' || j.state === 'printing');
    $: if (status && !status.color) color = false;
    $: if (status && !status.duplex) sides = 'one-sided';

    function say(message, kind = 'error') {
        if (kind === 'error') {
            error = message;
            setTimeout(() => {
                if (error === message) error = '';
            }, 6000);
        } else {
            notice = message;
            setTimeout(() => {
                if (notice === message) notice = '';
            }, 4000);
        }
    }

    async function loadStatus() {
        try {
            const res = await api('/api/paper');
            if (res.ok) status = await res.json();
        } catch {
            // offline: keep the last status
        }
    }

    async function loadJobs() {
        if (!user) return;
        try {
            const res = await api(`/api/paper/jobs${showAll ? '?all=1' : ''}`);
            if (res.ok) jobs = await res.json();
        } catch {
            // try again next round
        }
    }

    function scheduleJobs() {
        clearTimeout(jobsTimer);
        if (document.hidden) return;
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
        if (document.hidden) {
            stopPolling();
        } else {
            loadStatus();
            loadJobs();
            startPolling();
        }
    }

    onMount(async () => {
        user = getUser();
        user = (await refreshUser()) ?? user;
        await Promise.all([loadStatus(), loadJobs()]);
        startPolling();
        document.addEventListener('visibilitychange', onVisible);
    });

    onDestroy(() => {
        stopPolling();
        if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisible);
    });

    function choose(f) {
        if (!f) return;
        if (!/\.(pdf|png|jpe?g)$/i.test(f.name)) {
            say('Only PDF, PNG and JPEG files can be printed. Save other documents as PDF first.');
            return;
        }
        if (f.size > MAX_MB * 1024 * 1024) {
            say(`Files can be at most ${MAX_MB} MB`);
            return;
        }
        file = f;
        pages = '';
    }

    function onDrop(e) {
        dragOver = false;
        choose(e.dataTransfer?.files?.[0]);
    }

    async function send() {
        if (!file || sending) return;
        sending = true;
        const form = new FormData();
        form.append('file', file);
        form.append('copies', String(copies));
        form.append('color', color ? 'true' : 'false');
        form.append('sides', sides);
        if (isPdf && pages.trim()) form.append('pages', pages.trim());
        try {
            const res = await api('/api/paper/jobs', { method: 'POST', body: form });
            const body = await res.json().catch(() => ({}));
            if (!res.ok) {
                say(body.error || 'The printer did not take the document');
            } else {
                say(`Sent ${body.file_name} to the printer`, 'success');
                file = null;
                copies = 1;
                pages = '';
                if (fileInput) fileInput.value = '';
                await loadJobs();
                scheduleJobs();
            }
        } catch {
            say('Could not reach the server');
        } finally {
            sending = false;
        }
    }

    async function cancel(job) {
        try {
            const res = await api(`/api/paper/jobs/${job.id}/cancel`, { method: 'POST' });
            const body = await res.json().catch(() => ({}));
            if (!res.ok) say(body.error || 'Could not cancel');
            else say(`Cancelled ${job.file_name}`, 'success');
        } catch {
            say('Could not reach the server');
        }
        loadJobs();
    }

    function toggleAll() {
        showAll = !showAll;
        loadJobs();
    }

    const STATE_LABEL = { idle: 'Ready', printing: 'Printing', stopped: 'Needs attention', offline: 'Offline' };
    const STATE_CHIP = { idle: 'bg-green-lt', printing: 'bg-blue-lt', stopped: 'bg-red-lt', offline: 'bg-secondary-lt' };
    const JOB_CHIP = {
        queued: 'bg-yellow-lt',
        printing: 'bg-blue-lt',
        done: 'bg-green-lt',
        failed: 'bg-red-lt',
        cancelled: 'bg-secondary-lt'
    };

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

    function sidesText(s) {
        return s === 'one-sided' ? '1-sided' : s === 'two-sided-short-edge' ? '2-sided, flip on short edge' : '2-sided';
    }
</script>

<div class="page-header d-print-none mt-0 mb-3">
    <div class="row g-2 align-items-center">
        <div class="col">
            <div class="page-pretitle">Lab equipment</div>
            <h2 class="page-title">Paper printer</h2>
            <div class="text-secondary mt-1">
                Print documents on {status?.name || "the lab's printer"}{status?.model ? ` (${status.model})` : ''}
            </div>
        </div>
    </div>
</div>

{#if error}
    <div class="toast-msg error" role="status">{error}</div>
{/if}
{#if notice}
    <div class="toast-msg success" class:stacked={!!error} role="status">{notice}</div>
{/if}

{#if !status}
    <div class="card"><div class="card-body text-secondary">Loading the printer...</div></div>
{:else if !status.configured}
    <div class="card">
        <div class="empty">
            <div class="empty-icon"><IconPrinter size={48} class="icon" /></div>
            <p class="empty-title">No paper printer is set up yet</p>
            <p class="empty-subtitle text-secondary">A staff member adds it in the server's settings.</p>
        </div>
    </div>
{:else}
    <div class="row row-cards">
        <div class="col-lg-7">
            <div class="card">
                <div class="card-header"><h3 class="card-title">Print a document</h3></div>
                <div class="card-body">
                    {#if !loggedIn}
                        <div class="d-flex align-items-center gap-2 text-secondary">
                            <IconLock size={18} class="icon" />
                            <span><a href="/login?next=/paper">Log in</a> to print. Prints are logged against your account.</span>
                        </div>
                    {:else if !canPrint}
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
                            on:change={(e) => choose(e.currentTarget.files?.[0])}
                        />
                        <div
                            class="dropzone"
                            class:over={dragOver}
                            role="button"
                            tabindex="0"
                            on:click={() => fileInput.click()}
                            on:keydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), fileInput.click())}
                            on:dragover|preventDefault={() => (dragOver = true)}
                            on:dragleave={() => (dragOver = false)}
                            on:drop|preventDefault={onDrop}
                        >
                            {#if file}
                                <IconFile size={28} class="icon text-secondary" />
                                <div class="fw-medium text-break">{file.name}</div>
                                <div class="text-secondary small"><span class="tabular">{(file.size / 1024 / 1024).toFixed(1)}</span> MB. Click to choose another</div>
                            {:else}
                                <IconUpload size={28} class="icon text-secondary" />
                                <div class="fw-medium">Drop a file here or click to choose</div>
                                <div class="text-secondary small">PDF, PNG or JPEG, up to {MAX_MB} MB. Save Word or slides as PDF first.</div>
                            {/if}
                        </div>

                        <div class="row g-3 mt-1">
                            <div class="col-6 col-md-3">
                                <label class="form-label" for="copies">Copies</label>
                                <input id="copies" class="form-control tabular" type="number" min="1" max="20" bind:value={copies} />
                            </div>
                            <div class="col-6 col-md-4">
                                <label class="form-label" for="sides">Sides</label>
                                <select id="sides" class="form-select" bind:value={sides} disabled={!status.duplex}>
                                    <option value="one-sided">1-sided</option>
                                    {#if status.duplex}
                                        <option value="two-sided-long-edge">2-sided</option>
                                        <option value="two-sided-short-edge">2-sided, flip on short edge</option>
                                    {/if}
                                </select>
                            </div>
                            <div class="col-12 col-md-5">
                                <label class="form-label" for="pages">Pages</label>
                                <input
                                    id="pages"
                                    class="form-control"
                                    placeholder={isPdf || !file ? 'All, or e.g. 1-3,5' : 'Images print as one page'}
                                    bind:value={pages}
                                    disabled={!!file && !isPdf}
                                />
                            </div>
                        </div>

                        <label class="form-check form-switch mt-3">
                            <input class="form-check-input" type="checkbox" bind:checked={color} disabled={!status.color} />
                            <span class="form-check-label">
                                Colour
                                <span class="text-secondary small">- leave off for text; colour uses all four inks</span>
                            </span>
                        </label>

                        <div class="d-flex align-items-center gap-3 mt-3">
                            <button class="btn btn-primary" disabled={!file || sending || !status.queue_ready} on:click={send}>
                                <IconPrinter size={18} class="icon" />
                                {sending ? 'Sending...' : 'Print'}
                            </button>
                            {#if !status.queue_ready}
                                <span class="text-secondary small">The print queue is starting up. Try again in a minute.</span>
                            {:else if !status.online}
                                <span class="text-secondary small">The printer is offline. Your document will wait in the queue until it is back.</span>
                            {:else}
                                <span class="text-secondary small">A4 paper</span>
                            {/if}
                        </div>
                    {/if}
                </div>
            </div>
        </div>

        <div class="col-lg-5">
            <div class="card">
                <div class="card-header">
                    <h3 class="card-title">Printer</h3>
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
                                <div class="progress progress-sm">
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

        {#if loggedIn}
            <div class="col-12">
                <div class="card">
                    <div class="card-header">
                        <h3 class="card-title">{showAll ? 'All prints' : 'Your prints'}</h3>
                        {#if canManage}
                            <div class="card-actions">
                                <button class="btn btn-sm" on:click={toggleAll}>{showAll ? 'Show only mine' : 'Show everyone'}</button>
                            </div>
                        {/if}
                    </div>
                    {#if jobs.length === 0}
                        <div class="card-body text-secondary">Nothing printed yet.</div>
                    {:else}
                        <div class="table-responsive">
                            <table class="table table-vcenter card-table">
                                <thead>
                                    <tr>
                                        <th>File</th>
                                        {#if showAll}<th>By</th>{/if}
                                        <th>Sent</th>
                                        <th>Settings</th>
                                        <th>Status</th>
                                        <th></th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {#each jobs as job (job.id)}
                                        <tr>
                                            <td class="text-break">{job.file_name}</td>
                                            {#if showAll}<td>{job.user_name}</td>{/if}
                                            <td class="tabular text-nowrap">{when(job.created_at)}</td>
                                            <td class="text-secondary small">
                                                <span class="tabular">{job.copies}</span> cop{job.copies === 1 ? 'y' : 'ies'}, {job.color ? 'colour' : 'black and white'}, {sidesText(job.sides)}{job.pages ? `, pages ${job.pages}` : ''}
                                            </td>
                                            <td>
                                                <span class="badge {JOB_CHIP[job.state] || 'bg-secondary-lt'}">{job.state}</span>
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
        {/if}
    </div>
{/if}

<style>
    .dropzone {
        display: flex;
        flex-direction: column;
        align-items: center;
        gap: 0.15rem;
        padding: 1.5rem 1rem;
        border: 2px dashed var(--tblr-border-color);
        border-radius: var(--tblr-border-radius-lg, 8px);
        text-align: center;
        cursor: pointer;
        transition: border-color 0.15s, background-color 0.15s;
    }

    .dropzone:hover,
    .dropzone:focus-visible,
    .dropzone.over {
        border-color: var(--tblr-primary);
        background: color-mix(in srgb, var(--tblr-primary) 8%, transparent);
        outline: none;
    }

    .toast-msg.stacked {
        bottom: 80px;
    }
</style>
