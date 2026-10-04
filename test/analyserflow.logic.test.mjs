/**
 * Unit tests for static/analyserflow.logic.js - the analyser's flow strip and
 * empty-map card.  Run: node test/analyserflow.logic.test.mjs
 *
 * What matters: the strip never claims the map shows something it doesn't,
 * the "next" marker lands on the map exactly when there are results and
 * nothing drawn (the moment users got lost), and the overlay count is ROUNDS,
 * not rows - the overlay's unit is a round.
 */
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const F = require('../static/analyserflow.logic.js');

let passed = 0, failed = 0;
const ok = (c, m) => { if (c) passed++; else { failed++; console.error('  ✗ FAIL:', m); } };
const eq = (a, b, m) => ok(a === b, `${m} (got ${JSON.stringify(a)}, want ${JSON.stringify(b)})`);

const rows = [
    { match: 'a.json', round: 3, x: 1, y: 2 },
    { match: 'a.json', round: 3, x: 5, y: 6 },
    { match: 'a.json', round: 4 },
    { match: 'b.json', round: 3 },
    { match: 'b.json', round: null },
];

// ── roundCount ────────────────────────────────────────────────────────────────
eq(F.roundCount(rows), 3, 'rows collapse to distinct match:round pairs');
eq(F.roundCount([]), 0, 'no rows, no rounds');
eq(F.roundCount(undefined), 0, 'absent rows are no rounds, not a throw');

// ── steps ─────────────────────────────────────────────────────────────────────
{
    const s = F.steps({ describe: 'kills', conditionCount: 0, results: null, overlayRounds: 0 });
    eq(s.find.state, 'idle', 'no filters: find is idle');
    eq(s.results.state, 'idle', 'before a query lands, results are idle');
    eq(s.map.state, 'idle', 'no results and nothing drawn: map idle, not "next"');
    eq(s.map.text, 'empty', 'the map says it is empty');
}
{
    const s = F.steps({ describe: 'AWP kills', conditionCount: 1,
                        results: { total: 1234, rows }, overlayRounds: 0 });
    eq(s.find.state, 'done', 'a filter makes find done');
    eq(s.find.text, 'AWP kills', 'find shows the question');
    eq(s.results.text, '1,234 moments', 'results count is en-US formatted');
    eq(s.map.state, 'next', 'results + empty map: the map is the next step');
}
{
    const s = F.steps({ results: { total: 1, rows } });
    eq(s.results.text, '1 moment', 'singular');
}
{
    const s = F.steps({ results: { total: 0, rows: [] } });
    eq(s.results.state, 'warn', 'zero matches warns');
    eq(s.map.state, 'idle', 'nothing to overlay is not a next step');
}
{
    const s = F.steps({ results: { total: 5, rows }, overlayRounds: 2 });
    eq(s.map.state, 'done', 'rounds drawn: map done');
    eq(s.map.text, '2 rounds', 'map counts rounds');
    eq(F.steps({ results: { total: 5, rows }, overlayRounds: 1, heatOn: true }).map.text,
       '1 round + heatmap', 'rounds and heatmap together');
    eq(F.steps({ results: { total: 5, rows }, heatOn: true }).map.state, 'done',
       'a heatmap alone is something on the map');
}

// ── emptyCard ─────────────────────────────────────────────────────────────────
{
    const c = F.emptyCard({ results: { total: 5, rows }, overlayRounds: 0 });
    eq(c.show, true, 'shows over an empty map');
    eq(c.overlayRounds, 3, 'offers the rounds the results came from');
    eq(c.canHeat, true, 'rows with positions can be painted');
    ok(/3 rounds/.test(c.text), 'text names the round count');
}
eq(F.emptyCard({ results: { total: 5, rows }, overlayRounds: 1 }).show, false, 'hidden once a round is drawn');
eq(F.emptyCard({ results: { total: 5, rows }, heatOn: true }).show, false, 'hidden under a heatmap');
{
    const c = F.emptyCard({ results: null });
    eq(c.overlayRounds, 0, 'nothing to overlay before a query');
    eq(c.canHeat, false, 'nothing to paint before a query');
}
eq(F.emptyCard({ results: { total: 2, rows: [{ match: 'a', round: 1 }] } }).canHeat, false,
   'rows without positions offer no heatmap');

