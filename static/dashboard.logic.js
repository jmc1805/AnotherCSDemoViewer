/**
 * dashboard.logic.js - pure computation behind the Dashboard's Overview
 * (templates/preprocessor.html): headline totals, matches per week, the map
 * pool, the regulars, the score cell's winner and relative "played" labels.
 *
 * Input is a list of match rows, each the page's /matches/summary entry for a
 * visible table row (internal/webserver/summary.go, buildSummaryEntry):
 * {file, map, played_epoch, scoreCT, scoreT, topCT, topT, durationTicks,
 *  roundsTotal, overwatchFlags, sizeBytes, rankType, modeLabel}. A row whose
 * summary failed to load carries only {map, played_epoch}; every function
 * treats a missing field as absent rather than throwing.
 *
 * Times are epoch SECONDS. `now` is always a parameter so tests are
 * deterministic. Weeks start Monday 00:00 in the viewer's local time, so they
 * match the calendar the user lives in.
 *
 * No DOM: unit-testable under node (test/dashboard.logic.test.mjs). DOM glue
 * lives inline in templates/preprocessor.html.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.DashboardLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    const TICK_RATE = 64;
    const DAY = 86400;
    const CLOSE_MARGIN = 3;
    const isNum = v => typeof v === 'number' && Number.isFinite(v);
    const n0 = v => (isNum(v) ? v : 0);

    /**
     * Who won on the score cell: 'ct' (first team), 't' (second team) or null
     * for a draw / no score. `margin` is the absolute round difference.
     */
    function scoreState(ct, t) {
        if (!isNum(ct) || !isNum(t)) return { win: null, margin: 0 };
        return { win: ct > t ? 'ct' : t > ct ? 't' : null, margin: Math.abs(ct - t) };
    }

    /**
     * Rounds in regulation: 16 for Wingman (MR8), 24 otherwise (MR12; FACEIT's
     * knife and warmup rounds are already dropped by the parser).
     */
    function regulation(row) {
        const wing = row && (row.rankType === 7 || /WING/i.test(String(row.modeLabel || '')));
        return wing ? 16 : 24;
    }

    /** Headline numbers for the Overview tiles. */
    function totals(rows, now) {
        const t = { n: 0, rounds: 0, avgRounds: 0, seconds: 0, avgSeconds: 0, last7: 0,
                    scored: 0, close: 0, closePct: null, overtime: 0,
                    owAnalysed: 0, owFlagged: 0, bytes: 0 };
        let timed = 0, counted = 0;
        (rows || []).forEach(r => {
            if (!r) return;
            t.n++;
            const rounds = n0(r.roundsTotal);
            if (rounds > 0) { t.rounds += rounds; counted++; }
            const secs = n0(r.durationTicks) / TICK_RATE;
            if (secs > 0) { t.seconds += secs; timed++; }
            const ep = n0(r.played_epoch);
            if (ep > 0 && isNum(now) && ep <= now && now - ep < 7 * DAY) t.last7++;
            const s = scoreState(r.scoreCT, r.scoreT);
            if (rounds > 0 && isNum(r.scoreCT)) {
                t.scored++;
                if (s.margin <= CLOSE_MARGIN) t.close++;
                if (rounds > regulation(r)) t.overtime++;
            }
            if (isNum(r.overwatchFlags)) {
                t.owAnalysed++;
                if (r.overwatchFlags > 0) t.owFlagged++;
            }
            t.bytes += n0(r.sizeBytes);
        });
        t.avgRounds = counted ? t.rounds / counted : 0;
        t.avgSeconds = timed ? t.seconds / timed : 0;
        t.closePct = t.scored ? (100 * t.close) / t.scored : null;
        return t;
    }

    /** Monday 00:00 local of the week containing `epoch`, in epoch seconds. */
    function weekStart(epoch) {
        const d = new Date(n0(epoch) * 1000);
        d.setHours(0, 0, 0, 0);
        d.setDate(d.getDate() - ((d.getDay() + 6) % 7));
        return Math.round(d.getTime() / 1000);
    }

    /** The Monday `k` weeks after the one at `start` (negative goes back); DST-safe. */
    function addWeeks(start, k) {
        const d = new Date(start * 1000);
        d.setDate(d.getDate() + 7 * k);
        return Math.round(d.getTime() / 1000);
    }

    /**
     * Matches per week for the `weeks` weeks ending with the one containing
     * `now`, OLDEST first: {series: [{start, end, n}], unknown, older}.
     * `end` is the last second of the week (inclusive), ready for the
     * page's from/to filter. `unknown` counts rows with no played time,
     * `older` rows that predate the window.
     */
    function weeklyActivity(rows, now, weeks) {
        const w = Math.max(1, Math.floor(n0(weeks)) || 1);
        const last = weekStart(now);
        const series = [];
        for (let k = w - 1; k >= 0; k--) {
            const start = addWeeks(last, -k);
            series.push({ start, end: addWeeks(start, 1) - 1, n: 0 });
        }
        const first = series[0].start, stop = series[series.length - 1].end;
        let unknown = 0, older = 0;
        (rows || []).forEach(r => {
            const ep = r ? n0(r.played_epoch) : 0;
            if (ep <= 0) { unknown++; return; }
            if (ep < first) { older++; return; }
            if (ep > stop) return;   // a clock in the future: nowhere to draw it
            const ws = weekStart(ep);
            const b = series.find(s => s.start === ws);
            if (b) b.n++;
        });
        return { series, unknown, older };
    }

    /**
     * The map pool: [{map, n, share, avgMargin}], most played first (ties by
     * name). `share` is 0..1 of all rows; `avgMargin` is the mean round
     * difference over the scored matches on that map (null when none).
     */
    function mapPool(rows) {
        const acc = new Map();
        let total = 0;
        (rows || []).forEach(r => {
            if (!r) return;
            total++;
            const key = String(r.map || '');
            const m = acc.get(key) || { map: key, n: 0, mSum: 0, mN: 0 };
            m.n++;
            if (isNum(r.scoreCT) && isNum(r.scoreT) && n0(r.roundsTotal) > 0) {
                m.mSum += Math.abs(r.scoreCT - r.scoreT); m.mN++;
            }
            acc.set(key, m);
        });
        return [...acc.values()]
            .map(m => ({ map: m.map, n: m.n, share: total ? m.n / total : 0,
                         avgMargin: m.mN ? m.mSum / m.mN : null }))
            .sort((a, b) => b.n - a.n || a.map.localeCompare(b.map));
    }

    /**
     * The players seen in the most rows, from the rosters (topCT/topT):
     * [{name, matches, kills, kpm}] sorted by matches, then kills, then name.
     * A name is counted once per match even if a roster somehow repeats it.
     */
    function regulars(rows, limit) {
        const acc = new Map();
        (rows || []).forEach(r => {
            if (!r) return;
            const seen = new Set();
            [...(r.topCT || []), ...(r.topT || [])].forEach(p => {
                const name = p && typeof p.name === 'string' ? p.name : '';
                if (!name || seen.has(name)) return;
                seen.add(name);
                const e = acc.get(name) || { name, matches: 0, kills: 0 };
                e.matches++;
                e.kills += n0(p.kills);
                acc.set(name, e);
            });
        });
        const out = [...acc.values()]
            .map(e => ({ ...e, kpm: e.matches ? e.kills / e.matches : 0 }))
            .sort((a, b) => b.matches - a.matches || b.kills - a.kills || a.name.localeCompare(b.name));
        return isNum(limit) && limit >= 0 ? out.slice(0, limit) : out;
    }

    /** "just now" / "5m ago" / "5h ago" / "2d ago" / "3w ago" / "4mo ago" / "1y ago"; '' for no time. */
    function relTime(epoch, now) {
        const ep = n0(epoch);
        if (ep <= 0 || !isNum(now)) return '';
        const s = Math.max(0, now - ep);
        if (s < 60) return 'just now';
        if (s < 3600) return Math.floor(s / 60) + 'm ago';
        if (s < DAY) return Math.floor(s / 3600) + 'h ago';
        if (s < 14 * DAY) return Math.floor(s / DAY) + 'd ago';
        if (s < 60 * DAY) return Math.floor(s / (7 * DAY)) + 'w ago';
        if (s < 365 * DAY) return Math.floor(s / (30 * DAY)) + 'mo ago';
        return Math.floor(s / (365 * DAY)) + 'y ago';
    }

    /** Seconds as "h:mm" (hours unbounded): 5400 → "1:30". */
    function hoursMinutes(seconds) {
        const m = Math.round(n0(seconds) / 60);
        return `${Math.floor(m / 60)}:${String(m % 60).padStart(2, '0')}`;
    }

    /** Seconds as "m:ss": 2712 → "45:12". */
    function minutesSeconds(seconds) {
        const s = Math.round(n0(seconds));
        return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
    }

    /**
     * The count axis: 0 up to a "nice" ceiling at least 4, ticks at a step
     * that gives 2-5 gridlines (1, 2, 5, 10, 20...).
     */
    function countScale(maxN) {
        const hi = Math.max(4, Math.ceil(n0(maxN)));
        const steps = [1, 2, 5, 10, 20, 25, 50, 100, 200, 500, 1000];
        const step = steps.find(s => hi / s <= 5) || Math.ceil(hi / 5);
        const max = Math.ceil(hi / step) * step;
        const ticks = [];
        for (let t = step; t <= max; t += step) ticks.push(t);
        return { max, ticks };
    }

    // Rounded only at the data end, square on the baseline (as playerdash).
    function barPath(x, y, w, h, r) {
        const rr = Math.min(r, w / 2, h);
        return `M${x},${y + h}V${y + rr}Q${x},${y} ${x + rr},${y}H${x + w - rr}`
             + `Q${x + w},${y} ${x + w},${y + rr}V${y + h}Z`;
    }

    const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

    /**
     * The matches-per-week chart as an SVG string, `w` x `h` CSS px, reusing
     * the player page's .fchart classes. A bar is `.fb.fb-A`; the week at
     * `opts.active` (a series start) also gets `.hot` and the svg `.has-hot`,
     * dimming the rest. Each column has a full-height transparent `.fb-hit`
     * rect with data-k (index into `series`) as the hover/click target.
     * A month label sits under the first week that starts in a new month.
     */
    function activityChartSvg(series, opts) {
        const o = Object.assign({ w: 600, h: 160, active: null }, opts || {});
        const list = series || [];
        const padL = 26, padR = 6, padT = 8, padB = 18;
        const iw = Math.max(1, o.w - padL - padR), ih = Math.max(1, o.h - padT - padB);
        const n = list.length;
        const { max, ticks } = countScale(Math.max(0, ...list.map(p => n0(p.n))));
        const y = v => padT + ih - (v / max) * ih;
        const slot = iw / Math.max(n, 1);
        const gap = Math.min(3, slot * 0.25);
        const bw = Math.max(1, Math.min(26, slot - gap));
        const bx = k => padL + k * slot + (slot - bw) / 2;
        const hasHot = list.some(p => p.start === o.active);
        const total = list.reduce((a, p) => a + n0(p.n), 0);

        const parts = [`<svg class="fchart${hasHot ? ' has-hot' : ''}" width="${o.w}" height="${o.h}"`
            + ` viewBox="0 0 ${o.w} ${o.h}" role="img" aria-label="Matches per week, last ${n} weeks, ${total} matches">`];
        parts.push(`<line class="fc-base" x1="${padL}" x2="${o.w - padR}" y1="${padT + ih}" y2="${padT + ih}"/>`);
        ticks.forEach(t => {
            const ty = y(t).toFixed(1);
            parts.push(`<line class="fc-grid" x1="${padL}" x2="${o.w - padR}" y1="${ty}" y2="${ty}"/>`);
            parts.push(`<text class="fc-tick" x="${padL - 6}" y="${ty}" dy="0.32em" text-anchor="end">${t}</text>`);
        });
        list.forEach((p, k) => {
            if (n0(p.n) <= 0) return;
            const top = y(p.n);
            const hot = p.start === o.active ? ' hot' : '';
            parts.push(`<path class="fb fb-A${hot}" data-k="${k}" d="${barPath(bx(k), top, bw, padT + ih - top, 3)}"/>`);
        });
        let prevMonth = null;
        list.forEach((p, k) => {
            const d = new Date(p.start * 1000);
            const mo = d.getMonth();
            if (prevMonth !== null && mo !== prevMonth) {
                parts.push(`<text class="fc-tick" x="${(padL + k * slot).toFixed(1)}" y="${o.h - 4}">${MONTHS[mo]}</text>`);
            }
            prevMonth = mo;
        });
        list.forEach((p, k) => {
            parts.push(`<rect class="fb-hit" data-k="${k}" x="${(padL + k * slot).toFixed(1)}" y="${padT}"`
                + ` width="${slot.toFixed(1)}" height="${ih}"/>`);
        });
        parts.push('</svg>');
        return parts.join('');
    }

    /** "Mon 3 Nov" style label for a week start (local), for tooltips. */
    function weekLabel(start) {
        const d = new Date(n0(start) * 1000);
        return `${d.getDate()} ${MONTHS[d.getMonth()]} ${d.getFullYear()}`;
    }

    /** YYYY-MM-DD of an epoch in local time, for a date <input>. */
    function localDate(epoch) {
        const d = new Date(n0(epoch) * 1000);
        return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    }

    return { scoreState, regulation, totals, weekStart, addWeeks, weeklyActivity, mapPool,
             regulars, relTime, hoursMinutes, minutesSeconds, countScale, activityChartSvg,
             weekLabel, localDate, CLOSE_MARGIN };
}));
