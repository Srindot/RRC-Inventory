<script>
    // Scan a Tag: point the camera at an item's QR label (or type its asset
    // tag) to see what it is and borrow, return or open it. Labels encode
    // /scan?tag=RRC-0142, so a phone's own camera app lands here with the
    // item already open. The camera needs HTTPS; typing always works.
    import { onMount } from 'svelte';
    import { goto } from '$app/navigation';
    import { page } from '$app/stores';
    import { getUser, loginUrl, refreshUser } from '$lib/auth.js';
    import { cleanTag, normaliseTag, tagFromScan } from '$lib/qr.js';
    import { toast } from '$lib/toast.js';
    import QrScanner from '$lib/QrScanner.svelte';
    import PageHeader from '$lib/ui/PageHeader.svelte';
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import { CATALOGUE_API, call, itemHref, outCount, photoUrl } from '$lib/items/catalogue.js';
    import IconBorrow from '@tabler/icons-svelte-runes/icons/package-export';
    import IconReturn from '@tabler/icons-svelte-runes/icons/package-import';
    import IconEye from '@tabler/icons-svelte-runes/icons/eye';
    import IconScan from '@tabler/icons-svelte-runes/icons/scan';
    import IconPin from '@tabler/icons-svelte-runes/icons/map-pin';
    import IconAlert from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconBan from '@tabler/icons-svelte-runes/icons/ban';
    import IconQuestion from '@tabler/icons-svelte-runes/icons/help-circle';
    import IconPhoto from '@tabler/icons-svelte-runes/icons/photo';

    let user = null;
    let scanning = false;
    let typed = '';
    let tag = '';
    let detail = null;
    let missing = '';
    let looking = false;
    let started = false;

    $: urlTag = $page.url.searchParams.get('tag') || '';
    $: if (started && urlTag !== tag) open(urlTag);
    $: item = detail?.item;
    $: mine = item && user ? item.out.filter((l) => l.user_id === user.id && l.status === 'active') : [];

    onMount(async () => {
        user = getUser();
        started = true;
        if (!urlTag) scanning = true;
        user = await refreshUser();
        if (detail) open(tag, true);
    });

    async function open(raw, force = false) {
        const t = cleanTag(raw) || String(raw || '').trim().toUpperCase();
        if (t === tag && !force) return;
        tag = t;
        detail = null;
        missing = '';
        if (!t) return;
        scanning = false;
        looking = true;
        // By tag only (never an item ID), with ?tag= so tags holding a "/"
        // work. Just a number: an older label's number first, then RRC-<n>.
        const byTag = (x) => call(`${CATALOGUE_API}/items/tag?tag=${encodeURIComponent(x)}`);
        let { ok, status, data } = await byTag(t);
        if (!ok && status === 404 && /^\d+$/.test(t)) ({ ok, status, data } = await byTag(normaliseTag(`RRC-${t}`)));
        looking = false;
        if (t !== tag) return; // another scan came in meanwhile
        if (ok) detail = data;
        else if (status === 404) missing = t;
        else toast.error(data.error);
    }

    function show(t) {
        goto(`/scan?tag=${encodeURIComponent(t)}`, { replaceState: true, keepFocus: true, noScroll: true });
    }

    function onScan(text) {
        const t = tagFromScan(text);
        if (!t) {
            toast.error("That code isn't an asset tag label. Try another, or type the tag.");
            scanning = true;
            return;
        }
        if (navigator.vibrate) navigator.vibrate(60);
        show(t);
    }

    function submitTyped() {
        const raw = typed.trim();
        // Just the number from the label works too: 142 opens RRC-0142
        const t = cleanTag(raw) || raw.toUpperCase();
        if (!t) return;
        typed = '';
        show(t);
    }

    function again() {
        detail = null;
        missing = '';
        tag = '';
        goto('/scan', { replaceState: true, keepFocus: true, noScroll: true });
        scanning = true;
    }

    async function returnLoan(loan) {
        if (!user) {
            location.href = loginUrl();
            return;
        }
        const { ok, data } = await call(`/api/return/${loan.ID}`, { json: {} });
        if (!ok) return toast.error(data.error);
        toast.success(data.message || 'Returned');
        open(tag, true);
    }

    const availability = (it) => {
        if (it.kind === 'consumable') return `${it.stock_level} ${it.unit || 'in stock'}`;
        const out = outCount(it);
        if (it.total_quantity) return `${it.free ?? Math.max(it.total_quantity - out, 0)} of ${it.total_quantity} free`;
        return out ? `${out} out` : 'In the lab';
    };
</script>

<svelte:head><title>Scan a Tag · RRC</title></svelte:head>

<PageHeader page="scan" subtitle="Point the camera at an item's label, or type its asset tag." />