// ── one radar: only this map's rounds are offered ─────────────────────────────
{
    const mixed = [
        { match: 'd.json', round: 1, map: 'de_dust2', x: 1, y: 1 },
        { match: 'd.json', round: 2, map: 'de_dust2' },
        { match: 'm.json', round: 1, map: 'de_mirage', x: 3, y: 3 },
    ];
    eq(F.roundCount(mixed, 'de_dust2'), 2, 'roundCount filters by map');
    eq(F.roundCount(mixed), 3, 'no map, no filter');
    const c = F.emptyCard({ results: { total: 3, rows: mixed }, map: 'de_dust2', mapLabel: 'Dust 2' });
    eq(c.overlayRounds, 2, 'the card offers only rounds the overlay will draw');
    ok(/on Dust 2/.test(c.text), 'names the map');
    const none = F.emptyCard({ results: { total: 1, rows: [mixed[2]] }, map: 'de_dust2', mapLabel: 'Dust 2' });
    eq(none.overlayRounds, 0, 'other-map results offer no overlay');
    eq(none.canHeat, false, 'nor a heatmap - it draws this map only');
    ok(/None of your results/.test(none.text), 'and says why');
    const trunc = F.emptyCard({ results: { total: 900, rows: mixed }, map: 'de_dust2' });
    ok(/first 3 results of 900/.test(trunc.text), 'a truncated result says it was truncated');
}

// ── splitPresets ──────────────────────────────────────────────────────────────
{
    const ps = ['a', 'opening_lost', 'b', 'awp_kills', 'c'].map(id => ({ id }));
    const s = F.splitPresets(ps);
    eq(s.top.map(p => p.id).join(), 'opening_lost,awp_kills', 'featured lead, in server order');
    eq(s.rest.map(p => p.id).join(), 'a,b,c', 'the rest keep server order');
    eq(s.top.length + s.rest.length, ps.length, 'nothing dropped, nothing doubled');
    const none = F.splitPresets(['x', 'y', 'z', 'w', 'v', 'u'].map(id => ({ id })));
    eq(none.top.length, 5, 'no featured id survives: the first five lead');
    eq(none.rest.length, 1, 'and the rest are behind "more"');
    eq(F.splitPresets(undefined).top.length, 0, 'no presets, no throw');
}

// ── timelineMarks ─────────────────────────────────────────────────────────────
{
    const m = F.timelineMarks([
        { key: 'r1', tick: 1500, t0: 1000, len: 2000 },   // rel 500
        { key: 'r2', tick: 1100, t0: 1000, len: 1000 },   // rel 100
        { key: 'r1', tick: 1500, t0: 1000, len: 2000 },   // duplicate
        { key: 'r1', tick: 900,  t0: 1000, len: 2000 },   // before the drawn start
        { key: 'r2', tick: 2500, t0: 1000, len: 1000 },   // past its round's end
        { key: 'r3', tick: null, t0: 1000, len: 1000 },   // no tick
    ], 2000);
    eq(m.length, 2, 'out-of-span, tickless and duplicate moments are dropped');
    eq(m[0].key, 'r2', 'sorted by time into the round');
    eq(m[0].frac, 0.05, 'fraction is of the longest round');
    eq(m[1].frac, 0.25, 'second marker');
    eq(F.timelineMarks([{ key: 'a', tick: 5, t0: 0, len: 10 }], 0).length, 0,
       'no timeline, no marks');
    eq(F.timelineMarks([
        { key: 'r1', tick: 50, t0: 0, len: 100, kind: 'kill' },
        { key: 'r1', tick: 50, t0: 0, len: 100, kind: 'death' },
    ], 100).length, 2, 'a kill and its death on one tick are two marks, not a duplicate');
}

