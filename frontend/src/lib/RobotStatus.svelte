<script>
    // Walk-in use of a Mech Lab robot, on robots with "Walk-in use and queue"
    // switched on: whether it is free, who is using it until when, who goes
    // next, and Start session / Stop session. The rules live on the server
    // (backend/robot_queue_rules.go); this panel shows the robot's status,
    // asks for it every 30 s while the page is visible, and sends what people
    // tap.
    import { onMount } from 'svelte';
    import { api, can, getUser, loginUrl } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import StatusBadge from '$lib/ui/StatusBadge.svelte';
    import IconPlayerPlay from '@tabler/icons-svelte-runes/icons/player-play';
    import IconPlayerStop from '@tabler/icons-svelte-runes/icons/player-stop';
    import IconBell from '@tabler/icons-svelte-runes/icons/bell';
    import IconClock from '@tabler/icons-svelte-runes/icons/clock';
    import IconLogin from '@tabler/icons-svelte-runes/icons/login-2';
    import IconInfo from '@tabler/icons-svelte-runes/icons/info-circle';
    import IconAlert from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconUsers from '@tabler/icons-svelte-runes/icons/users';

    /**
     * @typedef {{ id: number, user_id: number, name: string, start_time: string, end_time: string }} UpcomingBooking
     * @typedef {{ id: number, user_id: number, name: string, joined_at: string, called_at: string | null, waiting_at: string | null }} QueuePlace
     * @typedef {{ user_id: number, name: string, thread_name: string, booking_id: number, started_at: string,
     *     est_end: string, stops_at: string | null, answer_by: string | null, out_of_turn: boolean, extend_asked_of: number }} Session
     * @typedef {{ user_id: number, name: string, waiting: boolean, booking_id: number, start_by: string }} Turn
     * @typedef {{ now: string, start_within_minutes: number, handover_minutes: number, max_minutes: number,
     *     session: Session | null, next: Turn | null, queue: QueuePlace[], bookings: UpcomingBooking[] }} Status
     */

    /** @type {{ slug: string, name: string, requires_approval: boolean, requires_thread: boolean }} The robot, as /api/resources lists it */
    export let resource;
    /** @type {{ ID: number, name: string }[]} The user's research threads that may use this robot */
    export let threads = [];
    /** Called after anything that may change the calendar */
    export let onchange = () => {};

    const POLL_MS = 30_000;
    const TICK_MS = 15_000; // keeps the countdown current between polls
    const EARLY_START_MS = 60 * 60 * 1000; // matches the server
    const HEADS_UP_MS = 2 * 60 * 60 * 1000; // mention a booking this close
    const LENGTHS = [30, 60, 120, 240, 480, 720]; // minutes

    /** @type {any} The signed-in user, or null */
    let user = getUser();
    /** @type {Status | null} */
    let status = null;
    let failed = false;
    let offset = 0; // server clock minus this browser's clock
    let clockNow = Date.now();
    let busy = false;
    let picking = false; // the length picker is open
    let joining = false; // picking a thread to join the queue with
    /** @type {number | ''} */
    let threadId = '';
    let loadedSlug = '';

    $: if (resource && resource.slug !== loadedSlug) {
        loadedSlug = resource.slug;
        status = null;
        picking = joining = false;
        threadId = '';
        load();
    }
    $: if (resource?.requires_thread && threads.length === 1) threadId = threads[0].ID;

    $: nowMs = clockNow + offset;
    $: me = user?.id;
    $: session = status?.session;
    $: next = status?.next;
    $: mine = !!session && session.user_id === me;
    $: myTurn = !!next && !!me && next.user_id === me;
    $: upcoming = (status?.bookings || []).filter((b) => ms(b.start_time) > nowMs);
    // The booking whose time has come, when it goes next
    $: turnBooking = next?.booking_id ? (status?.bookings || []).find((b) => b.id === next?.booking_id) : null;
    // Your own booking starting within the hour, which you may start early
    $: myEarly = !session && !next && me ? upcoming.find((b) => b.user_id === me && ms(b.start_time) - nowMs <= EARLY_START_MS) : null;
    // The next booking by someone else: a walk-in must end before it
    $: blocking = upcoming.find((b) => !me || b.user_id !== me);
    $: maxMinutes = status?.max_minutes || 720;
    $: limit = Math.min(maxMinutes, blocking ? Math.floor((ms(blocking.start_time) - nowMs) / 60000) : Infinity);
    $: lengths = LENGTHS.filter((m) => m <= limit);
    $: untilChoice = blocking && limit >= 5 && limit < maxMinutes && !lengths.includes(limit) ? limit : 0;
    // Starting now would be a walk-in (not your own booking)
    $: walkIn = !session && !(myTurn && next?.booking_id) && !myEarly && !(next && next.user_id !== me && next.waiting);
    $: canWalkIn = can(user, 'book_mech') && (!resource.requires_approval || can(user, 'auto_approve')) && (!resource.requires_thread || threads.length > 0);
    $: needThread = resource.requires_thread && !threadId;

    // Your place in the queue (1 is first), or 0
    $: myPlace = me ? (status?.queue || []).findIndex((q) => q.user_id === me) + 1 : 0;
    // You may join the queue: the robot is busy, or someone else goes next
    $: mayJoin = !!user && !mine && !myPlace && !myTurn && canWalkIn && (!!session || (!!next && next.user_id !== me));
    // The person using it asked you for 15 more minutes
    $: askedMe = !!session && !!me && session.extend_asked_of === me;
    // When the session would stop if the next person tapped Notify now: a few
    // minutes later, but not before the time they gave (unless it is a
    // booking's time or they started out of turn)
    $: notifyStops = session
        ? (next?.booking_id || session.out_of_turn ? nowMs : Math.max(nowMs, ms(session.est_end))) + (status?.handover_minutes || 5) * 60000
        : 0;

    // Whoever goes next heads the Up Next list
    $: showNext = !!next && (!session || next.user_id !== session.user_id);

    // The big line at the top and its colour
    $: state = !session ? 'free' : session.stops_at ? 'stopping' : 'in_use';
    $: STATE =
        state === 'free' ? { label: 'Free now', text: 'text-green', bg: 'bg-green', dot: 'status-green' }
        : state === 'stopping' ? { label: `Stops at ${clock(session?.stops_at)}`, text: 'text-yellow', bg: 'bg-yellow', dot: 'status-yellow' }
        : { label: 'In use', text: 'text-blue', bg: 'bg-blue', dot: 'status-blue' };

    // The time bar of a session: how far through it is, and the words around it
    $: bar = session ? sessionBar(session, nowMs) : null;

    onMount(() => {
        const poll = setInterval(() => document.visibilityState === 'visible' && load(), POLL_MS);
        const tick = setInterval(() => (clockNow = Date.now()), TICK_MS);
        const onVisible = () => document.visibilityState === 'visible' && load();
        document.addEventListener('visibilitychange', onVisible);
        return () => {
            clearInterval(poll);
            clearInterval(tick);
            document.removeEventListener('visibilitychange', onVisible);
        };
    });

    async function load() {
        const slug = resource?.slug;
        if (!slug) return;
        try {
            const response = await fetch(`/api/resources/${slug}/status`);
            if (slug !== resource?.slug) return;
            if (!response.ok) throw new Error();
            const data = await response.json();
            clockNow = Date.now();
            offset = new Date(data.now).getTime() - clockNow;
            status = data;
            failed = false;
        } catch {
            failed = true;
        }
    }

    /** @param {string} action e.g. 'session/start' @param {object} [body] */
    async function send(action, body = {}) {
        busy = true;
        try {
            const response = await api(`/api/resources/${resource.slug}/${action}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body)
            });
            if (response.status === 401) {
                location.href = loginUrl();
                return;
            }
            const result = await response.json().catch(() => ({}));
            if (response.ok) {
                toast.success(result.message || 'Done');
                picking = joining = false;
            } else {
                toast.error(result.error || 'Could not reach the server. Please try again.');
            }
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
        await load();
        onchange();
    }

    /** @param {number} minutes */
    const startWalkIn = (minutes) => send('session/start', { minutes, thread_id: Number(threadId) || 0 });

    /** @param {Session} s @param {number} now */
    function sessionBar(s, now) {
        if (s.stops_at) {
            const to = ms(s.stops_at);
            const from = to - (status?.handover_minutes || 5) * 60000;
            return {
                pct: percent(from, to, now),
                colour: 'bg-yellow',
                top: to > now ? `${minutesLeft(to - now)} left` : 'Stopping now',
                left: `Stopping for ${next?.name || 'the next person'}`,
                right: `Free by ${clock(s.stops_at)}`
            };
        }
        const from = ms(s.started_at);
        const to = ms(s.est_end);
        return {
            pct: percent(from, to, now),
            colour: now > to ? 'bg-yellow' : 'bg-blue',
            top: now > to ? `Over by ${minutesLeft(now - to)}` : `About ${minutesLeft(to - now)} left`,
            left: `Started ${clock(s.started_at)}`,
            right: `${s.booking_id ? 'Booked until' : 'Expected'} ${clock(s.est_end)}`
        };
    }

    /** @param {number} from @param {number} to @param {number} now */
    const percent = (from, to, now) => Math.max(0, Math.min(100, (100 * (now - from)) / Math.max(1, to - from)));

    /** @param {string} t */
    const ms = (t) => new Date(t).getTime();

    /** @param {string | number | null | undefined} t */
    function clock(t) {
        return t ? new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false }) : '';
    }

    /** A booking's day, when it isn't today @param {string} t */
    function dayOf(t) {
        const d = new Date(t);
        return d.toDateString() === new Date(nowMs).toDateString() ? '' : d.toLocaleDateString(undefined, { weekday: 'short' }) + ' ';
    }

    /** @param {number} m */
    const lengthLabel = (m) => (m < 60 ? `${m} min` : `${m / 60} h`);

    /** @param {number} gap */
    function minutesLeft(gap) {
        const m = Math.max(1, Math.round(gap / 60000));
        return m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60 ? `${m % 60} min` : ''}`.trim();
    }

    /** @param {string} name */
    function initials(name) {
        return name.split(/\s+/).filter(Boolean).slice(0, 2).map((w) => w[0].toUpperCase()).join('') || '?';
    }

    /** @param {number} userId */
    const you = (userId) => (me && userId === me ? ' (you)' : '');
</script>

<div class="card mb-3">
    {#if status}<div class="card-status-top {STATE.bg}"></div>{/if}
    <div class="card-header">
        <h3 class="card-title">{resource.name} Right Now</h3>
    </div>

    {#if !status}
        <div class="card-body">
            {#if failed}
                <p class="text-secondary mb-0">
                    Couldn't load the robot's status.
                    <button class="btn btn-link p-0 align-baseline" type="button" on:click={load}>Try again</button>
                </p>
            {:else}
                <p class="text-secondary mb-0 d-flex align-items-center gap-2">
                    <span class="spinner-border spinner-border-sm" aria-hidden="true"></span>Loading...
                </p>
            {/if}
        </div>
    {:else}
        <div class="card-body">
            <div class="row g-4">
                <!-- Now -->
                <div class="col-12 col-lg-7" aria-live="polite">
                    <div class="d-flex align-items-center gap-2 mb-2">
                        <span class="status-dot {STATE.dot}" class:status-dot-animated={state !== 'free'}></span>
                        <span class="h1 mb-0 {STATE.text}">{STATE.label}</span>
                    </div>

                    {#if session}
                        <div class="d-flex align-items-center gap-2 mb-2">
                            <span class="avatar avatar-sm">{initials(session.name)}</span>
                            <div>
                                <span class="fw-medium">{session.name}{you(session.user_id)}</span>
                                <span class="text-secondary">
                                    {session.thread_name ? `· ${session.thread_name} ` : ''}· since <span class="tabular">{clock(session.started_at)}</span>
                                </span>
                            </div>
                        </div>
                        {#if bar}
                            <div class="mt-3">
                                <div class="fw-medium tabular mb-1">{bar.top}</div>
                                <div class="progress progress-sm" role="progressbar" aria-label="Session time" aria-valuenow={Math.round(bar.pct)} aria-valuemin="0" aria-valuemax="100">
                                    <div class="progress-bar {bar.colour}" style="width: {bar.pct}%"></div>
                                </div>
                                <div class="d-flex justify-content-between gap-3 small text-secondary tabular mt-1">
                                    <span>{bar.left}</span><span>{bar.right}</span>
                                </div>
                            </div>
                        {/if}
                    {:else if !next || myTurn}
                        <p class="text-secondary mb-0">
                            {#if blocking}
                                Free to use now. Next booking: <strong>{blocking.name}</strong> at <span class="tabular">{dayOf(blocking.start_time)}{clock(blocking.start_time)}</span>.
                            {:else}
                                Free to use now. No booking coming up.
                            {/if}
                        </p>
                    {/if}

                    <!-- What it means for you -->
                    {#if askedMe && session}
                        <div class="alert alert-info mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconInfo size={20} class="icon alert-icon" />
                                <div>
                                    {session.name} asks for 15 more minutes before you start.
                                    <div class="btn-list mt-2">
                                        <button class="btn btn-primary" type="button" disabled={busy} on:click={() => send('session/answer-extend', { yes: true })}>Give 15 minutes</button>
                                        <button class="btn" type="button" disabled={busy} on:click={() => send('session/answer-extend', { yes: false })}>I need it now</button>
                                    </div>
                                </div>
                            </div>
                        </div>
                    {:else if mine && session?.answer_by}
                        <div class="alert alert-warning mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconAlert size={20} class="icon alert-icon" />
                                <div>
                                    Are you still using it? Answer by <span class="tabular">{clock(session.answer_by)}</span>, or your session stops.
                                    <div class="mt-2">
                                        <button class="btn btn-warning" type="button" disabled={busy} on:click={() => send('session/still-using')}>Yes, still using it</button>
                                    </div>
                                </div>
                            </div>
                        </div>
                    {:else if mine && session?.extend_asked_of}
                        <p class="text-secondary mt-3 mb-0">Waiting for {next?.name || 'the next person'} to answer your request for 15 more minutes.</p>
                    {:else if mine && session && next && !myTurn && !session.stops_at}
                        <p class="text-secondary mt-3 mb-0">
                            {next.name} goes next. When they arrive, your session stops {status.handover_minutes} min later{#if !next.booking_id && !session.out_of_turn && ms(session.est_end) > nowMs}, but not before <span class="tabular">{clock(ms(session.est_end) + status.handover_minutes * 60000)}</span>{/if}.
                        </p>
                    {:else if mine && !next && blocking && ms(blocking.start_time) - nowMs < HEADS_UP_MS}
                        <p class="text-secondary mt-3 mb-0">{blocking.name} has booked it from <span class="tabular">{clock(blocking.start_time)}</span>.</p>
                    {:else if myTurn && session && next}
                        <div class="alert alert-info mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconInfo size={20} class="icon alert-icon" />
                                <div>
                                    {#if next.waiting}
                                        {session.name} knows you're here. The robot is yours {session.stops_at ? `from ${clock(session.stops_at)}` : 'when their session stops'}.
                                    {:else}
                                        {next.booking_id ? 'Your booking has started.' : "You're next."}
                                        When you're at the robot, tap Notify {session.name}. Their session then stops at about
                                        <span class="tabular">{clock(notifyStops)}</span>.
                                    {/if}
                                </div>
                            </div>
                        </div>
                    {:else if myTurn && next}
                        <div class="alert alert-info mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconInfo size={20} class="icon alert-icon" />
                                <div>
                                    {next.booking_id ? 'Your booking has started.' : "It's your turn."}
                                    Tap Start session by <strong class="tabular">{clock(next.start_by)}</strong>,
                                    or {next.booking_id ? 'your booking is released' : 'your turn passes to the next person'}.
                                </div>
                            </div>
                        </div>
                    {:else if myEarly}
                        <div class="alert alert-info mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconInfo size={20} class="icon alert-icon" />
                                <div>Your booking starts at <span class="tabular">{clock(myEarly.start_time)}</span>. The robot is free, so you can start now.</div>
                            </div>
                        </div>
                    {:else if myPlace}
                        <p class="mt-3 mb-0">You're number <strong>{myPlace}</strong> in the queue. You'll get a notification when it's your turn.</p>
                    {:else if !session && next}
                        <p class="text-secondary mb-0">
                            {#if next.waiting}
                                <strong>{next.name}</strong> is here and goes next. They have until <span class="tabular">{clock(next.start_by)}</span> to start.
                            {:else if next.booking_id}
                                <strong>{next.name}</strong>'s booking has started. If they don't start by <span class="tabular">{clock(next.start_by)}</span>, it's released.
                                You can use the robot meanwhile: when {next.name} arrives, your session stops {status.handover_minutes} min later.
                            {:else}
                                It's <strong>{next.name}</strong>'s turn, until <span class="tabular">{clock(next.start_by)}</span>.
                            {/if}
                        </p>
                    {/if}

                    <!-- What you can do -->
                    <div class="btn-list mt-3">
                        {#if !user}
                            {#if !session}
                                <a class="btn btn-primary btn-lg" href={loginUrl()}><IconLogin size={20} class="icon" />Log in to start a session</a>
                            {/if}
                        {:else if mine}
                            <button class="btn btn-primary btn-lg" type="button" disabled={busy} on:click={() => confirm('Stop your session?') && send('session/stop')}>
                                <IconPlayerStop size={20} class="icon" />Stop session
                            </button>
                            <button class="btn btn-lg" type="button" disabled={busy} on:click={() => send('session/extend')}>
                                <IconClock size={20} class="icon" />15 more minutes
                            </button>
                        {:else if myTurn && session && !next?.waiting}
                            <button class="btn btn-primary btn-lg" type="button" disabled={busy} on:click={() => send('session/notify')}>
                                <IconBell size={20} class="icon" />Notify {session.name}
                            </button>
                        {:else if !session && (myTurn || myEarly) && !walkIn}
                            <button class="btn btn-primary btn-lg" type="button" disabled={busy} on:click={() => send('session/start')}>
                                <IconPlayerPlay size={20} class="icon" />Start session
                            </button>
                        {:else if !session && walkIn && canWalkIn && !picking}
                            {#if limit < 5 && blocking}
                                <p class="text-secondary mb-0">{blocking.name} has booked it from <span class="tabular">{clock(blocking.start_time)}</span>.</p>
                            {:else}
                                <button class="btn btn-primary btn-lg" type="button" disabled={busy} on:click={() => (picking = true)}>
                                    <IconPlayerPlay size={20} class="icon" />Start session
                                </button>
                            {/if}
                        {/if}
                        {#if mayJoin && !joining}
                            <button class="btn btn-lg {session ? 'btn-primary' : ''}" type="button" disabled={busy}
                                on:click={() => (resource.requires_thread ? (joining = true) : send('queue/join', {}))}>
                                <IconUsers size={20} class="icon" />Join queue
                            </button>
                        {/if}
                        {#if myPlace}
                            <button class="btn btn-lg" type="button" disabled={busy} on:click={() => confirm('Leave the queue?') && send('queue/leave')}>Leave queue</button>
                        {/if}
                    </div>

                    <!-- Joining a robot booked through research threads -->
                    {#if joining && mayJoin}
                        <div class="border rounded p-3 mt-3">
                            <label class="form-label" for="rs-join-thread-{resource.slug}">Research thread</label>
                            <select id="rs-join-thread-{resource.slug}" class="form-select mb-2" bind:value={threadId}>
                                <option value="">Pick a thread</option>
                                {#each threads as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
                            </select>
                            <div class="btn-list">
                                <button class="btn btn-primary" type="button" disabled={busy || needThread} on:click={() => send('queue/join', { thread_id: Number(threadId) || 0 })}>Join queue</button>
                                <button class="btn btn-ghost-secondary" type="button" on:click={() => (joining = false)}>Cancel</button>
                            </div>
                        </div>
                    {/if}

                    {#if user && !session && walkIn && !canWalkIn && !myTurn}
                        <p class="text-secondary small mt-2 mb-0">
                            {#if !can(user, 'book_mech')}
                                Your account can't use robots yet. Ask a staff member.
                            {:else if resource.requires_approval && !can(user, 'auto_approve')}
                                {resource.name} needs approval, so you can start a session only in your own approved booking.
                            {:else}
                                None of your research threads can use {resource.name} yet.
                            {/if}
                        </p>
                    {/if}

                    <!-- How long: one tap starts -->
                    {#if picking && !session}
                        <div class="border rounded p-3 mt-3">
                            <div class="fw-medium">How long, roughly?</div>
                            <div class="text-secondary small mb-2">Others see this. You can stop early or ask for 15 more minutes.</div>
                            {#if resource.requires_thread || threads.length}
                                <div class="mb-2">
                                    <label class="form-label" for="rs-thread-{resource.slug}">Research thread</label>
                                    <select id="rs-thread-{resource.slug}" class="form-select" bind:value={threadId}>
                                        <option value="">{resource.requires_thread ? 'Pick a thread' : 'None'}</option>
                                        {#each threads as t (t.ID)}<option value={t.ID}>{t.name}</option>{/each}
                                    </select>
                                </div>
                            {/if}
                            <div class="btn-list">
                                {#each lengths as m}
                                    <button type="button" class="btn btn-outline-primary" disabled={busy || needThread} on:click={() => startWalkIn(m)}>{lengthLabel(m)}</button>
                                {/each}
                                {#if untilChoice && blocking}
                                    <button type="button" class="btn btn-outline-primary" disabled={busy || needThread} on:click={() => startWalkIn(untilChoice)}>
                                        Until {clock(blocking.start_time)} ({blocking.name}'s booking)
                                    </button>
                                {/if}
                                <button type="button" class="btn btn-ghost-secondary" on:click={() => (picking = false)}>Cancel</button>
                            </div>
                        </div>
                    {/if}
                </div>

                <!-- Up next -->
                <div class="col-12 col-lg-5">
                    <div class="subheader mb-2">Up Next</div>
                    <div class="list-group list-group-flush">
                        {#if showNext && next}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(next.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{next.name}{you(next.user_id)}</div>
                                    <div class="small text-secondary tabular">
                                        {turnBooking ? `Booked ${clock(turnBooking.start_time)} - ${clock(turnBooking.end_time)}` : 'In the queue'}
                                    </div>
                                </div>
                                <StatusBadge status={next.waiting ? 'turn_here' : 'turn_now'} />
                            </div>
                        {/if}
                        {#each (status.queue || []).filter((q) => !next || q.user_id !== next.user_id) as q (q.id)}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(q.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{q.name}{you(q.user_id)}</div>
                                    <div class="small text-secondary tabular">In the queue since {clock(q.joined_at)}</div>
                                </div>
                                <StatusBadge status="in_queue" />
                            </div>
                        {/each}
                        {#each upcoming.slice(0, 3) as b (b.id)}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(b.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{b.name}{you(b.user_id)}</div>
                                    <div class="small text-secondary tabular">Booked {dayOf(b.start_time)}{clock(b.start_time)} - {clock(b.end_time)}</div>
                                </div>
                            </div>
                        {/each}
                        {#if !showNext && !(status.queue || []).length && !upcoming.length}
                            <div class="list-group-item px-0 text-secondary">Nobody waiting, nothing booked soon.</div>
                        {/if}
                    </div>
                </div>
            </div>
        </div>
    {/if}
</div>
