/**
 * analyserflow.logic.js - what the Multi Round Analyser's flow strip and its
 * empty-map card say (drawn by static/multi.js).
 *
 * The page has four parts that users could not connect: WHICH matches (the
 * scope bar), WHAT to find (the Find tab), the RESULTS (a list below the map
 * and the playback bar, usually off-screen) and what is ON THE MAP (rounds,
 * only ever put there by an explicit overlay). A query never touches the map by
 * itself, so someone who filtered and watched the canvas saw nothing happen.
 * The strip states each step's live value, and marks the step that is waiting
 * on the user as `next`.
 *
 * Pure (no DOM), so the wording and the state rules are unit-tested under node
 * (test/analyserflow.logic.test.mjs).
 *
 * States: 'done' (this step has an answer), 'next' (this is where to go now),
 * 'warn' (it has an answer and the answer is "nothing"), 'idle' (not reached).
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory(require('./fmt.logic.js'));
    else root.AnalyserFlowLogic = factory(root.FmtLogic);
}(typeof self !== 'undefined' ? self : this, function (Fmt) {
    'use strict';

    const num = n => (Fmt && Fmt.num) ? Fmt.num(n) : String(n);
    const plural = (n, word) => `${num(n)} ${word}${n === 1 ? '' : 's'}`;

    /**
     * How many distinct rounds a set of result rows puts on the map. The
     * overlay's unit is a whole round, so 40 kills from 12 rounds are 12
     * rounds - which is what a button offering to overlay them must say.
     *
     * With `map`, only rows on that (canonical) map count: the canvas draws one
     * radar and the overlay skips every other map, so under an all-maps scope
     * the unfiltered count promised rounds that never arrive.
     * @param {Array<{match: string, round: ?number, map?: string}>} rows
     * @param {string} [map]  canonical map the canvas draws
     * @returns {number}
     */
    function roundCount(rows, map) {
        const seen = new Set();
        (rows || []).forEach(r => {
            if (!r || r.round == null) return;
            if (map && r.map && r.map !== map) return;
            seen.add(r.match + ':' + r.round);
        });
        return seen.size;
    }

    /**
     * The three live steps after the scope (step 1 is the scope bar itself).
     * @param {Object} s
     * @param {string}  s.describe        QueryLogic.describe(spec) - the question
     * @param {number}  s.conditionCount  filters beyond the unit
     * @param {?Object} s.results         {total, rows} of the last query, null before one lands
     * @param {number}  s.overlayRounds   rounds currently on the map
     * @param {boolean} s.heatOn          result heatmap painted on the map
     * @returns {{find: Object, results: Object, map: Object}} each {text, state, title}
     */
    function steps(s) {
        s = s || {};
        const res = s.results || null;
        const total = res ? (res.total || 0) : 0;
        const rounds = s.overlayRounds || 0;

        const find = {
            text: s.describe || 'everything',
            state: s.conditionCount ? 'done' : 'idle',
            title: 'The question. Filters the results list - it does not change the map by itself.',
        };

        const results = !res
            ? { text: 'searching…', state: 'idle' }
            : total
                ? { text: plural(total, 'moment'), state: 'done' }
                : { text: 'nothing matches', state: 'warn' };
        results.title = 'Every moment that answers the question - listed below the map.';

        let map;
        if (rounds) {
            map = { text: plural(rounds, 'round') + (s.heatOn ? ' + heatmap' : ''), state: 'done' };
        } else if (s.heatOn) {
            map = { text: 'heatmap', state: 'done' };
        } else if (total) {
            map = { text: 'empty - overlay results', state: 'next' };
        } else {
            map = { text: 'empty', state: 'idle' };
        }
        map.title = 'What is drawn on the map. Rounds get here from a result\'s + overlay, '
                  + '+ Overlay all, or by hand in the Map rounds tab.';

        return { find, results, map };
    }

    /**
     * The card over an empty map: whether it shows, and which ways out it can
     * honestly offer.
     * The round count is only ever what the overlay will really add: rounds
     * on the canvas's map, from the rows the query returned (a truncated
     * result says so rather than implying every hit was counted).
     * @param {Object} s  {results, overlayRounds, heatOn} as for steps(), plus
     * @param {string} [s.map]       canonical map the canvas draws
     * @param {string} [s.mapLabel]  its display name
     * @returns {{show: boolean, overlayRounds: number, canHeat: boolean, text: string}}
     */
    function emptyCard(s) {
        s = s || {};
        const res = s.results || null;
        const show = !(s.overlayRounds > 0) && !s.heatOn;
        const total = res ? (res.total || 0) : 0;
        const rows = (res && res.rows) || [];
        const here = rows.filter(r => r && (!s.map || !r.map || r.map === s.map));
        const n = total ? roundCount(here) : 0;
        const canHeat = here.some(r => typeof r.x === 'number' && typeof r.y === 'number');
        const where = s.mapLabel || 'this map';
        let text;
        if (n) {
            const from = rows.length < total
                ? `The first ${plural(rows.length, 'result')} of ${num(total)}`
                : `Your ${plural(total, 'result')}`;
            text = `${from} happened in ${plural(n, 'round')} on ${where}. `
                 + 'Put them on the map to replay them together, or paint where they happened.';
        } else if (total) {
            text = `None of your results are on ${where}, and the map draws ${where} only. `
                 + 'Pick another map in step 1, or pick rounds by hand.';
        } else {
            text = 'The map replays rounds. Find moments on the right and put their rounds here, '
                 + 'or pick rounds by hand.';
        }
        return { show, overlayRounds: n, canHeat, text };
    }

    /**
     * The few presets the Find tab leads with. Twenty-plus buttons as the
     * first thing on the page was a wall, not a starting point, so the rest
     * sit behind one "more" chip. One per kind of question: an opening duel,
     * a trade, a weapon, a clutch, a pair of players. The server's PRESETS
     * list itself is unchanged (it is pinned by a recorded-oracle test).
     */
    const FEATURED_PRESETS = ['opening_lost', 'untraded_deaths', 'awp_kills', 'clutches', 'nemesis'];

    /**
     * Split the server's presets into the featured few and the rest, both in
     * server order. Featured ids the server no longer ships are skipped, and
     * if none survive, the first five lead instead - so a renamed preset
     * degrades to "some questions", never to none.
     * @param {Array<{id: string}>} presets
     * @param {string[]} [featured]
     * @returns {{top: Array, rest: Array}}
     */
    function splitPresets(presets, featured) {
        const list = presets || [];
        const want = new Set(featured || FEATURED_PRESETS);
        let top = list.filter(p => want.has(p.id));
        if (!top.length) top = list.slice(0, FEATURED_PRESETS.length);
        const inTop = new Set(top);
        return { top, rest: list.filter(p => !inTop.has(p)) };
    }

    /**
     * Where each matched moment sits on the playback timeline.
     *
     * The timeline is round-relative: 0 is each round's own start and the end
     * is the longest overlaid round (`maxLen`). A moment outside its round's
     * drawn span (before the freeze end while freeze time is hidden, or past
     * the round end) is dropped rather than pinned to an edge, where it would
     * mark a time nothing happened. Duplicates (one moment reached twice) draw
     * once.
     * @param {Array<{key: string, tick: number, t0: number, len: number}>} moments
     *        `t0`/`len` are that round's drawn start and length
     * @param {number} maxLen
     * @returns {Array<{key: string, rel: number, frac: number}>} sorted by rel
     */
    function timelineMarks(moments, maxLen) {
        if (!(maxLen > 0)) return [];
        const seen = new Set();
        const out = [];
        (moments || []).forEach(m => {
            if (!m || typeof m.tick !== 'number' || typeof m.t0 !== 'number') return;
            const rel = m.tick - m.t0;
            if (rel < 0 || rel > (m.len ?? maxLen) || rel > maxLen) return;
            // Kind is part of the identity: a duel query returns a kill and its
            // death row on the same tick of the same round, and those are two
            // different things to mark, not one reached twice.
            const id = m.key + '@' + rel + '@' + (m.kind || '');
            if (seen.has(id)) return;
            seen.add(id);
            out.push(Object.assign({}, m, { rel, frac: rel / maxLen }));
        });
        return out.sort((a, b) => a.rel - b.rel);
    }

    // The timeline legend (grouping marks by kind, round or match) lives in
    // static/timeline.logic.js's legendGroups, beside the replayer's.

    /** A moment kind as a CSS-safe token (`var(--kind-<kind>)`, a class) -
     *  kinds come from the server, so anything outside [a-z_] is dropped. */
    function kindToken(kind) {
        return String(kind || '').toLowerCase().replace(/[^a-z_]/g, '') || 'moment';
    }

    /**
     * Which of the Find tab's one-click flags mean anything for these rows.
     *
     * The flags are duel attributes (headshot, wallbang, opening...) and most
     * moment kinds never carry them - on a flash, round or execute query 8 of
     * the 10 flags matched nothing either way, so one click emptied the
     * result. The field registry has no per-unit applicability (and is pinned
     * by a recorded-oracle test), so the rows answer it: a flag is offered
     * when some row carries that attribute at all, true or false. A flag
     * already in the query is always offered, or it could not be cleared -
     * which matters most exactly when it has just emptied the result.
     * @param {Array<{attrs?: Object}>} rows  the current result rows
     * @param {string[]} flags   candidate flag names (each `attrs.<name>`)
     * @param {function(string): boolean} [active]  is this flag in the query?
     * @returns {string[]} the applicable flags, in the order given
     */
    function flagsFor(rows, flags, active) {
        const present = new Set();
        (rows || []).forEach(r => {
            const a = r && r.attrs;
            if (!a) return;
            (flags || []).forEach(k => { if (a[k] !== undefined && a[k] !== null) present.add(k); });
        });
        return (flags || []).filter(k => present.has(k) || (active && active(k)));
    }

    /**
     * The players a result row is ABOUT - who the map must draw when
     * the row's round is put on it. Usually the row's own subject; a moment
     * made by several players with no single subject (an execute) names them
     * in `attrs.players` instead.
     * @param {{player?: string, attrs?: {players?: string[]}}} row
     * @returns {string[]}
     */
    function momentPlayers(row) {
        if (!row) return [];
        if (row.player) return [row.player];
        const ps = row.attrs && row.attrs.players;
        return Array.isArray(ps) ? ps.filter(p => typeof p === 'string' && p) : [];
    }

    /**
     * Everyone a result row names as taking part - whose name label the map
     * keeps under Names: Auto once several rounds are overlaid:
     *   - the subject (momentPlayers);
     *   - the other side: `other` when the moment has one (the victim of a
     *     kill, the killer of a death, the enemy of a trade, support or
     *     crossfire), else `attrs.opps` (a multi-kill's victims, the
     *     opponents a clutch faced, the enemies a flash blinded or an HE or
     *     molotov hurt). `other` wins where both exist: a death's `opps` also
     *     carries the killer's assister, who is not what the row is about;
     *   - the teammate it was shared with (`attrs.partner`).
     * Never `attrs.mates`: teammates caught in a flash or credited with an
     * assist are bystanders. Checked against every kind in the corpus.
     * @param {{player?: string, other?: string, attrs?: Object}} row
     * @returns {string[]} distinct names, subject first
     */
    /**
     * When a result row's names are "of interest": its own clip window
     * (`start_tick`..`end_tick` - a kill's 3.5 s lead-in and short tail, the
     * window the 2D preview and the recorded clip show). A row without one
     * falls back to its tick. Naming a player for the whole round instead
     * made Names: Auto indistinguishable from All on any duel search, since
     * nearly everyone in a round kills or dies in it (a whole-match "kills"
     * overlay named 7 and 10 of the 10 players in its first two rounds).
     * @param {{tick?: number, start_tick?: number, end_tick?: number}} row
     * @returns {?{from: number, to: number}} absolute ticks, or null
     */
    function nameWindow(row) {
        if (!row) return null;
        const t = typeof row.tick === 'number' ? row.tick : null;
        const from = typeof row.start_tick === 'number' ? row.start_tick : t;
        const to = typeof row.end_tick === 'number' ? row.end_tick : t;
        return from == null || to == null ? null : { from: from, to: to };
    }

    /**
     * The names to label at absolute tick `tick`, from a round's recorded
     * entries [{names, from, to}] (one per result row).
     * @returns {Set<string>}
     */
    function namedAt(entries, tick) {
        const out = new Set();
        (entries || []).forEach(e => {
            if (tick >= e.from && tick <= e.to) e.names.forEach(n => out.add(n));
        });
        return out;
    }

    /**
     * The `t_into_round` condition a click or drag over the "When in the
     * round" histogram asks for: bins `i`..`j` of `nBins`, each `binS` wide.
     * The server's LAST bin also holds everything past it (aggregate.go clamps
     * the index), so a span reaching it is open-ended - `gte`, not a
     * `between` that would silently drop the stragglers it counted.
     * `between` is inclusive at both ends, so a moment at exactly a bin edge
     * (e.g. 25.00 s) also matches the span ending there - one tick in 320.
     * @returns {{op: string, v: number|number[]}}
     */
    function histSpan(i, j, nBins, binS) {
        const a = Math.min(i, j), b = Math.max(i, j);
        if (b >= nBins - 1) return { op: 'gte', v: a * binS };
        return { op: 'between', v: [a * binS, (b + 1) * binS] };
    }

    /**
     * Is histogram bin `i` inside the current `t_into_round` condition?
     * Overlap, not containment, so a range typed by hand (7-22 s) still lights
     * the bins it touches. A negated or unrecognised condition lights nothing.
     */
    function histBinSelected(cond, i, binS) {
        if (!cond) return false;
        const lo = i * binS, hi = (i + 1) * binS;
        if (cond.op === 'between' && Array.isArray(cond.v)) return lo < cond.v[1] && hi > cond.v[0];
        if (cond.op === 'gte' || cond.op === 'gt') return hi > cond.v;
        if (cond.op === 'lte' || cond.op === 'lt') return lo < cond.v;
        return false;
    }

    /** Does condition `cond` already ask exactly for `span`? (Click again to clear.) */
    function sameSpan(cond, span) {
        if (!cond || !span || cond.op !== span.op) return false;
        if (Array.isArray(span.v)) return Array.isArray(cond.v) && cond.v[0] === span.v[0] && cond.v[1] === span.v[1];
        return cond.v === span.v;
    }

    /**
     * Is kill `k` (absolute tick, attacker/victim names) one a search result
     * put on the map? True when one of the round's recorded entries
     * ({names, from, to}, the same ones Names: Auto reads) names BOTH its
     * killer and its victim and the kill falls inside that entry's window.
     * One rule covers every kind: a kill or death row is its own kill; a
     * multi-kill names the fragger and every victim across its window; a
     * clutch the clutcher and the opponents faced; a flash support the
     * teammate who converted it and the enemy; a crossfire the pair and the
     * enemy they killed. A suicide (no attacker) is never focused.
     */
    function feedFocus(k, entries) {
        if (!k || !k.attacker_name || !k.victim_name || !entries) return false;
        return entries.some(e => k.tick >= e.from && k.tick <= e.to
            && e.names.indexOf(k.attacker_name) >= 0 && e.names.indexOf(k.victim_name) >= 0);
    }

    function momentNames(row) {
        if (!row) return [];
        const out = momentPlayers(row).slice();
        const a = row.attrs || {};
        const side = (typeof row.other === 'string' && row.other) ? [row.other]
                   : (Array.isArray(a.opps) ? a.opps : []);
        side.concat([a.partner]).forEach(n => {
            if (typeof n === 'string' && n && out.indexOf(n) < 0) out.push(n);
        });
        return out;
    }

    return { roundCount, steps, emptyCard, splitPresets, timelineMarks, kindToken,
             flagsFor, momentPlayers, momentNames, nameWindow, namedAt,
             histSpan, histBinSelected, sameSpan, feedFocus, FEATURED_PRESETS };
}));
