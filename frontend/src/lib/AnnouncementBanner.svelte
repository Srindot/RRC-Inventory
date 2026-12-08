<script>
    // Running announcements, at the top of every page for logged-in people
    // (the shell mounts it). Closing one is remembered on the server, so it
    // stays closed on other devices; urgent ones can't be closed until they
    // end. Text is plain: Svelte escapes it and pre-line keeps line breaks.
    import { onDestroy, onMount } from 'svelte';
    import { page } from '$app/stores';
    import { api } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import IconSpeakerphone from '@tabler/icons-svelte-runes/icons/speakerphone';
    import IconAlertTriangle from '@tabler/icons-svelte-runes/icons/alert-triangle';
    import IconInfo from '@tabler/icons-svelte-runes/icons/info-circle';

    let shown = [];
    let timer;
    let lastPath = '';

    const TONE = { info: 'alert-info', warning: 'alert-warning', urgent: 'alert-danger' };
    const ICON = { info: IconInfo, warning: IconSpeakerphone, urgent: IconAlertTriangle };

    async function load() {
        try {
            const response = await api('/api/announcements/active');
            if (response.ok) shown = await response.json();
        } catch {
            // offline: keep what is shown
        }
    }

    async function dismiss(a) {
        shown = shown.filter((x) => x.id !== a.id);
        try {
            const response = await api(`/api/announcements/${a.id}/dismiss`, { method: 'POST' });
            if (!response.ok) {
                const result = await response.json().catch(() => ({}));
                toast.error(result.error || 'Could not close the announcement. Please try again.');
                load();
            }
        } catch {
            load();
        }
    }

    onMount(() => {
        load();
        timer = setInterval(load, 5 * 60 * 1000);
    });
    onDestroy(() => clearInterval(timer));

    // Look again when moving to another page, so a new one shows up promptly.
    $: if ($page.url.pathname !== lastPath) {
        if (lastPath) load();
        lastPath = $page.url.pathname;
    }
</script>

{#each shown as a (a.id)}
    <div class="alert {TONE[a.severity] || 'alert-info'} d-print-none mb-3" class:alert-dismissible={a.severity !== 'urgent'} role={a.severity === 'urgent' ? 'alert' : 'status'}>
        <div class="d-flex gap-2">
            <svelte:component this={ICON[a.severity] || IconInfo} size={20} class="icon alert-icon flex-shrink-0" />
            <div class="min-w-0">
                <h4 class="alert-title mb-1">
                    {a.title}{#if a.lab}<span class="fw-normal text-secondary"> · {a.lab}</span>{/if}
                </h4>
                {#if a.body}<div class="announcement-body text-secondary">{a.body}</div>{/if}
                <a class="small" href="/announcements?id={a.id}">See all announcements</a>
            </div>
        </div>
        {#if a.severity !== 'urgent'}
            <button type="button" class="btn-close" aria-label="Close this announcement" on:click={() => dismiss(a)}></button>
        {/if}
    </div>
{/each}

<style>
    .announcement-body {
        white-space: pre-line;
        overflow-wrap: anywhere;
        max-height: 8.5em;
        overflow: hidden;
    }

    .min-w-0 {
        min-width: 0;
    }
</style>
