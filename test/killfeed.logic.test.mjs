/**
 * Unit tests for the kill feed's row selection (static/killfeed.logic.js).
 * Run: node test/killfeed.logic.test.mjs   (no deps, no browser)
 *
 * The invariants: with nothing focused the feed is exactly the old
 * newest-maxRows scan; a focused kill keeps its slot against unrelated kills
 * and holds longer; rows come out oldest first in input order.
 */
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const L = require('../static/killfeed.logic.js');

let passed = 0, failed = 0;
const ok = (c, m) => { if (c) passed++; else { failed++; console.error('  ✗ FAIL:', m); } };
const eq = (a, b, m) => ok(a === b, `${m} (got ${a}, want ${b})`);

const O = { maxRows: 3, holdTicks: 192, fadeTicks: 384, focusExtraTicks: 128 };
const ids = rows => rows.map(k => k.id).join(',');

// The old scan, verbatim, as the reference for the unfocused case.
function oldPick(kills, tick, o) {
    const rows = [];
    for (let i = kills.length - 1; i >= 0 && rows.length < o.maxRows; i--) {
        const age = tick - kills[i].tick;
        if (age < 0) continue;
        if (age > o.fadeTicks) break;
        rows.push(kills[i]);
    }
    return rows.reverse();
}

// ── Nothing focused: identical to the old feed ────────────────────────────────
{
    const kills = [0, 50, 100, 100, 150, 300, 500].map((t, i) => ({ id: 'k' + i, tick: t }));
    for (const tick of [0, 99, 100, 160, 400, 520, 700, 900])
        eq(ids(L.pickRows(kills, tick, O)), ids(oldPick(kills, tick, O).filter(k => L.alphaAt(k, tick, O) > 0)),
            `unfocused rows match the old scan at tick ${tick}`);
    eq(ids(L.pickRows(kills, 100, O)), 'k1,k2,k3', 'two kills on one tick keep their input order');
    eq(L.pickRows([], 10, O).length, 0, 'no kills, no rows');
    eq(L.pickRows(kills, -1, O).length, 0, 'nothing before the first kill');
}

// ── A focused kill keeps its slot ─────────────────────────────────────────────
{
    const kills = [
        { id: 'searched', tick: 100, focus: true },
        { id: 'a', tick: 110 }, { id: 'b', tick: 120 }, { id: 'c', tick: 130 }, { id: 'd', tick: 140 },
    ];
    eq(ids(oldPick(kills, 150, O)), 'b,c,d', 'the old feed pushed the searched kill out');
    eq(ids(L.pickRows(kills, 150, O)), 'searched,c,d', 'now an unrelated kill gives way instead');
    const many = [1, 2, 3, 4].map(i => ({ id: 'f' + i, tick: 100 + i, focus: true }));
    eq(ids(L.pickRows(many, 110, O)), 'f2,f3,f4', 'more focused kills than rows: the newest of them');
}

// ── A focused kill holds longer ───────────────────────────────────────────────
{
    const plain = { tick: 0 }, focused = { tick: 0, focus: true };
    eq(L.alphaAt(plain, 192, O), 1, 'a plain kill is opaque to the end of its hold');
    ok(L.alphaAt(plain, 250, O) < 1, 'and fading after it');
    eq(L.alphaAt(focused, 250, O), 1, 'a focused kill is still opaque there');
    eq(L.alphaAt(focused, 320, O), 1, 'to the end of its longer hold');
    eq(L.alphaAt(plain, 384, O), 0, 'a plain kill is gone at fadeTicks');
    ok(L.alphaAt(focused, 400, O) > 0, 'a focused kill is still fading');
    eq(L.alphaAt(focused, 512, O), 0, 'and gone at fadeTicks + focusExtraTicks');
    eq(ids(L.pickRows([{ id: 'x', tick: 0, focus: true }], 450, O)), 'x', 'and still picked while visible');
    eq(L.alphaAt(plain, -5, O), 0, 'nothing before it happens');
}

console.log(`killfeed.logic: ${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
