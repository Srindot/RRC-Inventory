<script>
    // One robot's use on the Reports page: a few totals, hours per day (or
    // week) split into booked and walk-in, the busy times of the week, and who
    // used it most. Built from its sessions (backend/robot_report.go).
    import EmptyState from '$lib/ui/EmptyState.svelte';
    import IconInbox from '@tabler/icons-svelte-runes/icons/inbox';
    import IconDownload from '@tabler/icons-svelte-runes/icons/download';

    /**
     * @typedef {{ name: string, hours: number }} HoursRow
     * @typedef {{ start: string, booked_hours: number, walk_in_hours: number }} Period
     * @typedef {{ name: string, hours: number, walk_in_hours: number, sessions: number, people: number,
     *     avg_wait_minutes: number, unused_hours: number, period: string, periods: Period[], busy: number[][],
     *     by_person: HoursRow[], by_thread: HoursRow[] }} Usage
     */

    /** @type {Usage} */
    export let robot;
    /** Downloads the CSV */
    export let ondownload = () => {};

    const DAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];

    /** @param {number} h */
    const hrs = (h) => `${Number(h || 0).toLocaleString('en-IN', { maximumFractionDigits: 1 })} h`;
    /** @param {number} n */
    const num = (n) => Number(n || 0).toLocaleString('en-IN');
    /** @param {string} d YYYY-MM-DD */
    const dayLabel = (d) => new Date(`${d}T00:00`).toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
    /** @param {number} h */
    const hourLabel = (h) => `${String(h).padStart(2, '0')}:00`;

    $: periods = robot.periods || [];
    $: tallest = Math.max(0, ...periods.map((p) => p.booked_hours + p.walk_in_hours));
    // Round the scale up to a whole number of hours
    $: scale = Math.max(1, Math.ceil(tallest));
    $: weekly = robot.period === 'week';

    // The busy times grid shows 08:00-20:00, wider if the robot was used earlier or later
    $: usedHours = (robot.busy || []).flatMap((row) => row.map((v, h) => (v > 0 ? h : -1))).filter((h) => h >= 0);
    $: firstHour = Math.min(8, ...usedHours);
    $: lastHour = Math.max(19, ...usedHours);
    $: hours = Array.from({ length: lastHour - firstHour + 1 }, (_, i) => firstHour + i);
    $: busiest = Math.max(0, ...(robot.busy || []).flat());

    /** Four shades of one colour, by share of the busiest hour @param {number} v */
    function shade(v) {
        if (!v || !busiest) return '';
        const level = Math.ceil((v / busiest) * 4); // 1-4
        return `color-mix(in srgb, var(--tblr-blue) ${level * 25}%, transparent)`;
    }

    /** @param {Period} p */
    const barTitle = (p) =>
        `${weekly ? 'Week of ' : ''}${dayLabel(p.start)}: ${hrs(p.booked_hours)} booked, ${hrs(p.walk_in_hours)} walk-in`;

    /** @param {HoursRow[]} rows @param {number} v */
    const pct = (rows, v) => `${Math.min(100, (100 * v) / Math.max(1e-9, ...rows.map((r) => r.hours)))}%`;
</script>

