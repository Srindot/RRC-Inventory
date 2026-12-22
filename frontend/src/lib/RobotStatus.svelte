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
     *     est_end: string, stops_at: string | null, stops_for: string, answer_by: string | null, out_of_turn: boolean, extend_asked_of: number }} Session
     * @typedef {{ user_id: number, name: string, waiting: boolean, booking_id: number, start_by: string }} Turn
     * @typedef {{ now: string, start_within_minutes: number, handover_minutes: number, overrun_minutes: number, max_minutes: number,
     *     session: Session | null, next: Turn | null, queue: QueuePlace[], bookings: UpcomingBooking[] }} Status
     * @typedef {{ id: number, text: string, link: string, created_at: string }} Notice
     */

    /** @type {{ slug: string, name: string, requires_approval: boolean, requires_thread: boolean }} The robot, as /api/resources lists it */
    export let resource;
    /** @type {{ ID: number, name: string }[]} The user's research threads that may use this robot */
    export let threads = [];
    /** Called when something on the calendar changed: a session or a booking */
    export let onchange = () => {};

    const POLL_MS = 30_000;
    const TICK_MS = 15_000; // keeps the countdown current between polls
    const EARLY_START_MS = 60 * 60 * 1000; // matches the server
    const HEADS_UP_MS = 2 * 60 * 60 * 1000; // mention a booking this close
    const LENGTHS = [30, 60, 120, 240, 480, 720]; // minutes
    const MORE = [15, 30, 60, 120]; // "How much longer?", minutes
    const SOON_MS = 5 * 60 * 1000; // ask "How much longer?" this close to a walk-in's end
    const NOTICE_MS = 15 * 60 * 1000; // show a notification on the panel this long
    const HIDDEN_KEY = 'robotNoticesHidden'; // notifications hidden from the panel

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
    let calendarKey = ''; // what the calendar shows from the status, to notice a change
    let off = false; // walk-in use was switched off while the page was open
    /** @type {Notice | null} The user's latest notification about this robot */
    let notice = null;
    let noticeKey = ''; // who is using it and who waits, to fetch notifications on a change
    /** @type {number[]} Ids of the notifications about this robot when last fetched */
    let noticeIds = [];
    let polls = 0;

    $: if (resource && resource.slug !== loadedSlug) {
        loadedSlug = resource.slug;
        status = null;
        picking = joining = false;
        threadId = '';
        calendarKey = noticeKey = '';
        notice = null;
        noticeIds = [];
        off = false;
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
    // if nobody else's booking comes first
    $: myEarly = !session && !next && me
        ? upcoming.find((b) => b.user_id === me && ms(b.start_time) - nowMs <= EARLY_START_MS &&
            !upcoming.some((o) => o.user_id !== me && ms(o.start_time) < ms(b.start_time)))
        : null;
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
    // When the robot would be free for you if you go next, and someone's
    // booking that starts before you could use it: you go after it
    $: freeAt = session
        ? session.stops_at ? ms(session.stops_at) : next?.waiting ? ms(session.est_end) + (status?.handover_minutes || 5) * 60000 : notifyStops
        : 0;
    $: afterBooking = myTurn && !next?.booking_id && blocking && ms(blocking.start_time) - freeAt < 5 * 60000 ? blocking : null;

    // Someone else's booking that starts by the time the session ends goes
    // next, ahead of the queue: the session stops for it
    $: forBooking = session
        ? upcoming.find((b) => b.user_id !== session?.user_id && (session?.stops_for || ms(b.start_time) <= ms(session?.stops_at || session?.est_end || '')))
        : null;
    // The booking that goes before whoever is next, unless their own started booking does
    $: ahead = next?.booking_id ? null : forBooking;
    // Whoever goes next from the queue or their started booking, after that booking
    $: showNext = !!next && (!session || next.user_id !== session.user_id);
    // Their place in the queue, when they go next from it
    $: nextPlace = next && !next.booking_id ? (status?.queue || []).find((q) => q.user_id === next?.user_id) : null;

    // Staff can stop anyone's session and take people out of the queue
    $: isStaff = can(user, 'manage_bookings') || can(user, 'approve_mech_bookings');

    // The big line at the top and its colour
    $: state = !session ? 'free' : session.stops_at ? 'stopping' : 'in_use';
    $: STATE =
        state === 'free' ? { label: 'Free now', text: 'text-green', bg: 'bg-green', dot: 'status-green' }
        : state === 'stopping' ? { label: `Stops at ${clock(session?.stops_at)}`, text: 'text-yellow', bg: 'bg-yellow', dot: 'status-yellow' }
        : { label: 'In use', text: 'text-blue', bg: 'bg-blue', dot: 'status-blue' };

    // The time bar of a session: how far through it is, and the words around it
    $: bar = session ? sessionBar(session, nowMs) : null;

    // Your booked time is over: when the session stops on its own
    $: overrun = mine && session?.booking_id && nowMs >= ms(session.est_end)
        ? Math.min(ms(session.est_end) + (status?.overrun_minutes || 10) * 60000, session.stops_at ? ms(session.stops_at) : Infinity)
        : 0;
    // "How much longer?": your walk-in is near or past the time you gave and
    // nobody goes next, so you can give a new time
    $: askMore = mine && !!session && !session.booking_id && !session.stops_at && !session.answer_by && !session.extend_asked_of &&
        !next && !(status?.queue || []).length && limit >= 15 && ms(session.est_end) - nowMs < SOON_MS;
    $: moreLengths = MORE.filter((m) => m <= limit);
    $: moreUntil = blocking && limit >= 5 && limit < maxMinutes && !moreLengths.includes(limit) ? limit : 0;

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
            // Switched off meanwhile: say so; the calendar keeps what it shows
            off = response.status === 404;
            if (off) {
                status = null;
                failed = false;
                return;
            }
            if (!response.ok) throw new Error();
            const data = await response.json();
            clockNow = Date.now();
            offset = new Date(data.now).getTime() - clockNow;
            status = data;
            failed = false;
            // Notifications: when something changed for the robot, and every other poll (like the bell)
            const turn = JSON.stringify([data.session, data.next, data.queue]);
            if (turn !== noticeKey || polls++ % 2 === 0) loadNotice();
            noticeKey = turn;
            // Someone started or stopped a session, or a booking changed
            const s = data.session;
            const key = JSON.stringify([s && [s.user_id, s.started_at, s.est_end, s.stops_at], (data.bookings || []).map((/** @type {UpcomingBooking} */ b) => [b.id, b.end_time])]);
            if (calendarKey && key !== calendarKey) onchange();
            calendarKey = key;
        } catch {
            failed = true;
        }
    }

    // The user's latest notification about this robot from the last few
    // minutes, unless they hid it. The bell keeps them all, read or not.
    async function loadNotice() {
        if (!user) return;
        const slug = resource.slug;
        try {
            const response = await api('/api/notifications');
            if (!response.ok || slug !== resource.slug) return;
            /** @type {Notice[]} */
            const list = await response.json();
            const hidden = hiddenNotices();
            const about = list.filter((n) => n.link === `/mechlab?robot=${slug}`);
            noticeIds = about.map((n) => n.id);
            notice = about.find((n) => Date.now() + offset - ms(n.created_at) < NOTICE_MS && !hidden.includes(n.id)) || null;
        } catch {
            // the panel works without them
        }
    }

    /** @returns {number[]} */
    function hiddenNotices() {
        try {
            return JSON.parse(localStorage.getItem(HIDDEN_KEY) || '[]');
        } catch {
            return [];
        }
    }

    /** @param {number[]} ids */
    function hideNotices(ids) {
        localStorage.setItem(HIDDEN_KEY, JSON.stringify([...ids, ...hiddenNotices()].slice(0, 50)));
        notice = null;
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
                hideNotices(noticeIds); // they acted on them; newer ones still show
            } else {
                toast.error(result.error || 'Could not reach the server. Please try again.');
            }
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
        await load(); // reloads the calendar if this changed it
    }

    /** @param {number} minutes */
    const startWalkIn = (minutes) => send('session/start', { minutes, thread_id: Number(threadId) || 0 });

    /** @param {QueuePlace} q */
    const removePlace = (q) => confirm(`Take ${q.name} out of the queue? They get a notification.`) && send('queue/remove', { id: q.id });

    /** @param {Session} s @param {number} now */
    function sessionBar(s, now) {
        if (s.stops_at) {
            const to = ms(s.stops_at);
            const from = to - (status?.handover_minutes || 5) * 60000;
            return {
                pct: percent(from, to, now),
                colour: 'bg-yellow',
                top: to > now ? `${minutesLeft(to - now)} left` : 'Stopping now',
                left: s.stops_for ? `Stopping for ${s.stops_for}'s booking` : `Stopping for ${next?.name || 'the next person'}`,
                right: `Free by ${clock(s.stops_at)}`
            };
        }
        const from = ms(s.started_at);
        const to = ms(s.est_end);
        // A walk-in past the time it was given carries on; a booking past its end stops soon
        const late = now > to ? (s.booking_id ? `Over by ${minutesLeft(now - to)}` : `${minutesLeft(now - to)} past the expected time`) : '';
        return {
            pct: percent(from, to, now),
            colour: late && s.booking_id ? 'bg-yellow' : 'bg-blue',
            top: late || `About ${minutesLeft(to - now)} left`,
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
            {#if off}
                <p class="text-secondary mb-0">Walk-in use of {resource.name} was switched off. You can still book it as usual.</p>
            {:else if failed}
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
            {#if notice}
                <div class="alert alert-info alert-dismissible mb-3" role="status">
                    <div class="d-flex gap-2">
                        <IconBell size={20} class="icon alert-icon" />
                        <div>{notice.text} <span class="text-secondary small tabular">{clock(notice.created_at)}</span></div>
                    </div>
                    <button type="button" class="btn-close" aria-label="Hide this message" on:click={() => notice && hideNotices([notice.id])}></button>
                </div>
            {/if}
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
                    {:else if overrun && session}
                        <div class="alert alert-warning mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconAlert size={20} class="icon alert-icon" />
                                <div>
                                    Your booked time ended at <span class="tabular">{clock(session.est_end)}</span>. Tap Stop session, or ask for 15 more minutes.
                                    Otherwise your session stops at <strong class="tabular">{clock(overrun)}</strong>.
                                </div>
                            </div>
                        </div>
                    {:else if askMore && session}
                        <div class="alert alert-info mt-3 mb-0" role="alert">
                            <div class="d-flex gap-2">
                                <IconClock size={20} class="icon alert-icon" />
                                <div>
                                    {nowMs > ms(session.est_end) ? 'You are past the time you gave' : "You said you'd be done at"} <span class="tabular">{clock(session.est_end)}</span>.
                                    How much longer? Others see the new time.
                                    <div class="btn-list mt-2">
                                        {#each moreLengths as m}
                                            <button type="button" class="btn btn-outline-primary" disabled={busy} on:click={() => send('session/estimate', { minutes: m })}>{lengthLabel(m)}</button>
                                        {/each}
                                        {#if moreUntil && blocking}
                                            <button type="button" class="btn btn-outline-primary" disabled={busy} on:click={() => send('session/estimate', { minutes: moreUntil })}>
                                                Until {clock(blocking.start_time)} ({blocking.name}'s booking)
                                            </button>
                                        {/if}
                                    </div>
                                </div>
                            </div>
                        </div>
                    {:else if mine && forBooking && !session?.stops_at}
                        <p class="text-secondary mt-3 mb-0">
                            {forBooking.name} has booked it from <span class="tabular">{clock(forBooking.start_time)}</span>, so your session stops then.
                        </p>
                    {:else if mine && session?.stops_for && session.stops_at}
                        <p class="text-secondary mt-3 mb-0">
                            {session.stops_for} has booked it from <span class="tabular">{clock(session.stops_at)}</span>, so your session stops then.
                        </p>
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
                                    {#if afterBooking}
                                        {afterBooking.name} has booked it from <span class="tabular">{clock(afterBooking.start_time)}</span> to
                                        <span class="tabular">{clock(afterBooking.end_time)}</span>, so the robot is yours after that.
                                    {:else if next.waiting}
                                        {session.name} knows you're here. The robot is yours {session.stops_at ? `from ${clock(session.stops_at)}` : 'when their session stops'}.
                                    {:else}
                                        {next.booking_id ? 'Your booking has started.' : "You're next."}
                                        When you're at the robot, tap Notify {session.name}. Their session then stops at about
                                        <span class="tabular">{clock(notifyStops)}</span>.
                                        {#if next.booking_id && next.start_by}
                                            If you don't tap Notify by <strong class="tabular">{clock(next.start_by)}</strong>, your booking is released.
                                        {/if}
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
                                It's <strong>{next.name}</strong>'s turn. They have until <span class="tabular">{clock(next.start_by)}</span> to tap Start session.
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

                    {#if isStaff && session && !mine}
                        <div class="mt-2">
                            <button class="btn btn-sm btn-ghost-danger" type="button" disabled={busy}
                                on:click={() => session && confirm(`Stop ${session.name}'s session? They get a notification.`) && send('session/end')}>
                                Stop {session.name}'s session
                            </button>
                        </div>
                    {/if}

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
                        {#if ahead}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(ahead.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{ahead.name}{you(ahead.user_id)}</div>
                                    <div class="small text-secondary tabular">Booked {clock(ahead.start_time)} - {clock(ahead.end_time)}</div>
                                </div>
                                <StatusBadge status="turn_now" />
                            </div>
                        {/if}
                        {#if showNext && next}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(next.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{next.name}{you(next.user_id)}</div>
                                    <div class="small text-secondary tabular">
                                        {ahead ? `After ${ahead.name}'s booking` : turnBooking ? `Booked ${clock(turnBooking.start_time)} - ${clock(turnBooking.end_time)}` : 'In the queue'}
                                    </div>
                                </div>
                                <StatusBadge status={next.waiting ? 'turn_here' : ahead ? 'in_queue' : 'turn_now'} />
                                {#if isStaff && nextPlace}
                                    <button class="btn btn-sm btn-ghost-danger" type="button" disabled={busy} aria-label="Take {next.name} out of the queue"
                                        on:click={() => nextPlace && removePlace(nextPlace)}>Remove</button>
                                {/if}
                            </div>
                        {/if}
                        {#each (status.queue || []).filter((q) => !showNext || !next || q.user_id !== next.user_id) as q (q.id)}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(q.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{q.name}{you(q.user_id)}</div>
                                    <div class="small text-secondary tabular">In the queue since {clock(q.joined_at)}</div>
                                </div>
                                <StatusBadge status="in_queue" />
                                {#if isStaff}
                                    <button class="btn btn-sm btn-ghost-danger" type="button" disabled={busy} aria-label="Take {q.name} out of the queue"
                                        on:click={() => removePlace(q)}>Remove</button>
                                {/if}
                            </div>
                        {/each}
                        {#each upcoming.filter((b) => b !== ahead).slice(0, 3) as b (b.id)}
                            <div class="list-group-item px-0 d-flex align-items-center gap-2">
                                <span class="avatar avatar-sm">{initials(b.name)}</span>
                                <div class="flex-fill min-w-0">
                                    <div class="fw-medium text-truncate">{b.name}{you(b.user_id)}</div>
                                    <div class="small text-secondary tabular">Booked {dayOf(b.start_time)}{clock(b.start_time)} - {clock(b.end_time)}</div>
                                </div>
                            </div>
                        {/each}
                        {#if !showNext && !ahead && !(status.queue || []).length && !upcoming.length}
                            <div class="list-group-item px-0 text-secondary">Nobody waiting, nothing booked soon.</div>
                        {/if}
                    </div>
                </div>
            </div>
        </div>
    {/if}
</div>
