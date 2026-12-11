<script>
    // Who's In: sign in to a lab when you arrive, out when you leave, and see
    // who is around. /presence?lab=Main%20Lab is what a lab door's QR code
    // opens: a one-tap sign in or out. Logged-out visitors are asked to log in:
    // who is in, and how many, needs an account. Buddies, emergency contacts
    // and the history are for staff.
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import Modal from '$lib/ui/Modal.svelte';
    import { onDestroy, onMount } from 'svelte';
    import { api, getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import { qrSvg } from '$lib/qr.js';
    import { LAB } from '$lib/palette.js';
    import IconDoorEnter from '@tabler/icons-svelte-runes/icons/door-enter';
    import IconDoorExit from '@tabler/icons-svelte-runes/icons/door-exit';
    import IconMoon from '@tabler/icons-svelte-runes/icons/moon';
    import IconPhone from '@tabler/icons-svelte-runes/icons/phone';
    import IconUsers from '@tabler/icons-svelte-runes/icons/users';
    import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
    import IconPencil from '@tabler/icons-svelte-runes/icons/pencil';
    import IconTrash from '@tabler/icons-svelte-runes/icons/trash';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';
    import IconQrcode from '@tabler/icons-svelte-runes/icons/qrcode';
    import IconPrinter from '@tabler/icons-svelte-runes/icons/printer';
    import IconHistory from '@tabler/icons-svelte-runes/icons/history';

    let user = null;
    let data = { labs: [], lab_names: [], logged_in: false };
    let loading = true;
    let busy = false;
    let timer;

    let doorLab = ''; // from ?lab=, the QR code at a lab door
    let pickLab = '';
    let buddy = '';
    let alone = false;
    let needBuddy = false;

    let tab = 'now'; // now, after-hours, history, qr (staff)
    let history = [];
    let historyLoading = false;
    let filter = { lab: '', at: '', from: '', to: '' };
    let codes = {}; // lab -> svg

    let contactOpen = false;
    let contactEditing = null;
    let contact = { name: '', role: '', phone: '', sort_order: 0 };
    let removing = null;

    $: me = data.me || null;
    $: staff = !!data.staff;
    $: afterHoursNow = !!data.after_hours_now;
    $: labNames = data.lab_names?.length ? data.lab_names : data.labs.map((l) => l.name);
    // The door card only for a lab that exists, so a made-up ?lab= link
    // can't put any text it likes on the page.
    $: doorKnown = !!doorLab && labNames.includes(doorLab);
    $: if (!pickLab && labNames.length) pickLab = doorKnown ? doorLab : labNames[0];

    onMount(async () => {
        const params = new URLSearchParams(location.search);
        doorLab = params.get('lab') || '';
        tab = params.get('tab') || 'now';
        user = getUser();
        user = await refreshUser();
        await load();
        if (tab !== 'now' && staff) openTab(tab);
        timer = setInterval(load, 60 * 1000);
    });
    onDestroy(() => clearInterval(timer));

    async function load() {
        try {
            const response = await api('/api/presence');
            if (!response.ok) throw new Error();
            data = await response.json();
        } catch {
            if (loading) toast.error('Could not load who is in. Please try again.');
        } finally {
            loading = false;
        }
    }

    async function send(method, path, body) {
        if (busy) return null;
        busy = true;
        try {
            const response = await api(path, {
                method,
                headers: { 'Content-Type': 'application/json' },
                body: body ? JSON.stringify(body) : undefined
            });
            if (response.status === 401) {
                location.href = loginUrl();
                return null;
            }
            const result = await response.json().catch(() => ({}));
            if (!response.ok) {
                toast.error(result.error || 'Could not save. Please try again.');
                return { ok: false, ...result };
            }
            toast.success(result.message || 'Saved');
            await load();
            return { ok: true, ...result };
        } catch {
            toast.error('Could not reach the server. Check your connection.');
            return null;
        } finally {
            busy = false;
        }
    }

    async function signIn(lab) {
        const result = await send('POST', '/api/presence/sign-in', { lab, buddy_name: buddy, working_alone: alone });
        if (result?.need_buddy) needBuddy = true;
        if (result?.ok) {
            buddy = '';
            alone = false;
            needBuddy = false;
        }
    }

    const signOut = () => send('POST', '/api/presence/sign-out');

    function since(iso) {
        const d = new Date(iso);
        const today = new Date().toDateString() === d.toDateString();
        return d.toLocaleString(undefined, today ? { hour: '2-digit', minute: '2-digit' } : { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
    }

    function when(iso) {
        return iso ? new Date(iso).toLocaleString(undefined, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }) : '';
    }

    const people = (n) => `${n} ${n === 1 ? 'person' : 'people'}`;

    // --- Staff ---

    function openTab(t) {
        tab = t;
        if (t === 'after-hours' || t === 'history') loadHistory();
        if (t === 'qr') drawCodes();
    }

    function historyQuery() {
        const q = new URLSearchParams();
        if (tab === 'after-hours') {
            q.set('after_hours', '1');
            const from = new Date(Date.now() - 30 * 86400000);
            q.set('from', from.toISOString().slice(0, 10));
            return q;
        }
        if (filter.lab) q.set('lab', filter.lab);
        if (filter.at) q.set('at', filter.at);
        else {
            if (filter.from) q.set('from', filter.from);
            if (filter.to) q.set('to', filter.to);
        }
        return q;
    }

    async function loadHistory() {
        historyLoading = true;
        try {
            const response = await api(`/api/presence/history?${historyQuery()}`);
            const result = await response.json().catch(() => []);
            if (!response.ok) throw new Error(result.error);
            history = result;
        } catch (e) {
            toast.error(e.message || 'Could not load the history. Please try again.');
        } finally {
            historyLoading = false;
        }
    }

    async function exportCsv() {
        try {
            const response = await api(`/api/presence/history.csv?${historyQuery()}`);
            if (!response.ok) throw new Error();
            const url = URL.createObjectURL(await response.blob());
            const a = document.createElement('a');
            a.href = url;
            a.download = 'who-was-in.csv';
            a.click();
            setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch {
            toast.error('Could not export. Please try again.');
        }
    }

    function doorUrl(lab) {
        return `${location.origin}/presence?lab=${encodeURIComponent(lab)}`;
    }

    async function drawCodes() {
        for (const lab of labNames) {
            if (!codes[lab]) codes[lab] = await qrSvg(doorUrl(lab), { margin: 2 });
        }
        codes = codes;
    }

    // A sheet for the door: the code, the lab's name and what to do. The name
    // is set as text, never as markup.
    function printCode(lab) {
        const w = window.open('', '_blank', 'width=600,height=800');
        if (!w) {
            toast.error('Allow pop-ups for this site to print the code.');
            return;
        }
        const doc = w.document;
        doc.title = `${lab} sign-in code`;
        const style = doc.createElement('style');
        style.textContent = 'body{font-family:system-ui,sans-serif;text-align:center;padding:2rem}svg{width:80%;max-width:420px;height:auto}h1{font-size:2.5rem;margin:.5rem 0}p{font-size:1.25rem}';
        doc.head.appendChild(style);
        const h1 = doc.createElement('h1');
        h1.textContent = lab;
        const p = doc.createElement('p');
        p.textContent = "Scan to sign in or out of the lab (Who's In).";
        const box = doc.createElement('div');
        box.innerHTML = codes[lab]; // an SVG drawn by the qrcode library from a URL
        doc.body.append(h1, box, p);
        setTimeout(() => w.print(), 300);
    }

    function newContact() {
        contactEditing = null;
        contact = { name: '', role: '', phone: '', sort_order: (data.emergency_contacts?.length || 0) + 1 };
        contactOpen = true;
    }

    function editContact(c) {
        contactEditing = c;
        contact = { name: c.name, role: c.role, phone: c.phone, sort_order: c.sort_order };
        contactOpen = true;
    }

    async function saveContact() {
        const result = contactEditing
            ? await send('PUT', `/api/presence/contacts/${contactEditing.id}`, contact)
            : await send('POST', '/api/presence/contacts', contact);
        if (result?.ok) contactOpen = false;
    }

    async function removeContact() {
        const result = await send('DELETE', `/api/presence/contacts/${removing.id}`);
        if (result?.ok) removing = null;
    }

    const telHref = (phone) => 'tel:' + String(phone).replace(/[^0-9+]/g, '');
</script>

<svelte:head><title>Who's In · RRC</title></svelte:head>

<PageHeader page="presence" subtitle="Sign in when you arrive and out when you leave, so everyone knows who is around." />

{#if loading}
    <div class="empty"><p class="empty-title">Loading…</p></div>
{:else}
    {#if doorKnown}
        <!-- The lab door's QR code lands here -->
        <div class="card mb-3 border-primary">
            <div class="card-body text-center py-4">
                <div class="text-secondary mb-1">You scanned the code at</div>
                <h2 class="h1 mb-3">{doorLab}</h2>
                {#if !data.logged_in}
                    <a class="btn btn-primary btn-lg" href={loginUrl()}>Log in to sign in</a>
                {:else if !data.can_sign}
                    <p class="text-secondary mb-0">Your account can't sign in to the labs. Ask a staff member.</p>
                {:else if me && me.lab === doorLab}
                    <p class="mb-3">You're signed in here since <span class="tabular">{since(me.signed_in_at)}</span>.</p>
                    <button class="btn btn-danger btn-lg" type="button" on:click={signOut} disabled={busy}><IconDoorExit size={20} class="icon" />Sign out</button>
                {:else}
                    {#if me}<p class="text-secondary">You're signed in to {me.lab}. Signing in here signs you out there.</p>{/if}
                    {#if afterHoursNow || needBuddy}
                        <div class="text-start mx-auto mb-3 door-form">
                            <div class="alert alert-warning py-2"><IconMoon size={18} class="icon me-1" />It's after hours. Who is with you?</div>
                            <label class="form-label" for="door-buddy">Name of the person with you</label>
                            <input id="door-buddy" class="form-control mb-2" bind:value={buddy} maxlength="100" disabled={alone} />
                            <label class="form-check">
                                <input class="form-check-input" type="checkbox" bind:checked={alone} />
                                <span class="form-check-label">I'm working alone</span>
                            </label>
                        </div>
                    {/if}
                    <button class="btn btn-success btn-lg" type="button" on:click={() => signIn(doorLab)} disabled={busy}>
                        <IconDoorEnter size={20} class="icon" />Sign in to {doorLab}
                    </button>
                {/if}
            </div>
        </div>
    {/if}

    {#if staff}
        <ul class="nav nav-tabs mb-3" role="tablist">
            {#each [['now', "Who's In Now"], ['after-hours', 'After Hours'], ['history', 'History'], ['qr', 'Door QR Codes']] as [key, label]}
                <li class="nav-item" role="presentation">
                    <button class="nav-link" class:active={tab === key} type="button" role="tab" aria-selected={tab === key} on:click={() => openTab(key)}>{label}</button>
                </li>
            {/each}
        </ul>
    {/if}

    {#if tab === 'now'}
        <div class="row row-cards">
            {#if data.logged_in && data.can_sign && !doorKnown}
                <div class="col-12">
                    <div class="card">
                        <div class="card-body">
                            {#if me}
                                <div class="row g-3 align-items-center">
                                    <div class="col">
                                        <h2 class="card-title mb-1">You're in {me.lab}</h2>
                                        <div class="text-secondary">Since <span class="tabular">{since(me.signed_in_at)}</span>. Sign out when you leave.</div>
                                    </div>
                                    <div class="col-12 col-sm-auto">
                                        <button class="btn btn-danger w-100" type="button" on:click={signOut} disabled={busy}><IconDoorExit size={18} class="icon" />Sign out</button>
                                    </div>
                                </div>
                            {:else}
                                <form class="row g-2 align-items-end" on:submit|preventDefault={() => signIn(pickLab)}>
                                    <div class="col-12 col-sm">
                                        <label class="form-label" for="pick-lab">Sign in to</label>
                                        <select id="pick-lab" class="form-select" bind:value={pickLab}>
                                            {#each labNames as lab}<option value={lab}>{lab}</option>{/each}
                                        </select>
                                    </div>
                                    {#if afterHoursNow || needBuddy}
                                        <div class="col-12 col-sm">
                                            <label class="form-label" for="buddy">Who is with you</label>
                                            <input id="buddy" class="form-control" bind:value={buddy} maxlength="100" disabled={alone} placeholder="Their name" />
                                        </div>
                                        <div class="col-12 col-sm-auto">
                                            <label class="form-check mb-2">
                                                <input class="form-check-input" type="checkbox" bind:checked={alone} />
                                                <span class="form-check-label">I'm working alone</span>
                                            </label>
                                        </div>
                                    {/if}
                                    <div class="col-12 col-sm-auto">
                                        <button class="btn btn-success w-100" type="submit" disabled={busy}><IconDoorEnter size={18} class="icon" />Sign in</button>
                                    </div>
                                    {#if afterHoursNow || needBuddy}
                                        <div class="col-12 form-hint">It's after hours ({data.after_hours}). Name who is with you, or say you are working alone.</div>
                                    {/if}
                                </form>
                            {/if}
                        </div>
                    </div>
                </div>
            {/if}

            {#if !data.logged_in && !doorKnown}
                <div class="col-12">
                    <EmptyState card icon={IconUsers} title="Log in to see who's in" subtitle="Who is in each lab, and how many, is shown to people with an account.">
                        <a slot="action" class="btn btn-primary" href={loginUrl()}>Log in</a>
                    </EmptyState>
                </div>
            {/if}

            {#each data.labs as lab (lab.name)}
                <div class="col-12 col-md-6 col-xl-3">
                    <div class="card h-100">
                        <div class="card-header">
                            <h3 class="card-title d-flex align-items-center gap-2">
                                <span class="badge badge-dot" style="background: {LAB[lab.name] || 'var(--tblr-secondary)'}"></span>{lab.name}
                            </h3>
                            <div class="card-actions"><span class="badge bg-secondary-lt tabular">{people(lab.count)}</span></div>
                        </div>
                        {#if data.logged_in}
                            {#if lab.people?.length}
                                <div class="list-group list-group-flush">
                                    {#each lab.people as p (p.session_id)}
                                        <div class="list-group-item">
                                            <div class="d-flex align-items-center gap-2">
                                                <div class="flex-fill min-w-0">
                                                    <div class="text-truncate">{p.name}</div>
                                                    <div class="small text-secondary">Since <span class="tabular">{since(p.since)}</span></div>
                                                </div>
                                                {#if p.after_hours}<span class="badge bg-warning-lt" title="Signed in after hours"><IconMoon size={14} class="icon" /></span>{/if}
                                                {#if staff}
                                                    <button class="btn btn-sm btn-ghost-danger" type="button" title="Sign {p.name} out" aria-label="Sign {p.name} out"
                                                        on:click={() => send('POST', `/api/presence/sessions/${p.session_id}/sign-out`)} disabled={busy}>
                                                        <IconDoorExit size={16} class="icon" />
                                                    </button>
                                                {/if}
                                            </div>
                                            {#if staff && (p.after_hours || p.emergency_contact)}
                                                <div class="small text-secondary mt-1">
                                                    {#if p.after_hours}{p.working_alone ? 'Working alone' : `With ${p.buddy_name}`}.{/if}
                                                    {#if p.emergency_contact}
                                                        Emergency: {p.emergency_contact.name}{p.emergency_contact.relation ? ` (${p.emergency_contact.relation})` : ''},
                                                        <a href={telHref(p.emergency_contact.phone)}>{p.emergency_contact.phone}</a>
                                                    {/if}
                                                </div>
                                            {/if}
                                        </div>
                                    {/each}
                                </div>
                            {:else}
                                <EmptyState icon={IconUsers} title="Nobody signed in" />
                            {/if}
                        {/if}
                    </div>
                </div>
            {/each}

            {#if data.logged_in}
                <div class="col-12">
                    <div class="card">
                        <div class="card-header">
                            <h3 class="card-title d-flex align-items-center gap-2"><IconPhone size={18} class="icon text-danger" />Emergency Contacts</h3>
                            {#if staff}
                                <div class="card-actions">
                                    <button class="btn btn-sm" type="button" on:click={newContact}><IconPlus size={16} class="icon" />Add contact</button>
                                </div>
                            {/if}
                        </div>
                        {#if data.emergency_contacts?.length}
                            <div class="table-responsive">
                                <table class="table table-vcenter card-table">
                                    <thead>
                                        <tr><th>Name</th><th>Role</th><th>Phone</th>{#if staff}<th class="w-1"></th>{/if}</tr>
                                    </thead>
                                    <tbody>
                                        {#each data.emergency_contacts as c (c.id)}
                                            <tr>
                                                <td>{c.name}</td>
                                                <td class="text-secondary">{c.role}</td>
                                                <td><a class="tabular" href={telHref(c.phone)}>{c.phone}</a></td>
                                                {#if staff}
                                                    <td class="text-nowrap">
                                                        <button class="btn btn-sm btn-ghost-secondary" type="button" aria-label="Edit {c.name}" on:click={() => editContact(c)}><IconPencil size={16} class="icon" /></button>
                                                        <button class="btn btn-sm btn-ghost-danger" type="button" aria-label="Remove {c.name}" on:click={() => (removing = c)}><IconTrash size={16} class="icon" /></button>
                                                    </td>
                                                {/if}
                                            </tr>
                                        {/each}
                                    </tbody>
                                </table>
                            </div>
                        {:else}
                            <EmptyState icon={IconPhone} title="No emergency contacts yet" subtitle={staff ? 'Add the people to call in an emergency.' : 'Staff will add the people to call in an emergency.'} />
                        {/if}
                        <div class="card-footer text-secondary small">
                            Add your own emergency contact on <a href="/account">Your Account</a>. Only staff see it.
                        </div>
                    </div>
                </div>
            {/if}
        </div>
    {:else if tab === 'after-hours' || tab === 'history'}
        <div class="card">
            {#if tab === 'history'}
                <div class="card-body border-bottom">
                    <form class="row g-2 align-items-end" on:submit|preventDefault={loadHistory}>
                        <div class="col-12 col-sm-6 col-lg">
                            <label class="form-label" for="h-lab">Lab</label>
                            <select id="h-lab" class="form-select" bind:value={filter.lab}>
                                <option value="">All labs</option>
                                {#each labNames as lab}<option value={lab}>{lab}</option>{/each}
                            </select>
                        </div>
                        <div class="col-12 col-sm-6 col-lg">
                            <label class="form-label" for="h-at">Who was in at</label>
                            <input id="h-at" class="form-control" type="datetime-local" bind:value={filter.at} />
                        </div>
                        <div class="col-6 col-lg">
                            <label class="form-label" for="h-from">Or from</label>
                            <input id="h-from" class="form-control" type="date" bind:value={filter.from} disabled={!!filter.at} />
                        </div>
                        <div class="col-6 col-lg">
                            <label class="form-label" for="h-to">To</label>
                            <input id="h-to" class="form-control" type="date" bind:value={filter.to} disabled={!!filter.at} />
                        </div>
                        <div class="col-12 col-lg-auto btn-list">
                            <button class="btn btn-primary" type="submit"><IconHistory size={18} class="icon" />Show</button>
                            <button class="btn" type="button" on:click={exportCsv}><IconDownload size={18} class="icon" />Export CSV</button>
                        </div>
                    </form>
                    <div class="form-hint mt-2">Without dates it shows the last 7 days.</div>
                </div>
            {:else}
                <div class="card-header">
                    <h3 class="card-title">Signed In After Hours, Last 30 Days</h3>
                    <div class="card-actions">
                        <button class="btn btn-sm" type="button" on:click={exportCsv}><IconDownload size={16} class="icon" />Export CSV</button>
                    </div>
                </div>
            {/if}
            {#if historyLoading}
                <div class="empty"><p class="empty-title">Loading…</p></div>
            {:else if !history.length}
                <EmptyState icon={IconHistory} title="Nobody in this period" subtitle="Try another lab or time." />
            {:else}
                <div class="table-responsive">
                    <table class="table table-vcenter card-table">
                        <thead>
                            <tr><th>Name</th><th>Lab</th><th>Signed in</th><th>Signed out</th><th>After hours</th></tr>
                        </thead>
                        <tbody>
                            {#each history as s (s.id)}
                                <tr>
                                    <td>{s.user_name}</td>
                                    <td>{s.lab}</td>
                                    <td class="tabular text-nowrap">{when(s.signed_in_at)}</td>
                                    <td class="tabular text-nowrap">
                                        {#if s.signed_out_at}
                                            {when(s.signed_out_at)}
                                            {#if s.auto}<span class="badge bg-secondary-lt ms-1">Automatic</span>{:else if s.signed_out_by}<span class="text-secondary small ms-1">by {s.signed_out_by}</span>{/if}
                                        {:else}
                                            <span class="badge bg-green-lt">Still in</span>
                                        {/if}
                                    </td>
                                    <td>
                                        {#if s.after_hours}{s.working_alone ? 'Alone' : `With ${s.buddy_name}`}{/if}
                                    </td>
                                </tr>
                            {/each}
                        </tbody>
                    </table>
                </div>
            {/if}
        </div>
    {:else if tab === 'qr'}
        <p class="text-secondary">Print a code for each lab door. Scanning it opens this page with a one-tap sign in or out.</p>
        <div class="row row-cards">
            {#each labNames as lab}
                <div class="col-12 col-sm-6 col-lg-3">
                    <div class="card">
                        <div class="card-body text-center">
                            <h3 class="card-title mb-2">{lab}</h3>
                            {#if codes[lab]}
                                <div class="qr mx-auto mb-3">{@html codes[lab]}</div>
                            {:else}
                                <div class="qr mx-auto mb-3 text-secondary d-flex align-items-center justify-content-center"><IconQrcode size={48} class="icon" /></div>
                            {/if}
                            <button class="btn w-100" type="button" on:click={() => printCode(lab)} disabled={!codes[lab]}><IconPrinter size={18} class="icon" />Print code</button>
                        </div>
                    </div>
                </div>
            {/each}
        </div>
    {/if}
{/if}

<Modal bind:open={contactOpen} title={contactEditing ? 'Edit Emergency Contact' : 'Add an Emergency Contact'}>
    <form id="contact-form" on:submit|preventDefault={saveContact}>
        <div class="mb-3">
            <label class="form-label required" for="c-name">Name</label>
            <!-- svelte-ignore a11y_autofocus -->
            <input id="c-name" class="form-control" bind:value={contact.name} maxlength="100" required autofocus />
        </div>
        <div class="mb-3">
            <label class="form-label" for="c-role">Role</label>
            <input id="c-role" class="form-control" bind:value={contact.role} maxlength="100" placeholder="Lab manager, campus security" />
        </div>
        <div class="row g-2">
            <div class="col-8">
                <label class="form-label required" for="c-phone">Phone</label>
                <input id="c-phone" class="form-control" type="tel" bind:value={contact.phone} maxlength="30" required />
            </div>
            <div class="col-4">
                <label class="form-label" for="c-order">Order</label>
                <input id="c-order" class="form-control" type="number" bind:value={contact.sort_order} min="0" max="999" />
            </div>
        </div>
    </form>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-primary" type="submit" form="contact-form" disabled={busy}>Save</button>
    </svelte:fragment>
</Modal>

<Modal open={!!removing} title="Remove Contact" tone="danger" role="alertdialog" size="sm" on:close={() => (removing = null)}>
    <p>Remove {removing?.name} from the emergency contacts?</p>
    <svelte:fragment slot="footer" let:close>
        <button class="btn me-auto" type="button" on:click={close}>Cancel</button>
        <button class="btn btn-danger" type="button" on:click={removeContact} disabled={busy}>Remove contact</button>
    </svelte:fragment>
</Modal>

<style>
    .qr {
        width: 100%;
        max-width: 220px;
        aspect-ratio: 1;
        /* A code needs a white quiet zone to scan, in either theme */
        background: white;
        border-radius: var(--tblr-border-radius);
    }

    .qr :global(svg) {
        width: 100%;
        height: auto;
        display: block;
    }

    .door-form {
        max-width: 24rem;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
