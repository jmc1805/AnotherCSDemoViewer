/**
 * Unit tests for the utility-rendering math (static/utilfx.logic.js).
 * Run: node test/utilfx.logic.test.mjs   (no deps, no browser)
 *
 * What matters: molotov/incendiary classification from trajectory data
 * (incl. the parser's additive `weapon` field taking precedence); the smoke
 * footprint from decoded voxels and its radar flood fallback (walls stop it,
 * it goes round corners, a corridor stretches it); HE holes refilling from
 * the edge and bullet tunnels; fire a smoke puts out (parser end ticks and
 * the derived fallback) and fizzled molotovs; fire spread easing to the
 * weapon-correct size, and deterministic blob layouts.
 */
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const U = require('../static/utilfx.logic.js');

let passed = 0, failed = 0;
const ok = (c, m) => { if (c) passed++; else { failed++; console.error('  ✗ FAIL:', m); } };
const eq = (a, b, m) => ok(a === b, `${m} (got ${JSON.stringify(a)}, want ${JSON.stringify(b)})`);

// ── classifyInfernos: explicit weapon field wins ──────────────────────────────
{
    const infs = [{ start_tick: 100, X: 0, Y: 0, thrower_name: 'a', weapon: 'Incendiary' }];
    eq(U.classifyInfernos(infs, [])[0], 'Incendiary', 'parser weapon field is used as-is');
}

// ── classifyInfernos: correlates by thrower + time from trajectory stream ─────
{
    const grenades = [
        // bob's incendiary flies and lands near (500,500) just before tick 1000
        { entity_id: 7, grenade_type: 'Incendiary', thrower: 'bob', tick: 940, X: 480, Y: 470 },
        { entity_id: 7, grenade_type: 'Incendiary', thrower: 'bob', tick: 990, X: 500, Y: 500 },
        // alice's molotov elsewhere, much earlier
        { entity_id: 9, grenade_type: 'Molotov', thrower: 'alice', tick: 200, X: 0, Y: 0 },
        // non-fire grenades must be ignored entirely
        { entity_id: 11, grenade_type: 'SmokeGrenade', thrower: 'bob', tick: 995, X: 500, Y: 500 },
    ];
    const infs = [
        { start_tick: 1000, X: 505, Y: 495, thrower_name: 'bob' },
        { start_tick: 230, X: 5, Y: 5, thrower_name: 'alice' },
        { start_tick: 5000, X: 0, Y: 0, thrower_name: 'nobody' },   // no match
    ];
    const w = U.classifyInfernos(infs, grenades);
    eq(w[0], 'Incendiary', "bob's fire classified from his incendiary landing");
    eq(w[1], 'Molotov', "alice's fire classified from her molotov");
    eq(w[2], 'Molotov', 'unmatched inferno falls back to Molotov');
}

// ── classifyInfernos: time window - stale landings don't claim new fires ──────
{
    const grenades = [
        { entity_id: 1, grenade_type: 'Incendiary', thrower: 'bob', tick: 100, X: 0, Y: 0 },
    ];
    const infs = [{ start_tick: 2000, X: 0, Y: 0, thrower_name: 'bob' }];
    eq(U.classifyInfernos(infs, grenades)[0], 'Molotov',
       'landing far outside the window is ignored (falls back)');
}

// ── clampEnd: caps display duration to the authoritative real-game max ────────
{
    // demo recorded a much longer end (entity lingering) - clamp wins
    eq(U.clampEnd(1000, 1000 + 22 * 64, U.FIRE_LIFETIME_TICKS), 1000 + U.FIRE_LIFETIME_TICKS,
       'inflated recorded duration is clamped to the real burn time');
    // recorded end genuinely earlier than the cap (e.g. round ended) - kept as-is
    eq(U.clampEnd(1000, 1200, U.FIRE_LIFETIME_TICKS), 1200,
       'a recorded end shorter than the cap is not extended');
    // missing end_tick - falls back to start + cap
    eq(U.clampEnd(1000, null, U.SMOKE_LIFETIME_TICKS), 1000 + U.SMOKE_LIFETIME_TICKS,
       'missing end_tick falls back to start + max lifetime');
    eq(U.FIRE_LIFETIME_TICKS, 450, 'fire lifetime is exactly 7.03125s @ 64 tick');
    eq(U.SMOKE_LIFETIME_TICKS, 1152, 'smoke lifetime is exactly 18s @ 64 tick');
}

