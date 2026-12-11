<script>
    // Import Items (manage_inventory): add or update catalogue items from a
    // spreadsheet saved as CSV. Choosing a file runs a dry run: the columns
    // are matched to fields (change any that are wrong) and every row says
    // whether it adds an item, updates one, changes nothing or has an error.
    // Nothing is saved until "Import"; then it all goes in at once.
    // Also exports the catalogue in the same columns, and a template.
    import { onMount } from 'svelte';
    import { can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import { CATALOGUE_API, call, downloadFile } from '$lib/items/catalogue.js';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';
    import IconFileSpreadsheet from '@tabler/icons-svelte-runes/icons/file-spreadsheet';
    import IconLock from '@tabler/icons-svelte-runes/icons/lock';
    import IconCheck from '@tabler/icons-svelte-runes/icons/check';

    let user = null;
    let ready = false;
    let file = null;
    let fileInput;
    let result = null; // the last dry run or import
    let mapping = [];
    let checking = false;
    let applying = false;
    let skipErrors = false;
    let show_ = 'changes'; // changes | error | all
    let done = null; // summary of an applied import
    // The columns were changed since the last dry run. Changing them doesn't
    // run it again (a big file takes a while): "Check again" does.
    let stale = false;

    $: manager = can(user, 'manage_inventory');
    $: summary = result?.summary || {};
    $: changes = (summary.create || 0) + (summary.update || 0);
    $: rows = (result?.rows || []).filter((r) =>
        show_ === 'all' ? true : show_ === 'error' ? r.action === 'error' : r.action === 'create' || r.action === 'update' || r.action === 'error'
    );
    $: usedTwice = mapping.filter((m, i) => m && mapping.indexOf(m) !== i);

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        ready = true;
    });

    async function send(apply) {
        const body = new FormData();
        body.append('file', file);
        if (mapping.length) body.append('mapping', JSON.stringify(mapping));
        if (apply) {
            body.append('apply', 'true');
            if (skipErrors) body.append('skip_errors', 'true');
        }
        return call(`${CATALOGUE_API}/import`, { method: 'POST', body });
    }

    async function choose(e) {
        file = e.target.files?.[0] || null;
        result = null;
        mapping = [];
        done = null;
        stale = false;
        if (!file) return;
        if (file.size > 2 * 1024 * 1024) {
            toast.error('That file is too large. Import files can be up to 2MB.');
            file = null;
            return;
        }
        await check();
    }

    async function check() {
        if (!file || usedTwice.length) return;
        checking = true;
        const { ok, data } = await send(false);
        checking = false;
        stale = false;
        if (!ok) {
            toast.error(data.error);
            return;
        }
        result = data;
        mapping = [...data.mapping];
        if (data.error) toast.error(data.error);
    }

    async function apply() {
        applying = true;
        const { ok, data } = await send(true);
        applying = false;
        if (data.rows) result = data;
        if (!ok) {
            toast.error(data.error);
            return;
        }
        done = data.summary;
        toast.success(`Imported: ${data.summary.create} added, ${data.summary.update} updated`);
        file = null;
        if (fileInput) fileInput.value = '';
    }

    async function exportCsv() {
        const name = `catalogue-${new Date().toISOString().slice(0, 10)}.csv`;
        if (!(await downloadFile(`${CATALOGUE_API}/export.csv`, name))) toast.error('Could not export the catalogue. Please try again.');
    }

    async function template() {
        if (!(await downloadFile(`${CATALOGUE_API}/import/template.csv`, 'catalogue-template.csv'))) toast.error('Could not download the template. Please try again.');
    }
</script>

<svelte:head><title>Import Items · RRC</title></svelte:head>

<PageHeader page="catalogue-import" subtitle="Add or update items from a spreadsheet saved as CSV. You see every change before anything is saved." back={{ href: '/items', label: 'Inventory' }} />

