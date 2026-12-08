// One toast for the whole site, drawn by ui/Toast.svelte in the shell.
//
//     import { toast } from '$lib/toast.js';
//     toast.success('Saved');
//     toast.error(result.error || 'Could not save. Please try again.');
//
// It floats at the bottom of the screen (the .toast-msg style in theme.css)
// and goes away by itself. Older pages still draw their own
// <div class="toast-msg">; new pages use this instead.

import { writable } from 'svelte/store';

/** @type {import('svelte/store').Writable<{text: string, type: 'success'|'error'} | null>} */
export const current = writable(null);

let timer;

/**
 * Show text as a 'success' or 'error' toast for ms milliseconds.
 * @param {string} text
 * @param {'success'|'error'} [type]
 * @param {number} [ms]
 */
export function showToast(text, type = 'success', ms = 6000) {
    clearTimeout(timer);
    current.set(text ? { text, type } : null);
    if (text) timer = setTimeout(() => current.set(null), ms);
}

export function clearToast() {
    clearTimeout(timer);
    current.set(null);
}

export const toast = {
    success: (/** @type {string} */ text, /** @type {number} */ ms) => showToast(text, 'success', ms),
    error: (/** @type {string} */ text, /** @type {number} */ ms) => showToast(text, 'error', ms),
    clear: clearToast
};