// ── kindToken (the legend's grouping is tested in timeline.logic.test.mjs) ──
{
    eq(F.kindToken('impact_kill'), 'impact_kill', 'underscores survive');
    eq(F.kindToken('x"); background:url(y'), 'xbackgroundurly', 'nothing that can escape a CSS value');
    eq(F.kindToken(undefined), 'moment', 'no kind is a generic moment');
}

// ── flagsFor ──────────────────────────────────────────────────────────────────
{
    const FLAGS = ['opening', 'hs', 'won_round'];
    const kills = [{ attrs: { opening: false, hs: true, won_round: true } }];
    const flashes = [{ attrs: { won_round: false, enemies_flashed: 2 } }];
    eq(F.flagsFor(kills, FLAGS).join(), 'opening,hs,won_round', 'a kill carries every duel flag');
    eq(F.flagsFor(flashes, FLAGS).join(), 'won_round', 'a flash offers only what it carries');
    eq(F.flagsFor(flashes, FLAGS, k => k === 'hs').join(), 'hs,won_round',
        'a flag in the query stays offered, so it can be cleared');
    eq(F.flagsFor([], FLAGS, k => k === 'hs').join(), 'hs',
        'an emptied result still offers the flag that emptied it');
    eq(F.flagsFor([{ attrs: { hs: false } }], FLAGS).join(), 'hs', 'false is present, not absent');
    eq(F.flagsFor([{ attrs: { hs: null } }, {}], FLAGS).join(), '', 'null and no attrs are absent');
}

// ── momentPlayers ─────────────────────────────────────────────────────────────
{
    eq(F.momentPlayers({ player: 'a', attrs: { players: ['x', 'y'] } }).join(), 'a',
        'a subject is who the moment is about');
    eq(F.momentPlayers({ player: null, attrs: { players: ['x', 'y'] } }).join(), 'x,y',
        'an execute names its players instead');
    eq(F.momentPlayers({ player: null }).length, 0, 'nobody named, nobody spotlighted');
    eq(F.momentPlayers(null).length, 0, 'no row, no throw');
}

// ── histSpan / histBinSelected / sameSpan ─────────────────────────────────────
{
    eq(JSON.stringify(F.histSpan(4, 4, 24, 5)), '{"op":"between","v":[20,25]}', 'one bin is its 5 s');
    eq(JSON.stringify(F.histSpan(6, 3, 24, 5)), '{"op":"between","v":[15,35]}', 'a drag either way is one span');
    eq(JSON.stringify(F.histSpan(20, 23, 24, 5)), '{"op":"gte","v":100}',
        'a span reaching the clamped last bin is open-ended');
    const c = { f: 't_into_round', op: 'between', v: [20, 25] };
    eq([0, 3, 4, 5].map(i => F.histBinSelected(c, i, 5)).join(), 'false,false,true,false', 'lights its own bin only');
    eq([3, 4, 9].map(i => F.histBinSelected({ op: 'gte', v: 20 }, i, 5)).join(), 'false,true,true', 'gte lights to the end');
    eq([1, 2, 4, 5].map(i => F.histBinSelected({ op: 'between', v: [7, 22] }, i, 5)).join(), 'true,true,true,false',
        'a hand-typed range lights the bins it touches');
    eq(F.histBinSelected(null, 2, 5), false, 'no condition, nothing lit');
    eq(F.sameSpan(c, { op: 'between', v: [20, 25] }), true, 'the same span again clears');
    eq(F.sameSpan(c, { op: 'between', v: [20, 30] }), false, 'a different span replaces');
    eq(F.sameSpan({ op: 'gte', v: 100 }, { op: 'gte', v: 100 }), true, 'open-ended spans compare too');
}

