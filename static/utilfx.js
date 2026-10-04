/**
 * utilfx.js - canvas rendering for game-faithful utility visuals, shared by
 * viewer.js, multi.js and instantreplay.js (classic script, loaded after
 * utilfx.logic.js).
 *
 * All drawing happens in BASE canvas px (the un-zoomed 1024² image space
 * worldToCanvas() returns); callers apply the Viewport transform first and
 * hand in `toCanvas` plus `scale` (world units per base px = mapConfig.scale).
 * Ticks are whatever timeline the caller uses (absolute or round-relative) -
 * each caller normalises its data to one base before calling:
 *
 *   smoke   {X, Y, Z, start, end, voxels?}
 *   inferno {X, Y, start, end, weapon, cells?: [{tick, end?, X, Y}]}
 *   fizzle  {tick, X, Y}
 *   he      {tick, X, Y}        shot {tick, eye_x, eye_y, eye_z, yaw, pitch}
 *
 * Visuals:
 *  • drawSmoke - the smoke's real footprint (UtilFXLogic.smokeFootprint: the
 *    game's decoded voxel fill, or a radar flood fill on old parses), each
 *    16u column fading in when the fill reached it, softened into a volume,
 *    with HE holes that refill from their edge and bullet tunnels cut out.
 *  • drawInferno / drawFire - flames per ignited cell; cells a smoke put out
 *    disappear with a puff of steam.
 *  • drawFizzle - a molotov that died in a smoke (steam) or mid-air (burst).
 */
