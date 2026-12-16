/**
 * utilfx.logic.js - pure math behind the game-faithful utility rendering
 * (smokes that flood the map the way the game's voxel fill does, holes HE
 * and bullets cut through them, fire a smoke puts out, fire that spreads over
 * time, molotov-vs-incendiary sizing). No DOM, no canvas: unit-testable under
 * node (test/utilfx.logic.test.mjs). The canvas glue lives in
 * static/utilfx.js; consumers are viewer.js, multi.js and instantreplay.js.
 *
 * All radii here are WORLD UNITS - callers convert to base px with
 * worldUnits / mapConfig.scale (the per-map calibration in MAP_LIBRARY).
 * Old util rendering used hardcoded canvas-px radii; this module is the
 * single place the real-game sizes live.
 *
 * Data reality (see cmd/parser/main.go): the `infernos` array is a bare
 * centroid + start/end ticks - no weapon field on matches parsed before the
 * additive `weapon`/`cells` fields landed. classifyInfernos() therefore
 * falls back to correlating each inferno with the Molotov/Incendiary
 * projectile trajectories in `grenades` (thrower + time + landing point),
 * which exist in every processed match.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.UtilFXLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    // ── Real-game sizes (world units) ────────────────────────────────────────
    const MOLOTOV_RADIUS    = 140;  // T molotov fire footprint (larger)
    const INCENDIARY_RADIUS = 110;  // CT incendiary burns a smaller area
    const HE_HOLE_RADIUS    = 100;  // hole an HE carves through a smoke (unmeasured)
    const FIRE_SPREAD_TICKS = 128;  // ~2 s: fire grows from impact to full size
    const HOLE_REGROW_TICKS = 160;  // ~2.5 s: carved smoke refills
    const HOLE_PUNCH_TICKS  = 6;    // carve opens near-instantly

    // Authoritative real-game durations (@ 64 tick/s, per the CS wiki: fire
    // burns 7.03125s for both molotov and incendiary, smoke lasts 18s once
    // deployed). The demo's InfernoExpired/SmokeExpired events fire well
    // after this - they track entity/ember persistence, not the actual
    // burn/screen duration (observed on real matches: recorded durations
    // cluster around 20-22s) - so displayed lifetime is always clamped to
    // these rather than trusting the recorded end_tick.
    const FIRE_LIFETIME_TICKS  = 450;   // 7.03125 s
    const SMOKE_LIFETIME_TICKS = 1152;  // 18 s

    // Clamp a recorded end_tick (possibly null/missing, possibly inflated by
    // demo entity-lingering) to the authoritative max lifetime from start.
    // Never extends a genuinely-early end (e.g. round ending) past `startTick`.
    function clampEnd(startTick, endTick, maxTicks) {
        const recorded = (endTick == null) ? Infinity : endTick;
        return Math.min(recorded, startTick + maxTicks);
    }

    // ── Deterministic PRNG (mulberry32) - stable per-entity visuals ─────────
    function rng(seed) {
        let a = seed >>> 0;
        return function () {
            a |= 0; a = (a + 0x6D2B79F5) | 0;
            let t = Math.imul(a ^ (a >>> 15), 1 | a);
            t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
            return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
        };
    }

    // Blob layout for the volumetric smoke look / fire tongues: `count`
    // pseudo-random circles inside the unit disc, deterministic for a seed so
    // a given smoke keeps its shape between frames. Returns [{dx,dy,r}] with
    // dx/dy in [-1,1] (fraction of parent radius) and r a fraction of it.
    function blobLayout(seed, count) {
        const r = rng(seed);
        const blobs = [];
        for (let i = 0; i < count; i++) {
            const ang = r() * Math.PI * 2;
            const dist = Math.sqrt(r()) * 0.62;       // bias toward the core
            blobs.push({
                dx: Math.cos(ang) * dist,
                dy: Math.sin(ang) * dist,
                r: 0.38 + r() * 0.34,
                phase: r() * Math.PI * 2,             // per-blob drift phase
            });
        }
        return blobs;
    }

    const easeOut = t => 1 - Math.pow(1 - Math.min(1, Math.max(0, t)), 3);

    // Fire footprint radius at `age` ticks: eases out from ~15% to the
    // weapon's full radius over FIRE_SPREAD_TICKS (in-game fire spreads
    // outward from the impact point rather than appearing full-size).
    function fireSpreadRadius(age, maxRadius, spreadTicks) {
        const st = spreadTicks || FIRE_SPREAD_TICKS;
        return maxRadius * (0.15 + 0.85 * easeOut(age / st));
    }

    function infernoMaxRadius(weapon) {
        return weapon === 'Incendiary' ? INCENDIARY_RADIUS : MOLOTOV_RADIUS;
    }

    // ── Molotov vs incendiary classification ────────────────────────────────
    // Prefer the parser's additive `weapon` field (new parses). Otherwise
    // correlate: reduce the huge per-frame `grenades` trajectory stream to
    // one landing record per fire-grenade entity, then match each inferno to
    // the record with the same thrower whose last-seen tick is closest to
    // (and at most `window` ticks before / slightly after) the fire start,
    // breaking ties by landing-point distance when positions are usable.
    // Returns a new array of 'Molotov' | 'Incendiary' aligned with infernos.
    function classifyInfernos(infernos, grenades, opts) {
        const o = opts || {};
        const windowTicks = o.windowTicks || 256;
        const fireEnts = new Map();   // entity_id -> {type, thrower, tick, x, y}
        for (const g of grenades || []) {
            if (g.grenade_type !== 'Molotov' && g.grenade_type !== 'Incendiary') continue;
            const prev = fireEnts.get(g.entity_id);
            if (!prev || g.tick >= prev.tick) {
                fireEnts.set(g.entity_id, {
                    type: g.grenade_type, thrower: g.thrower,
                    tick: g.tick, x: g.X, y: g.Y,
                });
            }
        }
        const landings = [...fireEnts.values()];
        return (infernos || []).map(inf => {
            if (inf.weapon === 'Molotov' || inf.weapon === 'Incendiary') return inf.weapon;
            let best = null, bestScore = Infinity;
            for (const l of landings) {
                if (l.thrower !== inf.thrower_name) continue;
                const dt = inf.start_tick - l.tick;   // landing precedes the fire
                if (dt < -32 || dt > windowTicks) continue;
                // Time distance dominates; positional distance breaks ties
                // (inferno centroid can be (0,0) on old parses, so only use
                // position when both look sane).
                let score = Math.abs(dt);
                if ((inf.X || inf.Y) && (l.x || l.y)) {
                    score += Math.hypot(inf.X - l.x, inf.Y - l.y) / 100;
                }
                if (score < bestScore) { bestScore = score; best = l; }
            }
            return best ? best.type : 'Molotov';
        });
    }

    // ── Smoke volume: the footprint ─────────────────────────────────────────
    // A CS2 smoke is a flood fill over a 16-unit voxel grid, not a sphere:
    // it pours down corridors and stops at walls. New parses carry the game's
    // own voxel stream, decoded by cmd/parser/smokevoxels.go into `voxels` -
    // flat quads [dx, dy, dist, arrive] per grid column (see that file for
    // how the format was established). Old parses get the same model run over
    // the radar's walkable pixels instead. Both produce the same cell list, so
    // everything downstream is one code path.
    const VOXEL_SIZE = 16;           // world units per voxel (measured, smokevoxels.go)
    // Median columns an 18 s smoke covers, and the fill's reach from its
    // detonation: 321 of 92 decoded smokes (p10 231, p90 418), reaching the
    // 16-voxel edge of the game's own 32^3 grid. Fallback budget only.
    const FALLBACK_COLUMNS = 321;
    const FALLBACK_REACH = 16;
    // Median ticks after detonation at which a column at fill distance d
    // arrived, over the same 92 smokes (index = d). The bloom is ~1 s to d=7,
    // then the edge keeps creeping outward for most of the smoke's life.
    const ARRIVE_BY_DIST = [0, 0, 0, 0, 0, 8, 22, 22, 57, 66, 127, 178, 232, 267, 323, 385, 470];
    const CELL_FADE_TICKS = 16;      // a column fades in rather than popping

    // Cells from the parser's decoded voxel stream. World column centres:
    // voxel k spans [det + (k-16)*16, det + (k-15)*16).
    function cellsFromVoxels(smoke) {
        const v = smoke.voxels, out = [];
        for (let i = 0; i + 3 < v.length; i += 4) {
            out.push({
                dx: v[i], dy: v[i + 1],
                x: smoke.X + (v[i] + 0.5) * VOXEL_SIZE,
                y: smoke.Y + (v[i + 1] + 0.5) * VOXEL_SIZE,
                dist: v[i + 2], arrive: v[i + 3],
            });
        }
        return out;
    }

    // Fallback: a 4-connected flood fill from the detonation over whatever
    // `walkable(wx, wy)` says is floor, filling nearest-first until the
    // measured column budget is spent. Geodesic by construction - the fill
    // goes round a wall, never through it - and a corridor gets a long thin
    // smoke where an open room gets a round one, which is what the budget
    // does in the game. With no walkable function the result is a disc.
    function cellsFromFlood(smoke, walkable, opts) {
        const o = opts || {};
        const budget = o.columns || FALLBACK_COLUMNS;
        const reach = o.reach || FALLBACK_REACH;
        const ok = (dx, dy) => {
            if (dx * dx + dy * dy > reach * reach) return false;
            if (!walkable) return true;
            return walkable(smoke.X + (dx + 0.5) * VOXEL_SIZE, smoke.Y + (dy + 0.5) * VOXEL_SIZE);
        };
        // Nearest-first by distance along the floor. 8-connected with a √2
        // diagonal: a 4-connected fill spent against a budget grows by
        // Manhattan distance and comes out a diamond. A diagonal step needs
        // both of its orthogonal neighbours open, so it cannot cut a corner.
        const okMemo = new Map();
        const open = (dx, dy) => {
            const k = dx + ',' + dy;
            if (!okMemo.has(k)) okMemo.set(k, ok(dx, dy));
            return okMemo.get(k);
        };
        const best = new Map([['0,0', 0]]);
        const done = new Set();
        const heap = new MinHeap();
        heap.push(0, [0, 0]);
        const out = [];
        // The detonation column is always filled: a smoke on a radar pixel the
        // image paints as solid (an overhang, a doorway) still exists.
        while (heap.size && out.length < budget) {
            const [d, [dx, dy]] = heap.pop();
            const key = dx + ',' + dy;
            if (done.has(key)) continue;
            done.add(key);
            const di = Math.round(d);
            out.push({
                dx, dy,
                x: smoke.X + (dx + 0.5) * VOXEL_SIZE,
                y: smoke.Y + (dy + 0.5) * VOXEL_SIZE,
                dist: di, arrive: ARRIVE_BY_DIST[Math.min(di, ARRIVE_BY_DIST.length - 1)],
            });
            for (const [sx, sy] of NEIGHBOURS_8) {
                const nx = dx + sx, ny = dy + sy;
                if (!open(nx, ny)) continue;
                if (sx && sy && !(open(dx + sx, dy) && open(dx, dy + sy))) continue;
                const nd = d + (sx && sy ? Math.SQRT2 : 1);
                const nk = nx + ',' + ny;
                if (done.has(nk) || (best.has(nk) && best.get(nk) <= nd)) continue;
                best.set(nk, nd);
                heap.push(nd, [nx, ny]);
            }
        }
        return out;
    }

    const NEIGHBOURS_8 = [[1, 0], [-1, 0], [0, 1], [0, -1], [1, 1], [1, -1], [-1, 1], [-1, -1]];

    // Minimal binary min-heap of [priority, value] pairs.
    function MinHeap() { this.a = []; }
    Object.defineProperty(MinHeap.prototype, 'size', { get() { return this.a.length; } });
    MinHeap.prototype.push = function (p, v) {
        const a = this.a; a.push([p, v]);
        let i = a.length - 1;
        while (i > 0) {
            const up = (i - 1) >> 1;
            if (a[up][0] <= a[i][0]) break;
            [a[up], a[i]] = [a[i], a[up]]; i = up;
        }
    };
    MinHeap.prototype.pop = function () {
        const a = this.a, top = a[0], last = a.pop();
        if (a.length) {
            a[0] = last;
            let i = 0;
            for (;;) {
                const l = 2 * i + 1, r = l + 1;
                let m = i;
                if (l < a.length && a[l][0] < a[m][0]) m = l;
                if (r < a.length && a[r][0] < a[m][0]) m = r;
                if (m === i) break;
                [a[m], a[i]] = [a[i], a[m]]; i = m;
            }
        }
        return top;
    };

    // The footprint of one smoke: decoded voxels when the parse has them,
    // else the flood fallback. Returned as {cells, byKey, source} where byKey
    // maps "dx,dy" to a cell for point lookups (smokeCovers).
    function smokeFootprint(smoke, walkable, opts) {
        const fromVoxels = Array.isArray(smoke.voxels) && smoke.voxels.length >= 4;
        const cells = fromVoxels ? cellsFromVoxels(smoke) : cellsFromFlood(smoke, walkable, opts);
        const byKey = new Map();
        for (const c of cells) byKey.set(c.dx + ',' + c.dy, c);
        return { cells, byKey, source: fromVoxels ? 'voxels' : (walkable ? 'radar' : 'disc') };
    }

    // How present one column is `age` ticks after the smoke popped: 0 before
    // it arrives, easing to 1 over CELL_FADE_TICKS.
    function cellPresence(cell, age) {
        return Math.max(0, Math.min(1, (age - cell.arrive) / CELL_FADE_TICKS));
    }

    // Is world (wx, wy) inside this footprint's smoke at `age`? Presence of
    // the column it falls in (0 outside the footprint).
    function smokeCovers(smoke, footprint, wx, wy, age) {
        const dx = Math.floor((wx - smoke.X) / VOXEL_SIZE);
        const dy = Math.floor((wy - smoke.Y) / VOXEL_SIZE);
        const c = footprint.byKey.get(dx + ',' + dy);
        return c ? cellPresence(c, age) : 0;
    }

    // ── Smoke volume: what clears it ─────────────────────────────────────────
    // HE: the existing punch timing, but the hole REFILLS FROM ITS EDGE - the
    // radius shrinks back to nothing - rather than the whole hole fading
    // uniformly, which is how the game's smoke flows back in. Returns circles
    // {x, y, r} in world units at `tick`.
    function heHoles(smoke, heList, tick, opts) {
        const o = opts || {};
        const holeR = o.holeRadius || HE_HOLE_RADIUS;
        const regrow = o.regrowTicks || HOLE_REGROW_TICKS;
        const punch = o.punchTicks || HOLE_PUNCH_TICKS;
        const reach = (o.reach || FALLBACK_REACH) * VOXEL_SIZE;
        const tickOf = o.tickOf || (h => h.tick);
        const out = [];
        for (const he of heList || []) {
            const ht = tickOf(he), age = tick - ht;
            if (age < 0 || age > regrow) continue;
            if (ht < smoke.start || ht > smoke.end) continue;
            if (Math.hypot(he.X - smoke.X, he.Y - smoke.Y) > reach + holeR) continue;
            const open = Math.min(1, age / punch);
            const refill = easeOut(Math.max(0, age - punch) / (regrow - punch));
            const r = holeR * open * (1 - refill);
            if (r > 1) out.push({ kind: 'circle', x: he.X, y: he.Y, r });
        }
        return out;
    }

    // Bullets cut thin tunnels through a smoke. PROVISIONAL, not measured:
    // no Valve file states how long a tunnel stays open or how wide it is,
    // and a clip recorded in CS2 is how these two should be pinned down
    // (the way the plant/defuse durations were). Until then they are
    // labelled guesses, not transcriptions.
    const TUNNEL_TICKS = 40;         // unmeasured
    const TUNNEL_WIDTH = 12;         // world units, unmeasured
    // Height of the smoke volume above its detonation point, for the pitch
    // test: the decoded fills occupy z 16..27 of the 32-voxel grid, i.e.
    // ~0-190u above the floor the grenade landed on.
    const SMOKE_HEIGHT = 12 * VOXEL_SIZE;

    // Tunnels through one smoke at `tick`: each recent shot is a ray from the
    // shooter's eye along yaw, kept only if its height (from pitch; Source
    // pitch is positive looking DOWN) is inside the smoke's vertical band
    // where it crosses the smoke. The ray runs from the eye to just past the
    // smoke's far edge - the demo does not record where a bullet stopped, so
    // the smoke is the only thing it is allowed to cut. Capsules
    // {x1, y1, x2, y2, r} in world units, shrinking closed as they age.
    function bulletTunnels(smoke, shots, tick, opts) {
        const o = opts || {};
        const life = o.tunnelTicks || TUNNEL_TICKS;
        const reach = (o.reach || FALLBACK_REACH) * VOXEL_SIZE;
        const tickOf = o.tickOf || (s => s.tick);
        const out = [];
        for (const s of shots || []) {
            const age = tick - tickOf(s);
            if (age < 0 || age > life) continue;
            if (s.eye_x == null || s.yaw == null) continue;
            const yaw = s.yaw * Math.PI / 180;
            const dirx = Math.cos(yaw), diry = Math.sin(yaw);
            // closest approach of the ray to the smoke centre
            const ox = smoke.X - s.eye_x, oy = smoke.Y - s.eye_y;
            const along = ox * dirx + oy * diry;
            if (along < 0) continue;                              // behind the shooter
            if (Math.abs(ox * diry - oy * dirx) > reach) continue; // misses sideways
            if (s.pitch != null && s.eye_z != null && smoke.Z != null) {
                const z = s.eye_z - Math.tan(s.pitch * Math.PI / 180) * along;
                if (z < smoke.Z - VOXEL_SIZE || z > smoke.Z + SMOKE_HEIGHT) continue;
            }
            const far = along + reach;
            const r = (TUNNEL_WIDTH / 2) * (1 - easeOut(age / life));
            if (r <= 0.5) continue;
            out.push({ kind: 'capsule', x1: s.eye_x, y1: s.eye_y,
                       x2: s.eye_x + dirx * far, y2: s.eye_y + diry * far, r });
        }
        return out;
    }

    // Distance from (px,py) to segment (x1,y1)-(x2,y2).
    function segDist(px, py, x1, y1, x2, y2) {
        const vx = x2 - x1, vy = y2 - y1;
        const len2 = vx * vx + vy * vy;
        const t = len2 ? Math.max(0, Math.min(1, ((px - x1) * vx + (py - y1) * vy) / len2)) : 0;
        return Math.hypot(px - (x1 + vx * t), py - (y1 + vy * t));
    }

    // 1 = untouched, 0 = fully cleared, for a world point against holes of
    // either kind. Soft over the outer third so a hole has a feathered rim.
    function carveAt(x, y, holes) {
        let f = 1;
        for (const h of holes || []) {
            const d = h.kind === 'capsule'
                ? segDist(x, y, h.x1, h.y1, h.x2, h.y2)
                : Math.hypot(x - h.x, y - h.y);
            if (d >= h.r) continue;
            f = Math.min(f, Math.max(0, (d / h.r - 0.66) / 0.34));
        }
        return f;
    }

    // ── Fire meets smoke ─────────────────────────────────────────────────────
    const STEAM_TICKS = 32;          // a put-out cell's steam puff, 0.5 s

    // One inferno's cells at `tick`: {burning, out} where `out` are cells that
    // went out within STEAM_TICKS and were covered by a smoke at the time -
    // the ones to draw steam on. New parses carry each cell's `end`; on old
    // parses a cell counts as out once a smoke has bloomed over it.
    // `coveredAt(wx, wy, t)` answers "was a smoke here at t" (presence 0..1).
    function fireCellsAt(inf, tick, coveredAt, opts) {
        const o = opts || {};
        const tickOf = o.tickOf || (c => c.tick);
        const endOf = o.endOf || (c => c.end);
        const burning = [], out = [];
        for (const c of inf.cells || []) {
            if (tickOf(c) > tick) break;                 // ignition-ordered
            let end = endOf(c);
            if (end == null && coveredAt && coveredAt(c.X, c.Y, tick) >= 0.5) {
                // derived: the first moment a smoke covered it. Only the steam
                // window needs the exact tick; anything older is just "out".
                end = tick - STEAM_TICKS - 1;
                for (let t = tick; t >= tick - STEAM_TICKS && t >= tickOf(c); t -= 4) {
                    if (coveredAt(c.X, c.Y, t) < 0.5) break;
                    end = t;
                }
            }
            if (end == null || end > tick) { burning.push(c); continue; }
            const age = tick - end;
            // The voxel stream reports a column a few ticks after the game put
            // the fire under it out, so coverage is read a fade-length later.
            if (age < STEAM_TICKS && coveredAt && coveredAt(c.X, c.Y, end + CELL_FADE_TICKS) > 0) {
                out.push({ X: c.X, Y: c.Y, age });
            }
        }
        return { burning, out };
    }

    const FIZZLE_TICKS = 48;         // a fizzled molotov's puff, 0.75 s

    // A molotov destroyed without igniting (parser `fizzles[]`): 'steam' when
    // it died inside a smoke - CS2 puts it out - else 'burst' (mid-air).
    function fizzleAt(f, tick, coveredAt, opts) {
        const tickOf = (opts && opts.tickOf) || (z => z.tick);
        const age = tick - tickOf(f);
        if (age < 0 || age > FIZZLE_TICKS) return null;
        const inSmoke = coveredAt ? coveredAt(f.X, f.Y, tickOf(f)) > 0 : false;
        return { kind: inSmoke ? 'steam' : 'burst', t: age / FIZZLE_TICKS };
    }

    return {
        MOLOTOV_RADIUS, INCENDIARY_RADIUS, HE_HOLE_RADIUS,
        FIRE_SPREAD_TICKS, HOLE_REGROW_TICKS, HOLE_PUNCH_TICKS,
        FIRE_LIFETIME_TICKS, SMOKE_LIFETIME_TICKS, clampEnd,
        rng, blobLayout, easeOut,
        fireSpreadRadius, infernoMaxRadius, classifyInfernos,
        VOXEL_SIZE, FALLBACK_COLUMNS, FALLBACK_REACH, ARRIVE_BY_DIST, CELL_FADE_TICKS,
        TUNNEL_TICKS, TUNNEL_WIDTH, SMOKE_HEIGHT, STEAM_TICKS, FIZZLE_TICKS,
        cellsFromVoxels, cellsFromFlood, smokeFootprint, cellPresence, smokeCovers,
        heHoles, bulletTunnels, carveAt, fireCellsAt, fizzleAt,
    };
}));