// ── infernoMaxRadius: CT incendiary burns smaller than T molotov ──────────────
{
    ok(U.infernoMaxRadius('Incendiary') < U.infernoMaxRadius('Molotov'),
       'incendiary footprint smaller than molotov');
    eq(U.infernoMaxRadius('Molotov'), U.MOLOTOV_RADIUS, 'molotov uses MOLOTOV_RADIUS');
}

// ── fireSpreadRadius: grows monotonically to the max, starts small ────────────
{
    const max = U.MOLOTOV_RADIUS;
    const r0 = U.fireSpreadRadius(0, max);
    const rMid = U.fireSpreadRadius(U.FIRE_SPREAD_TICKS / 2, max);
    const rFull = U.fireSpreadRadius(U.FIRE_SPREAD_TICKS, max);
    ok(r0 < max * 0.25, `starts small (${r0.toFixed(1)} vs max ${max})`);
    ok(r0 < rMid && rMid < rFull, 'radius grows monotonically');
    ok(Math.abs(rFull - max) < 1e-9, 'reaches full size at spread end');
    ok(U.fireSpreadRadius(9999, max) <= max, 'never exceeds max');
}

// ── smoke footprint: decoded voxels are the source when present ───────────────
{
    const smoke = { X: 100, Y: 200, voxels: [0, 0, 0, 0, 1, 0, 1, 7, -1, 0, 1, 7] };
    const fp = U.smokeFootprint(smoke, null);
    eq(fp.source, 'voxels', 'voxels win over any fallback');
    eq(fp.cells.length, 3, 'one cell per quad');
    // voxel k spans [det + (k-16)*16, det + (k-15)*16): dx 0 is centred +8
    eq(fp.cells[0].x, 108, 'column centre x = det + (dx+0.5)*16');
    eq(fp.cells[2].x, 92, 'negative dx lands west of the detonation');
    eq(fp.cells[1].arrive, 7, 'arrival tick carried through');
    eq(U.smokeCovers(smoke, fp, 101, 201, 100), 1, 'detonation column covered once arrived');
    eq(U.smokeCovers(smoke, fp, 125, 201, 3), 0, 'column not yet arrived is not covered');
    eq(U.smokeCovers(smoke, fp, 500, 500, 100), 0, 'outside the footprint is not covered');
}

// ── flood fallback: stops at a wall, wraps round it, spends its budget ────────
{
    const smoke = { X: 0, Y: 0 };
    // a wall at x 48..64 (dx = 3), from far south up to y = 64 (dy < 4)
    const wall = (wx, wy) => !(wx >= 48 && wx < 64 && wy < 64);
    const cells = U.cellsFromFlood(smoke, wall, { columns: 5000, reach: 16 });
    const at = (dx, dy) => cells.find(c => c.dx === dx && c.dy === dy);
    ok(!at(3, 0), 'no cell inside the wall');
    const beyond = at(4, 0);
    ok(beyond && beyond.dist > 4, `far side reached round the wall, geodesic dist ${beyond && beyond.dist}`);
    ok(cells.every((c, i) => i === 0 || c.dist >= cells[i - 1].dist), 'cells come nearest-first');
    eq(U.cellsFromFlood(smoke, null, { columns: 50 }).length, 50, 'fill stops at the column budget');
    const reachOf = cs => Math.max(...cs.map(c => Math.abs(c.dx)));
    const corridor = U.cellsFromFlood(smoke, (wx, wy) => Math.abs(wy) < 16, { columns: 20 });
    const open = U.cellsFromFlood(smoke, null, { columns: 20 });
    ok(reachOf(corridor) > reachOf(open) + 1,
       'in a corridor the same budget reaches further - the game shape, not a circle');
    const disc = U.smokeFootprint({ X: 0, Y: 0 }, null);
    eq(disc.source, 'disc', 'no radar → disc');
    ok(disc.cells.every(c => c.dx * c.dx + c.dy * c.dy <= U.FALLBACK_REACH ** 2), 'disc within reach');
    eq(at(0, 0).arrive, 0, 'fallback arrival from the measured table');
    ok(U.ARRIVE_BY_DIST.every((v, i) => i === 0 || v >= U.ARRIVE_BY_DIST[i - 1]), 'arrival table monotonic');
}

