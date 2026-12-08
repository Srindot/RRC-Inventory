<script>
    // Your own emergency contact, on Your Account. Optional; only staff see
    // it, on the Who's In page, while you are signed in to a lab.
    import { onMount } from 'svelte';
    import { api } from '$lib/auth.js';
    import { toast } from '$lib/toast.js';
    import IconHeartbeat from '@tabler/icons-svelte-runes/icons/heartbeat';

    let contact = { name: '', relation: '', phone: '' };
    let loaded = false;
    let busy = false;

    onMount(async () => {
        try {
            const response = await api('/api/presence/me/emergency-contact');
            if (response.ok) {
                const c = await response.json();
                contact = { name: c.name || '', relation: c.relation || '', phone: c.phone || '' };
            }
        } catch {
            // leave the form empty
        } finally {
            loaded = true;
        }
    });

    async function save() {
        busy = true;
        try {
            const response = await api('/api/presence/me/emergency-contact', {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(contact)
            });
            const result = await response.json().catch(() => ({}));
            if (response.ok) toast.success(result.message || 'Saved');
            else toast.error(result.error || 'Could not save. Please try again.');
        } catch {
            toast.error('Could not reach the server. Check your connection.');
        } finally {
            busy = false;
        }
    }
</script>

<section class="card h-100">
    <div class="card-header">
        <h3 class="card-title d-flex align-items-center gap-2">
            <IconHeartbeat size={18} class="icon text-danger" /> Emergency Contact
        </h3>
    </div>
    <div class="card-body">
        <p class="text-secondary">Someone staff can call if something happens to you in the lab. It's optional, and only staff see it.</p>
        <form on:submit|preventDefault={save}>
            <div class="mb-3">
                <label class="form-label" for="ec-name">Name</label>
                <input id="ec-name" class="form-control" bind:value={contact.name} maxlength="100" disabled={!loaded} autocomplete="off" />
            </div>
            <div class="row g-2 mb-3">
                <div class="col-12 col-sm-5">
                    <label class="form-label" for="ec-relation">Relation</label>
                    <input id="ec-relation" class="form-control" bind:value={contact.relation} maxlength="50" placeholder="Parent, partner, friend" disabled={!loaded} />
                </div>
                <div class="col-12 col-sm-7">
                    <label class="form-label" for="ec-phone">Phone</label>
                    <input id="ec-phone" class="form-control" type="tel" bind:value={contact.phone} maxlength="30" disabled={!loaded} autocomplete="off" />
                </div>
            </div>
            <button class="btn btn-primary w-100" type="submit" disabled={busy || !loaded}>{busy ? 'Saving…' : 'Save emergency contact'}</button>
            <div class="form-hint mt-2">Clear both fields and save to remove it.</div>
        </form>
    </div>
</section>
