/**
 * timeline.logic.js - what goes on a playback timeline, and where.
 *
 * Two timelines use it:
 *   - the 2D replayer's whole-match bar (static/viewer.js), which marks the
 *     match's events: kills by the killer's side, utility by the thrower's
 *     side, bomb plant / defuse / detonation;
 *   - the Multi Match Analyser's round-relative bar (static/multi.js), whose
 *     moment markers can be coloured by type, round or match, with a legend
 *     that groups them the same way.
 *
 * Pure (no DOM), dependency-free, node-tested (test/timeline.logic.test.mjs).
 *
 * On the replayer, COLOUR IS SIDE AND SHAPE IS TYPE. The user asked for kills
 * and flashes coloured by side, so colour cannot also say which kind of event
 * a marker is - the glyph does, and the layer chips draw each glyph so the
 * shapes are learnable.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.TimelineLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    /**
     * The replayer's layers, in legend order. Smokes default OFF: a match
     * throws ~200 of them, mostly the same executes every round, and on one
     * strip they bury the kills - they are one click away.
     */
    const LAYERS = [
        { key: 'kills',    label: 'Kills',    defaultOn: true },
        { key: 'flashes',  label: 'Flashes',  defaultOn: true },
        { key: 'smokes',   label: 'Smokes',   defaultOn: false },
        { key: 'he',       label: 'HE',       defaultOn: true },
        { key: 'molotovs', label: 'Molotovs', defaultOn: true },
        { key: 'bomb',     label: 'Bomb',     defaultOn: true },
    ];

    /** Which bomb events are drawn: outcomes only. plant_begin / the aborts
     *  are progress, drop / pickup are carrying - neither is a moment. */
    const BOMB_EVENTS = {
        plant:    { side: 't',  shape: 'bomb-plant',    verb: 'planted' },
        defuse:   { side: 'ct', shape: 'bomb-defuse',   verb: 'defused' },
        detonate: { side: 't',  shape: 'bomb-detonate', verb: 'exploded' },
    };

    const flip = s => (s === 'ct' ? 't' : s === 't' ? 'ct' : null);
    const normSide = s => {
        const v = String(s || '').toLowerCase();
        return v === 'ct' ? 'ct' : v === 't' ? 't' : null;
    };

    /**
     * Position of a tick on a bar whose samples are `sortedTicks` (ascending
     * numbers): the index of the first sample at or after the tick, over the
     * last index. Same answer the replayer's old linear `findIndex` gave, in
     * log time - it runs once per marker, and a match has ~150k samples and
     * ~1,000 markers.
     * @param {number[]} sortedTicks
     * @param {number} tick
     * @returns {number} 0..1
     */
    function fracOfTick(sortedTicks, tick) {
        const n = sortedTicks ? sortedTicks.length : 0;
        if (n < 2) return 0;
        return indexOfTick(sortedTicks, tick) / (n - 1);
    }

    /** The sample index a tick lands on: the first at or after it, clamped to
     *  the last. What a seek needs, where a marker needs the fraction. */
    function indexOfTick(sortedTicks, tick) {
        const n = sortedTicks ? sortedTicks.length : 0;
        let lo = 0, hi = n;                    // first index with value >= tick
        while (lo < hi) {
            const mid = (lo + hi) >> 1;
            if (sortedTicks[mid] < tick) lo = mid + 1; else hi = mid;
        }
        return Math.max(0, Math.min(lo, n - 1));
    }

    /**
     * Every player's FIRST-HALF side, from the events that state a side:
     * kills (both players, with the round) and shots (with a tick). Utility
     * rows name only the thrower, so this is how a flash learns whose it was.
     * A majority vote, not first-seen, so one odd row can't flip a player.
     * Mirrors the Go index's roster rule (moments.RosterSideMap).
     * @param {{kills?: Array, shots?: Array}} data
     * @param {(tick: number) => ?number} roundAt  round number at a tick
     * @param {(round: number) => boolean} isSwapped  sides swapped at a round?
     * @returns {Map<string, 'ct'|'t'>}
     */
    function firstHalfSides(data, roundAt, isSwapped) {
        const votes = new Map();
        const vote = (name, side, round) => {
            const s = normSide(side);
            if (!name || !s || round == null) return;
            const fh = isSwapped(round) ? flip(s) : s;
            let v = votes.get(name);
            if (!v) { v = { ct: 0, t: 0 }; votes.set(name, v); }
            v[fh]++;
        };
        for (const k of (data && data.kills) || []) {
            const r = k.round_num > 0 ? k.round_num : roundAt(k.tick);
            vote(k.attacker_name, k.attacker_side, r);
            vote(k.victim_name, k.victim_side, r);
        }
        for (const s of (data && data.shots) || []) {
            vote(s.player_name, s.player_side, roundAt(s.tick));
        }
        const out = new Map();
        for (const [name, v] of votes) {
            if (v.ct !== v.t) out.set(name, v.ct > v.t ? 'ct' : 't');
        }
        return out;
    }

    /** A player's side in a round, from their first-half side. null when the
     *  player was never seen stating a side - never a guess. */
    function sideAt(fhSides, name, round, isSwapped) {
        const fh = fhSides.get(name);
        if (!fh || round == null) return null;
        return isSwapped(round) ? flip(fh) : fh;
    }

    /**
     * The replayer's timeline events, normalised:
     * `{tick, layer, side: 'ct'|'t'|null, shape, round, title}`.
     * @param {Object} data  match JSON (kills, flashes, smokes, he, infernos,
     *        bomb, shots) - every list optional, old parses included
     * @param {Object} deps
     * @param {(tick: number) => ?number} deps.roundAt
     * @param {(round: number) => boolean} deps.isSwapped
     * @returns {Array} sorted by tick
     */
    function viewerEvents(data, deps) {
        const roundAt = deps.roundAt, isSwapped = deps.isSwapped;
        const fh = firstHalfSides(data, roundAt, isSwapped);
        const out = [];
        const tag = r => (r != null ? `R${r} · ` : '');

        for (const k of data.kills || []) {
            if (typeof k.tick !== 'number') continue;
            const r = k.round_num > 0 ? k.round_num : roundAt(k.tick);
            const who = k.attacker_name || 'world';
            out.push({
                tick: k.tick, layer: 'kills', shape: 'kill', round: r,
                side: normSide(k.attacker_side),
                title: `${tag(r)}${who} killed ${k.victim_name || '?'}`
                     + (k.weapon ? ` (${String(k.weapon).replace(/^weapon_/, '')}${k.headshot ? ', HS' : ''})` : ''),
            });
        }
        const util = (list, layer, shape, word, tickKey) => {
            for (const u of list || []) {
                const tick = u[tickKey];
                if (typeof tick !== 'number') continue;
                const r = u.round_num > 0 ? u.round_num : roundAt(tick);
                const name = u.thrower_name || '';
                out.push({
                    tick, layer, shape, round: r,
                    side: sideAt(fh, name, r, isSwapped),
                    title: `${tag(r)}${name || 'unknown'} · ${word}`,
                });
            }
        };
        util(data.flashes,  'flashes',  'flash',   'flash',   'tick');
        util(data.smokes,   'smokes',   'smoke',   'smoke',   'start_tick');
        util(data.he,       'he',       'he',      'HE',      'tick');
        util(data.infernos, 'molotovs', 'molotov', 'molotov', 'start_tick');

        for (const b of data.bomb || []) {
            const def = BOMB_EVENTS[b.event];
            if (!def || typeof b.tick !== 'number') continue;
            const r = roundAt(b.tick);
            const site = b.bombsite ? ` ${b.bombsite}` : '';
            out.push({
                tick: b.tick, layer: 'bomb', shape: def.shape, round: r, side: def.side,
                title: b.event === 'detonate'
                    ? `${tag(r)}bomb exploded${site ? ' at' + site : ''}`
                    : `${tag(r)}${b.name || '?'} ${def.verb}${site ? ' at' + site : ''}`,
            });
        }
        return out.sort((a, b) => a.tick - b.tick);
    }

    /** Events per layer - the numbers on the legend chips. Counted over ALL
     *  events, so a chip that is switched off still says what it would add. */
    function layerCounts(events) {
        const c = {};
        LAYERS.forEach(l => { c[l.key] = 0; });
        (events || []).forEach(e => { if (e.layer in c) c[e.layer]++; });
        return c;
    }

    /**
     * Which layers are on: the stored choice where there is one, the default
     * otherwise. A stored value that isn't an object (corrupt, an old shape)
     * is ignored rather than trusted, and an unknown key in it is dropped.
     * @param {*} stored  parsed localStorage value, or null
     * @returns {Object<string, boolean>}
     */
    function layerState(stored) {
        const out = {};
        const ok = stored && typeof stored === 'object' && !Array.isArray(stored);
        LAYERS.forEach(l => {
            out[l.key] = ok && typeof stored[l.key] === 'boolean' ? stored[l.key] : l.defaultOn;
        });
        return out;
    }

    /**
     * The analyser's legend: marks grouped by one dimension.
     *
     * Each mark carries `groups: {kind, round, match}` - its key in each
     * dimension - and `meta(by, key)` supplies `{label, color, order}`. Kinds
     * are listed most frequent first (which kind dominates is the question);
     * rounds and matches in their own order (selection order, match order -
     * the order the map and the round rail already use).
     * @param {Array<{groups: Object}>} marks
     * @param {'kind'|'round'|'match'} by
     * @param {(by: string, key: string) => {label: string, color: string, order?: number}} meta
     * @returns {Array<{key: string, n: number, label: string, color: string, order: number}>}
     */
    function legendGroups(marks, by, meta) {
        const byKey = new Map();
        (marks || []).forEach(m => {
            const key = String(m && m.groups ? m.groups[by] : '');
            if (!key) return;
            let g = byKey.get(key);
            if (!g) {
                const info = meta(by, key) || {};
                g = { key, n: 0, label: info.label || key, color: info.color || '',
                      order: info.order != null ? info.order : Infinity };
                byKey.set(key, g);
            }
            g.n++;
        });
        const out = [...byKey.values()];
        return by === 'kind'
            ? out.sort((a, b) => b.n - a.n || a.label.localeCompare(b.label))
            : out.sort((a, b) => a.order - b.order || a.label.localeCompare(b.label));
    }

    /**
     * Gridlines for a round-relative timeline of `maxSec` seconds: the
     * smallest "round" step (5 s, 10 s, 15 s, 30 s, 1 min, 2 min) that keeps
     * the bar to at most `maxLines` lines, so a 20 s span is labelled every
     * 5 s and a 2 min one every 15 s. 0 is never a line - it is the bar's
     * start - and nor is a line within half a step of the end, where its
     * label would crowd the edge.
     * @param {number} maxSec
     * @param {number} [maxLines=8]
     * @returns {number[]} seconds
     */
    function gridSeconds(maxSec, maxLines) {
        const cap = maxLines || 8;
        if (!(maxSec > 0)) return [];
        const steps = [5, 10, 15, 30, 60, 120];
        const step = steps.find(s => Math.floor(maxSec / s) <= cap) || steps[steps.length - 1];
        const out = [];
        for (let t = step; t <= maxSec - step / 2; t += step) out.push(t);
        return out;
    }

    // ── The replayer's round-zoomed band ────────────────────────────────────
    // The band shows one round, not the match: 19-30 rounds on one strip
    // collapsed each round's kills and utility into a few pixels of ticks.

    /**
     * The tick span the band shows for round `i`: from the round going live
     * (or from its start, when freeze time is shown) to the next round's
     * start, so the post-round seconds belong to the round that just ended.
     * `live` is the round clock's zero (freeze end).
     * @param {Array<{start?: number, freeze_end?: number, end?: number}>} rounds
     * @param {number} i
     * @param {{freeze?: boolean, lastTick?: number}} [opts]
     * @returns {?{from: number, to: number, live: number}}
     */
    function roundWindow(rounds, i, opts) {
        const o = opts || {};
        const r = rounds && rounds[i];
        if (!r) return null;
        const start = num(r.start), freezeEnd = num(r.freeze_end);
        const live = freezeEnd != null ? freezeEnd : start;
        const from = o.freeze ? (start != null ? start : live) : live;
        const next = rounds[i + 1];
        let to = next && num(next.start) != null ? num(next.start)
               : num(r.end) != null ? num(r.end) : num(o.lastTick);
        if (from == null || to == null) return null;
        if (to <= from) to = from + 1;
        return { from, to, live: live != null ? live : from };
    }

    const num = v => (typeof v === 'number' && isFinite(v) ? v : null);

    /** Index of the round a tick belongs to: the last round started at or
     *  before it (so post-round time stays with the round that ended), 0
     *  before the first round, -1 with no rounds. */
    function roundIndexAt(rounds, tick) {
        if (!rounds || !rounds.length) return -1;
        let lo = 0, hi = rounds.length - 1, ans = 0;
        while (lo <= hi) {
            const mid = (lo + hi) >> 1;
            const st = num(rounds[mid].start);
            if (st != null && st <= tick) { ans = mid; lo = mid + 1; } else hi = mid - 1;
        }
        return ans;
    }

    /** Where a tick sits on a band spanning sample indexes [fromIdx, toIdx],
     *  0..1, clamped - the round-scoped twin of fracOfTick. */
    function windowFrac(sortedTicks, fromIdx, toIdx, tick) {
        if (!(toIdx > fromIdx)) return 0;
        const f = (indexOfTick(sortedTicks, tick) - fromIdx) / (toIdx - fromIdx);
        return Math.max(0, Math.min(1, f));
    }

    /** Round clock: seconds since the round went live as "m:ss" ("-0:05" in
     *  freeze time). */
    function roundClock(tick, liveTick, tickrate) {
        const tr = tickrate || 64;
        const secs = Math.round((tick - liveTick) / tr);
        const a = Math.abs(secs);
        return (secs < 0 ? '-' : '') + Math.floor(a / 60) + ':' + String(a % 60).padStart(2, '0');
    }

    /** Which lane of the band a marker shape goes on. */
    function laneOf(shape) {
        if (String(shape).startsWith('bomb')) return 'bomb';
        return shape === 'kill' ? 'kills' : 'util';
    }

    return { LAYERS, BOMB_EVENTS, fracOfTick, indexOfTick, gridSeconds, firstHalfSides, sideAt, viewerEvents,
             layerCounts, layerState, legendGroups, roundWindow, roundIndexAt, windowFrac, roundClock, laneOf };
}));
