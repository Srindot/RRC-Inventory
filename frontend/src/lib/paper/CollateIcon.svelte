<script>
    // The little picture next to Collate, as in Windows' print dialog: copies
    // as sets 1 2 3, 1 2 3 when collated, or 1 1, 2 2, 3 3 when not.
    export let collate = true;

    const STEP = 8; // how much of each page shows under the next
    const W = 12;
    const H = 16;
    const GAP = 5;

    $: stacks = collate
        ? [
              ['1', '2', '3'],
              ['1', '2', '3']
          ]
        : [
              ['1', '1'],
              ['2', '2'],
              ['3', '3']
          ];
    $: starts = stacks.map((_, i) => stacks.slice(0, i).reduce((x, st) => x + (st.length - 1) * STEP + W + GAP, 0));
    $: width = starts[starts.length - 1] + (stacks[stacks.length - 1].length - 1) * STEP + W + 1;
</script>

<svg class="collate" width={width * 1.5} height={(H + 2) * 1.5} viewBox="0 0 {width} {H + 2}" aria-hidden="true">
    {#each stacks as stack, si (si)}
        {#each stack as label, i (i)}
            <rect x={starts[si] + i * STEP + 0.5} y="0.5" width={W} height={H} rx="1.5" class="page" />
            <text x={starts[si] + i * STEP + 4} y={H / 2 + 3.5} text-anchor="middle" class="num">{label}</text>
        {/each}
    {/each}
</svg>

<style>
    .collate .page {
        fill: var(--tblr-bg-surface);
        stroke: currentColor;
        stroke-width: 1;
    }

    .collate .num {
        font-size: 8px;
        fill: currentColor;
    }
</style>
