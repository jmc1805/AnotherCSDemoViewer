/**
 * Unit tests for static/timeline.logic.js - what goes on the replayer's and
 * the analyser's timelines.  Run: node test/timeline.logic.test.mjs
 *
 * What matters: a marker lands where the old linear scan put it; a thrower's
 * side follows them across the halftime swap; a player nobody saw state a side
 * is drawn neutral rather than guessed; only bomb OUTCOMES are marked; and a
 * corrupt stored preference can't switch layers off.
 */
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const T = require('../static/timeline.logic.js');

let passed = 0, failed = 0;
const ok = (c, m) => { if (c) passed++; else { failed++; console.error('  ✗ FAIL:', m); } };
const eq = (a, b, m) => ok(a === b, `${m} (got ${JSON.stringify(a)}, want ${JSON.stringify(b)})`);

// ── fracOfTick: same answer as the old findIndex scan ─────────────────────────
{
    const ticks = [100, 132, 164, 196, 228];
    const linear = t => { let p = ticks.findIndex(x => x >= t); if (p === -1) p = ticks.length - 1; return p / (ticks.length - 1); };
    for (const t of [0, 100, 101, 132, 150, 228, 229, 99999])
        eq(T.fracOfTick(ticks, t), linear(t), `binary search agrees with the linear scan at ${t}`);
    eq(T.fracOfTick([5], 5), 0, 'a one-sample bar has no length');
    eq(T.fracOfTick([], 5), 0, 'an empty bar has no length');
    eq(T.indexOfTick(ticks, 150), 2, 'index is the first sample at or after the tick');
    eq(T.indexOfTick(ticks, 99999), 4, 'past the end clamps to the last sample');
}

// ── gridSeconds ───────────────────────────────────────────────────────────────
{
    eq(T.gridSeconds(20).join(), '5,10,15', 'a short span is labelled every 5 s, not at its end');
    eq(T.gridSeconds(115).join(), '15,30,45,60,75,90,105', '~2 min: every 15 s, at most 8 lines');
    ok(T.gridSeconds(600).length <= 8, 'a long span stays within the cap');
    eq(T.gridSeconds(0).length, 0, 'no span, no grid');
    eq(T.gridSeconds(12).join(), '5', 'a line too close to the end is dropped');
}

