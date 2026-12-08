<script>
    // Draws the site-wide toast from lib/toast.js. Mounted once, in the shell.
    import { current } from '$lib/toast.js';
</script>

{#if $current}
    <div class="toast-msg {$current.type}" role={$current.type === 'error' ? 'alert' : 'status'}>{$current.text}</div>
{/if}
