/**
 * clipmark.logic.js - the pure half of making a custom clip: turning a pair
 * of marks (the 2D viewer's in/out, or the match page's round + m:ss form)
 * into a window the server will accept, and naming it.
 *
 * The length rule mirrors internal/cliprecord's MinCustomClipTicks /
 * MaxCustomClipTicks so the form can say "too long" before asking; the
 * server (internal/webserver/customclips.go) stays the authority.
 *
 * No DOM: unit-tested under node (test/clipmark.logic.test.mjs).
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.ClipMarkLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    const TICKRATE = 64;
    const MIN_TICKS = 1 * TICKRATE;
    const MAX_TICKS = 120 * TICKRATE;

    /** "m:ss" for a non-negative number of seconds. */
    function fmtClock(seconds) {
        const s = Math.max(0, Math.floor(seconds));
        return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
    }

    /** "12.5 s" for a tick span. */
    function fmtDuration(ticks) {
        return (Math.max(0, ticks) / TICKRATE).toFixed(1) + ' s';
    }

    /**
     * The window a pair of marks describes: {start, end, error}. A backwards
     * pair is swapped - marking out before in is a slip, not a request for a
     * negative clip. `error` is '' when the server would accept the length.
     */
    function normalize(a, b) {
        if (!Number.isFinite(a) || !Number.isFinite(b)) {
            return { start: null, end: null, error: 'Mark both the start and the end.' };
        }
        const start = Math.min(a, b), end = Math.max(a, b);
        let error = '';
        if (end - start < MIN_TICKS) error = 'A clip must be at least 1 second long.';
        else if (end - start > MAX_TICKS) error = 'A clip can be at most 120 seconds long.';
        return { start, end, error };
    }

    /** The round (an entry of match.rounds) whose [start, end] holds tick. */
    function roundAt(rounds, tick) {
        const rs = rounds || [];
        for (let i = 0; i < rs.length; i++) {
            const r = rs[i];
            if (r.start == null || tick < r.start) continue;
            const end = r.end != null ? r.end
                : (rs[i + 1] && rs[i + 1].start != null ? rs[i + 1].start : Infinity);
            if (tick <= end) return r;
        }
        return null;
    }

    // The clock a player reads runs from the end of freeze time; an old parse
    // without freeze_end falls back to the round's start.
    function origin(r) {
        return r.freeze_end != null ? r.freeze_end : r.start;
    }

    /** The tick `seconds` into round `roundNum`, or null for an unknown round. */
    function tickFromRoundOffset(rounds, roundNum, seconds) {
        const r = (rounds || []).find(x => x.round_num === roundNum);
        if (!r || r.start == null || !Number.isFinite(seconds)) return null;
        return Math.round(origin(r) + seconds * TICKRATE);
    }

    /** The inverse: {round, seconds} for a tick, or null outside every round. */
    function roundOffsetOfTick(rounds, tick) {
        const r = roundAt(rounds, tick);
        if (!r) return null;
        return { round: r.round_num, seconds: (tick - origin(r)) / TICKRATE };
    }

    /** Parse "m:ss", "m:ss.s" or bare seconds; NaN when unreadable. */
    function parseClock(text) {
        const t = String(text == null ? '' : text).trim();
        let m = /^(\d+):([0-5]?\d(?:\.\d+)?)$/.exec(t);
        if (m) return (+m[1]) * 60 + (+m[2]);
        m = /^\d+(?:\.\d+)?$/.exec(t);
        return m ? +t : NaN;
    }

    /** A default name: "R7 · alpha · 0:42". */
    function defaultName(rounds, startTick, player) {
        const off = roundOffsetOfTick(rounds, startTick);
        const parts = [];
        if (off) parts.push('R' + off.round);
        if (player) parts.push(player);
        if (off) parts.push(fmtClock(off.seconds));
        return parts.join(' · ') || 'Clip';
    }

    return {
        TICKRATE, MIN_TICKS, MAX_TICKS,
        fmtClock, fmtDuration, normalize, roundAt,
        tickFromRoundOffset, roundOffsetOfTick, parseClock, defaultName,
    };
}));