// ── sides ─────────────────────────────────────────────────────────────────────
const isSwapped = r => r > 12;
const roundAt = t => (t >= 13000 ? 13 : 1);
const data = {
    kills: [
        { tick: 500,   round_num: 1,  attacker_name: 'ann', attacker_side: 'ct', victim_name: 'tom', victim_side: 't' },
        { tick: 13500, round_num: 13, attacker_name: 'tom', attacker_side: 'ct', victim_name: 'ann', victim_side: 't' },
    ],
    shots: [{ tick: 600, player_name: 'sam', player_side: 'CT' }],
    flashes: [
        { tick: 700,   thrower_name: 'ann' },
        { tick: 13600, thrower_name: 'ann' },
        { tick: 800,   thrower_name: 'ghost' },
    ],
    smokes: [{ start_tick: 900, thrower_name: 'sam' }],
    he: [{ tick: 13700, thrower_name: 'tom' }],
    infernos: [{ start_tick: 1000, thrower_name: 'tom' }],
    bomb: [
        { tick: 1100, event: 'plant_begin', name: 'tom' },
        { tick: 1300, event: 'plant', name: 'tom', bombsite: 'A' },
        { tick: 1400, event: 'defuse_start', name: 'ann' },
        { tick: 1700, event: 'defuse', name: 'ann', bombsite: 'A' },
        { tick: 1800, event: 'drop', name: 'tom' },
        { tick: 14000, event: 'detonate', bombsite: 'B' },
    ],
};
{
    const fh = T.firstHalfSides(data, roundAt, isSwapped);
    eq(fh.get('ann'), 'ct', 'ann starts CT');
    eq(fh.get('tom'), 't', 'a second-half CT kill still says tom started T');
    eq(fh.get('sam'), 'ct', 'shots count, case-insensitively');
    eq(T.sideAt(fh, 'ann', 13, isSwapped), 't', 'ann is T after the swap');
    eq(T.sideAt(fh, 'ghost', 1, isSwapped), null, 'a player never seen is unknown, not guessed');
}
{
    const ev = T.viewerEvents(data, { roundAt, isSwapped });
    const flashes = ev.filter(e => e.layer === 'flashes');
    eq(flashes.map(e => e.side).join(), 'ct,,t', 'flash side follows the thrower across halftime; unknown stays null');
    eq(ev.find(e => e.layer === 'smokes').side, 'ct', 'smoke reads start_tick');
    eq(ev.find(e => e.layer === 'molotovs').side, 't', 'molotov reads start_tick');
    eq(ev.find(e => e.layer === 'he').side, 'ct', 'second-half HE by a first-half T is CT');
    const bomb = ev.filter(e => e.layer === 'bomb');
    eq(bomb.map(e => e.shape).join(), 'bomb-plant,bomb-defuse,bomb-detonate', 'only plant, defuse and detonate');
    eq(bomb.map(e => e.side).join(), 't,ct,t', 'plant/detonate are T, defuse CT');
    ok(/tom planted at A/.test(bomb[0].title), 'plant title names who and where');
    const kills = ev.filter(e => e.layer === 'kills');
    eq(kills.map(e => e.side).join(), 'ct,ct', 'kills take the killer\'s side as recorded');
    ok(ev.every((e, i) => i === 0 || ev[i - 1].tick <= e.tick), 'events are sorted by tick');
    const c = T.layerCounts(ev);
    eq(c.flashes, 3, 'flash count'); eq(c.bomb, 3, 'bomb count'); eq(c.smokes, 1, 'smoke count');
    eq(T.viewerEvents({}, { roundAt, isSwapped }).length, 0, 'an old parse with no lists draws nothing');
}

// ── layerState ────────────────────────────────────────────────────────────────
{
    const d = T.layerState(null);
    eq(d.kills, true, 'kills on by default'); eq(d.smokes, false, 'smokes off by default');
    const s = T.layerState({ smokes: true, kills: false, bogus: true });
    eq(s.smokes, true, 'stored choice wins'); eq(s.kills, false, 'stored off wins');
    ok(!('bogus' in s), 'unknown stored keys are dropped');
    eq(T.layerState('garbage').kills, true, 'a corrupt value falls back to defaults');
    eq(T.layerState({ kills: 'no' }).kills, true, 'a non-boolean value is ignored');
}

// ── legendGroups ──────────────────────────────────────────────────────────────
{
    const marks = [
        { groups: { kind: 'flash', round: '0:3', match: '0' } },
        { groups: { kind: 'he',    round: '1:9', match: '1' } },
        { groups: { kind: 'flash', round: '0:3', match: '0' } },
        { groups: { kind: 'smoke', round: '0:5', match: '0' } },
    ];
    const order = { '0:5': 0, '0:3': 1, '1:9': 2, '0': 0, '1': 1 };
    const meta = (by, key) => ({ label: by + ':' + key, color: 'c' + key, order: order[key] });
    eq(T.legendGroups(marks, 'kind', meta).map(g => g.key + g.n).join(), 'flash2,he1,smoke1',
       'kinds: most frequent first');
    eq(T.legendGroups(marks, 'round', meta).map(g => g.key).join(), '0:5,0:3,1:9',
       'rounds: selection order, not frequency');
    eq(T.legendGroups(marks, 'match', meta).map(g => g.key + g.n).join(), '03,11',
       'matches: match order, with counts');
    eq(T.legendGroups(marks, 'kind', meta)[0].label, 'kind:flash', 'labels come from meta');
    eq(T.legendGroups([], 'kind', meta).length, 0, 'no marks, no legend');
}

console.log(`timeline.logic: ${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