// ── feedFocus ─────────────────────────────────────────────────────────────────
{
    const entries = [{ names: ['killer', 'victim'], from: 276, to: 532 },
                     { names: ['fragger', 'v1', 'v2'], from: 1000, to: 1600 }];
    const kill = (a, v, t) => ({ attacker_name: a, victim_name: v, tick: t });
    eq(F.feedFocus(kill('killer', 'victim', 500), entries), true, 'the searched kill is focused');
    eq(F.feedFocus(kill('victim', 'killer', 500), entries), true, 'either direction (a death row names both)');
    eq(F.feedFocus(kill('killer', 'victim', 600), entries), false, 'outside its window it is not');
    eq(F.feedFocus(kill('killer', 'someone', 500), entries), false, 'a kill naming only one of them is not');
    eq(F.feedFocus(kill('fragger', 'v2', 1500), entries), true, 'every kill of a multi-kill is');
    eq(F.feedFocus({ victim_name: 'victim', tick: 500 }, entries), false, 'a suicide never is');
    eq(F.feedFocus(kill('killer', 'victim', 500), undefined), false, 'a hand-picked round has no entries');
}

// ── nameWindow / namedAt ──────────────────────────────────────────────────────
{
    const w = F.nameWindow({ tick: 500, start_tick: 276, end_tick: 532 });
    eq(w.from + ',' + w.to, '276,532', 'a row names its players across its own clip window');
    const t = F.nameWindow({ tick: 500 });
    eq(t.from + ',' + t.to, '500,500', 'no window falls back to the tick');
    eq(F.nameWindow({}), null, 'no tick, no window');
    const entries = [{ names: ['killer', 'victim'], from: 276, to: 532 },
                     { names: ['awper', 'other'], from: 900, to: 1156 }];
    eq([...F.namedAt(entries, 400)].join(), 'killer,victim', 'inside the first window');
    eq([...F.namedAt(entries, 700)].length, 0, 'between moments nobody is named');
    eq([...F.namedAt(entries, 532)].join(), 'killer,victim', 'the window end is inclusive');
    eq([...F.namedAt(null, 400)].length, 0, 'no entries, no names');
}

// ── momentNames ───────────────────────────────────────────────────────────────
{
    eq(F.momentNames({ player: 'killer', other: 'victim' }).join(), 'killer,victim',
        'a kill names its killer and its victim');
    eq(F.momentNames({ player: 'victim', other: 'killer' }).join(), 'victim,killer',
        'a death names both too, subject first');
    eq(F.momentNames({ player: 'flasher', other: 'enemy', attrs: { partner: 'fragger' } }).join(),
        'flasher,enemy,fragger', 'a teamplay moment adds the teammate it was shared with');
    eq(F.momentNames({ player: 'a', other: 'a' }).join(), 'a', 'no duplicates');
    eq(F.momentNames({ player: 'victim', other: 'killer', attrs: { opps: ['killer', 'assister'] } }).join(),
        'victim,killer', 'other wins over opps: a death does not name the assister');
    eq(F.momentNames({ player: 'fragger', other: '', attrs: { opps: ['v1', 'v2', 'v3'] } }).join(),
        'fragger,v1,v2,v3', 'a multi-kill names its victims');
    eq(F.momentNames({ player: 'clutcher', attrs: { opps: ['e1', 'e2'] } }).join(),
        'clutcher,e1,e2', 'a clutch names the opponents it faced');
    eq(F.momentNames({ player: 'thrower', attrs: { opps: ['blind'], mates: ['teammate'] } }).join(),
        'thrower,blind', 'a flash names the enemies it blinded, never the teammates');
    eq(F.momentNames({ player: 'thrower', attrs: { opps: [] } }).join(), 'thrower',
        'a flash that caught nobody names only its thrower');
    eq(F.momentNames({ player: null, kind: 'round' }).length, 0, 'a round row names nobody');
    eq(F.momentNames({ player: null, attrs: { players: ['x', 'y'] } }).join(), 'x,y',
        'an execute names its players');
    eq(F.momentNames(null).length, 0, 'no row, no throw');
}

console.log(`analyserflow.logic: ${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
