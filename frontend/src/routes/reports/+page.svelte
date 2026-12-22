<script>
    // Usage totals for a date range, one card per area, each with a CSV
    // download. Everything is added up by the server (GET /api/reports).
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import RobotUsage from '$lib/RobotUsage.svelte';
    import { onMount } from 'svelte';
    import { api, can, loginUrl, refreshUser } from '$lib/auth.js';
    import { todayISO } from '$lib/labcare.js';
    import { toast } from '$lib/toast.js';
    import IconInbox from '@tabler/icons-svelte-runes/icons/inbox';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';

    let user = null;
    let data = null;
    let error = '';
    let loading = false;
    let preset = '90';
    let from = '';
    let to = '';

    const iso = (d) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    const daysAgo = (n) => {
        const d = new Date();
        d.setDate(d.getDate() - n);
        return iso(d);
    };

    /** Paise as rupees with Indian grouping: 12345600 -> "₹1,23,456.00". */
    const money = (paise) =>
        `₹${(Number(paise || 0) / 100).toLocaleString('en-IN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
    const hrs = (h) => `${Number(h || 0).toLocaleString('en-IN', { maximumFractionDigits: 1 })} h`;
    const num = (n) => Number(n || 0).toLocaleString('en-IN');
    const pct = (value, rows, key = 'count') => {
        const max = Math.max(0, ...rows.map((r) => r[key]));
        return `${max ? Math.min(100, (value / max) * 100) : 0}%`;
    };
    const labName = (s) => ({ mocap: 'MoCap Lab', mech: 'Mech Lab' })[s] || s || 'Unknown';
    const named = (s) => s || 'None given';

    const PRESETS = [
        ['30', 'Last 30 days'],
        ['90', 'Last 90 days'],
        ['year', 'This year'],
        ['custom', 'Custom']
    ];

    function choose(p) {
        preset = p;
        if (p === '30') [from, to] = [daysAgo(30), todayISO()];
        else if (p === '90') [from, to] = [daysAgo(90), todayISO()];
        else if (p === 'year') [from, to] = [`${new Date().getFullYear()}-01-01`, todayISO()];
        if (p !== 'custom') load();
    }

    onMount(async () => {
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        if (can(user, 'view_reports')) choose('90');
    });

    const query = () => new URLSearchParams({ from, to }).toString();

    async function load() {
        if (from && to && to < from) {
            error = 'The end date must not be before the start date.';
            return;
        }
        loading = true;
        error = '';
        try {
            const response = await api(`/api/reports?${query()}`);
            const body = await response.json().catch(() => ({}));
            if (response.ok) data = body;
            else error = body.error || 'Could not load the reports. Please try again.';
        } catch {
            error = 'Could not reach the server. Check your connection.';
        }
        loading = false;
    }

    // The CSV needs the login token, so fetch it and save the blob.
    async function download(section) {
        try {
            const response = await api(`/api/reports.csv?section=${section}&${query()}`);
            if (!response.ok) throw new Error();
            const url = URL.createObjectURL(await response.blob());
            const a = document.createElement('a');
            a.href = url;
            a.download = `report-${section}.csv`;
            a.click();
            URL.revokeObjectURL(url);
        } catch {
            toast.error('Could not download the file. Please try again.');
        }
    }

    $: allowed = !!user && can(user, 'view_reports');
    $: empty = data && {
        loans: !data.loans.started && !data.loans.out_now,
        bookings: !data.bookings.by_resource.length,
        printing: !data.printing.jobs,
        paper: !data.paper.jobs,
        spending: !data.spending.by_thread.length && !data.spending.by_funding.length,
        consumables: !data.consumables.top_taken.length && !data.consumables.low_now,
        presence: !data.presence.sessions
    };
</script>

<svelte:head><title>Reports</title></svelte:head>

<PageHeader page="reports" subtitle="How the equipment, printers and labs were used in the dates you choose." />

{#if user && !allowed}
    <EmptyState card icon={IconInbox} title="Reports are for staff" subtitle="You need the view reports permission to see this page. Ask a lab admin if you think you should have it." />
{:else if allowed}
    <div class="card mb-3">
        <div class="card-body">
            <div class="row g-2 align-items-end">
                <div class="col-12 col-md-auto">
                    <div class="btn-group w-100" role="group" aria-label="Date range">
                        {#each PRESETS as [key, text]}
                            <button type="button" class="btn" class:btn-primary={preset === key} on:click={() => choose(key)}>{text}</button>
                        {/each}
                    </div>
                </div>
                {#if preset === 'custom'}
                    <div class="col-6 col-md-auto">
                        <label class="form-label" for="rep-from">From</label>
                        <input id="rep-from" class="form-control" type="date" bind:value={from} />
                    </div>
                    <div class="col-6 col-md-auto">
                        <label class="form-label" for="rep-to">To</label>
                        <input id="rep-to" class="form-control" type="date" bind:value={to} />
                    </div>
                    <div class="col-12 col-md-auto">
                        <button type="button" class="btn btn-primary w-100" on:click={load}>Show report</button>
                    </div>
                {:else if data}
                    <div class="col-auto text-secondary">Showing {data.from} to {data.to}.</div>
                {/if}
            </div>
        </div>
    </div>

    {#if error}
        <div class="alert alert-danger" role="alert">{error}</div>
    {/if}

    {#if !data && loading}
        <div class="text-secondary">Loading the report…</div>
    {:else if data}
        <div class="row row-cards" class:opacity-50={loading}>
            <!-- Loans -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Loans</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('loans')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.loans}
                            <EmptyState icon={IconInbox} title="No loans in this period" subtitle="Nothing was borrowed in these dates, and nothing is out now." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-3"><div class="h2 mb-0 tabular">{num(data.loans.started)}</div><div class="text-secondary small">Started</div></div>
                                <div class="col-3"><div class="h2 mb-0 tabular">{num(data.loans.returned)}</div><div class="text-secondary small">Returned</div></div>
                                <div class="col-3"><div class="h2 mb-0 tabular">{num(data.loans.out_now)}</div><div class="text-secondary small">Out now</div></div>
                                <div class="col-3">
                                    <div class="h2 mb-0 tabular">{num(data.loans.overdue_now)}</div>
                                    <div class="text-secondary small">{#if data.loans.overdue_now}<StatusBadge status="overdue" label="Overdue now" />{:else}Overdue now{/if}</div>
                                </div>
                            </div>
                            <h3 class="h4">Most Borrowed Items</h3>
                            <table class="table table-sm">
                                <thead><tr><th>Item</th><th class="text-end">Loans</th></tr></thead>
                                <tbody>
                                    {#each data.loans.top_items as r}
                                        <tr>
                                            <td>{r.name || 'Unnamed item'}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.count, data.loans.top_items)}></div></div></td>
                                            <td class="text-end tabular">{num(r.count)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                            <h3 class="h4">Loans per Lab</h3>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Lab</th><th class="text-end">Loans</th></tr></thead>
                                <tbody>
                                    {#each data.loans.by_lab as r}
                                        <tr><td>{r.name || 'Unknown'}</td><td class="text-end tabular">{num(r.count)}</td></tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Bookings -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Bookings</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('bookings')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.bookings}
                            <EmptyState icon={IconInbox} title="No bookings in this period" subtitle="No approved bookings started in these dates." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-6"><div class="h2 mb-0 tabular">{hrs(data.bookings.hours)}</div><div class="text-secondary small">Hours booked</div></div>
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.bookings.no_shows)}</div><div class="text-secondary small">No-shows</div></div>
                            </div>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Resource</th><th class="text-end">Bookings</th><th class="text-end">Hours</th><th class="text-end">No-shows</th></tr></thead>
                                <tbody>
                                    {#each data.bookings.by_resource as r}
                                        <tr>
                                            <td>{r.name}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.hours, data.bookings.by_resource, 'hours')}></div></div></td>
                                            <td class="text-end tabular">{num(r.count)}</td>
                                            <td class="text-end tabular">{hrs(r.hours)}</td>
                                            <td class="text-end tabular">{num(r.no_shows)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Mech Lab robots with walk-in use and queue -->
            {#each data.robots || [] as robot (robot.name)}
                <div class="col-12"><RobotUsage {robot} ondownload={() => download('robots')} /></div>
            {/each}

            <!-- 3D printing -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">3D Printing</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('printing')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.printing}
                            <EmptyState icon={IconInbox} title="No print jobs in this period" subtitle="No 3D prints started in these dates." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.printing.jobs)}</div><div class="text-secondary small">Print jobs</div></div>
                                <div class="col-6"><div class="h2 mb-0 tabular">{hrs(data.printing.hours)}</div><div class="text-secondary small">Print hours</div></div>
                            </div>
                            <table class="table table-sm">
                                <thead><tr><th>Printer</th><th class="text-end">Jobs</th><th class="text-end">Hours</th></tr></thead>
                                <tbody>
                                    {#each data.printing.by_printer as r}
                                        <tr>
                                            <td>{r.printer || 'Unknown'}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.jobs, data.printing.by_printer, 'jobs')}></div></div></td>
                                            <td class="text-end tabular">{num(r.jobs)}</td>
                                            <td class="text-end tabular">{hrs(r.hours)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Result</th><th class="text-end">Jobs</th></tr></thead>
                                <tbody>
                                    {#each data.printing.by_result as r}
                                        <tr><td><StatusBadge status={r.name || 'unknown'} /></td><td class="text-end tabular">{num(r.count)}</td></tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Paper printing -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Paper Printing</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('paper')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.paper}
                            <EmptyState icon={IconInbox} title="No paper jobs in this period" subtitle="Nothing was printed on paper in these dates." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.paper.jobs)}</div><div class="text-secondary small">Jobs</div></div>
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.paper.sheets)}</div><div class="text-secondary small">Sheets</div></div>
                            </div>
                            <h3 class="h4">Top Users by Sheets</h3>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Name</th><th class="text-end">Jobs</th><th class="text-end">Sheets</th></tr></thead>
                                <tbody>
                                    {#each data.paper.top_users as r}
                                        <tr>
                                            <td>{r.name || 'Unknown'}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.sheets, data.paper.top_users, 'sheets')}></div></div></td>
                                            <td class="text-end tabular">{num(r.jobs)}</td>
                                            <td class="text-end tabular">{num(r.sheets)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Spending -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Spending</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('spending')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.spending}
                            <EmptyState icon={IconInbox} title="No purchases in this period" subtitle="No purchase requests were approved in these dates." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-6"><div class="h2 mb-0 tabular">{money(data.spending.approved_paise)}</div><div class="text-secondary small">Approved</div></div>
                                <div class="col-6"><div class="h2 mb-0 tabular">{money(data.spending.spent_paise)}</div><div class="text-secondary small">Spent</div></div>
                            </div>
                            <h3 class="h4">By Research Thread</h3>
                            <table class="table table-sm">
                                <thead><tr><th>Thread</th><th class="text-end">Requests</th><th class="text-end">Approved</th><th class="text-end">Spent</th></tr></thead>
                                <tbody>
                                    {#each data.spending.by_thread as r}
                                        <tr>
                                            <td>{named(r.name)}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.approved_paise, data.spending.by_thread, 'approved_paise')}></div></div></td>
                                            <td class="text-end tabular">{num(r.requests)}</td>
                                            <td class="text-end tabular">{money(r.approved_paise)}</td>
                                            <td class="text-end tabular">{money(r.spent_paise)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                            <h3 class="h4">By Funding Source</h3>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Source</th><th class="text-end">Requests</th><th class="text-end">Approved</th><th class="text-end">Spent</th></tr></thead>
                                <tbody>
                                    {#each data.spending.by_funding as r}
                                        <tr>
                                            <td>{named(r.name)}</td>
                                            <td class="text-end tabular">{num(r.requests)}</td>
                                            <td class="text-end tabular">{money(r.approved_paise)}</td>
                                            <td class="text-end tabular">{money(r.spent_paise)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Consumables -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Consumables</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('consumables')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.consumables}
                            <EmptyState icon={IconInbox} title="No consumables used" subtitle="Nothing was taken in these dates, and nothing is running low." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.consumables.taken_total)}</div><div class="text-secondary small">Units taken</div></div>
                                <div class="col-6"><div class="h2 mb-0 tabular">{num(data.consumables.low_now)}</div><div class="text-secondary small">Low now</div></div>
                            </div>
                            {#if data.consumables.top_taken.length}
                                <h3 class="h4">Most Taken</h3>
                                <table class="table table-sm">
                                    <thead><tr><th>Item</th><th class="text-end">Taken</th></tr></thead>
                                    <tbody>
                                        {#each data.consumables.top_taken as r}
                                            <tr>
                                                <td>{r.name}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.count, data.consumables.top_taken)}></div></div></td>
                                                <td class="text-end tabular">{num(r.count)}</td>
                                            </tr>
                                        {/each}
                                    </tbody>
                                </table>
                            {/if}
                            {#if data.consumables.low_items.length}
                                <h3 class="h4">Running Low</h3>
                                <table class="table table-sm mb-0">
                                    <thead><tr><th>Item</th><th class="text-end">In stock</th><th class="text-end">Reorder at</th></tr></thead>
                                    <tbody>
                                        {#each data.consumables.low_items as r}
                                            <tr><td>{r.name}</td><td class="text-end tabular">{num(r.stock_level)}</td><td class="text-end tabular">{num(r.reorder_level)}</td></tr>
                                        {/each}
                                    </tbody>
                                </table>
                            {/if}
                        {/if}
                    </div>
                </div>
            </div>

            <!-- Lab presence -->
            <div class="col-12 col-lg-6">
                <div class="card h-100">
                    <div class="card-header">
                        <h2 class="card-title">Lab Presence</h2>
                        <div class="card-actions"><button class="btn btn-sm" on:click={() => download('presence')}><IconDownload size={16} class="me-1" />Download CSV</button></div>
                    </div>
                    <div class="card-body">
                        {#if empty.presence}
                            <EmptyState icon={IconInbox} title="No lab sessions in this period" subtitle="Nobody signed in to a lab in these dates." />
                        {:else}
                            <div class="row g-2 mb-3 text-center">
                                <div class="col-4"><div class="h2 mb-0 tabular">{num(data.presence.sessions)}</div><div class="text-secondary small">Sessions</div></div>
                                <div class="col-4"><div class="h2 mb-0 tabular">{hrs(data.presence.person_hours)}</div><div class="text-secondary small">Person-hours</div></div>
                                <div class="col-4"><div class="h2 mb-0 tabular">{num(data.presence.after_hours)}</div><div class="text-secondary small">After-hours sessions</div></div>
                            </div>
                            <table class="table table-sm mb-0">
                                <thead><tr><th>Lab</th><th class="text-end">Sessions</th><th class="text-end">Person-hours</th><th class="text-end">After hours</th></tr></thead>
                                <tbody>
                                    {#each data.presence.by_lab as r}
                                        <tr>
                                            <td>{labName(r.lab)}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(r.person_hours, data.presence.by_lab, 'person_hours')}></div></div></td>
                                            <td class="text-end tabular">{num(r.sessions)}</td>
                                            <td class="text-end tabular">{hrs(r.person_hours)}</td>
                                            <td class="text-end tabular">{num(r.after_hours)}</td>
                                        </tr>
                                    {/each}
                                </tbody>
                            </table>
                        {/if}
                    </div>
                </div>
            </div>
        </div>
    {/if}
{/if}
