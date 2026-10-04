/**
 * Unit tests for static/clipmark.logic.js - turning marks into a custom clip
 * window. Run: node test/clipmark.logic.test.mjs   (no deps, no browser)
 */
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const C = require('../static/clipmark.logic.js');

let passed = 0, failed = 0;
const ok = (c, m) => { if (c) passed++; else { failed++; console.error('  ✗ FAIL:', m); } };
const eq = (a, b, m) => ok(a === b, `${m} (got ${JSON.stringify(a)}, want ${JSON.stringify(b)})`);

const rounds = [
    { round_num: 1, start: 1000, freeze_end: 2280, end: 9000 },
    { round_num: 2, start: 10000, end: 20000 },            // no freeze_end: an old parse
    { round_num: 3, start: 21000 },                        // no end: the demo stops mid-round
];

// ── the length rule mirrors the server's ─────────────────────────────────────
{
    eq(C.MIN_TICKS, 64, '1 s minimum, as MinCustomClipTicks');
    eq(C.MAX_TICKS, 7680, '120 s maximum, as MaxCustomClipTicks');
    const n = C.normalize(5000, 4000);
    eq(n.start, 4000, 'a backwards pair is swapped (start)');
    eq(n.end, 5000, 'a backwards pair is swapped (end)');
    eq(n.error, '', 'and accepted');
    ok(C.normalize(4000, 4030).error.includes('at least 1 second'), 'too short is refused');
    ok(C.normalize(0, 7681).error.includes('at most 120'), 'too long is refused');
    eq(C.normalize(0, 7680).error, '', 'exactly 120 s is allowed');
    ok(C.normalize(4000, null).error.includes('Mark both'), 'a missing mark is refused');
}

// ── rounds and the clock a player reads ──────────────────────────────────────
{
    eq(C.roundAt(rounds, 5000).round_num, 1, 'a tick inside round 1');
    eq(C.roundAt(rounds, 9500), null, 'between rounds is no round');
    eq(C.roundAt(rounds, 99999).round_num, 3, 'a round with no end runs on');
    eq(C.tickFromRoundOffset(rounds, 1, 10), 2280 + 640, 'counted from freeze end when known');
    eq(C.tickFromRoundOffset(rounds, 2, 10), 10000 + 640, 'else from the round start');
    eq(C.tickFromRoundOffset(rounds, 9, 10), null, 'an unknown round');
    const back = C.roundOffsetOfTick(rounds, C.tickFromRoundOffset(rounds, 1, 42.5));
    eq(back.round, 1, 'round trip: round');
    eq(back.seconds, 42.5, 'round trip: seconds');
}

// ── parsing and formatting ────────────────────────────────────────────────────
{
    eq(C.parseClock('1:05'), 65, 'm:ss');
    eq(C.parseClock('0:07.5'), 7.5, 'fractional seconds');
    eq(C.parseClock('42'), 42, 'bare seconds');
    ok(Number.isNaN(C.parseClock('soon')), 'unreadable is NaN');
    ok(Number.isNaN(C.parseClock('1:75')), 'seconds past 59 are unreadable');
    eq(C.fmtClock(65.9), '1:05', 'clock floors');
    eq(C.fmtDuration(800), '12.5 s', 'duration');
}

// ── default names ─────────────────────────────────────────────────────────────
{
    eq(C.defaultName(rounds, 2280 + 42 * 64, 'alpha'), 'R1 · alpha · 0:42', 'round, POV, clock');
    eq(C.defaultName(rounds, 9500, 'alpha'), 'alpha', 'outside a round: just the POV');
    eq(C.defaultName([], 100, ''), 'Clip', 'nothing known');
}

console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
