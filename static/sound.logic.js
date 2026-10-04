/**
 * sound.logic.js - what can be HEARD on the map right now, and from how far.
 *
 * The 2D replayer's audibility layer used to draw footsteps and nothing else,
 * which is misleading in the direction that matters: a footstep carries 1100
 * units, an unsuppressed gunshot 2869, and the bomb plant 4100. Showing only
 * the quietest of the three makes the map look far safer than it is.
 *
 * EVERY RADIUS BELOW IS TRANSCRIBED FROM CS2'S OWN SOUNDEVENT FILES, and
 * `tools/extract_sound_params.py` re-derives them from the VPK and fails on a
 * mismatch - the same contract `tools/extract_map_calibration.mjs` has for
 * radar calibration. Do not adjust one by eye. `CS2_SOUND.md` is the research;
 * the three things it establishes that this module has to encode are:
 *
 *   1. CS2 has no radii. Each soundevent carries a `distance_volume_mapping_
 *      curve` of (distance, volume) keyframes, and `soundstacks_csgo_mega`
 *      culls the voice once the curve falls under `voice_culling_threshold`.
 *      So the curve's zero crossing IS a hard cutoff, which is what makes a
 *      single radius a fair summary of it.
 *   2. Loud sounds are TWO events - a near layer plus a `*Distant` child that
 *      fades in around 800u. The ceiling is the child's, not the parent's:
 *      reading only `Weapon_AK47.Single` gives 2500 and misses the layer that
 *      does all the long-range work. All 32 weapon distant layers end at the
 *      same 2868.57u, which is why one `gunshot` constant covers every
 *      unsuppressed weapon even though their near layers differ (1288-2800).
 *   3. The distance is THREE-DIMENSIONAL - see sliceRadius() below.
 *
 * What a ring here can never model: occlusion. CS2 runs Steam Audio, so a wall
 * applies a per-frequency-band transmission rather than a fixed loss or a
 * cutoff, and the near and distant layers of one gunshot are occluded by
 * different amounts on purpose (`occlusion_intensity` 0.6 vs 0.0 - the far-off
 * crack is authored to carry through geometry that muffles the near report).
 * A 2D viewer has no map geometry, so every ring drawn from this module is an
 * UPPER BOUND: the true audible set is the ring minus whatever the walls take.
 *
 * Only sounds this repo's parsed data can actually witness are modelled:
 * movement, gunfire, detonations, fire ignition and the bomb. Reloads are real
 * and carry 1100u - and are suppressed to near-nothing when the player is
 * shift-walking (`suppression_falloff_multiplier` 0.2, `..._volume_multiplier`
 * 0.07 on 154 handling events) - but nothing in the demo export records them,
 * and inventing them from inventory changes would be a guess drawn as a
 * measurement. Landing/ladder/water are likewise omitted: a Z delta can
 * suggest a landing but cannot distinguish it from a ramp.
 *
 * Pure: no DOM, no canvas. Unit-tested by test/sound.logic.test.mjs.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.SoundLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    const TICKRATE = 64;

    // World units, from the distance_volume_mapping_curve of the named event.
    // A "+" row is a near layer plus its *Distant child; the number is the
    // child's horizon, because that is the one that carries.
    const RADII = {
        footstep:    1100,   // Base.Footstep - identical on all 144 surfaces
        gunshot:     2869,   // Weapon_*.Single + *.SingleDistant (2868.57)
        gunshot_sil: 1400,   // Weapon_USP.SilencedShot - no distant layer exists
        explosion:   2800,   // BaseGrenade/Flashbang .Explode + .ExplodeDistant
        fire_ignite: 3000,   // Molotov.Start - the whoosh when it catches
        fire_loop:   1200,   // Inferno.Loop - see the note in events()
        bomb_plant:  4100,   // c4.plant - the loudest sound in the game
        bomb_defuse: 2000,   // c4.disarmstart / c4.disarmfinish
    };

    // How long a one-shot sound stays drawn, in ticks. These are display
    // decays, not physical durations: the point is to make an instantaneous
    // event visible while scrubbing, not to claim the sound lasted this long.
    // Deliberately NOT measured - there is nothing in the game data to measure
    // them against, because the game has no equivalent of a scrub bar.
    const DECAY = {
        gunshot:   Math.round(0.35 * TICKRATE),
        explosion: Math.round(0.9 * TICKRATE),
        bomb:      Math.round(1.2 * TICKRATE),
    };

    // Ring colour per kind, as "r,g,b" for an rgba() the caller composes with
    // its own alpha. One table for both canvas pages, so a gunshot ring is the
    // same colour in the replayer and the analyser.
    const COLORS = {
        footstep:  '255,235,150',
        gunshot:   '255,120,90',
        explosion: '255,170,60',
        fire:      '255,110,40',
        bomb:      '120,220,255',
    };

    // Suppressed weapons, per `m_eSilencerType` in scripts/weapons.vdata. The
    // MP5-SD is INTEGRATED and the other two DETACHABLE; all three fire events
    // carry the identical suppressed curve and have no *Distant layer.
    //
    // The MP5-SD is the one that is easy to miss - its soundevent is named
    // `Weapon_MP5.Single`, exactly like an ordinary rifle's, so nothing but the
    // curve and the vdata gives it away. The parser emits both the `weapon_`
    // form and the bare name depending on the surface, so both are matched.
    //
    // The USP-S and M4A1-S can detach the silencer and have a second, loud fire
    // event for that state, which a demo's weapon name cannot distinguish. They
    // are treated as always suppressed: that is an assumption, and the rarer of
    // the two cases.
    const SILENCED = /(usps|usp_silencer|m4a1_silencer|mp5sd)/;

    /** Audible radius of one shot, in world units. */
    function shotRadius(weapon) {
        const w = String(weapon || '').toLowerCase();
        return SILENCED.test(w) ? RADII.gunshot_sil : RADII.gunshot;
    }

    /**
     * The ground-plane radius of an audible SPHERE, seen from `dz` above or
     * below its centre.
     *
     * CS2 attenuates on a straight-line 3-D distance: the `calc_distance`
     * operator takes the event's float3 position and the listener's float3
     * position, with no flattening anywhere in the stack. So a sound fills a
     * sphere, and the circle this module's radii describe is that sphere's
     * widest slice - correct only for a listener at the same height.
     *
     * A listener `dz` units above or below hears it out to sqrt(r^2 - dz^2),
     * and not at all once |dz| >= r. The shape of that is worth knowing before
     * reading a ring on Nuke or Vertigo: it is flat then sudden. 500 units of
     * separation costs a footstep only ~10% of its ground reach (1100 -> 980),
     * 1000 units costs it 58% (-> 458), and at 1100 it is gone. So height is
     * nearly free right up until it takes everything.
     *
     * `dz == null` means the height is not known - an old parse with no Z, or
     * no listener at all - and returns the full radius rather than 0. Absent is
     * not zero: guessing 0 would silently claim same-floor.
     */
    function sliceRadius(radius, dz) {
        if (dz == null || !isFinite(dz)) return radius;
        const r2 = radius * radius - dz * dz;
        return r2 <= 0 ? 0 : Math.sqrt(r2);
    }

    /**
     * Movement audibility for one player.
     *
     * CS2 has a global silent-movement cutoff (~135 u/s): below it, movement
     * makes no sound at all. Above it the sound does not grow - a footstep is
     * a footstep - so the radius is flat and only the fade-in near the
     * threshold varies, which keeps the ring from popping on and off as a
     * walking player crosses the cutoff.
     *
     * The cutoff is the one number in this module that is NOT in the game
     * files: whether to emit a footstep is game code, not data, and every
     * surface's event carries the same 1100u curve. `scripts/weapons.vdata`
     * bounds it, though - the slowest run is the Negev at 150 u/s and the
     * fastest shift-walk is the knife at ~130, so any fixed threshold in
     * (130, 150] makes every walk silent and every run audible, and 135 is in
     * that window.
     *
     * Returns null when the player is inaudible.
     */
    function movement(speed, opts) {
        opts = opts || {};
        const cutoff = opts.cutoff === undefined ? 135 : opts.cutoff;
        const margin = opts.margin === undefined ? 20 : opts.margin;
        if (speed == null || !isFinite(speed)) return null;
        if (speed < cutoff - margin) return null;
        const fade = Math.max(0, Math.min(1, (speed - (cutoff - margin)) / margin));
        return { radius: RADII.footstep, alpha: fade, kind: 'footstep' };
    }

    /** Linear fade from 1 at the event tick to 0 at tick+decay. */
    function decayAlpha(tick, eventTick, decayTicks) {
        if (eventTick == null || tick < eventTick) return 0;
        const age = tick - eventTick;
        if (age >= decayTicks) return 0;
        return 1 - age / decayTicks;
    }

    /**
     * Every non-movement sound audible at `tick`.
     *
     * Inputs are the viewer's own event arrays, all optional - a match parsed
     * before a given array existed simply contributes nothing rather than
     * throwing. Movement is handled per player by movement() above, since it
     * needs the caller's smoothed speed.
     *
     * `roundStart` scopes the scan the same way the ground-item and bomb
     * layers are scoped: a gunshot from the previous round is not audible now.
     *
     * Each source carries `z` when the parse recorded one, so the caller can
     * run sliceRadius() against a listener; it is undefined otherwise, which
     * sliceRadius reads as "unknown", not as "ground level".
     */
    function events(opts) {
        opts = opts || {};
        const tick = opts.tick || 0;
        const from = opts.roundStart == null ? -Infinity : opts.roundStart;
        const out = [];

        const push = (src, radius, kind, eventTick, decay) => {
            if (eventTick == null || eventTick < from) return;
            const a = decayAlpha(tick, eventTick, decay);
            if (a <= 0) return;
            const x = src.X != null ? src.X : src.x;
            const y = src.Y != null ? src.Y : src.y;
            if (typeof x !== 'number' || typeof y !== 'number') return;
            const z = src.Z != null ? src.Z : src.z;
            out.push({
                x: x, y: y, radius: radius, kind: kind, alpha: a,
                z: typeof z === 'number' ? z : undefined,
            });
        };

        (opts.shots || []).forEach(s => {
            // Shots carry the shooter's eye position; fall back to X/Y for
            // older exports that only had the feet origin.
            const src = (s.eye_x != null && s.eye_y != null)
                ? { x: s.eye_x, y: s.eye_y, z: s.eye_z } : s;
            push(src, shotRadius(s.weapon), 'gunshot', s.tick, DECAY.gunshot);
        });
        (opts.he || []).forEach(g => push(g, RADII.explosion, 'explosion', g.tick, DECAY.explosion));
        (opts.flashes || []).forEach(g => push(g, RADII.explosion, 'explosion', g.tick, DECAY.explosion));

        // A molotov makes two quite different sounds and only the first is a
        // one-shot: `Molotov.Start` is a 3000u whoosh as it catches, and
        // `Inferno.Loop` is a 1200u loop that runs for the whole burn. Only
        // the ignition is drawn. The loop would need the fire's lifetime, which
        // `UtilFXLogic.FIRE_LIFETIME_TICKS` already owns - importing it here, or
        // worse re-declaring it, is exactly the two-copies-drift this repo
        // keeps getting bitten by, and a ring that outlives the flames it
        // belongs to is worse than no ring.
        (opts.infernos || []).forEach(f => {
            const t = f.start_tick != null ? f.start_tick : f.tick;
            push(f, RADII.fire_ignite, 'fire', t, DECAY.explosion);
        });

        (opts.bomb || []).forEach(b => {
            // The plant and the defuse are not one sound: 4100u against 2000u.
            // Only these two of the eight bomb events make a noise worth a
            // ring - a drop or a pickup is a handling sound.
            if (b.event === 'plant') push(b, RADII.bomb_plant, 'bomb', b.tick, DECAY.bomb);
            else if (b.event === 'defuse') push(b, RADII.bomb_defuse, 'bomb', b.tick, DECAY.bomb);
        });

        return out;
    }

    return {
        RADII, DECAY, TICKRATE, SILENCED, COLORS,
        shotRadius, sliceRadius, movement, decayAlpha, events,
    };
}));