{#if !ready}
    <div class="text-secondary">Loading…</div>
{:else if !user}
    <EmptyState card icon={IconLock} title="Log in to import items" subtitle="Importing is for staff who look after the inventory.">
        <a slot="action" class="btn btn-primary" href={loginUrl()}>Log in</a>
    </EmptyState>
{:else if !manager}
    <EmptyState card icon={IconLock} title="Only inventory staff can import items" subtitle="Ask a staff member to add items for you." />
{:else}
    <div class="row row-cards mb-3">
        <div class="col-12 col-lg-8">
            <div class="card h-100">
                <div class="card-header"><h2 class="card-title">Choose a File</h2></div>
                <div class="card-body">
                    <input bind:this={fileInput} class="form-control" type="file" accept=".csv,text/csv" on:change={choose} aria-label="CSV file" />
                    <div class="form-hint">
                        Save the sheet as CSV (UTF-8), up to 2MB. A row finds its item by asset tag, then by name; otherwise it adds a new item.
                        Empty cells leave a field as it is. Give locations as a path, like Main Lab &gt; Room 2 &gt; Shelf B; missing ones are created.
                    </div>
                </div>
            </div>
        </div>
        <div class="col-12 col-lg-4">
            <div class="card h-100">
                <div class="card-header"><h2 class="card-title">Templates and Export</h2></div>
                <div class="card-body d-grid gap-2">
                    <button class="btn" type="button" on:click={template}><IconFileSpreadsheet size={18} class="icon" /> Download a template</button>
                    <button class="btn" type="button" on:click={exportCsv}><IconDownload size={18} class="icon" /> Export the catalogue</button>
                    <div class="form-hint">The export uses the same columns, so you can edit it and import it back.</div>
                </div>
            </div>
        </div>
    </div>

    {#if done}
        <div class="alert alert-success" role="status">
            <div class="d-flex gap-2">
                <IconCheck size={20} class="icon alert-icon flex-shrink-0" />
                <div>
                    Imported. <span class="tabular">{done.create}</span> added, <span class="tabular">{done.update}</span> updated,
                    <span class="tabular">{done.unchanged}</span> unchanged{#if done.error}, <span class="tabular">{done.error}</span> skipped with errors{/if}.
                    <a href="/items">Open Inventory</a>
                </div>
            </div>
        </div>
    {/if}

    {#if result && file}
        <div class="card mb-3">
            <div class="card-header">
                <h2 class="card-title">Columns</h2>
                <div class="card-actions">
                    <button class="btn btn-sm" class:btn-primary={stale} type="button" on:click={check} disabled={checking || usedTwice.length > 0}>{checking ? 'Checking…' : 'Check again'}</button>
                </div>
            </div>
            <div class="table-responsive">
                <table class="table table-vcenter card-table">
                    <thead><tr><th>Column in the file</th><th>Field</th><th>First values</th></tr></thead>
                    <tbody>
                        {#each result.headers as header, i}
                            <tr>
                                <td class="fw-medium">{header || `Column ${i + 1}`}</td>
                                <td class="field-col">
                                    <select class="form-select form-select-sm" class:is-invalid={usedTwice.includes(mapping[i])} bind:value={mapping[i]} on:change={() => (stale = true)} aria-label="Field for {header}">
                                        <option value="">Ignore</option>
                                        {#each result.fields as f}<option value={f.key}>{f.label}</option>{/each}
                                    </select>
                                </td>
                                <td class="small text-secondary text-truncate sample-col">
                                    {result.sample.map((r) => r[i]).filter(Boolean).slice(0, 3).join(' · ')}
                                </td>
                            </tr>
                        {/each}
                    </tbody>
                </table>
            </div>
            {#if usedTwice.length}
                <div class="card-footer text-danger small">Each field can be picked for one column only.</div>
            {:else if stale}
                <div class="card-footer small">You changed the columns. Check again to see what will change before you import.</div>
            {/if}
        </div>

        <div class="card">
            <div class="card-header flex-wrap gap-2">
                <h2 class="card-title">What Will Change</h2>
                <div class="d-flex flex-wrap gap-1 ms-auto">
                    <StatusBadge status="import_create" label="{summary.create || 0} new" />
                    <StatusBadge status="import_update" label="{summary.update || 0} updated" />
                    <StatusBadge status="import_unchanged" label="{summary.unchanged || 0} unchanged" />
                    <StatusBadge status="import_error" label="{summary.error || 0} with errors" />
                </div>
            </div>
            <div class="card-body border-bottom py-2">
                <div class="nav nav-segmented" role="group" aria-label="Show rows">
                    <button class="nav-link" class:active={show_ === 'changes'} aria-pressed={show_ === 'changes'} type="button" on:click={() => (show_ = 'changes')}>Changes and errors</button>
                    <button class="nav-link" class:active={show_ === 'error'} aria-pressed={show_ === 'error'} type="button" on:click={() => (show_ = 'error')}>Errors</button>
                    <button class="nav-link" class:active={show_ === 'all'} aria-pressed={show_ === 'all'} type="button" on:click={() => (show_ = 'all')}>Every row</button>
                </div>
            </div>
            {#if rows.length}
                <div class="table-responsive rows">
                    <table class="table table-vcenter card-table">
                        <thead><tr><th class="w-1">Row</th><th>What happens</th><th>Item</th><th>Details</th></tr></thead>
                        <tbody>
                            {#each rows as r (r.row)}
                                <tr class="align-top">
                                    <td class="tabular text-secondary">{r.row}</td>
                                    <td><StatusBadge status="import_{r.action}" /></td>
                                    <td>
                                        <div class="fw-medium text-break">{r.name || '-'}</div>
                                        {#if r.tag}<div class="small font-monospace text-secondary">{r.tag}</div>{/if}
                                    </td>
                                    <td class="small text-break">
                                        {#if r.error}<span class="text-danger">{r.error}</span>{:else if r.changes}{r.changes}{/if}
                                        {#if r.new_locations?.length}<div class="text-secondary">New location: {r.new_locations.join(', ')}</div>{/if}
                                    </td>
                                </tr>
                            {/each}
                        </tbody>
                    </table>
                </div>
            {:else}
                <EmptyState title="Nothing to show" subtitle={result.error || 'No rows match. Try showing every row.'} />
            {/if}
            <div class="card-footer">
                <div class="d-flex flex-wrap align-items-center gap-3">
                    {#if summary.error}
                        <label class="form-check mb-0">
                            <input class="form-check-input" type="checkbox" bind:checked={skipErrors} />
                            <span class="form-check-label">Skip the <span class="tabular">{summary.error}</span> {summary.error === 1 ? 'row' : 'rows'} with errors</span>
                        </label>
                    {/if}
                    <button
                        class="btn btn-primary ms-auto"
                        type="button"
                        disabled={applying || checking || stale || !changes || (summary.error > 0 && !skipErrors) || usedTwice.length > 0}
                        on:click={apply}
                    >
                        {applying ? 'Importing…' : `Import ${changes} ${changes === 1 ? 'change' : 'changes'}`}
                    </button>
                </div>
            </div>
        </div>
    {/if}
{/if}

<style>
    .field-col {
        min-width: 12rem;
    }

    .sample-col {
        max-width: 20rem;
    }

    .rows {
        max-height: 36rem;
        overflow-y: auto;
    }
</style>
