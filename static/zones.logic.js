/**
 * zones.logic.js - Valve callout zones in the browser: which named region a
 * position is in, how to print its name, and where its box sits on the radar.
 *
 * The regions are the map's own env_cs_place boxes ("BombsiteB", "TopofMid"),
 * extracted per map into analysis_data/map_zones/ and served by
 * GET /map-zones (internal/analysis/mapzones). The server already names the
 * zone of every moment; this lets the Multi Match Analyser name the zone of
 * every PLAYER at every frame - player labels, the Positions tab and the zone
 * outlines - without a request per frame.
 *
 * zoneAt() must answer exactly what the server's Store.ZoneAt answers:
 * one shared set of test cases is run by both the Go and the JS tests.
 *
 * Pure: no DOM, no canvas.
 */
(function (root, factory) {
    if (typeof module === 'object' && module.exports) module.exports = factory();
    else root.ZonesLogic = factory();
}(typeof self !== 'undefined' ? self : this, function () {
    'use strict';

    /**
     * The smallest box containing (x, y[, z]), or null. Boxes are exact
     * axis-aligned volumes with inclusive bounds; a null/undefined z matches
     * on x/y only (it then cannot tell stacked floors apart, which is what z
     * is for). On equal volumes the earlier box wins - Store.ZoneAt's strict
     * "<" - so both sides agree on a tie too.
     */
    function zoneAt(zones, x, y, z) {
        if (!zones || x == null || y == null) return null;
        const useZ = z != null && Number.isFinite(z);
        let best = null, bestVol = Infinity;
        for (const zone of zones) {
            const mn = zone.mins, mx = zone.maxs;
            if (!(mn[0] <= x && x <= mx[0])) continue;
            if (!(mn[1] <= y && y <= mx[1])) continue;
            if (useZ && !(mn[2] <= z && z <= mx[2])) continue;
            const vol = (mx[0] - mn[0]) * (mx[1] - mn[1]) * (mx[2] - mn[2]);
            if (best === null || vol < bestVol) { best = zone; bestVol = vol; }
        }
        return best;
    }

    /**
     * A callout name as people say it: "BombsiteB" → "B Site",
     * "CTSpawn" → "CT Spawn", "TopofMid" → "Top of Mid",
     * "MidDoors" → "Mid Doors", "TSideUpper" → "T Side Upper".
     */
    function label(name) {
        if (!name) return '';
        const site = /^Bombsite([A-Z])$/.exec(name);
        if (site) return site[1] + ' Site';
        return String(name)
            .replace(/([a-z])of(?=[A-Z])/g, '$1 of ')        // TopofMid, BackofB
            .replace(/([a-z])([A-Z0-9])/g, '$1 $2')          // MidDoors, Stairs2
            .replace(/([A-Z])([A-Z][a-z])/g, '$1 $2')        // CTSpawn, ABoost, TSideUpper
            .replace(/\s+/g, ' ')
            .trim();
    }

    /**
     * The box's rectangle in canvas coordinates. The radar transform is a
     * scale plus offset with y flipped (Match2DLogic.worldToCanvas), so a box
     * stays a rectangle: world (minX, maxY) is its top-left corner.
     */
    function rectFor(zone, worldToCanvas) {
        const a = worldToCanvas(zone.mins[0], zone.maxs[1]);
        const b = worldToCanvas(zone.maxs[0], zone.mins[1]);
        const x = Math.min(a.x, b.x), y = Math.min(a.y, b.y);
        return { x, y, w: Math.abs(b.x - a.x), h: Math.abs(b.y - a.y) };
    }

    /**
     * The box's middle height - which radar layer it belongs to on
     * Nuke/Vertigo. Not its floor: Valve authors the boxes from a little
     * below the walkable floor up to about head height, so the middle is the
     * height a player standing in it is at.
     */
    function midZ(zone) { return (zone.mins[2] + zone.maxs[2]) / 2; }

    return { zoneAt, label, rectFor, midZ };
}));
