/**
 * playerdash.logic.js - pure computation behind the player page dashboard
 * (templates/player.html): recent form, streaks, the per-map rating split,
 * "vs corpus median" deltas and the rating-per-match chart's SVG.
 *
 * Input is the page's `history` list (internal/webserver/players.go,
 * playerHistory): one row per match, NEWEST FIRST, each
 * {file, map, map_raw, mode, played_epoch, played_label, rounds, kills,
 *  deaths, assists, kd, adr, hsPct, kastPct, rating, win, rank_type, rank}.
 * `rating` and `kastPct` are null for a match with no rounds; `win` is
 * true / false / null (a tie or an undecided match).
 *
 * No DOM: unit-testable under node (test/playerdash.logic.test.mjs). DOM glue
 * lives inline in templates/player.html. Every function is total.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory(require('./fmt.logic.js'));
    else root.PlayerDashLogic = factory(root.FmtLogic);
}(typeof self !== 'undefined' ? self : this, function (FmtLogic) {
    'use strict';

    const isNum = v => typeof v === 'number' && Number.isFinite(v);

    /** 'W' / 'L' / 'T' for a history row's `win` (null = tie / undecided). */
    function resultOf(win) {
        return win === true ? 'W' : win === false ? 'L' : 'T';
    }

    /**
     * The chart's series: the newest `n` matches that have a rating, returned
     * OLDEST first (left to right in time). Each point keeps `i`, its index
     * into `history`, so a click on a bar can find its row.
     */
    function formSeries(history, n) {
        const out = [];
        (history || []).forEach((h, i) => {
            if (out.length < n && h && isNum(h.rating)) {
                out.push({ i, rating: h.rating, result: resultOf(h.win),
                           map: h.map || '', label: h.played_label || '' });
            }
        });
        return out.reverse();
    }

    /**
     * Trailing mean over `w` values; null until a full window exists, so the
     * trend line starts where it means something rather than at one match.
     */
    function rollingAvg(values, w) {
        const out = [];
        let sum = 0;
        (values || []).forEach((v, i) => {
            sum += v;
            if (i >= w) sum -= values[i - w];
            out.push(i >= w - 1 ? sum / w : null);
        });
        return out;
    }

    /** W/L/T record and mean rating over the newest `n` matches. */
    function record(history, n) {
        const rows = (history || []).slice(0, n);
        const r = { n: rows.length, wins: 0, losses: 0, ties: 0, avgRating: null };
        let sum = 0, cnt = 0;
        rows.forEach(h => {
            const res = resultOf(h.win);
            if (res === 'W') r.wins++; else if (res === 'L') r.losses++; else r.ties++;
            if (isNum(h.rating)) { sum += h.rating; cnt++; }
        });
        if (cnt) r.avgRating = sum / cnt;
        return r;
    }

    /** The run the newest matches share: {result: 'W'|'L'|'T', n}, or null. */
    function streak(history) {
        const rows = history || [];
        if (!rows.length) return null;
        const res = resultOf(rows[0].win);
        let n = 0;
        while (n < rows.length && resultOf(rows[n].win) === res) n++;
        return { result: res, n };
    }

    /**
     * How a stat compares with the corpus median. `higherIsBetter` false is
     * for a time (faster is better). Differences inside `flat` (absolute) are
     * 'flat' so a rounding hair doesn't paint a tile green or red.
     * null when either side is missing.
     */
    function delta(value, median, higherIsBetter, flat) {
        if (!isNum(value) || !isNum(median)) return null;
        const diff = value - median;
        const eps = isNum(flat) ? flat : 0;
        let cls = 'flat';
        if (Math.abs(diff) > eps) {
            const better = higherIsBetter === false ? diff < 0 : diff > 0;
            cls = better ? 'up' : 'down';
        }
        return { diff, cls };
    }

    /** {map: {n, avgRating}} from history - the player's form per map. */
    function mapBreakdown(history) {
        const acc = {};
        (history || []).forEach(h => {
            const m = acc[h.map] || (acc[h.map] = { n: 0, sum: 0, rated: 0 });
            m.n++;
            if (isNum(h.rating)) { m.sum += h.rating; m.rated++; }
        });
        const out = {};
        Object.keys(acc).forEach(k => {
            out[k] = { n: acc[k].n, avgRating: acc[k].rated ? acc[k].sum / acc[k].rated : null };
        });
        return out;
    }

    /**
     * The chart's value axis: 0 up to a round step above the best match (and
     * never below 1.6, so 1.00 sits in the middle of an average player's
     * chart instead of at the top). Ticks every 0.5.
     */
    function ratingScale(series) {
        const hi = Math.max(1.6, ...series.map(p => p.rating));
        const max = Math.ceil(hi * 2) / 2;
        const ticks = [];
        for (let t = 0.5; t <= max + 1e-9; t += 0.5) ticks.push(Math.round(t * 10) / 10);
        return { max, ticks };
    }

    // Rounded only at the data end, square on the baseline.
    function barPath(x, y, w, h, r) {
        const rr = Math.min(r, w / 2, h);
        return `M${x},${y + h}V${y + rr}Q${x},${y} ${x + rr},${y}H${x + w - rr}`
             + `Q${x + w},${y} ${x + w},${y + rr}V${y + h}Z`;
    }

    const f1 = v => (Math.round(v * 10) / 10).toFixed(1);

    /**
     * The rating-per-match chart as an SVG string, sized `w` x `h` CSS px.
     * Bars are coloured by result through classes (.fb-W/.fb-L/.fb-T, styled
     * from the page's tokens), a dashed rule marks 1.00, and the rolling mean
     * of `avgWindow` matches is drawn as a line. Each column has a full-height
     * transparent `.fb-hit` rect carrying data-k (the index into `series`) -
     * the hover/click target, wider and taller than the bar it describes.
     */
    function formChartSvg(series, opts) {
        const o = Object.assign({ w: 600, h: 180, avgWindow: 5 }, opts || {});
        const padL = 30, padR = 6, padT = 8, padB = 18;
        const iw = Math.max(1, o.w - padL - padR), ih = Math.max(1, o.h - padT - padB);
        const n = series.length;
        const { max, ticks } = ratingScale(series);
        const y = v => padT + ih - (v / max) * ih;
        const slot = iw / Math.max(n, 1);
        const gap = Math.min(2, slot * 0.25);
        const bw = Math.max(1, Math.min(28, slot - gap));
        const bx = k => padL + k * slot + (slot - bw) / 2;

        const parts = [`<svg class="fchart" width="${o.w}" height="${o.h}" viewBox="0 0 ${o.w} ${o.h}" role="img"`
            + ` aria-label="Rating per match, last ${n} matches">`];
        ticks.forEach(t => {
            const ty = y(t).toFixed(1);
            const cls = t === 1 ? 'fc-one' : 'fc-grid';
            parts.push(`<line class="${cls}" x1="${padL}" x2="${o.w - padR}" y1="${ty}" y2="${ty}"/>`);
            parts.push(`<text class="fc-tick" x="${padL - 6}" y="${ty}" dy="0.32em" text-anchor="end">${t.toFixed(1)}</text>`);
        });
        series.forEach((p, k) => {
            const top = y(p.rating);
            parts.push(`<path class="fb fb-${p.result}" data-k="${k}" d="${barPath(bx(k), top, bw, padT + ih - top, 4)}"/>`);
        });
        const avg = rollingAvg(series.map(p => p.rating), o.avgWindow);
        const pts = avg.map((v, k) => v == null ? null : `${(bx(k) + bw / 2).toFixed(1)},${y(v).toFixed(1)}`)
                       .filter(Boolean);
        if (pts.length >= 2) parts.push(`<polyline class="fc-avg" points="${pts.join(' ')}"/>`);
        series.forEach((p, k) => {
            parts.push(`<rect class="fb-hit" data-k="${k}" x="${(padL + k * slot).toFixed(1)}" y="${padT}"`
                + ` width="${slot.toFixed(1)}" height="${ih}"/>`);
        });
        // Oldest / newest labels under the ends; every date would collide.
        if (n) {
            const esc = FmtLogic.esc;
            const day = s => esc(String(s || '').slice(0, 10));
            parts.push(`<text class="fc-tick" x="${padL}" y="${o.h - 4}">${day(series[0].label)}</text>`);
            if (n > 1) parts.push(`<text class="fc-tick" x="${o.w - padR}" y="${o.h - 4}" text-anchor="end">${day(series[n - 1].label)}</text>`);
        }
        parts.push('</svg>');
        return parts.join('');
    }

    /** Signed, fixed-precision delta text: +0.08 / -3.1 / ±0. */
    function signed(diff, digits) {
        const s = Math.abs(diff).toFixed(digits);
        if (Number(s) === 0) return '±' + s;
        return (diff > 0 ? '+' : '−') + s;
    }

    return { resultOf, formSeries, rollingAvg, record, streak, delta, mapBreakdown,
             ratingScale, formChartSvg, signed, f1 };
}));
