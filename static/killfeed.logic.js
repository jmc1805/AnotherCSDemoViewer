/**
 * killfeed.logic.js - which kills the in-canvas feed shows, and how opaque.
 * Pure (no DOM, no canvas), used by static/killfeed.js and unit-tested by
 * test/killfeed.logic.test.mjs.
 *
 * A kill can carry `focus: true` - on the analyser, a kill a search result
 * put on the map (AnalyserFlowLogic.feedFocus). A focused kill:
 *   - keeps its slot: when more kills are in the fade window than the feed
 *     has rows, unrelated kills give way first, so with ten rounds overlaid
 *     the one searched for is not pushed out by kills from other rounds;
 *   - holds longer: fully opaque for holdTicks + focusExtraTicks, then fades
 *     over the same span an ordinary row does.
 * Everything else behaves exactly as before - with no focused kill in view
 * the result is identical to the old newest-maxRows scan.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.KillFeedLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    /** Opaque window and end of fade for one kill, in ticks after it. */
    function windowOf(k, o) {
        const extra = k.focus ? (o.focusExtraTicks || 0) : 0;
        return { hold: o.holdTicks + extra, fade: o.fadeTicks + extra };
    }

    /** Opacity of kill `k` at `tick` (0 once faded, or before it happened). */
    function alphaAt(k, tick, o) {
        const age = tick - k.tick;
        if (age < 0) return 0;
        const w = windowOf(k, o);
        if (age <= w.hold) return 1;
        return Math.max(0, 1 - (age - w.hold) / (w.fade - w.hold));
    }

    /**
     * The rows to draw at `tick`, oldest first, at most o.maxRows.
     * @param {Array<{tick:number, focus?:boolean}>} kills ascending by tick
     */
    function pickRows(kills, tick, o) {
        if (!kills || !kills.length) return [];
        const longest = o.fadeTicks + (o.focusExtraTicks || 0);
        const live = [];                      // indices, newest first
        for (let i = kills.length - 1; i >= 0; i--) {
            const age = tick - kills[i].tick;
            if (age < 0) continue;
            if (age > longest) break;
            if (alphaAt(kills[i], tick, o) > 0) live.push(i);
        }
        let picked = live;
        if (live.length > o.maxRows) {
            const focused = live.filter(i => kills[i].focus).slice(0, o.maxRows);
            const others = live.filter(i => !kills[i].focus).slice(0, o.maxRows - focused.length);
            picked = focused.concat(others);
        }
        // Input order, not tick order: two kills on one tick keep the order
        // the caller gave them, exactly as the old scan-and-reverse did.
        return picked.sort((a, b) => a - b).map(i => kills[i]);
    }

    return { pickRows, alphaAt, windowOf };
}));
