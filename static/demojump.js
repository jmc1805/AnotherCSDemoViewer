/**
 * demojump.js - the "open this moment in CS2" button behaviour.
 *
 * POSTs /demo/watch, which launches the original .dem in CS2 - plain, with no
 * HLAE and nothing injected - and then drives the game to the moment over its
 * own console socket, with a key bind as the fallback (see internal/cliprecord's
 * watch mode). Four callers share it: the match page's kill log, its Highlights rows, its
 * Overwatch moment rows, and the 2D replayer's control bar - so the
 * disabled-while-launching handling and the result message live here once
 * instead of four times.
 *
 * The result is a transient toast rather than inline text: the replayer's
 * control bar has nowhere to put a message, and a launch takes a few seconds
 * during which the page the user clicked from may well be scrolled away.
 *
 * The POST only starts the jump. Its reply carries a job id, and the toast
 * follows GET /demo/watch/status/<id> until CS2 itself confirms the seek
 * (✓) or the server gives up (✗, with what to do in game). The POST's own
 * message is only the intention, so it is never shown as the result.
 *
 *   DemoJump.launch({ match, tick, focusPlayer, button })
 *
 * Pages own the button markup and styling (each of the four matches its own
 * surrounding controls); this module only disables it while in flight.
 */
const DemoJump = (() => {
    'use strict';

    let toastEl = null;
    let toastTimer = null;

    // The launch reply only says what is being attempted; the job behind it
    // says how it went, once CS2 itself has confirmed the jump (or not). The
    // toast follows the newest click's job - an older one a newer click
    // superseded stops quietly.
    const POLL_MS = 1500;
    const POLL_GIVE_UP_MS = 10 * 60 * 1000;   // the server always ends a job well before this
    let activeJob = null;

    function follow(jobId, startedAt) {
        if (activeJob !== jobId) return;
        if (Date.now() - startedAt > POLL_GIVE_UP_MS) return;
        fetch('/demo/watch/status/' + encodeURIComponent(jobId))
            .then(r => r.json())
            .then(d => {
                if (activeJob !== jobId) return;
                if (!d.ok || d.state === 'superseded') return;   // forgotten, or replaced
                const done = d.state === 'done', failed = d.state === 'failed';
                toast((done ? '✓ ' : failed ? '✗ ' : '⏳ ') + d.message, failed, !(done || failed));
                if (!(done || failed)) setTimeout(() => follow(jobId, startedAt), POLL_MS);
            })
            .catch(() => setTimeout(() => follow(jobId, startedAt), POLL_MS * 2));
    }

    // sticky: an in-progress message stays up until the next update replaces it.
    function toast(message, isError, sticky) {
        if (!toastEl) {
            toastEl = document.createElement('div');
            toastEl.className = 'demojump-toast';
            // Inline so every page gets it without importing a stylesheet -
            // there are only two states and they never vary per page.
            toastEl.style.cssText = 'position:fixed;right:18px;bottom:18px;z-index:9999;'
                + 'max-width:min(420px,80vw);padding:10px 14px;border-radius:var(--radius-md);'
                + "font-family:var(--font-mono);font-size:12px;line-height:1.5;"
                + 'background:#111820;border:1px solid #253045;color:#c8d4e0;'
                + 'box-shadow:0 6px 24px rgba(0,0,0,.5);cursor:pointer';
            toastEl.addEventListener('click', () => { toastEl.style.display = 'none'; });
            document.body.appendChild(toastEl);
        }
        toastEl.style.display = '';
        toastEl.style.borderColor = isError ? '#ff4455' : '#253045';
        toastEl.style.color = isError ? '#ff8892' : '#c8d4e0';
        toastEl.textContent = message;
        clearTimeout(toastTimer);
        if (sticky) return;
        // Errors are the ones worth reading (usually "not configured" with a
        // pointer to Settings, or what to do in game when a jump failed), so
        // they linger; a success message is just an acknowledgement.
        toastTimer = setTimeout(() => { toastEl.style.display = 'none'; },
                                isError ? 15000 : 9000);
    }

    function launch(opts) {
        const { match, tick, focusPlayer, button } = opts || {};
        if (!match || tick == null) return;
        if (button) {
            if (button.disabled) return;
            button.disabled = true;
            button.dataset.label = button.dataset.label || button.textContent;
            button.textContent = '⏳ starting…';
        }
        const done = () => {
            if (!button) return;
            button.disabled = false;
            button.textContent = button.dataset.label;
        };
        fetch('/demo/watch', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ match, tick: Math.max(0, Math.round(tick)),
                                   focus_player: focusPlayer || '' }),
        })
            .then(r => r.json())
            .then(d => {
                const id = d.ok ? (d.job_id || null) : null;
                activeJob = id;
                toast(d.ok ? '⏳ ' + d.message : d.error, !d.ok, !!id);
                if (id) { const t0 = Date.now(); setTimeout(() => follow(id, t0), POLL_MS); }
                done();
            })
            .catch(() => { activeJob = null; toast('Could not reach the server.', true); done(); });
    }

    return { launch, toast };
})();
