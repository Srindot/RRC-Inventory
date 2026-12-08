<script>
    // Scans QR codes with the camera.
    //
    //     <QrScanner on:scan={(e) => open(tagFromScan(e.detail.text))} />
    //
    // Uses the browser's BarcodeDetector where there is one (Chrome on
    // Android) and the jsQR library elsewhere (iPhones, Firefox). Stops after
    // the first code unless `continuous`; in continuous mode the same code is
    // reported again only after a pause, so a held-up label counts once.
    //
    // Browsers only allow the camera on HTTPS (or localhost): on a plain
    // http:// address this shows a message instead, so always offer a way to
    // type the tag as well.
    import { createEventDispatcher, onDestroy, onMount } from 'svelte';
    import IconCameraOff from '@tabler/icons-svelte-runes/icons/camera-off';

    /** Scanning while true; set false to pause and release the camera */
    export let active = true;
    /** Keep scanning after a code is found (stock-takes) */
    export let continuous = false;
    /** Called with the code's text, for runes pages (or use on:scan) */
    export let onscan = null;
    /** Read out to screen readers */
    export let label = 'Camera view for scanning a QR code';

    const dispatch = createEventDispatcher();
    const REPEAT_AFTER = 2500; // ms before the same code counts again

    let video;
    let canvas;
    let stream = null;
    let error = '';
    let starting = false;
    let mounted = false;
    let loopTimer;
    let detector = null;
    let jsQR = null;
    let last = { text: '', at: 0 };

    onMount(() => {
        mounted = true;
        if (active) start();
    });
    onDestroy(() => {
        mounted = false;
        stop();
    });

    $: if (mounted) active ? start() : stop();

    async function start() {
        if (stream || starting) return;
        error = '';
        if (!navigator.mediaDevices?.getUserMedia) {
            error = window.isSecureContext
                ? "This browser can't use the camera. Type the tag instead."
                : 'The camera only works over a secure (https://) connection. Type the tag instead.';
            return;
        }
        starting = true;
        try {
            stream = await navigator.mediaDevices.getUserMedia({ video: { facingMode: { ideal: 'environment' } }, audio: false });
            if (!mounted || !active) {
                stop();
                return;
            }
            video.srcObject = stream;
            await video.play().catch(() => {});
            await pickDecoder();
            loop();
        } catch (/** @type {any} */ e) {
            stop();
            error =
                e?.name === 'NotAllowedError'
                    ? "Camera access is blocked. Allow it in your browser's site settings, or type the tag instead."
                    : e?.name === 'NotFoundError'
                      ? 'No camera was found on this device. Type the tag instead.'
                      : 'Could not start the camera. Type the tag instead.';
        } finally {
            starting = false;
        }
    }

    function stop() {
        clearTimeout(loopTimer);
        stream?.getTracks().forEach((t) => t.stop());
        stream = null;
        if (video) video.srcObject = null;
    }

    async function pickDecoder() {
        if (detector || jsQR) return;
        try {
            const BarcodeDetector = /** @type {any} */ (window).BarcodeDetector;
            if (BarcodeDetector) {
                const formats = await BarcodeDetector.getSupportedFormats();
                if (formats.includes('qr_code')) {
                    detector = new BarcodeDetector({ formats: ['qr_code'] });
                    return;
                }
            }
        } catch {
            // fall through to jsQR
        }
        const mod = await import('jsqr');
        jsQR = mod.default || mod;
    }

    async function decode() {
        if (!video || video.readyState < 2 || !video.videoWidth) return '';
        if (detector) {
            const codes = await detector.detect(video).catch(() => []);
            return codes[0]?.rawValue || '';
        }
        // jsQR works on pixels; a smaller frame is plenty and much faster.
        const scale = Math.min(1, 640 / Math.max(video.videoWidth, video.videoHeight));
        const w = Math.round(video.videoWidth * scale);
        const h = Math.round(video.videoHeight * scale);
        canvas.width = w;
        canvas.height = h;
        const ctx = canvas.getContext('2d', { willReadFrequently: true });
        ctx.drawImage(video, 0, 0, w, h);
        const found = jsQR(ctx.getImageData(0, 0, w, h).data, w, h, { inversionAttempts: 'dontInvert' });
        return found?.data || '';
    }

    async function loop() {
        if (!stream) return;
        const text = await decode();
        if (text) {
            const now = Date.now();
            if (text !== last.text || now - last.at > REPEAT_AFTER) {
                last = { text, at: now };
                dispatch('scan', { text });
                onscan?.(text);
                if (!continuous) {
                    active = false;
                    stop();
                    return;
                }
            } else {
                last.at = now;
            }
        }
        loopTimer = setTimeout(loop, 150);
    }
</script>

<div class="scanner">
    {#if error}
        <div class="empty py-4">
            <div class="empty-icon"><IconCameraOff size={48} class="icon" /></div>
            <p class="empty-subtitle text-secondary" role="alert">{error}</p>
        </div>
    {:else}
        <div class="viewport ratio ratio-4x3" class:paused={!active}>
            <!-- svelte-ignore a11y_media_has_caption -->
            <video bind:this={video} playsinline muted aria-label={label}></video>
            <div class="finder" aria-hidden="true"></div>
        </div>
        {#if !active}
            <div class="text-secondary small mt-2">Scanner paused</div>
        {/if}
    {/if}
    <canvas bind:this={canvas} hidden></canvas>
</div>

<style>
    .viewport {
        overflow: hidden;
        border-radius: var(--tblr-border-radius-lg, 8px);
        background: var(--rp-base);
        border: 1px solid var(--tblr-border-color);
    }

    .viewport video {
        width: 100%;
        height: 100%;
        object-fit: cover;
    }

    .viewport.paused video {
        opacity: 0.4;
    }

    /* A square to aim at */
    .finder {
        position: absolute;
        top: 50%;
        left: 50%;
        transform: translate(-50%, -50%);
        width: 55%;
        height: auto;
        aspect-ratio: 1;
        border: 3px solid var(--rp-iris);
        border-radius: 12px;
        box-shadow: 0 0 0 100vmax rgba(0, 0, 0, 0.25);
    }
</style>