<div class="row row-cards">
    <div class="col-12 col-lg-6">
        <div class="card">
            <div class="card-body">
                {#if scanning}
                    <QrScanner bind:active={scanning} on:scan={(e) => onScan(e.detail.text)} label="Camera view for scanning an asset tag" />
                {:else}
                    <button class="btn btn-outline-primary w-100" type="button" on:click={again}>
                        <IconScan size={18} class="icon" /> Scan a label
                    </button>
                {/if}
                <form class="mt-3" on:submit|preventDefault={submitTyped}>
                    <label class="form-label" for="typed-tag">Asset tag</label>
                    <div class="input-group">
                        <input
                            id="typed-tag"
                            class="form-control font-monospace"
                            bind:value={typed}
                            placeholder="RRC-0142"
                            autocapitalize="characters"
                            autocomplete="off"
                            spellcheck="false"
                        />
                        <button class="btn btn-primary" type="submit">Open</button>
                    </div>
                    <div class="form-hint">The number on the label is enough: 142 opens RRC-0142.</div>
                </form>
            </div>
        </div>
    </div>

    <div class="col-12 col-lg-6">
        {#if looking}
            <div class="card"><div class="card-body text-secondary">Looking up {tag}…</div></div>
        {:else if item}
            <div class="card">
                <div class="card-body">
                    <div class="d-flex gap-3">
                        {#if item.photo_filename}
                            <img class="thumb rounded flex-shrink-0" src={photoUrl(item)} alt="" />
                        {:else}
                            <span class="avatar avatar-lg flex-shrink-0"><IconPhoto size={24} class="icon" /></span>
                        {/if}
                        <div class="min-w-0">
                            <div class="text-secondary small font-monospace">{item.asset_tag}</div>
                            <h2 class="h2 mb-1 text-break">{item.name}</h2>
                            <div class="d-flex flex-wrap gap-2 align-items-center">
                                <StatusBadge status={item.status} />
                                <span class="badge bg-secondary-lt">{availability(item)}</span>
                            </div>
                            <div class="small text-secondary mt-2 d-flex align-items-center gap-1">
                                <IconPin size={14} class="icon" />{item.location_path || item.home_lab || 'Location not set'}
                            </div>
                        </div>
                    </div>

                    {#if detail.borrow.blocked}
                        <div class="alert alert-danger mt-3 mb-0" role="note">
                            <div class="d-flex gap-2"><IconBan size={20} class="icon alert-icon flex-shrink-0" /><div>{detail.borrow.blocked}</div></div>
                        </div>
                    {:else if detail.borrow.warning}
                        <div class="alert alert-warning mt-3 mb-0" role="note">
                            <div class="d-flex gap-2"><IconAlert size={20} class="icon alert-icon flex-shrink-0" /><div>{detail.borrow.warning}</div></div>
                        </div>
                    {/if}

                    {#if item.out.some((l) => l.status === 'active')}
                        <div class="small text-secondary mt-3">
                            Out with {item.out.filter((l) => l.status === 'active').map((l) => l.borrower_name || 'someone').join(', ')}
                        </div>
                    {/if}
                </div>
                <div class="card-footer">
                    <div class="btn-list">
                        {#each mine as loan (loan.ID)}
                            <button class="btn btn-primary flex-fill" type="button" on:click={() => returnLoan(loan)}>
                                <IconReturn size={18} class="icon" /> Return{loan.quantity_borrowed > 1 ? ` ${loan.quantity_borrowed}` : ''}
                            </button>
                        {/each}
                        {#if !mine.length && !detail.borrow.blocked && item.kind !== 'consumable'}
                            <a class="btn btn-primary flex-fill" href="/?view=borrow&item={item.ID}"><IconBorrow size={18} class="icon" /> Borrow</a>
                        {/if}
                        {#if !user && item.out.some((l) => l.status === 'active' && !l.user_id)}
                            <a class="btn flex-fill" href="/?view=return"><IconReturn size={18} class="icon" /> Return</a>
                        {/if}
                        <a class="btn flex-fill" href={itemHref(item)}><IconEye size={18} class="icon" /> View item</a>
                        <button class="btn flex-fill" type="button" on:click={again}><IconScan size={18} class="icon" /> Scan another</button>
                    </div>
                </div>
            </div>
        {:else if missing}
            <EmptyState card icon={IconQuestion} title="No item has the tag {missing}" subtitle="Check the label, or search the catalogue by name.">
                <svelte:fragment slot="action">
                    <button class="btn btn-primary" type="button" on:click={again}>Scan again</button>
                    <a class="btn" href="/items?q={encodeURIComponent(missing)}">Search the catalogue</a>
                </svelte:fragment>
            </EmptyState>
        {:else}
            <EmptyState card icon={IconScan} title="Nothing scanned yet" subtitle="Scan a label or type a tag to see the item here." />
        {/if}
    </div>
</div>

<style>
    .thumb {
        width: 4.5rem;
        height: 4.5rem;
        object-fit: cover;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