// ── cellPresence: fades in after arrival ─────────────────────────────────────
{
    const c = { arrive: 20 };
    eq(U.cellPresence(c, 10), 0, 'before arrival');
    eq(U.cellPresence(c, 20 + U.CELL_FADE_TICKS / 2), 0.5, 'half way through the fade');
    eq(U.cellPresence(c, 999), 1, 'settled');
}

// ── heHoles: opens fast, then refills from the EDGE (radius shrinks) ─────────
{
    const smoke = { start: 1000, end: 2200, X: 0, Y: 0 };
    const he = [{ tick: 1500, X: 30, Y: 0 }];
    const h1 = U.heHoles(smoke, he, 1500 + U.HOLE_PUNCH_TICKS);
    eq(h1.length, 1, 'hole exists right after detonation');
    ok(Math.abs(h1[0].r - U.HE_HOLE_RADIUS) < 1e-9, 'fully open at punch end');
    const h2 = U.heHoles(smoke, he, 1500 + Math.floor(U.HOLE_REGROW_TICKS * 0.5));
    ok(h2.length === 1 && h2[0].r < h1[0].r, 'radius shrinks as the smoke flows back');
    eq(U.heHoles(smoke, he, 1500 + U.HOLE_REGROW_TICKS + 1).length, 0, 'gone after regrow');
    eq(U.heHoles(smoke, he, 1490).length, 0, 'no hole before the HE');
    eq(U.heHoles(smoke, [{ tick: 1500, X: 9999, Y: 0 }], 1510).length, 0, 'distant HE does not carve');
    eq(U.heHoles(smoke, [{ tick: 900, X: 0, Y: 0 }], 1000).length, 0, 'HE before the smoke ignored');
}

// ── bulletTunnels: ray through the smoke, pitch-gated, closes with age ───────
{
    const smoke = { start: 0, end: 2000, X: 0, Y: 0, Z: 0 };
    const shot = (o) => Object.assign({ tick: 100, eye_x: -500, eye_y: 0, eye_z: 64, yaw: 0, pitch: 0 }, o);
    const t = U.bulletTunnels(smoke, [shot()], 101);
    eq(t.length, 1, 'level shot across the smoke cuts a tunnel');
    ok(t[0].x2 > 0, 'tunnel runs past the smoke centre');
    eq(U.bulletTunnels(smoke, [shot({ yaw: 180 })], 101).length, 0, 'shot away from the smoke: none');
    eq(U.bulletTunnels(smoke, [shot({ yaw: 90 })], 101).length, 0, 'shot sideways: none');
    eq(U.bulletTunnels(smoke, [shot({ pitch: -45 })], 101).length, 0, 'shot over the top: none');
    eq(U.bulletTunnels(smoke, [shot({ pitch: 45 })], 101).length, 0, 'shot into the floor first: none');
    eq(U.bulletTunnels(smoke, [shot()], 100 + U.TUNNEL_TICKS + 1).length, 0, 'closed after its life');
    ok(U.bulletTunnels(smoke, [shot()], 100 + U.TUNNEL_TICKS / 2)[0].r < t[0].r, 'narrows as it closes');
    eq(U.bulletTunnels(smoke, [shot({ eye_x: null })], 101).length, 0, 'shot without aim data ignored');
}

