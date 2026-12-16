/**
 * viewport.js - browser glue for the shared pan/zoom view transform.
 * Binds wheel-zoom-at-cursor, drag-to-pan
 * and double-click-to-reset on a canvas, and applies the transform to a 2D
 * context around world-space drawing. Pure math lives in viewport.logic.js.
 *
 * Wheel ownership (ViewportLogic.wheelIntent): a bare wheel zooms, except that
 * at the default view it is handed to the page while a page scroll is in
 * progress, when it would zoom out (a no-op there), or when the canvas fills
 * the window - so the page can always be scrolled past the map. Ctrl/Cmd/Shift
 * + wheel always zooms.
 *
 * Perf: no per-frame allocation - the transform is a single setTransform() call
 * per frame; interaction handlers only mutate the shared view object and ask the
 * caller to redraw. Reused verbatim by viewer.js and (later) multi.js.
 */
(function () {
    'use strict';
    const L = (typeof ViewportLogic !== 'undefined') ? ViewportLogic : null;

    // Map a DOM mouse/pointer event to canvas-internal (screen) coordinates,
    // accounting for CSS scaling of the fixed-resolution canvas buffer.
    function eventToCanvas(canvas, ev) {
        const r = canvas.getBoundingClientRect();
        return {
            x: (ev.clientX - r.left) * (canvas.width / r.width),
            y: (ev.clientY - r.top) * (canvas.height / r.height),
        };
    }

    // A transient "hold Ctrl to zoom" note, shown the first few times a wheel
    // event is handed back to the page. Created lazily inside the canvas's
    // positioned wrapper (#map-wrap on both canvas pages) so no page has to
    // add markup for it. Purely advisory - it never takes pointer events.
    function makeHint(canvas) {
        let el = null, timer = 0, shown = 0;
        function show() {
            if (shown >= HINT_MAX_SHOWS) return;
            const host = canvas.parentNode;
            if (!host) return;
            if (!el) {
                el = document.createElement('div');
                el.className = 'vp-zoom-hint';
                el.textContent = 'Hold Ctrl (or ⇧) and scroll to zoom';
                el.style.cssText = [
                    'position:absolute', 'left:50%', 'top:12px', 'transform:translateX(-50%)',
                    'padding:5px 11px', 'border-radius:999px', 'pointer-events:none',
                    'background:rgba(10,12,15,.86)', 'color:#c8d0dc',
                    'font-size:11px', 'letter-spacing:1px', 'white-space:nowrap',
                    'border:1px solid rgba(255,255,255,.14)', 'z-index:20',
                    'opacity:0', 'transition:opacity .18s',
                ].join(';');
                host.appendChild(el);
            }
            shown++;
            el.style.opacity = '1';
            clearTimeout(timer);
            timer = setTimeout(() => { if (el) el.style.opacity = '0'; }, 1400);
        }
        function destroy() {
            clearTimeout(timer);
            if (el && el.parentNode) el.parentNode.removeChild(el);
            el = null;
        }
        return { show, destroy };
    }

    // How many times the passthrough note is shown before it stops nagging.
    const HINT_MAX_SHOWS = 3;

    // Bind pan/zoom on `canvas` mutating `view`; calls onChange() after any change
    // (the caller redraws - needed while paused, harmless while playing). Returns
    // { unbind, isPanning() }.
    function bindPanZoom(canvas, view, onChange) {
        const ZOOM_STEP = 1.15;
        let panning = false, lastX = 0, lastY = 0, movedPx = 0;
        const hint = makeHint(canvas);

        // Ctrl/Cmd/Shift all mean "this wheel is a zoom".
        const zoomIntent = (ev) => ev.ctrlKey || ev.metaKey || ev.shiftKey;

        // When the page last scrolled - a wheel arriving inside the latch is
        // the tail of a page scroll that the cursor carried onto the map.
        let lastPageScroll = -Infinity;
        const onScroll = () => { lastPageScroll = performance.now(); };

        const onWheel = (ev) => {
            // preventDefault on EVERY wheel event would leave no way to scroll
            // the page back up past a map that fills a small window - the
            // whole page trapped behind the zoom - and requiring a modifier
            // at the default view would make the plain zoom undiscoverable.
            // wheelIntent keeps the bare-wheel zoom and gives the page every
            // wheel the map would otherwise trap.
            const box = canvas.getBoundingClientRect();
            const intent = L.wheelIntent(view, {
                modifier: zoomIntent(ev),
                zoomIn: ev.deltaY < 0,
                sinceScrollMs: performance.now() - lastPageScroll,
                canvasW: box.width, canvasH: box.height,
                viewportW: window.innerWidth, viewportH: window.innerHeight,
            });
            if (intent === 'hint') hint.show();
            if (intent !== 'zoom') return;
            ev.preventDefault();
            const p = eventToCanvas(canvas, ev);
            L.zoomAt(view, p.x, p.y, ev.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP);
            L.clampPan(view, canvas.width, canvas.height);
            onChange();
        };
        const onDown = (ev) => {
            if (ev.button !== 0) return;
            panning = true; movedPx = 0;
            lastX = ev.clientX; lastY = ev.clientY;
            canvas.style.cursor = 'grabbing';
            try { canvas.setPointerCapture(ev.pointerId); } catch (e) { /* older browsers */ }
        };
        const onMove = (ev) => {
            if (!panning) return;
            const r = canvas.getBoundingClientRect();
            const dx = (ev.clientX - lastX) * (canvas.width / r.width);
            const dy = (ev.clientY - lastY) * (canvas.height / r.height);
            movedPx += Math.abs(dx) + Math.abs(dy);
            lastX = ev.clientX; lastY = ev.clientY;
            L.panBy(view, dx, dy);
            L.clampPan(view, canvas.width, canvas.height);
            onChange();
        };
        const onUp = (ev) => {
            if (!panning) return;
            panning = false;
            canvas.style.cursor = 'grab';
            try { canvas.releasePointerCapture(ev.pointerId); } catch (e) { /* ignore */ }
        };
        const onDblClick = (ev) => { ev.preventDefault(); L.reset(view); onChange(); };

        window.addEventListener('scroll', onScroll, { passive: true });
        canvas.addEventListener('wheel', onWheel, { passive: false });
        canvas.addEventListener('pointerdown', onDown);
        canvas.addEventListener('pointermove', onMove);
        canvas.addEventListener('pointerup', onUp);
        canvas.addEventListener('pointercancel', onUp);
        canvas.addEventListener('dblclick', onDblClick);
        canvas.style.cursor = 'grab';

        return {
            isPanning: () => panning,
            // Whether the last press was a drag (vs a click) - lets callers that
            // also want click-to-select ignore the click at the end of a pan.
            didDrag: () => movedPx > 4,
            unbind() {
                window.removeEventListener('scroll', onScroll);
                canvas.removeEventListener('wheel', onWheel);
                canvas.removeEventListener('pointerdown', onDown);
                canvas.removeEventListener('pointermove', onMove);
                canvas.removeEventListener('pointerup', onUp);
                canvas.removeEventListener('pointercancel', onUp);
                canvas.removeEventListener('dblclick', onDblClick);
                canvas.style.cursor = '';
                hint.destroy();
            },
        };
    }

    // Set the 2D context transform for world-space drawing (background + entities).
    function apply(ctx, view) { ctx.setTransform(view.scale, 0, 0, view.scale, view.tx, view.ty); }
    // Reset to identity for screen-space HUD (killfeed, flash overlay, scoreboard).
    function clear(ctx) { ctx.setTransform(1, 0, 0, 1, 0, 0); }

    window.Viewport = { bindPanZoom, apply, clear, eventToCanvas };
}());