(function () {
    'use strict';
    const L = window.UtilFXLogic;

    // layout cache: seed -> blobs (layouts are deterministic, so cache freely)
    const layoutCache = new Map();
    function layout(seed, count) {
        const key = seed * 64 + count;
        let b = layoutCache.get(key);
        if (!b) { b = L.blobLayout(seed, count); layoutCache.set(key, b); }
        return b;
    }

    // ── Walkable mask from the radar's alpha ─────────────────────────────────
    // Valve's radars paint only walkable floor; building blocks are
    // transparent (Mirage: 30% of the image is opaque). That is the fallback
    // smoke's notion of a wall. Missing radar, an image not yet loaded or a
    // tainted canvas → null, and the fallback becomes a disc (today's look).
    const maskCache = new Map();   // img.src -> {w, h, a} | null
    function walkMask(img) {
        if (!img || !img.complete || !img.naturalWidth) return null;
        if (maskCache.has(img.src)) return maskCache.get(img.src);
        let mask = null;
        try {
            const w = img.naturalWidth, h = img.naturalHeight;
            const c = document.createElement('canvas');
            c.width = w; c.height = h;
            const cx = c.getContext('2d');
            cx.drawImage(img, 0, 0);
            const px = cx.getImageData(0, 0, w, h).data;
            const a = new Uint8Array(w * h);
            for (let i = 0; i < a.length; i++) a[i] = px[i * 4 + 3];
            mask = { w, h, a };
        } catch (e) { mask = null; }
        maskCache.set(img.src, mask);
        return mask;
    }

    // walkable(wx, wy) over a mask. The mask is image px; the base canvas is
    // 1024², so scale when the radar is not.
    function walkableFn(mask, toCanvas) {
        if (!mask) return null;
        const sx = mask.w / 1024, sy = mask.h / 1024;
        return (wx, wy) => {
            const p = toCanvas(wx, wy);
            const x = Math.floor(p.x * sx), y = Math.floor(p.y * sy);
            if (x < 0 || y < 0 || x >= mask.w || y >= mask.h) return false;
            return mask.a[y * mask.w + x] > 40;
        };
    }

    // ── Footprints, cached per smoke object ──────────────────────────────────
    const fpCache = new WeakMap();   // smoke -> {fp, withMask}
    function footprintOf(smoke, walkable) {
        let e = fpCache.get(smoke);
        // Rebuild once if the radar arrived after a disc fallback was cached.
        if (!e || (!e.withMask && walkable && e.fp.source === 'disc')) {
            e = { fp: L.smokeFootprint(smoke, walkable), withMask: !!walkable };
            fpCache.set(smoke, e);
        }
        return e.fp;
    }

    // coveredAt(wx, wy, t) over a set of smokes: how much smoke is at a world
    // point at tick t (0..1). What fire and fizzles ask.
    function coverageFn(smokes, walkable) {
        return (wx, wy, t) => {
            let best = 0;
            for (const s of smokes || []) {
                if (t < s.start || t > s.end) continue;
                const v = L.smokeCovers(s, footprintOf(s, walkable), wx, wy, t - s.start);
                if (v > best) best = v;
            }
            return best;
        };
    }

    // ── The smoke volume ─────────────────────────────────────────────────────
    const SMOKE_RGB = '176,210,180';
    const shapeCache = new WeakMap();   // smoke -> {key, canvas, ox, oy, res, edges}

    // Per-column density: thicker toward the core, with a stable per-column
    // jitter so the volume reads mottled rather than flat.
    // A smoke blocks sight, so the body is near-opaque; the map shows through
    // only at the thinning edge the blur produces.
    function density(cell, seed) {
        const j = ((Math.imul((cell.dx + 97) * 73856093 ^ (cell.dy + 131) * 19349663, seed | 1) >>> 0) % 1000) / 1000;
        const core = Math.max(0, 1 - cell.dist / 14);
        return 0.62 + 0.22 * core + 0.14 * (j - 0.5);
    }

    // The rasterised footprint at `age`, rebuilt only when the set of arrived
    // columns changes (age is quantised to 4 ticks while columns are still
    // arriving) or the zoom bucket does.
    function shapeFor(smoke, fp, age, toCanvas, cellPx, res, seed) {
        let lastArrive = 0;
        for (const c of fp.cells) if (c.arrive > lastArrive) lastArrive = c.arrive;
        const settled = age >= lastArrive + L.CELL_FADE_TICKS;
        const q = settled ? -1 : Math.floor(age / 4);
        const key = q + '|' + res + '|' + fp.cells.length;
        const hit = shapeCache.get(smoke);
        if (hit && hit.key === key) return hit;

        const qa = settled ? age : q * 4;
        const vis = [];
        let minx = Infinity, miny = Infinity, maxx = -Infinity, maxy = -Infinity;
        for (const c of fp.cells) {
            const pres = L.cellPresence(c, qa);
            if (pres <= 0) continue;
            const p = toCanvas(c.x, c.y);
            vis.push({ c, p, pres });
            if (p.x < minx) minx = p.x; if (p.x > maxx) maxx = p.x;
            if (p.y < miny) miny = p.y; if (p.y > maxy) maxy = p.y;
        }
        if (!vis.length) { shapeCache.delete(smoke); return null; }
        const pad = cellPx * 5;   // room for the halo's blur
        const ox = minx - pad, oy = miny - pad;
        const w = Math.ceil((maxx - minx + pad * 2) * res), h = Math.ceil((maxy - miny + pad * 2) * res);

        // pass 1: hard cells
        const raw = document.createElement('canvas');
        raw.width = w; raw.height = h;
        const rc = raw.getContext('2d');
        const half = cellPx / 2 * 1.02;   // hairline overlap, no seams
        for (const v of vis) {
            rc.fillStyle = `rgba(${SMOKE_RGB},${(density(v.c, seed) * v.pres).toFixed(3)})`;
            rc.fillRect((v.p.x - ox - half) * res, (v.p.y - oy - half) * res, half * 2 * res, half * 2 * res);
        }
        // pass 2: soften into a volume - a wide faint halo under a tighter
        // body, so the 16u staircase of the voxel grid melts into a billow
        // while the smoke still ends where the fill ended.
        const canvas = document.createElement('canvas');
        canvas.width = w; canvas.height = h;
        const cc = canvas.getContext('2d');
        cc.globalAlpha = 0.55;
        cc.filter = `blur(${(cellPx * 1.6 * res).toFixed(2)}px)`;
        cc.drawImage(raw, 0, 0);
        cc.globalAlpha = 1;
        cc.filter = `blur(${(cellPx * 0.8 * res).toFixed(2)}px)`;
        cc.drawImage(raw, 0, 0);
        cc.filter = 'none';

        // boundary edges of the settled footprint, for the contour line
        const present = new Set();
        for (const v of vis) if (v.pres >= 0.5) present.add(v.c.dx + ',' + v.c.dy);
        const edges = new Path2D();
        for (const v of vis) {
            if (v.pres < 0.5) continue;
            const { dx, dy } = v.c;
            // world +y is canvas -y, so "up" on screen is dy+1
            const x0 = v.p.x - cellPx / 2, x1 = v.p.x + cellPx / 2;
            const y0 = v.p.y - cellPx / 2, y1 = v.p.y + cellPx / 2;
            if (!present.has(dx + ',' + (dy + 1))) { edges.moveTo(x0, y0); edges.lineTo(x1, y0); }
            if (!present.has(dx + ',' + (dy - 1))) { edges.moveTo(x0, y1); edges.lineTo(x1, y1); }
            if (!present.has((dx - 1) + ',' + dy)) { edges.moveTo(x0, y0); edges.lineTo(x0, y1); }
            if (!present.has((dx + 1) + ',' + dy)) { edges.moveTo(x1, y0); edges.lineTo(x1, y1); }
        }
        const entry = { key, canvas, ox, oy, res, edges };
        shapeCache.set(smoke, entry);
        return entry;
    }

    let scratch = null;
    function scratchCanvas(w, h) {
        if (!scratch) scratch = document.createElement('canvas');
        if (scratch.width !== w || scratch.height !== h) { scratch.width = w; scratch.height = h; }
        return scratch;
    }

    /**
     * env: { tick, toCanvas, scale, he?, shots?, walkable?, alpha?,
     *        outline?: css colour (identity rim), label?: bool }
     */
    function drawSmoke(ctx, smoke, env) {
        const { tick, toCanvas, scale } = env;
        if (tick < smoke.start || tick > smoke.end) return;
        const age = tick - smoke.start;
        const fade = (smoke.end - tick < 128 ? (smoke.end - tick) / 128 : 1) * (env.alpha == null ? 1 : env.alpha);
        if (fade <= 0.01) return;
        const fp = footprintOf(smoke, env.walkable);
        const cellPx = L.VOXEL_SIZE / scale;
        const zoom = Math.abs(ctx.getTransform().a) || 1;
        const res = zoom > 2.5 ? 4 : zoom > 1.25 ? 2 : 1;
        const seed = (smoke.start * 31 + Math.round(smoke.X)) | 0;
        const shape = shapeFor(smoke, fp, age, toCanvas, cellPx, res, seed);
        if (!shape) return;

        const holes = L.heHoles(smoke, env.he, tick)
            .concat(L.bulletTunnels(smoke, env.shots, tick));
        let img = shape.canvas;
        if (holes.length) {
            const s = scratchCanvas(img.width, img.height);
            const sc = s.getContext('2d');
            sc.globalCompositeOperation = 'source-over';
            sc.clearRect(0, 0, s.width, s.height);
            sc.drawImage(img, 0, 0);
            sc.globalCompositeOperation = 'destination-out';
            sc.filter = `blur(${(cellPx * 0.4 * shape.res).toFixed(2)}px)`;
            sc.fillStyle = sc.strokeStyle = '#000';
            sc.lineCap = 'round';
            const P = (wx, wy) => { const p = toCanvas(wx, wy); return [(p.x - shape.ox) * shape.res, (p.y - shape.oy) * shape.res]; };
            for (const h of holes) {
                const rPx = h.r / scale * shape.res;
                if (h.kind === 'capsule') {
                    const [x1, y1] = P(h.x1, h.y1), [x2, y2] = P(h.x2, h.y2);
                    sc.lineWidth = rPx * 2;
                    sc.beginPath(); sc.moveTo(x1, y1); sc.lineTo(x2, y2); sc.stroke();
                } else {
                    const [x, y] = P(h.x, h.y);
                    sc.beginPath(); sc.arc(x, y, rPx, 0, Math.PI * 2); sc.fill();
                }
            }
            sc.filter = 'none';
            sc.globalCompositeOperation = 'source-over';
            img = s;
        }

        ctx.save();
        ctx.globalAlpha = fade;
        ctx.drawImage(img, shape.ox, shape.oy, img.width / shape.res, img.height / shape.res);
        // identity rim (analyser overlay): the footprint's exact edge, in the
        // selection's colour. Not drawn otherwise - on its own the voxel
        // staircase reads as pixel art rather than smoke.
        if (env.outline) {
            ctx.lineWidth = 1 / zoom;
            ctx.strokeStyle = env.outline;
            ctx.globalAlpha = fade * 0.5;
            ctx.stroke(shape.edges);
        }
        ctx.restore();

        if (env.label && fade > 0.35) {
            const p = toCanvas(smoke.X, smoke.Y);
            ctx.fillStyle = `rgba(215,245,220,${(0.8 * fade).toFixed(3)})`;
            ctx.font = '9px sans-serif';
            ctx.textAlign = 'center';
            ctx.fillText('SMOKE', p.x, p.y + 3);
            ctx.textAlign = 'left';   // restore - shared ctx, other callers assume left-aligned
        }
    }

    // ── Fire ─────────────────────────────────────────────────────────────────
    const FIRE_RIM = {
        Molotov:    'rgba(255,110,30,',    // T - deep orange rim
        Incendiary: 'rgba(150,200,255,',   // CT - blue-white rim
    };

    /**
     * opts: { x, y, rPx (current spread radius in px), tick, seed,
     *         weapon: 'Molotov'|'Incendiary', alpha (0-1),
     *         cells?: [{x, y}] base-px burning fire cells (new parses) }
     */
    function drawFire(ctx, opts) {
        const { x, y, rPx, tick, seed } = opts;
        const alpha = opts.alpha == null ? 1 : opts.alpha;
        if (alpha <= 0.01 || rPx <= 0) return;
        const rim = FIRE_RIM[opts.weapon] || FIRE_RIM.Molotov;

        if (opts.cells) {
            // real per-cell geometry: scorch + flame per burning cell, so a
            // fire a smoke cut in half is drawn in half
            const cr = Math.max(3.5, rPx * 0.16);
            for (const c of opts.cells) {
                ctx.beginPath(); ctx.arc(c.x, c.y, cr * 1.6, 0, Math.PI * 2);
                ctx.fillStyle = `rgba(60,25,5,${(0.22 * alpha).toFixed(3)})`;
                ctx.fill();
            }
            for (let i = 0; i < opts.cells.length; i++) {
                const c = opts.cells[i];
                flame(ctx, c.x, c.y, cr, tick, i, alpha);
            }
            for (const c of opts.cells) {
                ctx.beginPath(); ctx.arc(c.x, c.y, cr * 1.6, 0, Math.PI * 2);
                ctx.strokeStyle = rim + (0.35 * alpha).toFixed(3) + ')';
                ctx.lineWidth = 1;
                ctx.stroke();
            }
            return;
        }

        // no cells (old parse): flame tongues inside the current spread radius
        ctx.beginPath();
        ctx.arc(x, y, rPx, 0, Math.PI * 2);
        ctx.fillStyle = `rgba(60,25,5,${(0.30 * alpha).toFixed(3)})`;
        ctx.fill();
        const blobs = layout(seed, 7);
        for (let i = 0; i < blobs.length; i++) {
            const b = blobs[i];
            flame(ctx, x + b.dx * rPx * 0.8, y + b.dy * rPx * 0.8,
                  b.r * rPx * 0.55, tick, i + b.phase, alpha);
        }
        flame(ctx, x, y, rPx * 0.4, tick, 2.7, alpha);   // core flame
        // weapon-tinted rim marks the true damage boundary (and CT vs T)
        ctx.beginPath();
        ctx.arc(x, y, rPx, 0, Math.PI * 2);
        ctx.strokeStyle = rim + (0.75 * alpha).toFixed(3) + ')';
        ctx.lineWidth = 1.6;
        ctx.stroke();
    }

    // one flickering flame: outer orange + inner yellow
    function flame(ctx, fx, fy, fr, tick, phase, alpha) {
        const flick = 1 + 0.16 * Math.sin(tick / 3.1 + phase * 5.13);
        const r = fr * flick;
        if (r < 0.5) return;
        ctx.beginPath();
        ctx.arc(fx, fy, r, 0, Math.PI * 2);
        ctx.fillStyle = `rgba(255,95,20,${(0.5 * alpha).toFixed(3)})`;
        ctx.fill();
        ctx.beginPath();
        ctx.arc(fx, fy, r * 0.55, 0, Math.PI * 2);
        ctx.fillStyle = `rgba(255,210,80,${(0.75 * alpha).toFixed(3)})`;
        ctx.fill();
    }

    // A puff of steam where fire met smoke: a soft pale disc that swells and
    // fades over t = 0..1.
    function steam(ctx, x, y, r, t) {
        const a = (1 - t) * 0.7;
        if (a <= 0.01) return;
        const rr = r * (0.6 + 0.9 * t);
        const g = ctx.createRadialGradient(x, y, 0, x, y, rr);
        g.addColorStop(0, `rgba(240,245,250,${a.toFixed(3)})`);
        g.addColorStop(1, 'rgba(240,245,250,0)');
        ctx.fillStyle = g;
        ctx.beginPath(); ctx.arc(x, y, rr, 0, Math.PI * 2); ctx.fill();
    }

    /**
     * env: { tick, toCanvas, scale, coveredAt?, alpha? }
     * inferno: {X, Y, start, end, weapon, cells?}
     */
    function drawInferno(ctx, inf, env) {
        const { tick, toCanvas, scale } = env;
        if (tick < inf.start || tick > inf.end) return;
        const fade = (inf.end - tick < 96 ? (inf.end - tick) / 96 : 1) * (env.alpha == null ? 1 : env.alpha);
        const pos = toCanvas(inf.X, inf.Y);
        const maxR = L.infernoMaxRadius(inf.weapon);
        const rPx = L.fireSpreadRadius(tick - inf.start, maxR) / scale;
        let cells = null;
        if (inf.cells && inf.cells.length) {
            const { burning, out } = L.fireCellsAt(inf, tick, env.coveredAt);
            cells = burning.map(c => toCanvas(c.X, c.Y));
            const puff = Math.max(4, 40 / scale);
            for (const o of out) {
                const p = toCanvas(o.X, o.Y);
                steam(ctx, p.x, p.y, puff, o.age / L.STEAM_TICKS);
            }
        }
        drawFire(ctx, {
            x: pos.x, y: pos.y, rPx, tick,
            seed: (inf.start * 17 + Math.round(inf.X)) | 0,
            weapon: inf.weapon, alpha: fade, cells,
        });
    }

    /** env: { tick, toCanvas, scale, coveredAt? } */
    function drawFizzle(ctx, f, env) {
        const st = L.fizzleAt(f, env.tick, env.coveredAt);
        if (!st) return;
        const p = env.toCanvas(f.X, f.Y);
        const r = Math.max(5, 60 / env.scale);
        if (st.kind === 'steam') {
            steam(ctx, p.x, p.y, r, st.t);
        } else {
            const a = (1 - st.t) * 0.8;
            const g = ctx.createRadialGradient(p.x, p.y, 0, p.x, p.y, r * (0.5 + st.t));
            g.addColorStop(0, `rgba(255,200,90,${a.toFixed(3)})`);
            g.addColorStop(1, 'rgba(255,90,20,0)');
            ctx.fillStyle = g;
            ctx.beginPath(); ctx.arc(p.x, p.y, r * (0.5 + st.t), 0, Math.PI * 2); ctx.fill();
        }
    }

    window.UtilFX = { drawSmoke, drawInferno, drawFizzle, drawFire, walkMask, walkableFn, coverageFn };
})();