// ── carveAt: circles and capsules, feathered ─────────────────────────────────
{
    const holes = [{ kind: 'circle', x: 0, y: 0, r: 100 },
                   { kind: 'capsule', x1: 0, y1: 500, x2: 400, y2: 500, r: 10 }];
    eq(U.carveAt(0, 0, holes), 0, 'circle centre cleared');
    eq(U.carveAt(1000, 0, holes), 1, 'far away untouched');
    const rim = U.carveAt(90, 0, holes);
    ok(rim > 0 && rim < 1, `feathered rim (${rim.toFixed(2)})`);
    eq(U.carveAt(200, 500, holes), 0, 'capsule axis cleared');
    eq(U.carveAt(200, 530, holes), 1, 'beside the capsule untouched');
}

// ── fireCellsAt: parser end ticks, and the derived smoke fallback ────────────
{
    const inf = { cells: [
        { tick: 10, X: 0, Y: 0, end: 100 },
        { tick: 12, X: 500, Y: 0 },            // still burning (no end)
        { tick: 400, X: 0, Y: 500 },           // not ignited yet at 110
    ] };
    const smokeAt = (x) => (wx, wy) => (Math.hypot(wx - x, wy) < 50 ? 1 : 0);
    let r = U.fireCellsAt(inf, 110, smokeAt(0));
    eq(r.burning.length, 1, 'only the unextinguished, ignited cell burns');
    eq(r.out.length, 1, 'the cell a smoke put out steams');
    r = U.fireCellsAt(inf, 110, smokeAt(9999));
    eq(r.out.length, 0, 'burnt out with no smoke there: no steam');
    r = U.fireCellsAt(inf, 100 + U.STEAM_TICKS + 1, smokeAt(0));
    eq(r.out.length, 0, 'steam gone after its window');
    // old parse: no end ticks - the smoke itself puts the cell out
    const old = { cells: [{ tick: 10, X: 0, Y: 0 }, { tick: 12, X: 500, Y: 0 }] };
    const smokeFrom = (t0) => (wx, wy, t) => (t >= t0 && Math.hypot(wx, wy) < 50 ? 1 : 0);
    r = U.fireCellsAt(old, 208, smokeFrom(200));
    eq(r.burning.length, 1, 'derived: covered cell no longer burns');
    eq(r.out.length, 1, 'derived: and steams');
    ok(r.out[0].age >= 4 && r.out[0].age <= 12, `derived steam age ~8 (${r.out[0].age})`);
    r = U.fireCellsAt(old, 400, smokeFrom(200));
    eq(r.out.length, 0, 'derived: long-covered cell is simply out, no steam');
}

// ── fizzleAt: steam inside a smoke, burst outside ────────────────────────────
{
    const f = { tick: 100, X: 0, Y: 0 };
    eq(U.fizzleAt(f, 110, () => 1).kind, 'steam', 'in a smoke → steam');
    eq(U.fizzleAt(f, 110, () => 0).kind, 'burst', 'outside → burst');
    eq(U.fizzleAt(f, 90, () => 1), null, 'before it');
    eq(U.fizzleAt(f, 100 + U.FIZZLE_TICKS + 1, () => 1), null, 'after its life');
}

// ── blobLayout: deterministic, inside unit disc ───────────────────────────────
{
    const a = U.blobLayout(1234, 8), b = U.blobLayout(1234, 8);
    eq(JSON.stringify(a), JSON.stringify(b), 'same seed → identical layout');
    ok(JSON.stringify(a) !== JSON.stringify(U.blobLayout(999, 8)), 'different seed differs');
    ok(a.every(bl => Math.hypot(bl.dx, bl.dy) <= 1 && bl.r > 0), 'blobs inside unit disc');
    eq(a.length, 8, 'requested count honoured');
}

console.log(`\nutilfx.logic: ${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