<div class="card">
    <div class="card-header">
        <h2 class="card-title">{robot.name} Use</h2>
        <div class="card-actions"><button class="btn btn-sm" on:click={ondownload}><IconDownload size={16} class="me-1" />Download CSV</button></div>
    </div>
    <div class="card-body">
        {#if !robot.hours && !robot.unused_hours}
            <EmptyState icon={IconInbox} title="Not used in this period" subtitle="Nobody started a session on {robot.name} in these dates." />
        {:else}
            <div class="row g-2 mb-4 text-center">
                <div class="col-4 col-md"><div class="h2 mb-0 tabular">{hrs(robot.hours)}</div><div class="text-secondary small">Hours used</div></div>
                <div class="col-4 col-md"><div class="h2 mb-0 tabular">{num(robot.sessions)}</div><div class="text-secondary small">Sessions</div></div>
                <div class="col-4 col-md"><div class="h2 mb-0 tabular">{num(robot.people)}</div><div class="text-secondary small">People</div></div>
                <div class="col-6 col-md">
                    <div class="h2 mb-0 tabular">{robot.avg_wait_minutes ? `${robot.avg_wait_minutes} min` : '-'}</div>
                    <div class="text-secondary small">Average wait in queue</div>
                </div>
                <div class="col-6 col-md"><div class="h2 mb-0 tabular">{hrs(robot.unused_hours)}</div><div class="text-secondary small">Booked, not used</div></div>
            </div>

            <div class="row g-4">
                <!-- Hours per day or week -->
                <div class="col-12 col-xl-7">
                    <div class="d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2">
                        <h3 class="h4 mb-0">Hours per {weekly ? 'Week' : 'Day'}</h3>
                        <div class="d-flex gap-3 small text-secondary">
                            <span class="d-flex align-items-center gap-1"><span class="key bg-blue"></span>Booked</span>
                            <span class="d-flex align-items-center gap-1"><span class="key bg-orange"></span>Walk-in</span>
                        </div>
                    </div>
                    <div class="d-flex gap-2">
                        <div class="axis small text-secondary tabular"><span>{scale} h</span><span>0</span></div>
                        <div class="bars flex-fill" role="img" aria-label="Hours used per {weekly ? 'week' : 'day'}, booked and walk-in. The CSV has the numbers.">
                            {#each periods as p (p.start)}
                                <div class="bar" title={barTitle(p)}>
                                    {#if p.walk_in_hours}<div class="bg-orange" style:height="{(100 * p.walk_in_hours) / scale}%"></div>{/if}
                                    {#if p.booked_hours}<div class="bg-blue" style:height="{(100 * p.booked_hours) / scale}%"></div>{/if}
                                </div>
                            {/each}
                        </div>
                    </div>
                    {#if periods.length}
                        <div class="d-flex justify-content-between small text-secondary tabular mt-1 dates">
                            <span>{dayLabel(periods[0].start)}</span><span>{dayLabel(periods[periods.length - 1].start)}</span>
                        </div>
                    {/if}
                </div>

                <!-- Busy times -->
                <div class="col-12 col-xl-5">
                    <h3 class="h4 mb-2">Busy Times</h3>
                    <div class="heat small text-secondary tabular" style:--cols={hours.length} role="img" aria-label="Hours used by day of the week and hour of the day.">
                        <span></span>
                        {#each hours as h}<span class="hour">{h % 3 === 0 ? String(h).padStart(2, '0') : ''}</span>{/each}
                        {#each DAYS as d, i}
                            <span>{d}</span>
                            {#each hours as h}
                                {@const v = robot.busy?.[i]?.[h] || 0}
                                <span class="cell" style:background={shade(v)} title="{d} {hourLabel(h)}: {hrs(v)}"></span>
                            {/each}
                        {/each}
                    </div>
                    <div class="d-flex align-items-center gap-1 small text-secondary mt-2">
                        Less
                        {#each [1, 2, 3, 4] as level}<span class="key" style:background="color-mix(in srgb, var(--tblr-blue) {level * 25}%, transparent)"></span>{/each}
                        More
                    </div>
                </div>

                <!-- Who used it -->
                <div class="col-12 col-md-6">
                    <h3 class="h4">Most Hours</h3>
                    <table class="table table-sm mb-0">
                        <tbody>
                            {#each robot.by_person as r}
                                <tr>
                                    <td>{r.name}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(robot.by_person, r.hours)}></div></div></td>
                                    <td class="text-end tabular">{hrs(r.hours)}</td>
                                </tr>
                            {/each}
                        </tbody>
                    </table>
                </div>
                {#if robot.by_thread.length}
                    <div class="col-12 col-md-6">
                        <h3 class="h4">By Research Thread</h3>
                        <table class="table table-sm mb-0">
                            <tbody>
                                {#each robot.by_thread as r}
                                    <tr>
                                        <td>{r.name}<div class="progress progress-sm mt-1"><div class="progress-bar" style:width={pct(robot.by_thread, r.hours)}></div></div></td>
                                        <td class="text-end tabular">{hrs(r.hours)}</td>
                                    </tr>
                                {/each}
                            </tbody>
                        </table>
                    </div>
                {/if}
            </div>
        {/if}
    </div>
</div>

<style>
    .bars {
        display: flex;
        align-items: flex-end;
        gap: 2px;
        height: 15rem;
        border-bottom: 1px solid var(--tblr-border-color);
    }
    .bar {
        flex: 1 1 0;
        min-width: 0;
        height: 100%;
        display: flex;
        flex-direction: column;
        justify-content: flex-end;
        gap: 2px;
    }
    .bar > div:first-child {
        border-radius: 4px 4px 0 0;
    }
    .bar:hover {
        background: var(--tblr-border-color);
    }
    .axis {
        display: flex;
        flex-direction: column;
        justify-content: space-between;
        height: 15rem;
        text-align: end;
        width: 2.5rem;
    }
    .dates {
        margin-left: 3rem;
    }
    .key {
        display: inline-block;
        width: 0.75rem;
        height: 0.75rem;
        border-radius: 2px;
    }
    .heat {
        display: grid;
        grid-template-columns: 2.25rem repeat(var(--cols), minmax(0, 1fr));
        gap: 2px;
        align-items: center;
    }
    .heat .hour {
        overflow: visible;
        white-space: nowrap;
    }
    .cell {
        aspect-ratio: 1;
        border-radius: 2px;
        border: 1px solid var(--tblr-border-color);
    }
</style>
