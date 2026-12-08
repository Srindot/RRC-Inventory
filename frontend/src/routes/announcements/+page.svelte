<script>
    // Announcements: what is running now, what is coming (for those who post
    // them) and what has ended. Staff with post_announcements post, edit and
    // end them; while one runs it is the banner at the top of every page.
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import { onMount, tick } from 'svelte';
    import { api, can, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import IconSpeakerphone from '@tabler/icons-svelte-runes/icons/speakerphone';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconPin from '@tabler/icons-svelte-runes/icons/pin';
    import IconPencil from '@tabler/icons-svelte-runes/icons/pencil';
    import IconPlayerStop from '@tabler/icons-svelte-runes/icons/player-stop';

    let user = null;
    let all = [];
    let dismissed = [];
    let labs = [];
    let loading = true;
    let busy = false;
    let highlight = 0;

    let editorOpen = false;
    let editing = null; // the announcement being edited, or null for a new one
    let form = blank();
    let ending = null;

    const SEVERITY = {
        info: ['bg-info-lt', 'Info'],
        warning: ['bg-warning-lt', 'Warning'],
        urgent: ['bg-danger-lt', 'Urgent']
    };

    $: poster = can(user, 'post_announcements');
    $: now = Date.now();
    $: running = all.filter((a) => started(a, now) && !ended(a, now));
    $: upcoming = all.filter((a) => !started(a, now));
    $: past = all.filter((a) => ended(a, now));

    function blank() {
        return { title: '', body: '', severity: 'info', lab: '', starts_at: '', ends_at: '', pinned: false };
    }

    const started = (a, t) => new Date(a.starts_at).getTime() <= t;
    const ended = (a, t) => a.ends_at && new Date(a.ends_at).getTime() <= t;

    function when(iso) {
        return new Date(iso).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
    }

    // ISO time -> the value a datetime-local field wants, in local time
    function localInput(iso) {
        if (!iso) return '';
        const d = new Date(iso);
        const pad = (n) => String(n).padStart(2, '0');
        return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }

    onMount(async () => {
        user = getUser();
        user = await refreshUser();
        if (!user) {
            location.href = loginUrl();
            return;
        }
        highlight = Number(new URLSearchParams(location.search).get('id')) || 0;
        await load();
        if (highlight) {
            await tick();
            document.getElementById(`announcement-${highlight}`)?.scrollIntoView({ block: 'center' });
        }
    });

    async function load() {
        try {
            const response = await api('/api/announcements');
            if (!response.ok) throw new Error();
            const data = await response.json();
            all = data.announcements || [];
            dismissed = data.dismissed || [];
            labs = data.labs || [];
            now = Date.now();
        } catch {
            toast.error('Could not load announcements. Please try again.');
        } finally {
            loading = false;
        }
    }

    function openNew() {
        editing = null;
        form = blank();
        editorOpen = true;
    }

    function openEdit(a) {
        editing = a;
        form = {
            title: a.title,
            body: a.body,
            severity: a.severity,
            lab: a.lab,
            starts_at: localInput(a.starts_at),
            ends_at: localInput(a.ends_at),
            pinned: a.pinned
        };
        editorOpen = true;
    }

    async function send(method, path, body) {
        if (busy) return false;
        busy = true;
        try {
            const response = await api(path, {
                method,
                headers: { 'Content-Type': 'application/json' },
                body: body ? JSON.stringify(body) : undefined
            });
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                return false;
            }
            toast.success(result.message || 'Saved');
            await load();
            return true;
        } catch {
            toast.error('Could not reach the server. Check your connection.');
            return false;
        } finally {
            busy = false;
        }
    }

    async function save() {
        const body = {
            title: form.title,
            body: form.body,
            severity: form.severity,
            lab: form.lab,
            pinned: form.pinned,
            starts_at: form.starts_at ? new Date(form.starts_at).toISOString() : null,
            ends_at: form.ends_at ? new Date(form.ends_at).toISOString() : null
        };
        const ok = editing ? await send('PUT', `/api/announcements/${editing.id}`, body) : await send('POST', '/api/announcements', body);
        if (ok) editorOpen = false;
    }

    async function confirmEnd() {
        if (await send('POST', `/api/announcements/${ending.id}/end`)) ending = null;
    }
</script>

<svelte:head><title>Announcements · RRC</title></svelte:head>

