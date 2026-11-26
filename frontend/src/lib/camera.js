import { writable } from 'svelte/store';
import { getToken } from '$lib/auth.js';

// Camera frames for the printer cards, one object URL per printer id.
//
// Pointing an <img> straight at /snapshot and bumping a ?t= every two seconds
// shows a broken image whenever one fetch misses - and the printers drop their
// camera connection every few minutes, so misses are routine. Here each frame
// is fetched first and only swapped in once it has arrived, so a miss just
// leaves the last good picture up.
//
// Snapshots need a login (the cameras film the room), so the session token is
// sent, and nothing is fetched without one. Each frame's ETag goes back as
// If-None-Match: when the printer has not sent a new frame yet the server
// answers 304 with no body, instead of the same 90 KB again. Nothing is
// fetched while the tab is hidden.
export function cameraFeed() {
    let current = {};
    let destroyed = false;
    const frames = writable(current);
    const inFlight = new Set();
    const etags = {};

    async function load(id, token) {
        if (inFlight.has(id)) return;
        inFlight.add(id);
        try {
            /** @type {Record<string, string>} */
            const headers = { Authorization: `Bearer ${token}` };
            if (etags[id] && current[id]) headers['If-None-Match'] = etags[id];
            const response = await fetch(`/api/printers/${id}/snapshot`, { cache: 'no-store', headers });
            if (response.status === 304 || !response.ok) return;
            const blob = await response.blob();
            if (destroyed || blob.size === 0) return;

            etags[id] = response.headers.get('ETag') || '';
            const old = current[id];
            current = { ...current, [id]: URL.createObjectURL(blob) };
            frames.set(current);
            if (old) URL.revokeObjectURL(old);
        } catch (e) {
            // Keep showing the last frame; the next refresh tries again
        } finally {
            inFlight.delete(id);
        }
    }

    // Fetch a fresh frame for every printer whose camera is up
    function refresh(printers) {
        if (destroyed || (typeof document !== 'undefined' && document.hidden)) return;
        const token = getToken();
        if (!token) return;
        for (const printer of printers) {
            if (printer.camera_online) load(printer.id, token);
        }
    }

    function destroy() {
        destroyed = true;
        for (const url of Object.values(current)) URL.revokeObjectURL(url);
        current = {};
        frames.set(current);
    }

    return { subscribe: frames.subscribe, refresh, destroy };
}