<PageHeader page="announcements" subtitle="News and notices for the lab. A running announcement shows at the top of every page.">
    <svelte:fragment slot="actions">
        {#if poster}
            <button class="btn btn-primary w-100" type="button" on:click={openNew}><IconPlus size={18} class="icon" />Post an announcement</button>
        {/if}
    </svelte:fragment>
</PageHeader>

{#if loading}
    <div class="empty"><p class="empty-title">Loading announcements…</p></div>
{:else}
    {#each [['Now', running], ['Coming Up', upcoming], ['Earlier', past]] as [heading, list]}
        {#if list.length || heading === 'Now'}
            <h2 class="h3 mt-2 mb-3">{heading}</h2>
            {#if !list.length}
                <EmptyState card icon={IconSpeakerphone} title="No announcements running" subtitle="When staff post one it shows here and at the top of every page." />
            {/if}
            <div class="row row-cards mb-4">
                {#each list as a (a.id)}
                    <div class="col-12">
                        <article id="announcement-{a.id}" class="card" class:border-primary={a.id === highlight}>
                            <div class="card-body">
                                <div class="d-flex flex-wrap align-items-center gap-2 mb-2">
                                    <span class="badge {SEVERITY[a.severity]?.[0] || 'bg-info-lt'}">{SEVERITY[a.severity]?.[1] || 'Info'}</span>
                                    {#if a.pinned}<span class="badge bg-secondary-lt"><IconPin size={14} class="icon me-1" />Pinned</span>{/if}
                                    {#if a.lab}<span class="badge bg-secondary-lt">{a.lab}</span>{/if}
                                    {#if heading === 'Now' && dismissed.includes(a.id)}<span class="text-secondary small">You closed this banner</span>{/if}
                                </div>
                                <h3 class="card-title mb-2">{a.title}</h3>
                                {#if a.body}<div class="announcement-body mb-3">{a.body}</div>{/if}
                                <div class="text-secondary small">
                                    Posted by {a.author_name}.
                                    <span class="tabular">{started(a, now) ? 'Started' : 'Starts'} {when(a.starts_at)}</span>{#if a.ends_at}<span class="tabular">, {ended(a, now) ? 'ended' : 'ends'} {when(a.ends_at)}</span>{/if}.
                                </div>
                            </div>
                            {#if poster && !ended(a, now)}
                                <div class="card-footer">
                                    <div class="btn-list">
                                        <button class="btn btn-sm" type="button" on:click={() => openEdit(a)}><IconPencil size={16} class="icon" />Edit</button>
                                        <button class="btn btn-sm btn-outline-danger" type="button" on:click={() => (ending = a)}>
                                            <IconPlayerStop size={16} class="icon" />End announcement
                                        </button>
                                    </div>
                                </div>
                            {/if}
                        </article>
                    </div>
                {/each}
            </div>
        {/if}
    {/each}
{/if}

<Modal bind:open={editorOpen} title={editing ? 'Edit Announcement' : 'Post an Announcement'} size="lg">
    <form id="announcement-form" on:submit|preventDefault={save}>
        <div class="mb-3">
            <label class="form-label required" for="an-title">Title</label>
            <!-- svelte-ignore a11y_autofocus -->
            <input id="an-title" class="form-control" bind:value={form.title} maxlength="150" required autofocus />
        </div>
        <div class="mb-3">
            <label class="form-label" for="an-body">Text</label>
            <textarea id="an-body" class="form-control" rows="5" bind:value={form.body} maxlength="5000"></textarea>
            <div class="form-hint">Plain text. Line breaks are kept.</div>
        </div>
        <div class="row g-3 mb-3">
            <div class="col-12 col-sm-6">
                <label class="form-label" for="an-severity">How important</label>
                <select id="an-severity" class="form-select" bind:value={form.severity}>
                    <option value="info">Info</option>
                    <option value="warning">Warning</option>
                    <option value="urgent">Urgent (can't be closed until it ends)</option>
                </select>
            </div>
            <div class="col-12 col-sm-6">
                <label class="form-label" for="an-lab">Lab</label>
                <select id="an-lab" class="form-select" bind:value={form.lab}>
                    <option value="">Everyone</option>
                    {#each labs as lab}<option value={lab}>{lab}</option>{/each}
                </select>
            </div>
            <div class="col-12 col-sm-6">
                <label class="form-label" for="an-start">Starts</label>
                <input id="an-start" class="form-control" type="datetime-local" bind:value={form.starts_at} />
                <div class="form-hint">Leave empty to start now.</div>
            </div>
            <div class="col-12 col-sm-6">
                <label class="form-label" for="an-end">Ends</label>
                <input id="an-end" class="form-control" type="datetime-local" bind:value={form.ends_at} />
                <div class="form-hint">Leave empty to run until you end it.</div>
            </div>
        </div>
        <label class="form-check">
            <input class="form-check-input" type="checkbox" bind:checked={form.pinned} />
            <span class="form-check-label">Pin it to the top of the list</span>
        </label>
        {#if !editing}
            <div class="form-hint">Everyone gets a notification when it starts, and an email if the site sends email.</div>
        {/if}
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="announcement-form" disabled={busy}>{editing ? 'Save' : 'Post announcement'}</button>
    </svelte:fragment>
</Modal>

<Modal open={!!ending} title="End Announcement" tone="danger" role="alertdialog" size="sm" on:close={() => (ending = null)}>
    <p>End "{ending?.title}" now? Its banner goes away for everyone.</p>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-danger" type="button" on:click={confirmEnd} disabled={busy}>End announcement</button>
    </svelte:fragment>
</Modal>

<style>
    .announcement-body {
        white-space: pre-line;
        overflow-wrap: anywhere;
    }
</style>
