/**
 * multi.js - the canvas half of the Multi Match Analyser (`/multi`).
 *
 * Overlays rounds from one or many matches on the same map. A selection is a
 * (match, round) pair; every selected round is aligned to its own start
 * (round-relative t=0), so one playhead shows the same moment of each round
 * stacked on top of the others - players, trails and all utility.
 *
 * Two views:
 *   Playback  live round-relative playback with a single playhead
 *   Density   no playhead; accumulates paths, deaths and utility across every
 *             selected round inside a [from..to] round-time window
 *
 * This file owns the canvas, the round rail and playback. It does NOT build
 * queries - analyser.js does, and owns the scope. They meet at exactly three
 * hooks, all called by analyser.js:
 *   addQueryRounds(rows)  put matched moments' rounds on the map
 *   setQueryHeat(points)  hand over coordinates for the heatmap layer
 *   onScope(scope)        report the effective scope so the rail re-renders
 * Plus one going the other way: requestMap() -> goToMap(), because changing
 * map is a navigation (MATCHES and the radar are server-provided per map),
 * not a re-query.
 *
 * Two invariants that break things silently:
 *
 *   1. Tick numbers collide between demos, so tick data lives strictly per
 *      match (M.tickMap / M.sortedTicks). Only round-relative samples mix.
 *   2. MATCHES indices are load-bearing - matchColor, selectedRounds[].m, the
 *      `mhead-/mbody-/rgrid-<mi>` element ids and addQueryRounds' findIndex
 *      all key on position. Never rebuild MATCHES from an in-scope subset.
 *
 * Match documents load through `/data/slim/<file>` (the match minus
 * grenades[], ~1 MB instead of ~28 MB); ensureGrenades(M) upgrades one to the
 * full document only when nade trails are actually switched on.
 *
 * Render-order and multi-level-map conventions are the same as viewer.js -
 * see that file's header.
 */

// ─── DOM ──────────────────────────────────────────────────────────────────
const canvas        = document.getElementById('mapCanvas');
const ctx           = canvas.getContext('2d');
const timeline      = document.getElementById('timeline');
const timelineA     = document.getElementById('timelineA');
const timeLabel     = document.getElementById('timeLabel');
const loadingEl     = document.getElementById('loading');
const matchSections = document.getElementById('match-sections');
const playerGroups  = document.getElementById('player-groups');
const playerSearch  = document.getElementById('player-search');
const statusEl      = document.getElementById('status');
const legendEl      = document.getElementById('round-legend');
const heatLegendEl  = document.getElementById('heat-legend');
const scopeSegsEl   = document.getElementById('sb-segs');
const scopeWhatEl   = document.getElementById('sb-what');
const heroLoadedEl  = document.getElementById('hero-loaded');
const railScopeEl   = document.getElementById('rail-scope');
const scopeMapEl    = document.getElementById('sb-map');
const railCtxEl     = document.getElementById('rail-ctx');
const railAnalyserEl = document.getElementById('rail-analyser');
const mapEmptyEl    = document.getElementById('map-empty');
const tabRoundsNEl  = document.getElementById('tab-rounds-n');
// Flow strip state - up here rather than beside renderFlow(), because
// syncSelectionUI() calls it and a `let` further down would still be in its
// temporal dead zone for any call made while the script is still loading.
let lastResults = null;      // {total, rows, heatOn} of the analyser's last query
let lastMapState = null;     // to pulse step 4 once, on the transition to "next"
// keyOf(sel) -> [{tick, label}]: the search moments that put a round on the
// map, drawn as markers on the playback timeline. Only rounds added from the
// results have any; a round picked by hand has nothing to point at.
const roundMoments = new Map();
const timelineMarksEl = document.getElementById('timeline-marks');
const timelineLegendEl = document.getElementById('timeline-legend');
// What a timeline marker's colour means: its moment kind, its round (the
// overlay colour the map draws it in) or its match. A per-user display
// preference, so it persists; failing storage just means the default.
const MARK_COLOUR_KEY = 'cs2viewer.markColour';
const MARK_COLOUR_MODES = ['kind', 'round', 'match'];
let markColourBy = (() => {
    try {
        const v = localStorage.getItem(MARK_COLOUR_KEY);
        return MARK_COLOUR_MODES.includes(v) ? v : 'kind';
    } catch (err) { return 'kind'; }
})();
// Legend entries switched off, as keys in the CURRENT mode's dimension.
// Cleared when the mode changes - a hidden round means nothing in Type mode.
const hiddenMarkGroups = new Set();

// ─── Map Library (shared with viewer.js/match.html - static/match2d.logic.js) ─
const MAP_LIBRARY = Match2DLogic.MAP_LIBRARY;

// ─── Constants ──────────────────────────────────────────────────────────────
const TICKRATE             = Match2DLogic.TICKRATE;
const DEFAULT_ROUND_TICKS  = 115 * TICKRATE;   // fallback round length
const HE_FADE_TICKS        = Match2DLogic.HE_FADE_TICKS;
const FLASH_FADE_TICKS     = TICKRATE * 1.5;
const GRENADE_LOOKBACK     = 24;
const SPRAY_DURATION_TICKS = Match2DLogic.SPRAY_DURATION_TICKS;
const PLAYBACK_SOFT_CAP    = 10;               // rounds; above this suggest Density
const PLAYER_TRAIL_TICKS   = Match2DLogic.PLAYER_TRAIL_TICKS;   // ~1.5s - same fixed window as viewer.js

// Audibility: the replayer's model (static/sound.logic.js) - radii
// transcribed from CS2's own soundevent files, covering movement, gunfire,
// detonations, molotov ignition and the bomb - the same model as the
// replayer, not a copy of its own. Speed is smoothed over a trailing window (see smoothedSpeed) because raw
// per-tick velocity is noisy enough to make the ring twitch.
const FOOTSTEP_SMOOTH_SAMPLES = 32;   // trailing samples to average (~1s at this track's sample spacing)

// Distinct hues, used for rounds (selection order) and matches (match index).
const ROUND_PALETTE = [
    '#4a9eff', '#ff5d5d', '#54d98c', '#ffb627', '#c77dff', '#22d3ee',
    '#ff7ac6', '#a3e635', '#fb923c', '#818cf8', '#f43f5e', '#2dd4bf',
];

// ─── Fixed team identity (same rules as templates/match.html) ──────────────
// Team 1 = first-half-CT roster, Team 2 = first-half-T roster - stays fixed
// across the halftime side swap, unlike the literal per-round `winner` side.
const REGULATION_HALF   = Match2DLogic.REGULATION_HALF;
const REGULATION_ROUNDS = Match2DLogic.REGULATION_ROUNDS;
const OT_HALF_LEN       = Match2DLogic.OT_HALF_LEN;
// Each loaded match has its own halftime: 8 rounds for Wingman, else 12.
function halfOf(M) {
    if (!M || !M.master) return REGULATION_HALF;
    if (M.half == null) M.half = Match2DLogic.halfFor(M.master);
    return M.half;
}
const isSwappedAtRound  = (rNum, M) => Match2DLogic.isSwappedAtRoundSimple(rNum, halfOf(M));
// Which roster team (1|2) occupies `side` ('ct'|'t') in round `rNum`.
/**
 * Fixed team identity for a side in a round, across the halftime swap.
 * @param {number} rNum  round number
 * @param {string} side  'ct' | 't'
 * @returns {1|2} 1 = first-half CT, 2 = first-half T
 */
function teamIdForSide(rNum, side, M) {
    const swapped = isSwappedAtRound(rNum, M);
    if (side === 'ct') return swapped ? 2 : 1;
    return swapped ? 1 : 2;
}

// ─── State ────────────────────────────────────────────────────────────────
let mapName       = null;
let mapConfig     = null;
let mapImg        = new Image();
let mapImageReady = false;

// ── Multi-level maps (Nuke, Vertigo) - see static/maplayers.logic.js ────────
// Same model as the 2D replayer: `layerMode` is the user's choice, `shownLayer`
// is what it resolves to for the frame being drawn, and it is null on every
// single-level map, which is what keeps all of this inert elsewhere.
let layerMode  = 'auto';
let shownLayer = null;
const mapImgLower = new Image();
let mapImgLowerReady = false, mapImgLowerRequested = false;

// Hero band totals (static/matchhero.js) - running sums across every match
// loaded so far, since the analyser can overlay several matches on one map.
let heroRoundsTotal = 0;
let heroKillsTotal  = 0;
let heroDmgTotal    = 0;
let heroRanksAcc    = [];

// One entry per same-map match offered by the server; master data lazy-loaded.
// Every match on this page's map - the OFFERED superset, not the in-scope
// subset. Indices are load-bearing (matchColor, selectedRounds[].m, the
// mhead-/mbody-/rgrid- DOM ids, addQueryRounds' findIndex), so scope is a flag
// over a fixed array rather than a rebuild; widening then costs no fetch and
// renumbers nothing.
const MATCHES = (window.MULTI_MATCHES || []).map((m, i) => ({
    idx: i, file: m.file, label: m.label || m.file, mode: m.mode || '',
    loaded: false, loadPromise: null,
    master: null, rounds: [], roundByNum: new Map(),
    source: null, chunkIndex: [], chunkCache: new Map(),
    tickMap: new Map(), sortedTicks: [],
    grenades: [], shots: [],
    firstHalfSide: null,
}));

let roster = [];                  // merged across loaded matches [{name, side, matches:Set}]

// Per-match round filters. A round matches a def iff its literal winner side
// equals `side` AND that side is occupied by roster team `team` in that round
// (teamIdForSide) - so the buckets follow a team across the halftime swap
// rather than following a colour. The four are mutually disjoint per match,
// which is what lets them be additive: any combination can be checked at once
// and each simply contributes its own rounds.
const ROUND_FILTER_DEFS = [
    { key: 'ct1', label: 'won as CT', team: 1, side: 'ct' },
    { key: 't1',  label: 'won as T',  team: 1, side: 't'  },
    { key: 'ct2', label: 'won as CT', team: 2, side: 'ct' },
    { key: 't2',  label: 'won as T',  team: 2, side: 't'  },
];
function roundMatchesDef(r, def, M) {
    return (r.winner || '').toLowerCase() === def.side && teamIdForSide(r.round_num, def.side, M) === def.team;
}

// Selections
let selectedRounds  = [];         // ordered [{m: matchIdx, rn: round_num}]
let selectedPlayers = new Set();  // player names
// Names spotlighted by hand (◎), in every round - dims everyone else. The
// ONLY emphasis on the map: overlaying search results highlights nobody (see
// addQueryRounds). A search does not spotlight its subjects: that would dim
// the other half of the duel it had found, show nowhere in the Map players
// tab and could not be undone from ◎.
let focusedPlayers  = new Set();
let includeFreeze   = false;
let showFootsteps   = false;   // pulse a ring on players moving loud enough to be heard
let colorMode       = 'round';    // 'round' | 'match' | 'team'
let showTrails      = false;      // same on/off model as the 2D viewer (display.trails)
// Nade paths start OFF: they are the one layer the slim match document leaves
// out, so having them on by default fetched every overlaid match's full ~28 MB
// document and made /data/slim/ pointless (see ensureGrenades).
let showUtil        = { smoke: true, fire: true, flash: true, he: true, nade: false, drops: true, bomb: true };

// HUD size for the in-canvas kill feed. SHARES viewer.js's storage key on
// purpose: both pages draw the same feed, from the same module, onto a canvas
// of the same 1024x1024 backing size that CSS then scales - so it is one
// per-user display preference ("the feed is too small on my monitor"), not
// two. That is also why it persists at all when every other toggle here is
// per-analysis and resets.
//
// Reads and writes are wrapped: private mode and blocked site data both throw
// on access, and a display preference must never cost the page.
const HUD_SCALE_KEY = 'cs2viewer.hudScale';
let hudScale = (() => {
    try {
        const v = parseFloat(localStorage.getItem(HUD_SCALE_KEY));
        return (v >= 0.6 && v <= 2) ? v : 1;
    } catch (e) { return 1; }
})();

/**
 * Run `draw` with the context scaled about a fixed anchor.
 *
 * One transform rather than a multiplier threaded through killfeed.js's ~dozen
 * hardcoded sizes - fonts, icons, row pitch and gaps all follow by
 * construction, and killfeed.js needs no change at all (its `gap`/`iconH` are
 * locals it does not expose). The anchor is the load-bearing part: the feed is
 * pinned to the top-right and must GROW FROM that corner, so scaling about it
 * leaves anything drawn at `ax` exactly at `ax`. A bare ctx.scale() would
 * multiply those positions and walk the feed off the canvas.
 */
function withHudScale(ax, ay, draw) {
    if (hudScale === 1) { draw(); return; }
    ctx.save();
    ctx.translate(ax, ay);
    ctx.scale(hudScale, hudScale);
    ctx.translate(-ax, -ay);
    draw();
    ctx.restore();
}
let viewMode        = 'play';     // 'play' | 'density'
// Query heatmap: the analyser's current result set as map positions. It is
// deliberately independent of `selectedRounds` - the rows already carry the
// subject's own coordinates, so "where does this happen" needs no round loaded,
// no chunk fetched and no playhead. {points, label, mode} or null.
let queryHeat       = null;
// What the page is analysing right now, as reported by the analyser (the only
// writer - see the `onScope` hook at the bottom). multi.js renders the header
// bar and filters the round rail from this, and never sets it itself: one
// writer plus one event is what keeps the header, the rail and the query from
// disagreeing about which matches are in scope.
let scopeState      = null;
const SCOPE_CTX     = (window.MULTI_SCOPE || {});
// 'auto' | 'all' | 'off'. Auto: every name while one round is on the map;
// once there are more, the ◎-spotlighted players plus, in each round a search
// put there, the players a matched moment names while that moment plays
// (roundNames) - ten rounds under 'all' is a hundred labels.
let nameMode        = 'auto';
// keyOf(sel) -> [{names, from, to}]: per search moment that brought a round
// in, the players it names (the killer and the killed, …:
// AnalyserFlowLogic.momentNames) and its clip window in absolute ticks
// (nameWindow). Read with namedAt at the playhead. Only NAMES follow from
// it, only under Auto: no ring, no dimming - a search highlights nobody.
// Pruned with roundMoments when a round leaves.
const roundNames    = new Map();

// Callout zones - the map's own named regions ("B Site", "Top of Mid"),
// fetched from /map-zones once the map is known (static/zones.logic.js).
// Empty for a map whose zones were never extracted; every zone feature then
// stays off rather than printing "unknown" everywhere.
let mapZones   = [];
let zoneRects  = null;            // [{zone, r, text}] largest first, built lazily per map
const ZONE_PREFS_KEY = 'cs2viewer.multiZones';
let zoneLabels   = true;          // " · B Site" after a player's name
let zoneOutlines = false;         // faint callout boxes on the radar
try {
    const p = JSON.parse(localStorage.getItem(ZONE_PREFS_KEY) || 'null');
    if (p) { zoneLabels = p.labels !== false; zoneOutlines = !!p.outlines; }
} catch (e) { /* storage blocked - defaults */ }
const hasZones = () => mapZones.length > 0;
let utilityOwners   = new Set();  // player names; empty = everyone's utility (additive spotlight)

// Derived per rebuild - keyed by "m:rn"
let tracks    = {};               // key -> { t0, tEnd, len, players: Map(name->samples[]) }
let roundUtil = {};               // key -> { smokes, infernos, flashes, he, grenades:Map, shots }
let maxLen    = 0;                // longest selected round, in ticks
let relTick   = 0;                // playback playhead
let winA      = 0, winB = 0;      // density window [from..to], round-relative ticks

let isPlaying     = false;
let speedMult     = 1.0;
let lastFrameTime = 0;

// Shared pan/zoom view transform (static/viewport.js) - imported verbatim so
// the overlay gets wheel-zoom-at-cursor, drag-to-pan and dbl-click reset. worldToCanvas()
// returns BASE (un-zoomed) coords; render() draws the map + entities under the
// transform, then clears it for the screen-space kill feed.
const view      = ViewportLogic.create({ minScale: 1, maxScale: 8 });
let feedKills   = [];             // kills across selected rounds, round-relative, asc by tick

const keyOf      = sel => `${sel.m}:${sel.rn}`;
const matchColor = mi  => ROUND_PALETTE[mi % ROUND_PALETTE.length];
const roundColor = i   => ROUND_PALETTE[i % ROUND_PALETTE.length];
// Colour for a selection's util/trails: match hue in match mode, else selection order.
// Under By Team a round has no colour of its own - its players and utility
// take their side's - so round chips, buttons and rims go neutral rather than
// keep a round hue the map no longer uses.
const TEAM_NEUTRAL = '#8695ac';
const CT_COL = '#4a9eff', T_COL = '#ffaa22';
const selColor   = (sel, k) => colorMode === 'match' ? matchColor(sel.m)
                             : colorMode === 'team' ? TEAM_NEUTRAL : roundColor(k);

/** Is `name` spotlighted (◎)? A spotlight holds in every round. */
function isFocused(name) { return focusedPlayers.has(name); }
/** Does anything dim the other players? */
function hasFocus() { return focusedPlayers.size > 0; }

// ─── Helpers ────────────────────────────────────────────────────────────────
function worldToCanvas(wx, wy) { return Match2DLogic.worldToCanvas(mapConfig, wx, wy); }
function isOnCanvas(p, m = 40) {
    return ViewportLogic.isVisible(view, p.x, p.y, canvas.width, canvas.height, m);
}
const easeOut = Match2DLogic.easeOut;
function formatClock(secs) {
    const sign = secs < 0 ? '-' : '';
    secs = Math.abs(secs);
    const m = Math.floor(secs / 60);
    const s = Math.floor(secs % 60).toString().padStart(2, '0');
    return `${sign}${m}:${s}`;
}
function showLoading(msg) { loadingEl.textContent = msg || 'Loading…'; loadingEl.style.display = 'flex'; }
function hideLoading()    { loadingEl.style.display = 'none'; }
function setStatus(msg)   { statusEl.textContent = msg; statusEl.title = msg; }

function roundEndTick(M, r) {
    const idx = M.rounds.indexOf(r);
    const next = M.rounds[idx + 1];
    const t0 = r.freeze_end ?? r.start;
    return r.end ?? next?.start ?? (t0 + DEFAULT_ROUND_TICKS);
}
function roundStartTick(r) { return includeFreeze ? r.start : (r.freeze_end ?? r.start); }

// Largest index in ascending `arr` whose value <= x (binary search). -1 if none.
function lowerIdx(arr, x, key) {
    let lo = 0, hi = arr.length - 1, res = -1;
    while (lo <= hi) {
        const mid = (lo + hi) >> 1;
        const v = key ? key(arr[mid]) : arr[mid];
        if (v <= x) { res = mid; lo = mid + 1; } else { hi = mid - 1; }
    }
    return res;
}

// ═══════════════════════════════════════════════════════════════════════════
// Match loading (lazy - master JSONs are large)
// ═══════════════════════════════════════════════════════════════════════════
/**
 * Fetch and register one match, lazily, on first expand.
 * @param {number} mi  index into MATCHES - load-bearing, see the file header
 * @returns {Promise<Object>} the match record M: {file, data, tickMap,
 *   sortedTicks, slim, sideMap, ...}. Loads `/data/slim/<file>`,
 *   so M.data has no grenades[] until ensureGrenades(M) upgrades it.
 */
function loadMatch(mi) {
    const M = MATCHES[mi];
    if (M.loadPromise) return M.loadPromise;
    M.loadPromise = (async () => {
        showLoading(`Loading ${M.label}…`);
        // Slim document: everything except grenades[], which is ~95% of a
        // match (205k trajectory points, ~28 MB parsed vs ~1.1 MB without).
        // Overlaying several matches at once would otherwise cost hundreds of
        // MB of heap for data that is only ever drawn as nade trails.
        // ensureGrenades() fetches the full document if and when it's needed.
        const res = await fetch(`/data/slim/${encodeURIComponent(M.file)}`);
        if (!res.ok) throw new Error(`${M.file}: HTTP ${res.status}`);
        const data = await res.json();
        data.flashes = Match2DLogic.dedupeFlashes(data.flashes);   // older parses doubled them

        M.master     = data;
        M.slim       = !data.grenades;
        M.rounds     = (data.rounds || []).slice().sort((a, b) => a.start - b.start);
        M.roundByNum = new Map(M.rounds.map(r => [r.round_num, r]));
        M.source     = ChunkSource.create(data);   // v2 binary chunks preferred
        M.chunkIndex = M.source.entries;
        M.grenades   = data.grenades || [];
        M.shots      = data.shots || [];
        M.items      = GroundItemsLogic.prepare(data.items);

        // Legacy flat-ticks fallback: treat as already-loaded.
        if (!M.chunkIndex.length && data.ticks) {
            for (const [k, v] of Object.entries(data.ticks)) M.tickMap.set(Number(k), v);
            M.sortedTicks = [...M.tickMap.keys()].sort((a, b) => a - b);
        }

        if (!mapName) {
            mapName = MapsLogic.canonical(data.mapName);
            mapConfig = Match2DLogic.mapConfigFor(mapName);
            mapImg.onload  = () => { mapImageReady = true;  render(); };
            mapImg.onerror = () => { mapImageReady = false; render(); };
            mapImg.src = MapsLogic.radarUrl(mapName);
            updateLayerButtons();   // mapName is only known now
            loadMapZones();
        }

        // Hero band (map icon/name/mode, avg rank, rounds/kills/dmg pills) -
        // shared with the stats page / 2D viewer via matchhero.js. Totals run
        // across every match loaded so far, since this page can overlay several.
        // No faceitId for the same reason: one room link under a band that is
        // summing several matches would name whichever happened to load first.
        heroRoundsTotal += M.rounds.length;
        heroKillsTotal  += (data.kills || []).length;
        heroDmgTotal    += window.MatchHeroLogic ? MatchHeroLogic.totalDamage(data.damage) : 0;
        heroRanksAcc     = heroRanksAcc.concat(data.ranks || []);
        if (window.MatchHero) {
            MatchHero.update({
                mapRaw: mapName, mode: M.mode, ranks: heroRanksAcc,
                rounds: heroRoundsTotal, kills: heroKillsTotal, totalDmg: heroDmgTotal,
            });
            document.getElementById('match-hero').style.display = '';
        }

        M.loaded = true;          // before mergeRoster - buildPlayerGroups filters on it
        mergeRoster(data, mi);
        if (window.Assets) await Assets.load();   // round-grid icons need the manifest resolved once
        buildRoundGridFor(mi);
        hideLoading();
        return M;
    })().catch(err => {
        M.loadPromise = null;
        hideLoading();
        setStatus(`Failed to load ${M.label}`);
        console.error(err);
        throw err;
    });
    return M.loadPromise;
}

// Roster: union of player names from kills (covers every player, no chunk load
// needed). Side is a first-seen grouping hint; real side comes from tick data.
// Each entry records which matches the player appears in.
function mergeRoster(data, mi) {
    const byName = new Map(roster.map(p => [p.name, p]));
    const seen = new Map();
    for (const k of (data.kills || [])) {
        if (k.attacker_name && !seen.has(k.attacker_name)) seen.set(k.attacker_name, (k.attacker_side || '').toLowerCase());
        if (k.victim_name   && !seen.has(k.victim_name))   seen.set(k.victim_name,   (k.victim_side   || '').toLowerCase());
    }
    for (const [name, side] of seen) {
        let p = byName.get(name);
        if (!p) {
            p = { name, side, matches: new Set() };
            roster.push(p);
            byName.set(name, p);
            selectedPlayers.add(name);   // new names join the selection by default
        }
        p.matches.add(mi);
    }
    roster.sort((a, b) => (a.side === b.side ? a.name.localeCompare(b.name) : (a.side === 'ct' ? -1 : 1)));
    buildPlayerGroups();
    syncSelectionUI();
}

// Per-match fixed team identity for the Player panel (the same as
// templates/match.html's ensureSideMap/teamIdOf, scoped to a match object `M`
// instead of a page-global - this page can have several matches loaded at
// once, each with its own roster/halftime schedule). A player's SIDE swaps at
// halftime, so we derive each player's FIRST-HALF side once (from the side-
// carrying kill/damage events, translated back through isSwappedAtRound) and
// resolve their roster-team from that.
function normSide(s) {
    s = (s || '').toLowerCase();
    return s === 'ct' ? 'ct' : (s === 't' || s === 'terrorist') ? 't' : null;
}
function ensureMatchSideMap(M) {
    if (M.firstHalfSide) return M.firstHalfSide;
    const m = new Map();
    const note = (name, side, rnum) => {
        const s = normSide(side);
        if (!name || !s || rnum == null || m.has(name)) return;
        m.set(name, isSwappedAtRound(rnum, M) ? (s === 'ct' ? 't' : 'ct') : s);   // back to first-half frame
    };
    (M.master?.kills || []).forEach(k => { note(k.attacker_name, k.attacker_side, k.round_num); note(k.victim_name, k.victim_side, k.round_num); });
    (M.master?.damage || []).forEach(d => { note(d.attacker_name, d.attacker_side, d.round_num); note(d.victim_name, d.victim_side, d.round_num); });
    M.firstHalfSide = m;
    return m;
}
function matchTeamIdOf(M, name) {   // 1 = first-half CT, 2 = first-half T, 0 = unknown
    const fh = ensureMatchSideMap(M).get(name);
    return fh === 'ct' ? 1 : fh === 't' ? 2 : 0;
}
/** The side ('ct'|'t') `name` played in round `rn` of match M, or null. */
function sideInRound(M, name, rn) {
    const fh = M ? ensureMatchSideMap(M).get(name) : null;
    if (!fh) return null;
    return isSwappedAtRound(rn, M) ? (fh === 'ct' ? 't' : 'ct') : fh;
}
/** A thrower's colour: their side's under By Team (utility is a player's, so
 *  it follows the players' colouring), the selection's otherwise. */
function ownerColor(sel, name, col) {
    if (colorMode !== 'team') return col;
    const side = sideInRound(MATCHES[sel.m], name, sel.rn);
    return side === 'ct' ? CT_COL : side === 't' ? T_COL : TEAM_NEUTRAL;
}
/** Player names of a match, split by fixed team identity - for the round
 *  filters, which otherwise say "T1" about a team nobody has named. */
function matchTeamNames(M) {
    const out = { 1: [], 2: [] };
    for (const [name] of ensureMatchSideMap(M)) {
        const id = matchTeamIdOf(M, name);
        if (id) out[id].push(name);
    }
    out[1].sort((a, b) => a.localeCompare(b));
    out[2].sort((a, b) => a.localeCompare(b));
    return out;
}

// ═══════════════════════════════════════════════════════════════════════════
// Grenade trajectories (deferred - see loadMatch)
// ═══════════════════════════════════════════════════════════════════════════

/** Does this match need its grenades[] resolved for what's currently drawn? */
function needsGrenades(M) {
    if (!M.slim) return false;
    if (showUtil.nade) return true;
    // Older parses have no `weapon` on infernos, so molotov vs CT
    // incendiary can only be recovered by correlating fire-nade trajectories
    // (UtilFXLogic.classifyInfernos). Without them every fire would render as
    // a T molotov - wrong radius and wrong rim colour.
    return (M.master?.infernos || []).some(i => !i.weapon);
}

/** Upgrade a slim match to the full document, once. Idempotent. */
function ensureGrenades(M) {
    if (!M.slim) return Promise.resolve();
    if (!M.fullPromise) {
        M.fullPromise = fetch(`/data/${encodeURIComponent(M.file)}`)
            .then(r => r.ok ? r.json() : null)
            .then(full => {
                if (!full) return;
                M.grenades = full.grenades || [];
                M.master.grenades = M.grenades;
                M.slim = false;
            })
            .catch(() => {});   // trails simply stay absent; nothing else breaks
    }
    return M.fullPromise;
}

/** Resolve grenades for every match backing the current selection. */
function ensureGrenadesForSelection() {
    const need = [...new Set(selectedRounds.map(s => s.m))]
        .map(mi => MATCHES[mi])
        .filter(M => M && M.loaded && needsGrenades(M));
    if (!need.length) return Promise.resolve();
    return Promise.all(need.map(ensureGrenades));
}

// ═══════════════════════════════════════════════════════════════════════════
// Chunk loading (only chunks covering selected rounds, per match)
// ═══════════════════════════════════════════════════════════════════════════
function chunksForRounds(M, rnums) {
    const need = new Set();
    rnums.forEach(rn => {
        for (let i = 0; i < M.chunkIndex.length; i++) {
            const c = M.chunkIndex[i];
            if (rn >= c.roundStart && rn <= c.roundEnd) need.add(i);
        }
    });
    return need;
}

async function fetchChunk(M, idx) {
    if (M.chunkCache.has(idx)) return M.chunkCache.get(idx);
    const data = await M.source.fetchDict(idx);
    M.chunkCache.set(idx, data);
    return data;
}

// Returns false when a newer rebuild started while chunks were loading: the
// merge is then left to it, so an older selection can't overwrite the tickMap.
async function ensureChunks(gen) {
    const byMatch = new Map();   // matchIdx -> Set(round_num)
    for (const sel of selectedRounds) {
        if (!byMatch.has(sel.m)) byMatch.set(sel.m, new Set());
        byMatch.get(sel.m).add(sel.rn);
    }
    const tasks = [];
    for (const [mi, rset] of byMatch) {
        const M = MATCHES[mi];
        for (const ci of chunksForRounds(M, [...rset])) {
            if (!M.chunkCache.has(ci)) tasks.push(fetchChunk(M, ci));
        }
    }
    if (tasks.length) {
        showLoading(`Loading ${tasks.length} chunk${tasks.length > 1 ? 's' : ''}…`);
        try { await Promise.all(tasks); } finally { hideLoading(); }
    }
    if (gen !== rebuildGen) return false;
    for (const [mi, rset] of byMatch) mergeLoadedChunks(MATCHES[mi], [...rset]);
    return true;
}

// Rebuild a match's tickMap from the chunks covering its selected rounds, so
// memory stays bounded to what's on screen.
function mergeLoadedChunks(M, rnums) {
    if (!M.chunkIndex.length) return;   // legacy flat-ticks: tickMap is already final
    M.tickMap.clear();
    for (const idx of chunksForRounds(M, rnums)) {
        const c = M.chunkCache.get(idx);
        if (!c) continue;
        for (const [k, v] of Object.entries(c)) M.tickMap.set(Number(k), v);
    }
    M.sortedTicks = [...M.tickMap.keys()].sort((a, b) => a - b);
}

// ═══════════════════════════════════════════════════════════════════════════
// Precompute tracks + utility for the current selection
// ═══════════════════════════════════════════════════════════════════════════
let rebuildGen = 0;   // bumped per rebuild; a superseded one stops at its next await
async function rebuild() {
    const gen = ++rebuildGen;
    if (!selectedRounds.length) {
        tracks = {}; roundUtil = {}; maxLen = 0; relTick = 0;
        timeline.max = 0; timeline.value = 0; timelineA.max = 0;
        buildLegend(); render(); setStatus('Select one or more rounds');
        return;
    }
    try {
        if (!await ensureChunks(gen)) return;
        await ensureGrenadesForSelection();
    } catch (e) {
        if (gen === rebuildGen) setStatus('Could not load round data: ' + (e && e.message || e));
        return;
    }
    if (gen !== rebuildGen) return;
    buildTracks();
    buildUtil();
    buildFeedKills();
    timeline.max  = Math.max(0, maxLen);
    timelineA.max = Math.max(0, maxLen);
    relTick = Math.min(relTick, maxLen);
    winA = Math.min(winA, maxLen);
    if (winB <= 0 || winB > maxLen) winB = maxLen;
    syncSliders();
    buildLegend();
    render();

    const nM = new Set(selectedRounds.map(s => s.m)).size;
    let msg = `${selectedRounds.length} round${selectedRounds.length > 1 ? 's' : ''}`
            + (nM > 1 ? ` from ${nM} matches` : '')
            + ` · ${selectedPlayers.size} player${selectedPlayers.size > 1 ? 's' : ''}`;
    if (viewMode === 'play' && selectedRounds.length > PLAYBACK_SOFT_CAP)
        msg += ' · ⚠ many rounds - try Density view';
    setStatus(msg);
}

/**
 * Rebuild the per-selection player tracks that render()/density draw from.
 * Reads selectedRounds and each match's decoded ticks; produces round-relative
 * samples, which are the only thing that may mix across matches.
 */
function buildTracks() {
    tracks = {};
    maxLen = 0;
    for (const sel of selectedRounds) {
        const M = MATCHES[sel.m];
        const r = M.roundByNum.get(sel.rn);
        if (!r) continue;
        const t0 = roundStartTick(r), tEnd = roundEndTick(M, r);
        const players = new Map();
        let i = lowerIdx(M.sortedTicks, t0 - 1) + 1;   // first tick >= t0
        if (i < 0) i = 0;
        for (; i < M.sortedTicks.length; i++) {
            const tk = M.sortedTicks[i];
            if (tk > tEnd) break;
            const arr = M.tickMap.get(tk);
            if (!arr) continue;
            const rel = tk - t0;
            for (const p of arr) {
                if (!selectedPlayers.has(p.name)) continue;
                let s = players.get(p.name);
                if (!s) { s = []; players.set(p.name, s); }
                s.push({ rel, X: p.X, Y: p.Y, Z: p.Z, hp: p.health, side: p.side, yaw: p.yaw,
                         flash: p.flash_duration, active: p.active_weapon, inv: p.inventory, c4: p.has_c4,
                         speed: p.speed });
            }
        }
        const len = tEnd - t0;
        tracks[keyOf(sel)] = { t0, tEnd, len, players };
        if (len > maxLen) maxLen = len;
    }
}

function buildUtil() {
    roundUtil = {};
    for (const sel of selectedRounds) {
        const M = MATCHES[sel.m];
        const r = M.roundByNum.get(sel.rn);
        if (!r) continue;
        const t0 = roundStartTick(r), tEnd = roundEndTick(M, r), lo = r.start;
        const inWin = tk => tk >= lo && tk <= tEnd;

        // endRel is clamped to the real burn/screen duration - the demo's own
        // expire events fire well after the actual visual effect ends.
        // start/end are startRel/endRel under the names UtilFX reads.
        const smokes = (M.master.smokes || []).filter(s => inWin(s.start_tick))
            .map(s => {
                const startRel = s.start_tick - t0;
                const endRel = UtilFXLogic.clampEnd(s.start_tick, s.end_tick, UtilFXLogic.SMOKE_LIFETIME_TICKS) - t0;
                return { X: s.X, Y: s.Y, Z: s.Z, voxels: s.voxels, startRel, endRel,
                         start: startRel, end: endRel, thrower: s.thrower_name };
            });
        // Molotov vs CT incendiary (parser `weapon` field on new parses,
        // trajectory correlation otherwise) → fire size + rim colour; the
        // additive `cells` ignition timeline is remapped to round-relative.
        const infSrc = (M.master.infernos || []).filter(s => inWin(s.start_tick));
        const infWeapons = UtilFXLogic.classifyInfernos(infSrc, M.grenades);
        const infernos = infSrc.map((s, i) => {
            const startRel = s.start_tick - t0;
            const endRel = UtilFXLogic.clampEnd(s.start_tick, s.end_tick, UtilFXLogic.FIRE_LIFETIME_TICKS) - t0;
            return {
                X: s.X, Y: s.Y, startRel, endRel, start: startRel, end: endRel,
                thrower: s.thrower_name,
                weapon: infWeapons[i],
                cells: (s.cells && s.cells.length)
                    ? s.cells.map(c => ({ tick: c.tick - t0, end: c.end != null ? c.end - t0 : null, X: c.X, Y: c.Y }))
                    : null,
            };
        });
        const fizzles = (M.master.fizzles || []).filter(f => inWin(f.tick))
            .map(f => ({ tick: f.tick - t0, X: f.X, Y: f.Y, thrower: f.thrower_name }));
        const flashes = (M.master.flashes || []).filter(f => inWin(f.tick))
            .map(f => ({ X: f.X, Y: f.Y, rel: f.tick - t0, tick: f.tick - t0, thrower: f.thrower_name }));
        const he = (M.master.he || []).filter(h => inWin(h.tick))
            .map(h => ({ X: h.X, Y: h.Y, rel: h.tick - t0, tick: h.tick - t0, thrower: h.thrower_name }));

        const grenades = new Map();
        for (const g of M.grenades) {
            if (g.entity_id == null || !inWin(g.tick)) continue;
            let t = grenades.get(g.entity_id);
            if (!t) { t = []; grenades.set(g.entity_id, t); }
            t.push({ rel: g.tick - t0, X: g.X, Y: g.Y, type: g.grenade_type, thrower: g.thrower });
        }
        for (const t of grenades.values()) t.sort((a, b) => a.rel - b.rel);

        // Shots (for the firing spray flick), round-relative & sorted ascending.
        // Also carries the aim, for the tunnels a bullet cuts through a smoke.
        const shots = M.shots.filter(sh => inWin(sh.tick))
            .map(sh => ({ rel: sh.tick - t0, tick: sh.tick - t0, name: sh.player_name, weapon: sh.weapon,
                          eye_x: sh.eye_x, eye_y: sh.eye_y, eye_z: sh.eye_z, yaw: sh.yaw, pitch: sh.pitch }))
            .sort((a, b) => a.rel - b.rel);

        // Dropped weapons/utility: kept as raw drop/pickup events (round-relative
        // `tick`) rather than pre-resolved, so GroundItemsLogic.resolveGroundItems
        // can answer "what's on the ground" at any relTick during playback.
        const items = (M.master.items || []).filter(it => inWin(it.tick))
            .map(it => ({ tick: it.tick - t0, event: it.event, item_id: it.item_id, X: it.X, Y: it.Y, weapon: it.weapon }))
            .sort((a, b) => a.tick - b.tick);

        // Bomb events kept RAW and round-relative, not pre-resolved - same
        // reason as `items` above: BombActionLogic answers "what is happening
        // at this tick" for any relTick during playback, and pre-computing a
        // single state would pin the overlay to one moment.
        const bomb = (M.master.bomb || []).filter(b => inWin(b.tick))
            .map(b => ({ tick: b.tick - t0, event: b.event, name: b.name,
                         X: b.X, Y: b.Y, has_kit: b.has_kit, bombsite: b.bombsite }))
            .sort((a, b) => a.tick - b.tick);

        roundUtil[keyOf(sel)] = { smokes, infernos, fizzles, flashes, he, grenades, shots, items, bomb };
    }
}

// Kills across all selected rounds, round-relative and sorted ascending, feeding
// the in-canvas kill feed. Same round window as buildUtil().
function buildFeedKills() {
    const all = [];
    // With several rounds sharing one timeline, each row says which round it
    // is from, in that round's overlay colour ("R7", or "M2R7" across matches).
    const multiRound = selectedRounds.length > 1;
    const multiMatch = new Set(selectedRounds.map(s => s.m)).size > 1;
    selectedRounds.forEach((sel, si) => {
        const M = MATCHES[sel.m];
        const r = M.roundByNum.get(sel.rn);
        if (!r || !M.master) return;
        const t0 = roundStartTick(r), tEnd = roundEndTick(M, r), lo = r.start;
        const entries = roundNames.get(keyOf(sel));
        const tag = !multiRound ? null : (multiMatch ? `M${sel.m + 1}R${sel.rn}` : `R${sel.rn}`);
        const tagColor = colorMode === 'team' ? TEAM_NEUTRAL : selColor(sel, si);
        for (const k of (M.master.kills || [])) {
            if (k.tick < lo || k.tick > tEnd) continue;
            // Focus is judged on the ABSOLUTE tick, which is what the search
            // entries' windows are in; the feed itself runs round-relative.
            all.push({ tick: k.tick - t0,
                       focus: AnalyserFlowLogic.feedFocus(k, entries), tag, tagColor,
                       attacker_name: k.attacker_name, victim_name: k.victim_name,
                       attacker_side: k.attacker_side, victim_side: k.victim_side,
                       weapon: k.weapon, headshot: k.headshot,
                       assister_name: k.assister_name, assist_flash: k.assist_flash,
                       wallbang: k.wallbang, through_smoke: k.through_smoke,
                       attacker_blind: k.attacker_blind, noscope: k.noscope,
                       attacker_air: k.attacker_air, suicide: k.suicide });
        }
    });
    all.sort((a, b) => a.tick - b.tick);
    feedKills = all;
}

// ═══════════════════════════════════════════════════════════════════════════
// Render
// ═══════════════════════════════════════════════════════════════════════════
// Every player visible in the current frame across every selected round -
// the electorate for the automatic floor choice. The overlay can be showing
// several rounds at once, so this is not one roster but all of them.
/**
 * Every player record currently drawn, across all selections.
 * @returns {Array<Object>} tick records - used for the multi-level-map
 *   majority vote, which only counts the living.
 */
function playersOnScreen() {
    const out = [];
    // Density view has no playhead; the window's later edge stands in for it,
    // so Auto still follows the play instead of a playhead nobody can see.
    const at = viewMode === 'density' ? Math.max(winA, winB) : relTick;
    for (const sel of selectedRounds) {
        const tr = tracks[keyOf(sel)];
        if (!tr) continue;
        for (const [, samples] of tr.players) {
            const idx = lowerIdx(samples, at, x => x.rel);
            if (idx < 0) continue;
            const s = samples[idx];
            out.push({ Z: s.Z, health: s.hp });
        }
    }
    return out;
}

// Resolve layerMode to the floor on show, loading the lower radar the first
// time it is needed. Mirrors viewer.js's resolveLayer().
function resolveLayer() {
    if (!MapLayersLogic.isLayered(mapName)) { shownLayer = null; return; }
    const next = MapLayersLogic.resolve(mapName, layerMode, playersOnScreen(), shownLayer);
    if (next !== shownLayer) { shownLayer = next; updateLayerButtons(); }
    if (shownLayer === MapLayersLogic.LOWER && !mapImgLowerRequested) {
        mapImgLowerRequested = true;
        mapImgLower.onload  = () => { mapImgLowerReady = true;  render(); };
        mapImgLower.onerror = () => { mapImgLowerReady = false; render(); };
        mapImgLower.src = MapsLogic.radarUrl(MapLayersLogic.radarName(mapName, MapLayersLogic.LOWER));
    }
}

function layerAlpha(z) { return MapLayersLogic.alphaFor(mapName, z, shownLayer); }

// Show the Layer row only on a map that has floors; in 'auto' the button says
// which floor it settled on, so the map never shows a level the UI can't name.
function updateLayerButtons() {
    const row = document.getElementById('layer-row');
    if (!row) return;
    const layered = MapLayersLogic.isLayered(mapName);
    row.style.display = layered ? '' : 'none';
    if (!layered) return;
    row.querySelectorAll('[data-layer]').forEach(b =>
        b.classList.toggle('active', b.dataset.layer === layerMode));
    const auto = row.querySelector('[data-layer="auto"]');
    if (auto) auto.textContent = layerMode === 'auto' && shownLayer
        ? 'Auto \u00b7 ' + (shownLayer === MapLayersLogic.LOWER ? 'lower' : 'upper')
        : 'Auto';
}

// ═══════════════════════════════════════════════════════════════════════════
// Callout zones - player labels and outlines (static/zones.logic.js)
// ═══════════════════════════════════════════════════════════════════════════
function loadMapZones() {
    const forMap = mapName;
    fetch('/map-zones?map=' + encodeURIComponent(forMap))
        .then(r => r.json())
        .then(d => {
            if (forMap !== mapName) return;
            mapZones = (d && d.ok && Array.isArray(d.zones)) ? d.zones : [];
            zoneRects = null;
            syncZoneControls();
            render();
        })
        .catch(() => { mapZones = []; syncZoneControls(); });
}

function saveZonePrefs() {
    try { localStorage.setItem(ZONE_PREFS_KEY, JSON.stringify({ labels: zoneLabels, outlines: zoneOutlines })); }
    catch (e) { /* storage blocked - the session still works */ }
}

// The Display box's Zones row: off and explained on a map with no zone data.
function syncZoneControls() {
    const row = document.getElementById('zone-row');
    if (!row) return;
    const on = hasZones();
    row.classList.toggle('na-zones', !on);
    row.querySelectorAll('input').forEach(c => { c.disabled = !on; });
    const lab = document.getElementById('chkZoneLabels');
    const out = document.getElementById('chkZoneOutlines');
    if (lab) lab.checked = zoneLabels;
    if (out) out.checked = zoneOutlines;
    const note = document.getElementById('zone-none');
    if (note) note.hidden = on || !mapName;
}

/** Readable callout a sample stands in, or '' (no zone data / outside every box). */
function zoneLabelAt(s) {
    if (!mapZones.length || !s) return '';
    const z = ZonesLogic.zoneAt(mapZones, s.X, s.Y, s.Z);
    return z ? ZonesLogic.label(z.name) : '';
}

// Every callout box as a faint dashed rectangle, named where the name fits.
// Largest first, so a nested box (a site's default spot) is drawn over the
// region it sits in. On Nuke/Vertigo a box on the hidden floor fades the same
// way the players standing there do.
function drawZoneOutlines() {
    if (!zoneOutlines || !mapZones.length || !mapConfig) return;
    if (!zoneRects) {
        zoneRects = mapZones
            .map(zone => ({ zone, r: ZonesLogic.rectFor(zone, worldToCanvas), text: ZonesLogic.label(zone.name) }))
            .sort((a, b) => b.r.w * b.r.h - a.r.w * a.r.h);
    }
    ctx.save();
    ctx.lineWidth = 1;
    ctx.font = '600 10px ' + FmtLogic.FONT_NARROW;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    for (const { zone, r, text } of zoneRects) {
        const a = layerAlpha(ZonesLogic.midZ(zone));
        ctx.globalAlpha = 0.5 * a;
        ctx.setLineDash([4, 3]);
        ctx.strokeStyle = 'rgba(255,255,255,0.75)';
        ctx.strokeRect(r.x, r.y, r.w, r.h);
        if (r.h >= 12 && ctx.measureText(text).width + 6 <= r.w) {
            ctx.setLineDash([]);
            ctx.globalAlpha = 0.85 * a;
            ctx.fillStyle = 'rgba(255,255,255,0.9)';
            ctx.shadowColor = 'rgba(0,0,0,0.9)'; ctx.shadowBlur = 3;
            ctx.fillText(text, r.x + r.w / 2, r.y + r.h / 2);
            ctx.shadowBlur = 0;
        }
    }
    ctx.restore();
}

/**
 * Draw one frame. Same order contract as viewer.js: viewport transform, then
 * background and all world entities in base 1024² coords, then
 * Viewport.clear(ctx) before any screen-space HUD.
 */
function render() {
    // Draw the map + all world entities under the shared pan/zoom transform
    // so every worldToCanvas() call inherits zoom for free; then clear the transform
    // and draw the screen-space HUD (kill feed / messages).
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.clearRect(0, 0, canvas.width, canvas.height);

    resolveLayer();

    Viewport.apply(ctx, view);
    const radar = (shownLayer === MapLayersLogic.LOWER && mapImgLowerReady) ? mapImgLower
                : mapImageReady ? mapImg : null;
    if (radar) ctx.drawImage(radar, 0, 0, canvas.width, canvas.height);
    else { ctx.fillStyle = '#0d1117'; ctx.fillRect(0, 0, canvas.width, canvas.height); }

    // Under the rounds, over the radar: the heatmap is context for whatever
    // is being replayed, not a layer that hides it.
    const heat = drawQueryHeat();
    drawZoneOutlines();

    if (!selectedRounds.length) {
        Viewport.clear(ctx);
        // A heatmap IS a result - telling someone to pick a round while their
        // query is painted across the map would be nonsense.
        if (!heat) drawNoRoundsMessage();
        setMapEmpty(!heat);
        return;
    }
    setMapEmpty(false);

    if (viewMode === 'density') {
        const lo = Math.min(winA, winB), hi = Math.max(winA, winB);
        timeLabel.textContent = `${formatClock(lo / TICKRATE)}–${formatClock(hi / TICKRATE)}`;
        renderDensity(lo, hi);
        Viewport.clear(ctx);
        syncPlayed();
        return;
    }

    timeLabel.textContent = formatClock(relTick / TICKRATE);
    timeline.value = relTick;
    syncPlayed();

    selectedRounds.forEach((sel, k) => {
        if (showUtil.smoke || showUtil.fire || showUtil.flash || showUtil.he
            || showUtil.nade || showUtil.drops || showUtil.bomb)
            drawRoundUtil(sel, selColor(sel, k));
    });
    if (showFootsteps) selectedRounds.forEach(sel => drawRoundSounds(sel));
    selectedRounds.forEach((sel, k) => drawRoundPlayers(sel, k));

    // Screen-space HUD: in-canvas kill feed (shared killfeed.js), top-right, fading.
    // Rounds share a round-relative timeline, so the feed shows the recent kills
    // across all overlaid rounds at the current playhead.
    Viewport.clear(ctx);
    if (feedKills.length)
        withHudScale(canvas.width, 0, () =>          // pinned to the top-right corner
            KillFeed.draw(ctx, { kills: feedKills, tick: relTick, canvasW: canvas.width,
                weaponLabel: w => (w || '').replace('weapon_', '').replace(/_/g, ' ') }));
}

/**
 * Paint the analyser's current result set as a density layer. Points from
 * other maps are dropped here rather than by the query side: which radar is
 * loaded is a property of this canvas, not of the question that was asked.
 */
function drawQueryHeat() {
    if (!queryHeat || !queryHeat.points || !queryHeat.points.length) {
        if (heatLegendEl) heatLegendEl.innerHTML = '';
        return null;
    }
    // No radar loaded yet means no projection: worldToCanvas reads mapConfig,
    // and plotting map positions with nothing to plot them on is not a
    // degraded picture, it is a crash.
    if (!mapConfig) {
        if (heatLegendEl)
            heatLegendEl.innerHTML = '<span class="heat-legend-r">open a match to plot these on the map</span>';
        return null;
    }
    const pts = mapName
        ? queryHeat.points.filter(p => !p.map || p.map === mapName)
        : queryHeat.points;
    const binned = MomentHeat.draw(ctx, {
        points: pts, worldToCanvas,
        mode: queryHeat.mode || 'heat',
        w: canvas.width, h: canvas.height,
    });
    if (heatLegendEl) {
        const off = queryHeat.points.length - pts.length;
        heatLegendEl.innerHTML = MomentHeat.legendHtml(binned, queryHeat.label)
            + (off ? `<span class="heat-legend-r">${off} on other maps</span>` : '');
    }
    return binned;
}

/** Called by analyser.js whenever the query result changes while the heatmap
 *  is on (and with null when it is switched off). */
function setQueryHeat(heat) {
    queryHeat = heat;
    render();
}

function drawNoRoundsMessage() {
    ctx.save();
    ctx.fillStyle = 'rgba(10,12,15,0.55)';
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    // The explanation and the ways out live in the HTML #map-empty card, which
    // can hold buttons. The canvas text is only for a page without it.
    if (!mapEmptyEl) {
        ctx.textAlign = 'center';
        ctx.fillStyle = '#c8d0dc';
        ctx.font = 'bold 28px ' + FmtLogic.FONT_UI;
        ctx.fillText('No rounds selected', canvas.width / 2, canvas.height / 2 - 16);
        ctx.fillStyle = '#556070';
        ctx.font = '19px ' + FmtLogic.FONT_UI;
        ctx.fillText('Overlay rounds from the results, or pick them in the Map rounds tab', canvas.width / 2, canvas.height / 2 + 18);
    }
    ctx.restore();
}

/** Show or hide the empty-map card. Called from render(), so it writes only
 *  on a change. */
function setMapEmpty(show) {
    if (!mapEmptyEl) return;
    const want = show ? '' : 'none';
    if (mapEmptyEl.style.display !== want) mapEmptyEl.style.display = want;
}

/**
 * The bomb for ONE selected round: where it is, and any plant/defuse running.
 *
 * The replayer draws its progress ring around the acting PLAYER; here it is
 * drawn around the bomb instead, and that is deliberate rather than a
 * shortcut. The parser records an action's position as the bomb's own
 * (`BombDefuseStart` fires with the defuser in arm's reach of it), so the two
 * are the same spot to within a few units - and this canvas can be showing
 * ten rounds at once, where hunting the matching player record per round buys
 * nothing but a per-frame lookup. One marker per round, in that round's
 * overlay colour, is also what keeps several planted bombs distinguishable.
 *
 * Round-relative throughout: `u.bomb` ticks were rebased in buildUtil(), so
 * `relTick` is the right clock and roundStart is 0.
 */
function drawRoundBomb(u, col) {
    let state = null;
    for (const b of u.bomb) {
        if (b.tick > relTick) break;
        if (BombActionLogic.isStateEvent(b.event)) state = b;
    }
    const action = BombActionLogic.actionAt(u.bomb, relTick, 0);

    if (state && (state.event === 'plant' || state.event === 'drop')
        && state.X != null && state.Y != null) {
        const p = worldToCanvas(state.X, state.Y);
        if (isOnCanvas(p)) {
            const planted = state.event === 'plant';
            ctx.save();
            ctx.globalAlpha = planted ? 0.9 : 0.55;
            ctx.beginPath();
            ctx.arc(p.x, p.y, planted ? 5 : 3.5, 0, Math.PI * 2);
            ctx.fillStyle = planted ? '#ff3333' : col;
            ctx.fill();
            ctx.strokeStyle = 'rgba(255,255,255,0.85)';
            ctx.lineWidth = 1;
            ctx.stroke();
            ctx.restore();
        }
    }

    if (action && action.x != null && action.y != null) {
        const p = worldToCanvas(action.x, action.y);
        if (!isOnCanvas(p)) return;
        // Shared with the replayer - see static/bombaction.js. Only the
        // anchor differs between the two pages, and that is on purpose.
        BombAction.drawRing(ctx, {
            x: p.x, y: p.y, kind: action.kind, progress: action.progress,
        });
    }
}

// The radar's floor, for smokes on parses without voxel data (see
// viewer.js's utilWalkable). Null on layered maps: a lower-floor smoke would
// flood over the wrong floor's outline, so there the fallback is a disc.
function utilWalkable() {
    if (!mapImageReady || MapLayersLogic.isLayered(mapName)) return null;
    return UtilFX.walkableFn(UtilFX.walkMask(mapImg), worldToCanvas);
}

function drawRoundUtil(sel, col) {
    const u = roundUtil[keyOf(sel)];
    if (!u) return;

    if (showUtil.bomb && u.bomb && u.bomb.length) drawRoundBomb(u, col);

    // Smokes, fire and how they meet - the replayer's drawing (utilfx.js),
    // on this round's relative ticks. A smoke's rim takes the selection's
    // colour: overlay mode shows several rounds at once.
    const walkable = utilWalkable();
    const env = {
        tick: relTick, toCanvas: worldToCanvas, scale: mapConfig.scale,
        he: u.he, shots: u.shots, walkable,
        coveredAt: UtilFX.coverageFn(u.smokes, walkable),
    };
    if (showUtil.smoke) for (const s of u.smokes) {
        if (utilityOwners.size && !utilityOwners.has(s.thrower)) continue;
        if (relTick < s.start || relTick > s.end) continue;
        if (!isOnCanvas(worldToCanvas(s.X, s.Y))) continue;
        UtilFX.drawSmoke(ctx, s, { ...env, alpha: 0.85, outline: ownerColor(sel, s.thrower, col) });
    }
    if (showUtil.fire) {
        for (const s of u.infernos) {
            if (utilityOwners.size && !utilityOwners.has(s.thrower)) continue;
            if (relTick < s.start || relTick > s.end) continue;
            if (!isOnCanvas(worldToCanvas(s.X, s.Y))) continue;
            UtilFX.drawInferno(ctx, s, { ...env, alpha: 0.85 });
        }
        for (const f of u.fizzles || []) {
            if (utilityOwners.size && !utilityOwners.has(f.thrower)) continue;
            UtilFX.drawFizzle(ctx, f, env);
        }
    }
    if (showUtil.nade) for (const trail of u.grenades.values()) {
        if (utilityOwners.size && trail[0] && !utilityOwners.has(trail[0].thrower)) continue;
        const pts = trail.filter(pt => pt.rel <= relTick && pt.rel >= relTick - GRENADE_LOOKBACK);
        if (pts.length < 2) continue;
        const tcol = ownerColor(sel, trail[0] && trail[0].thrower, col);
        ctx.save(); ctx.lineJoin = 'round'; ctx.lineCap = 'round';
        for (let i = 1; i < pts.length; i++) {
            const a0 = worldToCanvas(pts[i - 1].X, pts[i - 1].Y);
            const a1 = worldToCanvas(pts[i].X, pts[i].Y);
            const al = Math.max(0, 1 - (relTick - pts[i].rel) / GRENADE_LOOKBACK);
            ctx.beginPath(); ctx.moveTo(a0.x, a0.y); ctx.lineTo(a1.x, a1.y);
            ctx.strokeStyle = tcol; ctx.globalAlpha = al * 0.9; ctx.lineWidth = 2; ctx.stroke();
        }
        const head = worldToCanvas(pts[pts.length - 1].X, pts[pts.length - 1].Y);
        ctx.globalAlpha = 1; ctx.beginPath(); ctx.arc(head.x, head.y, 3.5, 0, Math.PI * 2);
        ctx.fillStyle = tcol; ctx.fill(); ctx.restore();
    }
    if (showUtil.flash) for (const f of u.flashes) {
        if (utilityOwners.size && !utilityOwners.has(f.thrower)) continue;
        const age = relTick - f.rel; if (age < 0 || age > FLASH_FADE_TICKS) continue;
        const p = worldToCanvas(f.X, f.Y); if (!isOnCanvas(p)) continue;
        const r = 40 * (0.4 + 0.6 * easeOut(Math.min(age / 10, 1)));
        const a = easeOut(1 - age / FLASH_FADE_TICKS);
        const grad = ctx.createRadialGradient(p.x, p.y, 0, p.x, p.y, r);
        grad.addColorStop(0, `rgba(255,255,255,${a})`);
        grad.addColorStop(0.5, `rgba(235,245,255,${a * 0.5})`);
        grad.addColorStop(1, 'rgba(200,230,255,0)');
        ctx.beginPath(); ctx.arc(p.x, p.y, r, 0, Math.PI * 2); ctx.fillStyle = grad; ctx.fill();
    }
    if (showUtil.he) for (const h of u.he) {
        if (utilityOwners.size && !utilityOwners.has(h.thrower)) continue;
        const age = relTick - h.rel; if (age < 0 || age > HE_FADE_TICKS) continue;
        const p = worldToCanvas(h.X, h.Y); if (!isOnCanvas(p)) continue;
        const t = age / HE_FADE_TICKS, a = easeOut(1 - t), r = 10 + easeOut(t) * 36;
        ctx.beginPath(); ctx.arc(p.x, p.y, r, 0, Math.PI * 2);
        ctx.strokeStyle = `rgba(255,180,60,${a * 0.9})`; ctx.lineWidth = 3; ctx.stroke();
    }
    if (showUtil.drops && u.items && u.items.length) {
        const items = GroundItemsLogic.resolveGroundItems(u.items, relTick, -Infinity);
        GroundItems.draw(ctx, { items, worldToCanvas, isOnCanvas });
    }
}

// Blend a #rrggbb colour toward white by t∈[0,1] (flash tint, like viewer.js).
function tintWhite(hex, t) {
    const m = hex.replace('#', '');
    const r = parseInt(m.slice(0, 2), 16),
          g = parseInt(m.slice(2, 4), 16),
          b = parseInt(m.slice(4, 6), 16);
    return `rgb(${Math.round(r + (255 - r) * t)},${Math.round(g + (255 - g) * t)},${Math.round(b + (255 - b) * t)})`;
}

function drawSpray(pos, color, yaw, dim = 1) { Match2D.drawSpray(ctx, pos, color, yaw, dim); }

/** One audibility ring in world space, coloured by what made the noise. Always
 *  the full equator: this page has no POV, so there is no listener height to
 *  slice the sphere at (the replayer's sliceRadius needs one). */
function drawSoundRing(x, y, radiusUnits, kind, alpha) {
    if (!mapConfig || !(alpha > 0) || !(radiusUnits > 0)) return;
    const rgb = SoundLogic.COLORS[kind] || SoundLogic.COLORS.footstep;
    ctx.beginPath();
    ctx.arc(x, y, radiusUnits / mapConfig.scale, 0, Math.PI * 2);
    ctx.fillStyle = `rgba(${rgb},${(0.06 * alpha).toFixed(3)})`;
    ctx.fill();
    ctx.strokeStyle = `rgba(${rgb},${(0.5 * alpha).toFixed(3)})`;
    ctx.lineWidth = 1.5;
    ctx.stroke();
}

/** Gunfire, detonations, molotov ignition and the bomb for one overlaid
 *  round. World events with their own positions, so drawn once per round
 *  rather than per player (movement is per player, in drawRoundPlayers). */
function drawRoundSounds(sel) {
    const u = roundUtil[keyOf(sel)];
    if (!u) return;
    const sources = SoundLogic.events({
        tick: relTick,
        shots: u.shots, he: u.he, flashes: u.flashes, bomb: u.bomb,
        // Rebased infernos carry their start as `start`; events() reads a tick.
        infernos: u.infernos.map(f => ({ X: f.X, Y: f.Y, tick: f.start })),
    });
    for (const src of sources) {
        const p = worldToCanvas(src.x, src.y);
        drawSoundRing(p.x, p.y, src.radius, src.kind, src.alpha);
    }
}

// Average a player's speed over a short trailing window of samples ending at
// idx, to smooth out per-tick velocity noise (same rationale as viewer.js).
function smoothedSpeed(samples, idx) {
    const start = Math.max(0, idx - FOOTSTEP_SMOOTH_SAMPLES);
    let sum = 0, n = 0;
    for (let i = start; i <= idx; i++) {
        const s = samples[i];
        if (!s || s.speed == null || s.hp <= 0) continue;
        sum += s.speed; n++;
    }
    return n ? sum / n : null;
}

function drawRoundPlayers(sel, k) {
    const tr = tracks[keyOf(sel)];
    if (!tr) return;
    const col = selColor(sel, k);
    const multiMatch = new Set(selectedRounds.map(s => s.m)).size > 1;
    const tag = multiMatch ? ` ·M${sel.m + 1}R${sel.rn}`
              : selectedRounds.length > 1 ? ` ·R${sel.rn}` : '';

    // Players firing right now in this round (recent shot within the spray
    // window), mirroring viewer.js's firingPlayers scan.
    const firing = new Set();
    const shots = (roundUtil[keyOf(sel)] && roundUtil[keyOf(sel)].shots) || [];
    for (let i = shots.length - 1; i >= 0; i--) {
        if (shots[i].rel > relTick) continue;
        if (relTick - shots[i].rel > SPRAY_DURATION_TICKS) break;
        firing.add(shots[i].name);
    }

    const anyFocus = hasFocus();
    const named = AnalyserFlowLogic.namedAt(roundNames.get(keyOf(sel)), tr.t0 + relTick);

    for (const [name, samples] of tr.players) {
        const idx = lowerIdx(samples, relTick, s => s.rel);
        if (idx < 0) continue;
        const s = samples[idx];
        const pos = worldToCanvas(s.X, s.Y);
        if (!isOnCanvas(pos)) continue;

        const focused = isFocused(name);
        // Two independent reasons to fade a player, multiplied together: not
        // being the spotlighted one, and standing on the floor of a
        // multi-level map that isn't the one on show. Every draw below already
        // multiplies by `dim`, so the floor rides along for free.
        const dim     = (anyFocus && !focused ? 0.25 : 1) * layerAlpha(s.Z);
        const dead = s.hp <= 0;
        const teamCol = s.side === 'ct' ? CT_COL : T_COL;
        const drawCol = colorMode === 'team' ? teamCol : col;

        // Trail (short window of path travelled up to now) - same on/off model
        // and fixed ~1.5s window as the 2D viewer's Trails toggle.
        if (showTrails && idx > 0) {
            const from = lowerIdx(samples, s.rel - PLAYER_TRAIL_TICKS, x => x.rel) + 1;
            ctx.save(); ctx.lineJoin = 'round'; ctx.lineCap = 'round'; ctx.lineWidth = 2;
            for (let i = Math.max(1, from); i <= idx; i++) {
                const a0 = worldToCanvas(samples[i - 1].X, samples[i - 1].Y);
                const a1 = worldToCanvas(samples[i].X, samples[i].Y);
                const al = Math.max(0, 1 - (s.rel - samples[i].rel) / PLAYER_TRAIL_TICKS);
                ctx.beginPath(); ctx.moveTo(a0.x, a0.y); ctx.lineTo(a1.x, a1.y);
                ctx.strokeStyle = drawCol; ctx.globalAlpha = al * 0.7 * dim; ctx.stroke();
            }
            ctx.restore(); ctx.globalAlpha = 1;
        }

        if (dead) {
            // Death marker (×) where they fell.
            ctx.save(); ctx.strokeStyle = drawCol; ctx.globalAlpha = 0.8 * dim; ctx.lineWidth = 2;
            ctx.beginPath();
            ctx.moveTo(pos.x - 4, pos.y - 4); ctx.lineTo(pos.x + 4, pos.y + 4);
            ctx.moveTo(pos.x + 4, pos.y - 4); ctx.lineTo(pos.x - 4, pos.y + 4);
            ctx.stroke(); ctx.restore(); ctx.globalAlpha = 1;
            continue;
        }

        // ── Player marker, matching viewer.js's drawPlayers design ──────────
        // Flash intensity → body tints toward white and the halo swells/whitens
        let intensity = 0;
        if (s.flash > 0) intensity = Math.pow(Math.min(s.flash / 2.5, 1.0), 0.8);
        const activeCol = intensity > 0 ? tintWhite(drawCol, intensity) : drawCol;

        // Movement audibility (static/sound.logic.js): a ring at the real
        // footstep range once the smoothed speed nears the silent-walk cutoff,
        // drawn beneath the body as in viewer.js. The other sounds are world
        // events, drawn per round by drawRoundSounds().
        const mv = showFootsteps ? SoundLogic.movement(smoothedSpeed(samples, idx)) : null;
        if (mv) drawSoundRing(pos.x, pos.y, mv.radius, mv.kind, mv.alpha * dim);

        // Firing spray flick (drawn beneath the body, as in viewer.js)
        if (firing.has(name)) drawSpray(pos, activeCol, s.yaw, dim);

        // Non-focused players draw dimmed while any focus is active
        ctx.save();
        ctx.globalAlpha = dim;

        // Soft halo - team-tinted normally, white & enlarged while flashed
        const bodyR = focused ? 9 : 7;
        ctx.beginPath(); ctx.arc(pos.x, pos.y, (focused ? 16 : 13) + intensity * 5, 0, Math.PI * 2);
        ctx.fillStyle = intensity > 0
            ? `rgba(255,255,255,${intensity * 0.35})`
            : (s.side === 'ct' ? 'rgba(74,158,255,0.15)' : 'rgba(255,170,34,0.15)');
        ctx.fill();
        // Solid body dot
        ctx.beginPath(); ctx.arc(pos.x, pos.y, bodyR, 0, Math.PI * 2);
        ctx.fillStyle = activeCol; ctx.fill();
        ctx.strokeStyle = intensity > 0.4 ? 'white' : 'rgba(255,255,255,0.85)';
        ctx.lineWidth = (focused ? 2.5 : 1.5) + intensity * 1.5; ctx.stroke();
        // Direction triangle (same construction as viewer.js)
        if (s.yaw != null) {
            const yawRad   = (-s.yaw) * (Math.PI / 180);
            const circleR  = bodyR;
            const tipDist  = circleR + 5;
            const baseHalf = 3.5;
            const tipX  = pos.x + Math.cos(yawRad) * tipDist;
            const tipY  = pos.y + Math.sin(yawRad) * tipDist;
            const perpX = -Math.sin(yawRad);
            const perpY =  Math.cos(yawRad);
            const baseX = pos.x + Math.cos(yawRad) * circleR;
            const baseY = pos.y + Math.sin(yawRad) * circleR;
            ctx.save();
            ctx.beginPath();
            ctx.moveTo(tipX, tipY);
            ctx.lineTo(baseX + perpX * baseHalf, baseY + perpY * baseHalf);
            ctx.lineTo(baseX - perpX * baseHalf, baseY - perpY * baseHalf);
            ctx.closePath();
            ctx.fillStyle   = activeCol;
            ctx.strokeStyle = 'rgba(255,255,255,0.85)';
            ctx.lineWidth   = 1;
            ctx.fill();
            ctx.stroke();
            ctx.restore();
        }
        // Name label - Auto: every name while one round is on the map; once
        // there are more, spotlighted players and the ones this round's
        // search moments name keep theirs (dots and trails remain for
        // everyone). All: always. Off: never.
        const showName = nameMode === 'all'
            || (nameMode === 'auto' && (selectedRounds.length <= 1 || focused
                                        || named.has(name)));
        if (showName) {
            const zl = zoneLabels ? zoneLabelAt(s) : '';
            ctx.fillStyle   = 'white';
            ctx.font        = (focused ? 'bold 13px ' : 'bold 11px ') + FmtLogic.FONT_NARROW;
            ctx.shadowColor = 'rgba(0,0,0,0.95)'; ctx.shadowBlur = 4;
            ctx.fillText(name + tag + (zl ? ' \u00b7 ' + zl : ''), pos.x + bodyR + 3, pos.y + 4);
            ctx.shadowBlur = 0;
        }
        ctx.restore();   // pop the dim globalAlpha
    }
}

// ═══════════════════════════════════════════════════════════════════════════
// Density view - accumulate everything inside the [lo..hi] round-time window
// ═══════════════════════════════════════════════════════════════════════════
function renderDensity(lo, hi) {
    // Utility footprints (drawn first, under the paths)
    selectedRounds.forEach((sel, k) => {
        const u = roundUtil[keyOf(sel)];
        if (!u) return;
        const col = selColor(sel, k);

        if (showUtil.smoke) for (const s of u.smokes) {
            if (utilityOwners.size && !utilityOwners.has(s.thrower)) continue;
            if (s.startRel > hi || s.endRel < lo) continue;
            const p = worldToCanvas(s.X, s.Y); if (!isOnCanvas(p)) continue;
            // the true footprint once settled, faint, rimmed in the selection's colour
            UtilFX.drawSmoke(ctx, s, {
                tick: Math.min(s.end, s.start + 256), toCanvas: worldToCanvas,
                scale: mapConfig.scale, walkable: utilWalkable(), alpha: 0.3,
                outline: ownerColor(sel, s.thrower, col),
            });
        }
        if (showUtil.fire) for (const s of u.infernos) {
            if (utilityOwners.size && !utilityOwners.has(s.thrower)) continue;
            if (s.startRel > hi || s.endRel < lo) continue;
            const p = worldToCanvas(s.X, s.Y); if (!isOnCanvas(p)) continue;
            // true footprint per weapon; rim colour marks CT incendiary vs T molly
            const rPx = UtilFXLogic.infernoMaxRadius(s.weapon) / mapConfig.scale;
            ctx.beginPath(); ctx.arc(p.x, p.y, rPx, 0, Math.PI * 2);
            ctx.fillStyle = 'rgba(255,100,20,0.10)'; ctx.fill();
            ctx.strokeStyle = s.weapon === 'Incendiary'
                ? 'rgba(150,200,255,0.55)' : 'rgba(255,140,40,0.5)';
            ctx.lineWidth = 1.5; ctx.stroke();
        }
        if (showUtil.nade) for (const trail of u.grenades.values()) {
            if (utilityOwners.size && trail[0] && !utilityOwners.has(trail[0].thrower)) continue;
            const pts = trail.filter(pt => pt.rel >= lo && pt.rel <= hi);
            if (pts.length < 2) continue;
            ctx.save(); ctx.lineJoin = 'round'; ctx.lineCap = 'round';
            ctx.strokeStyle = ownerColor(sel, trail[0] && trail[0].thrower, col);
            ctx.globalAlpha = 0.22; ctx.lineWidth = 1.5;
            ctx.beginPath();
            const p0 = worldToCanvas(pts[0].X, pts[0].Y);
            ctx.moveTo(p0.x, p0.y);
            for (let i = 1; i < pts.length; i++) {
                const p = worldToCanvas(pts[i].X, pts[i].Y);
                ctx.lineTo(p.x, p.y);
            }
            ctx.stroke(); ctx.restore(); ctx.globalAlpha = 1;
        }
        if (showUtil.flash) for (const f of u.flashes) {
            if (utilityOwners.size && !utilityOwners.has(f.thrower)) continue;
            if (f.rel < lo || f.rel > hi) continue;
            const p = worldToCanvas(f.X, f.Y); if (!isOnCanvas(p)) continue;
            ctx.beginPath(); ctx.arc(p.x, p.y, 5, 0, Math.PI * 2);
            ctx.strokeStyle = 'rgba(255,255,255,0.55)'; ctx.lineWidth = 1.5; ctx.stroke();
        }
        if (showUtil.he) for (const h of u.he) {
            if (utilityOwners.size && !utilityOwners.has(h.thrower)) continue;
            if (h.rel < lo || h.rel > hi) continue;
            const p = worldToCanvas(h.X, h.Y); if (!isOnCanvas(p)) continue;
            ctx.beginPath(); ctx.arc(p.x, p.y, 6, 0, Math.PI * 2);
            ctx.strokeStyle = 'rgba(255,180,60,0.6)'; ctx.lineWidth = 1.5; ctx.stroke();
        }
        // Density view has no single playhead, so just mark where drops happened
        // inside the window rather than resolving on-ground/picked-up state.
        if (showUtil.drops && u.items && u.items.length) {
            const drops = u.items.filter(it => it.event === 'drop' && it.tick >= lo && it.tick <= hi);
            if (drops.length) GroundItems.draw(ctx, { items: drops, worldToCanvas, isOnCanvas, alpha: 0.55 });
        }
        // Where the bomb went down (filled) and was defused (hollow) inside the
        // window. Playback's "where is it now" plus progress ring needs a
        // playhead; a window can still say where every plant happened.
        if (showUtil.bomb && u.bomb && u.bomb.length) {
            for (const b of u.bomb) {
                if (b.tick < lo || b.tick > hi) continue;
                if (b.event !== 'plant' && b.event !== 'defuse') continue;
                if (b.X == null || b.Y == null) continue;
                const p = worldToCanvas(b.X, b.Y); if (!isOnCanvas(p)) continue;
                ctx.save();
                ctx.beginPath(); ctx.arc(p.x, p.y, 5, 0, Math.PI * 2);
                if (b.event === 'plant') { ctx.fillStyle = '#ff3333'; ctx.globalAlpha = 0.8; ctx.fill(); }
                ctx.strokeStyle = b.event === 'plant' ? 'rgba(255,255,255,0.85)' : '#7fd4ff';
                ctx.lineWidth = b.event === 'plant' ? 1 : 2; ctx.globalAlpha = 0.9; ctx.stroke();
                ctx.restore();
            }
        }
    });

    // Path density: low-alpha trails accumulate into a heatmap where routes
    // repeat. Deaths inside the window get an × marker. Focused players draw
    // stronger; everyone else fades while any focus is active.
    selectedRounds.forEach((sel, k) => {
        const key = keyOf(sel);
        const tr = tracks[key];
        if (!tr) return;
        const col = selColor(sel, k);
        const anyFocus = hasFocus();

        for (const [name, samples] of tr.players) {
            const focused   = isFocused(name);
            const pathAlpha = anyFocus ? (focused ? 0.32 : 0.04) : 0.14;
            const markAlpha = anyFocus ? (focused ? 1.0  : 0.15) : 0.9;
            const startI = Math.max(0, lowerIdx(samples, lo - 1, s => s.rel) + 1);
            ctx.save(); ctx.lineJoin = 'round'; ctx.lineCap = 'round'; ctx.lineWidth = 2;
            let death = null;
            let started = false;
            ctx.beginPath();
            for (let i = startI; i < samples.length; i++) {
                const s = samples[i];
                if (s.rel > hi) break;
                if (s.hp <= 0) {
                    if (!death && (i === 0 || samples[i - 1].hp > 0)) death = s;
                    continue;   // don't draw the corpse position as a path
                }
                const p = worldToCanvas(s.X, s.Y);
                if (!started) { ctx.moveTo(p.x, p.y); started = true; }
                else ctx.lineTo(p.x, p.y);
            }
            const drawCol = colorMode === 'team'
                ? ((samples[startI] || samples[0] || {}).side === 'ct' ? CT_COL : T_COL)
                : col;
            ctx.strokeStyle = drawCol; ctx.globalAlpha = pathAlpha;
            ctx.stroke();
            ctx.restore(); ctx.globalAlpha = 1;

            if (death) {
                const p = worldToCanvas(death.X, death.Y);
                if (isOnCanvas(p)) {
                    ctx.save(); ctx.strokeStyle = drawCol; ctx.globalAlpha = markAlpha; ctx.lineWidth = 2;
                    ctx.beginPath();
                    ctx.moveTo(p.x - 5, p.y - 5); ctx.lineTo(p.x + 5, p.y + 5);
                    ctx.moveTo(p.x + 5, p.y - 5); ctx.lineTo(p.x - 5, p.y + 5);
                    ctx.stroke(); ctx.restore(); ctx.globalAlpha = 1;
                }
            }
        }
    });
}

// ═══════════════════════════════════════════════════════════════════════════
// UI building
// ═══════════════════════════════════════════════════════════════════════════
function buildMatchSections() {
    matchSections.innerHTML = '';
    MATCHES.forEach((M, mi) => {
        const sec = document.createElement('div');
        sec.className = 'match-sec';
        sec.id = 'msec-' + mi;
        // The match you arrived on gets a mark. Until now the only cues were
        // that it auto-expanded and happened to sort first, which is not the
        // same as being told.
        const entry = M.file === SCOPE_CTX.entry
            ? '<span class="mentry" title="the match you came from">⌂</span>' : '';
        // Which matches are in scope is the Matches tab's job (its checklist
        // and "only"); this head just opens the match's round grid.
        sec.innerHTML = `
            <div class="match-head" id="mhead-${mi}">
                <span class="mtag" style="--mc:${matchColor(mi)}">M${mi + 1}</span>
                ${entry}
                <span class="mlabel">${FmtLogic.esc(M.label)}</span>
                <span class="mmode">${FmtLogic.esc(M.mode)}</span>
                <span class="mscore" id="mscore-${mi}"></span>
                <span class="mcount" id="mcount-${mi}"></span>
                <span class="chev" id="mchev-${mi}">▸</span>
            </div>
            <div class="match-body" id="mbody-${mi}" style="display:none">
                <div class="rfilters" id="rfilters-${mi}"></div>
                <div class="round-grid" id="rgrid-${mi}"></div>
            </div>`;
        sec.querySelector('.match-head').onclick = () => toggleSection(mi);
        matchSections.appendChild(sec);
    });
    // One row standing in for everything the current scope leaves out. Hiding
    // matches with no way back is how a page loses the user; this is the way
    // back, and it says how many.
    const more = document.createElement('div');
    more.className = 'match-more';
    more.id = 'match-more';
    more.style.display = 'none';
    more.onclick = () => showSideTab('matches');
    matchSections.appendChild(more);
    buildMatchChecklist();
    syncScopeRail();
}

/**
 * The Matches tab's checklist: one row per offered match (MATCHES - this
 * page's map), ticked when it is in scope. Ticking builds a set scope through
 * Analyser.setScopeFiles; "only" narrows to one; "Select all" widens back to
 * the map. Built once (MATCHES never changes on a page), synced on every scope
 * change by syncMatchChecklist().
 */
function buildMatchChecklist() {
    const list = document.getElementById('m-list');
    if (!list) return;
    list.innerHTML = MATCHES.map((M, mi) => {
        const entry = M.file === SCOPE_CTX.entry
            ? '<span class="mentry" title="the match you came from">⌂</span>' : '';
        return `<label class="m-row" data-mi="${mi}">
            <input type="checkbox" data-mi="${mi}">
            <span class="mtag" style="--mc:${matchColor(mi)}">M${mi + 1}</span>${entry}
            <span class="mlabel">${FmtLogic.esc(M.label)}</span>
            <span class="mmode">${FmtLogic.esc(M.mode)}</span>
            <span class="mscope" data-only="${mi}" title="Analyse only this match">only</span>
        </label>`;
    }).join('');
    list.addEventListener('click', e => {
        const only = e.target.closest('[data-only]');
        if (!only || typeof Analyser === 'undefined') return;
        e.preventDefault();   // the row is a <label>: don't also toggle its box
        Analyser.setScopeFiles([MATCHES[+only.dataset.only].file]);
    });
    list.addEventListener('change', e => {
        if (!e.target.matches('input[data-mi]') || typeof Analyser === 'undefined') return;
        const files = [...list.querySelectorAll('input[data-mi]:checked')].map(c => MATCHES[+c.dataset.mi].file);
        // Every match ticked (or none left) is the whole map, not a set that
        // happens to contain all of it.
        if (!files.length || files.length === MATCHES.length) Analyser.setScope('map');
        else Analyser.setScopeFiles(files);
    });
    const all = document.getElementById('m-all');
    if (all) all.onclick = () => { if (typeof Analyser !== 'undefined') Analyser.setScope('map'); };
}

function syncMatchChecklist() {
    const list = document.getElementById('m-list');
    if (!list) return;
    const files = scopeState ? scopeState.files : null;
    const allMaps = scopeState && scopeState.kind === 'all';
    list.querySelectorAll('.m-row').forEach(row => {
        const M = MATCHES[+row.dataset.mi];
        const on = !files || files.indexOf(M.file) >= 0;
        row.classList.toggle('on', on);
        row.querySelector('input').checked = on;
        const only = row.querySelector('.mscope');
        if (only) only.classList.toggle('on', !!files && files.length === 1 && files[0] === M.file);
    });
    const title = document.getElementById('m-list-title');
    const where = MapsLogic.label(SCOPE_CTX.map) || 'this map';
    if (title) title.textContent = allMaps ? `Matches on ${where} (plus every other map)` : `Matches on ${where}`;
    const n = document.getElementById('tab-matches-n');
    // `files` is the in-scope list for every kind (all of this map's under
    // 'map' and 'all'), so the badge goes by the kind.
    if (n) n.textContent = allMaps ? 'all' : (files ? files.length : MATCHES.length);
}

/**
 * Show only the in-scope matches, with the rest behind the widen row. The
 * sections themselves are never rebuilt - see the note on MATCHES.
 */
function syncScopeRail() {
    const files = scopeState ? scopeState.files : null;
    let hidden = 0;
    MATCHES.forEach((M, mi) => {
        const sec = document.getElementById('msec-' + mi);
        if (!sec) return;
        const inScope = !files || files.indexOf(M.file) >= 0;
        sec.style.display = inScope ? '' : 'none';
        if (!inScope) hidden++;
        const only = sec.querySelector('.mscope');
        if (only) only.classList.toggle('on', !!files && files.length === 1 && files[0] === M.file);
    });
    const more = document.getElementById('match-more');
    if (more) {
        more.style.display = hidden ? '' : 'none';
        more.textContent = `+ ${hidden} more on ${MapsLogic.label(SCOPE_CTX.map) || 'this map'} - widen scope`;
    }
    if (railScopeEl) {
        const shown = MATCHES.length - hidden;
        railScopeEl.textContent = hidden
            ? `${shown} of ${MATCHES.length} matches in scope`
            : `all ${MATCHES.length} match${MATCHES.length === 1 ? '' : 'es'} on ${MapsLogic.label(SCOPE_CTX.map) || 'this map'}`;
    }
}

/**
 * Render the scope controls (the Matches tab): what this page is analysing,
 * and the switch. It drives BOTH halves of the page (the query and the rail),
 * which is why it is its own tab - the workflow's first step - rather than
 * part of Find.
 */
function renderScopeBar() {
    if (!scopeSegsEl || !scopeState) return;
    const ctx = scopeState.ctx, counts = scopeState.counts;
    const kinds = ScopeLogic.kindsFor(ctx, scopeState.kind);
    scopeSegsEl.innerHTML = kinds.map(k => {
        const on = k === scopeState.kind ? ' on' : '';
        const title = k === 'all'
            ? 'Search every match in the corpus - the overlay can still only draw '
              + (ctx.map || 'one map')
            : '';
        return `<button type="button" class="sb-seg${on}" data-kind="${k}" title="${FmtLogic.esc(title)}">`
             + FmtLogic.esc(ScopeLogic.label(k, ctx, counts)) + '</button>';
    }).join('');
    if (scopeMapEl) {
        // Which radar this page draws. On an all-maps scope it repoints the
        // canvas without narrowing the question; otherwise it IS the map scope.
        const maps = scopeState.maps || [];
        scopeMapEl.innerHTML = maps.map(m =>
            `<option value="${FmtLogic.esc(m.map)}">${FmtLogic.esc(MapsLogic.label(m.map))} (${m.n})</option>`).join('');
        scopeMapEl.value = ctx.map || '';
        scopeMapEl.style.display = maps.length > 1 ? '' : 'none';
        const row = document.getElementById('m-maprow');
        if (row) row.hidden = maps.length <= 1;
        scopeMapEl.title = scopeState.kind === 'all'
            ? 'Which map the overlay and heatmap draw - the query still covers every map'
            : 'Which map to analyse';
    }
    const what = ScopeLogic.describe(
        { scope: scopeState.scope }, ctx, MATCHES.map(M => ({ file: M.file, label: M.label })), counts);
    if (scopeWhatEl) {
        // Under an all-maps scope the results outrun the canvas. Say so here
        // rather than letting "+ overlay" refuse rows with no warning.
        scopeWhatEl.textContent = what + (scopeState.kind === 'all'
            ? ` · overlay and heatmap draw ${ctx.map || 'this map'} only` : '');
    }
    document.title = 'Multi Round Analyser · ' + what;
}

/**
 * The hero's rounds/kills/damage pills are running sums over every match that
 * has been LOADED (expanded), which is not the same as what is in scope. With
 * one match loaded that distinction doesn't exist; from the second onwards it
 * does, so it gets stated instead of leaving the numbers to be read as this
 * match's.
 */
function syncLoadedPill() {
    if (!heroLoadedEl) return;
    const loaded = MATCHES.filter(M => M.loaded);
    // Shown from the second match on... and always on an entry-less page,
    // where the hero's rounds/kills/damage otherwise read as the scope's
    // totals when they are really one match's - the one loaded to give the
    // canvas a radar.
    const say = loaded.length > 1 || !SCOPE_CTX.entry;
    heroLoadedEl.style.display = say && loaded.length ? '' : 'none';
    // Name the match when there is only one: the match whose totals these are
    // is not necessarily the match in focus (focusing does not load anything),
    // and "1 loaded match" left the reader to assume it was.
    heroLoadedEl.textContent = loaded.length === 1
        ? `TOTALS: ${loaded[0].label}`
        : `TOTALS OVER ${loaded.length} MATCHES`;
    heroLoadedEl.title = loaded.map(M => M.label).join(' · ');
}

/**
 * Move the page to another map, carrying the query with it.
 *
 * `location.assign`, not `history.replaceState` - the deliberate contrast with
 * how the analyser syncs a filter edit (editing a filter is not a navigation;
 * changing the map is, and Back must return to the map you were on). Returning
 * true tells the analyser the host took it, so it doesn't also re-query in
 * place against a radar that is about to be replaced.
 */
function goToMap(map, q, keepAll) {
    setStatus(`Loading ${map}…`);
    const url = new URL('/multi', location.origin);
    if (keepAll) url.searchParams.set('scope', 'all');
    url.searchParams.set('map', map);
    if (q) url.searchParams.set('q', q);
    location.assign(url.toString());
    return true;
}

/**
 * Make the left rail describe what the page is analysing *now*.
 *
 * The rail follows the scope, not the address the page was opened at. Widen a
 * single match to its map and the page becomes the general analyser, so the
 * global "Match Analyser" entry lights instead; narrow the general analyser to
 * one match and the MATCH group appears with that match's Stats and Replay one
 * click away. Deriving this from the scope on every change is what keeps the
 * rail from describing where you arrived rather than where you are.
 *
 * The MATCH group is shown for whichever single match is in focus - which may
 * be one the page was never opened at, so it comes from
 * `ScopeLogic.focusFile`, not from the immutable `ctx.entry`.
 */
function syncRailFocus(state) {
    const focus = state && state.focus;
    if (railCtxEl) {
        railCtxEl.style.display = focus ? '' : 'none';
        if (focus) {
            const f = encodeURIComponent(focus);
            const set = (id, href, active) => {
                const el = document.getElementById(id);
                if (!el) return;
                el.href = href;
                el.classList.toggle('active', !!active);
            };
            set('rail-ctx-stats', '/match?match=' + f);
            set('rail-ctx-viewer', '/viewer?match=' + f);
            set('rail-ctx-multi', '/multi?match=' + f, true);
        }
    }
    // Exactly one of the two analyser entries is lit: the contextual one when a
    // match is in focus, the global one otherwise.
    if (railAnalyserEl) railAnalyserEl.classList.toggle('active', !focus);
}

/**
 * Keep the address describing the current scope, so a reload - or a link you
 * send someone - lands in the mode you are in rather than the one you started
 * in. `?q=` (written by the analyser) carries the query; these params carry the
 * identity beside it. replaceState, not assign: this is the same page.
 */
function syncScopeUrl(state) {
    if (!state || !state.entryParams) return;
    const url = new URL(location.href);
    ['match', 'files', 'map', 'scope'].forEach(k => url.searchParams.delete(k));
    Object.keys(state.entryParams).forEach(k => url.searchParams.set(k, state.entryParams[k]));
    history.replaceState(null, '', url);
}

/** Called by the analyser whenever the effective scope changes. */
function onScopeChanged(state) {
    scopeState = state;
    renderScopeBar();
    renderFlow();
    syncScopeRail();
    syncMatchChecklist();
    syncRailFocus(state);
    syncScopeUrl(state);
}

async function toggleSection(mi, forceOpen) {
    const body = document.getElementById('mbody-' + mi);
    const chev = document.getElementById('mchev-' + mi);
    const open = body.style.display !== 'none';
    if (open && !forceOpen) {
        body.style.display = 'none';
        chev.textContent = '▸';
        return;
    }
    try { await loadMatch(mi); } catch { return; }
    body.style.display = '';
    chev.textContent = '▾';
    syncLoadedPill();
}

// Win-condition icon/label for a round's `reason` field - see
// Match2DLogic.roundReasonIcon/Label (static/match2d.logic.js) for the mapping
// rationale, shared with viewer.js and templates/match.html.
function roundReasonIcon(reason)  { return Match2DLogic.roundReasonIcon(reason, window.Assets); }
function roundReasonLabel(reason) { return Match2DLogic.roundReasonLabel(reason); }

function buildRoundGridFor(mi) {
    const grid = document.getElementById('rgrid-' + mi);
    if (!grid) return;
    grid.innerHTML = '';
    const WIN_COLOR = { ct: 'var(--ct)', t: 'var(--t)' };
    MATCHES[mi].rounds.forEach(r => {
        const btn = document.createElement('button');
        btn.className = 'rbtn';
        btn.dataset.mi = mi;
        btn.dataset.rn = r.round_num;
        const w = (r.winner || '').toLowerCase();
        const reasonIcon = roundReasonIcon(r.reason);
        const reasonTxt  = roundReasonLabel(r.reason);
        const sideLetter = w === 'ct' ? 'C' : w === 't' ? 'T' : '';
        btn.style.setProperty('--wc', WIN_COLOR[w] || 'transparent');
        btn.innerHTML = `<span class="rn">${r.round_num}</span>` +
            (sideLetter ? `<span class="rside ${w}">${sideLetter}</span>` : '') +
            (reasonIcon ? `<span class="rreason">${reasonIcon}</span>` : '');
        btn.title = `M${mi + 1} round ${r.round_num} - ${w ? w.toUpperCase() + ' win' : 'winner unknown'}${reasonTxt ? ' · ' + reasonTxt : ''}`;
        btn.onclick = () => toggleRound(mi, r.round_num);
        grid.appendChild(btn);
    });

    // Header score: Team 1 : Team 2, i.e. the match result - not CT-side wins
    // against T-side wins, which is not a score at all once the teams swap
    // sides at halftime.
    // Colours follow the fixed-identity convention (Team 1 = first-half CT).
    const score = document.getElementById('mscore-' + mi);
    if (score) {
        let t1 = 0, t2 = 0;
        MATCHES[mi].rounds.forEach(r => {
            const w = (r.winner || '').toLowerCase();
            if (w !== 'ct' && w !== 't') return;
            if (teamIdForSide(r.round_num, w, MATCHES[mi]) === 1) t1++; else t2++;
        });
        score.innerHTML = `<span class="ct">${t1}</span>:<span class="t">${t2}</span>`;
        score.title = `Team 1 ${t1} : ${t2} Team 2 - rounds won`;
    }

    buildRoundFiltersFor(mi);
}

// Render one match's T1/T2 CT/T-win filter checkboxes. Each adds or removes
// exactly the rounds matching its def (ROUND_FILTER_DEFS), and because the
// four buckets are disjoint, checking several is a union with no double-count.
//
// Laid out one line per team, headed by who that team WAS - "T1 CT-wins"
// asked the reader to know which roster the app calls Team 1.
function buildRoundFiltersFor(mi) {
    const box = document.getElementById('rfilters-' + mi);
    if (!box) return;
    box.innerHTML = '';
    const names = matchTeamNames(MATCHES[mi]);
    [1, 2].forEach(team => {
        const line = document.createElement('div');
        line.className = 'rfilter-team ' + (team === 1 ? 'ct' : 't');
        const who = names[team];
        const shown = who.slice(0, 3).join(', ') + (who.length > 3 ? ` +${who.length - 3}` : '');
        line.innerHTML = `<span class="rfilter-who" title="${FmtLogic.esc(who.join(', '))}">`
            + `Team ${team}${shown ? ' · ' + FmtLogic.esc(shown) : ''}</span>`;
        ROUND_FILTER_DEFS.filter(def => def.team === team).forEach(def => {
            const label = document.createElement('label');
            label.className = 'chk-inline';
            label.title = `Every round Team ${team} won on the ${def.side.toUpperCase()} side`;
            label.innerHTML = `<input type="checkbox" data-key="${def.key}"> ${def.label}`;
            label.querySelector('input').onchange = e => applyRoundFilter(mi, def, e.target.checked);
            line.appendChild(label);
        });
        box.appendChild(line);
    });
    syncRoundFilterCheckboxes(mi);
}

// Union (on) or remove (off) def's matching rounds in match mi - other
// matches, and this match's rounds matching OTHER defs, are untouched.
function applyRoundFilter(mi, def, on) {
    const matching = MATCHES[mi].rounds.filter(r => roundMatchesDef(r, def, MATCHES[mi]));
    if (on) {
        matching.forEach(r => {
            if (!selectedRounds.some(s => s.m === mi && s.rn === r.round_num))
                selectedRounds.push({ m: mi, rn: r.round_num });
        });
    } else {
        const rns = new Set(matching.map(r => r.round_num));
        selectedRounds = selectedRounds.filter(s => !(s.m === mi && rns.has(s.rn)));
    }
    syncSelectionUI();
    rebuild();
}

// Standard "select-all" tri-state: checked if every one of def's rounds is
// selected, indeterminate if some are, unchecked if none are.
function syncRoundFilterCheckboxes(mi) {
    const box = document.getElementById('rfilters-' + mi);
    if (!box || !MATCHES[mi].rounds.length) return;
    const selRns = new Set(selectedRounds.filter(s => s.m === mi).map(s => s.rn));
    ROUND_FILTER_DEFS.forEach(def => {
        const input = box.querySelector(`input[data-key="${def.key}"]`);
        if (!input) return;
        const matching = MATCHES[mi].rounds.filter(r => roundMatchesDef(r, def, MATCHES[mi]));
        const nSel = matching.filter(r => selRns.has(r.round_num)).length;
        input.checked = matching.length > 0 && nSel === matching.length;
        input.indeterminate = nSel > 0 && nSel < matching.length;
    });
}

// Wipe match mi's round selection (used by the collapsed-legend "×" summary chip).
function clearMatchRounds(mi) {
    selectedRounds = selectedRounds.filter(s => s.m !== mi);
    syncSelectionUI();
    rebuild();
}

// Player panel: one block per LOADED match, each split into fixed T1/T2
// (roster-identity) columns via matchTeamIdOf - same convention as the round
// filters above, so a player always shows under the team they actually played
// for in that match, not just their side in whichever kill first named them.
// Checkbox/name toggles visibility on the map; ◎ toggles spotlight (additive -
// several players can be spotlighted at once); 💣 toggles utility spotlight
// (also additive - several players' smokes/flashes/nades can show at once).
function buildPlayerGroups() {
    playerGroups.innerHTML = '';
    const loaded = MATCHES.filter(M => M.loaded);

    for (const M of loaded) {
        const ps = roster.filter(p => p.matches.has(M.idx));
        if (!ps.length) continue;
        const t1 = ps.filter(p => matchTeamIdOf(M, p.name) === 1);
        const t2 = ps.filter(p => matchTeamIdOf(M, p.name) === 2);
        const unk = ps.filter(p => matchTeamIdOf(M, p.name) === 0);

        const block = document.createElement('div');
        block.className = 'pmatch-block';
        block.innerHTML = `
            <div class="pmatch-head"><span class="mtag" style="--mc:${matchColor(M.idx)}">M${M.idx + 1}</span><span>${FmtLogic.esc(M.label)}</span></div>
            <div class="pgroup-pair">
                <div class="pgroup"><div class="pgroup-head ct"><span>Team 1</span></div><div class="pgroup-rows" data-team="1"></div></div>
                <div class="pgroup"><div class="pgroup-head t"><span>Team 2</span></div><div class="pgroup-rows" data-team="2"></div></div>
            </div>`;
        if (unk.length) {
            const extra = document.createElement('div');
            extra.className = 'pgroup';
            extra.innerHTML = `<div class="pgroup-head"><span>Unassigned</span></div><div class="pgroup-rows" data-team="0"></div>`;
            block.appendChild(extra);
        }

        [[t1, '1'], [t2, '2'], [unk, '0']].forEach(([players, teamAttr]) => {
            const rowsEl = block.querySelector(`.pgroup-rows[data-team="${teamAttr}"]`);
            if (!rowsEl) return;
            players.forEach(p => rowsEl.appendChild(buildPlayerRow(p)));
        });
        playerGroups.appendChild(block);
    }
    applyPlayerSearch();
}

function buildPlayerRow(p) {
    const row = document.createElement('div');
    row.className = `player-row ${p.side === 't' ? 't' : 'ct'}`;
    row.dataset.name = encodeURIComponent(p.name);
    row.innerHTML = `
        <input type="checkbox" title="Show on map">
        <span class="player-name" title="Show/hide on map">${FmtLogic.esc(p.name)}</span>
        <span class="util-btn" title="Utility spotlight - additive, toggle this player's smokes/flashes/HE/nades">💣</span>
        <span class="focus-btn" title="Spotlight - additive, highlight this player and dim everyone else">◎</span>`;
    const setSelected = on => {
        if (on) selectedPlayers.add(p.name);
        else { selectedPlayers.delete(p.name); focusedPlayers.delete(p.name); }
        syncSelectionUI();
        rebuild();
    };
    row.querySelector('input').onchange = e => setSelected(e.target.checked);
    row.querySelector('.player-name').onclick = () => setSelected(!selectedPlayers.has(p.name));
    row.querySelector('.focus-btn').onclick = () => {
        const wasHidden = !selectedPlayers.has(p.name);
        selectedPlayers.add(p.name);   // spotlighting an off player turns it on
        if (focusedPlayers.has(p.name)) focusedPlayers.delete(p.name);
        else focusedPlayers.add(p.name);
        syncSelectionUI();
        if (wasHidden) rebuild(); else render();
    };
    row.querySelector('.util-btn').onclick = () => {
        if (utilityOwners.has(p.name)) utilityOwners.delete(p.name);
        else utilityOwners.add(p.name);
        syncSelectionUI();
        render();
    };
    return row;
}

function applyPlayerSearch() {
    const q = (playerSearch.value || '').trim().toLowerCase();
    document.querySelectorAll('.player-row').forEach(row => {
        const name = decodeURIComponent(row.dataset.name).toLowerCase();
        row.style.display = !q || name.includes(q) ? '' : 'none';
    });
}

// Enter in the search box adds every player currently passing the substring
// filter to the selection (additive - repeat with a different query to build
// up a multi-player selection) without touching spotlight/utility state.
function addMatchingPlayers() {
    const q = (playerSearch.value || '').trim().toLowerCase();
    if (!q) return;
    let added = 0;
    roster.forEach(p => {
        if (p.name.toLowerCase().includes(q) && !selectedPlayers.has(p.name)) {
            selectedPlayers.add(p.name);
            added++;
        }
    });
    if (!added) return;
    playerSearch.value = '';
    applyPlayerSearch();
    syncSelectionUI();
    rebuild();
}

const LEGEND_CHIP_CAP = 16;   // above this, one summary chip per match instead

/**
 * Markers on the playback timeline: one per search moment that put a round on
 * the map, in that round's colour, at its time into the round - so "where in
 * this round is the thing I searched for" is on the bar, and a click jumps
 * there. Rebuilt with the legend, which already runs on every selection,
 * freeze-time and colour change - the three things that move a marker.
 */
function buildMomentMarks() {
    if (!timelineMarksEl) return;
    // A round taken off the map forgets its moments, or re-adding it by hand
    // later would bring back markers for a search that no longer applies.
    const live = new Set(selectedRounds.map(keyOf));
    for (const k of [...roundMoments.keys()]) if (!live.has(k)) roundMoments.delete(k);
    for (const k of [...roundNames.keys()]) if (!live.has(k)) roundNames.delete(k);

    const moments = [];
    const roundInfo = new Map();          // keyOf(sel) -> {sel, i}, for the legend
    selectedRounds.forEach((sel, i) => {
        const k = keyOf(sel), tr = tracks[k];
        if (!tr) return;
        roundInfo.set(k, { sel, i });
        const M = MATCHES[sel.m];
        for (const mo of roundMoments.get(k) || []) {
            const kind = AnalyserFlowLogic.kindToken(mo.kind);
            moments.push({ key: k, tick: mo.tick, t0: tr.t0, len: tr.len, kind,
                           groups: { kind, round: k, match: String(sel.m) },
                           title: `R${sel.rn}${M ? ' · ' + M.label : ''} · ${mo.label}` });
        }
    });
    const marks = AnalyserFlowLogic.timelineMarks(moments, maxLen);

    // Label, colour and order of one legend group. Round and match colours
    // are the ones the map draws that selection in (roundColor/matchColor -
    // what Display → Color "By Round"/"By Match" uses), so the two agree.
    const meta = (by, key) => {
        if (by === 'kind') return { label: MomentRowLogic.typeLabel({ type: key }) || key,
                                    color: `var(--kind-${key}, var(--dim))` };
        if (by === 'round') {
            const ri = roundInfo.get(key);
            if (!ri) return { label: key, color: 'var(--dim)' };
            const M = MATCHES[ri.sel.m];
            return { label: `R${ri.sel.rn}${M ? ' · ' + M.label : ''}`, color: roundColor(ri.i), order: ri.i };
        }
        const mi = Number(key), M = MATCHES[mi];
        return { label: M ? M.label : key, color: matchColor(mi), order: mi };
    };
    const by = markColourBy;
    const colourOf = new Map();
    const colour = key => {
        if (!colourOf.has(key)) colourOf.set(key, meta(by, key).color);
        return colourOf.get(key);
    };
    timelineMarksEl.innerHTML = marks
        .filter(m => !hiddenMarkGroups.has(m.groups[by]))
        .map(m =>
            `<button type="button" class="tl-mark" data-rel="${m.rel}"`
            + ` style="--p:${m.frac};--c:${colour(m.groups[by])}"`
            + ` title="${FmtLogic.esc(m.title + ' · ' + formatClock(m.rel / TICKRATE))}"></button>`).join('');
    renderMarkLegend(marks, meta);
}

/** Round chips past this many collapse into "+N more": a legend of 80 rounds
 *  is a wall, and past a dozen the colours stop being tellable apart anyway. */
const MARK_LEGEND_ROUND_CAP = 12;

/**
 * The timeline legend: the "Colour by" switch, then one toggle per group in
 * that dimension (TimelineLogic.legendGroups). Every group is listed,
 * including hidden ones, or a hidden group could never be turned back on.
 */
function renderMarkLegend(marks, meta) {
    if (!timelineLegendEl) return;
    if (!marks.length) { timelineLegendEl.innerHTML = ''; return; }
    const by = markColourBy;
    const groups = TimelineLogic.legendGroups(marks, by, meta);
    const shown = by === 'round' ? groups.slice(0, MARK_LEGEND_ROUND_CAP) : groups;
    const names = { kind: 'Type', round: 'Round', match: 'Match' };
    timelineLegendEl.innerHTML =
        '<span class="tl-by" role="group" aria-label="Colour markers by">Colour by'
        + MARK_COLOUR_MODES.map(m =>
            `<button type="button" class="tl-by-btn${m === by ? ' on' : ''}" data-by="${m}"`
            + ` aria-pressed="${m === by}">${names[m]}</button>`).join('')
        + '</span>'
        + shown.map(g => {
            const off = hiddenMarkGroups.has(g.key);
            return `<button type="button" class="tl-leg${off ? ' off' : ''}" data-key="${FmtLogic.esc(g.key)}"`
                + ` aria-pressed="${!off}" title="${off ? 'Show' : 'Hide'} these markers">`
                + `<span class="tl-leg-dot" style="--c:${g.color}"></span>`
                + `${FmtLogic.esc(g.label)} <b>${FmtLogic.num(g.n)}</b></button>`;
        }).join('')
        + (groups.length > shown.length
            ? `<span class="tl-leg-more">+${groups.length - shown.length} more</span>` : '');
}

/** Time gridlines on the band - the analyser's counterpart of the replayer's
 *  round blocks, since its rounds are overlaid rather than played in
 *  sequence. Rebuilt with the legend, i.e. whenever maxLen can change. */
function buildTimelineGrid() {
    const el = document.getElementById('timeline-grid');
    if (!el) return;
    el.innerHTML = maxLen > 0
        ? TimelineLogic.gridSeconds(maxLen / TICKRATE).map(sec =>
            `<div class="tl-grid" style="--p:${(sec * TICKRATE / maxLen).toFixed(5)}">`
            + `<span>${formatClock(sec)}</span></div>`).join('')
        : '';
    syncPlayed();
}

/** The lifted part of the band: 0 → playhead in playback, the chosen window
 *  in Density view. Positioned on the thumb's inset scale, like everything
 *  else on the bar. Called every rendered frame, so it only writes styles. */
function syncPlayed() {
    const el = document.getElementById('timeline-played');
    if (!el) return;
    if (!(maxLen > 0)) { el.style.width = '0'; return; }
    let a = 0, b = relTick;
    if (viewMode === 'density') { a = Math.min(winA, winB); b = Math.max(winA, winB); }
    el.style.left  = `calc(2px + (100% - 4px) * ${a / maxLen})`;
    el.style.width = `calc((100% - 4px) * ${Math.max(0, b - a) / maxLen})`;
}

function buildLegend() {
    buildTimelineGrid();
    buildMomentMarks();
    legendEl.innerHTML = '';
    if (selectedRounds.length < 1) return;
    const multiMatch = new Set(selectedRounds.map(s => s.m)).size > 1 || MATCHES.length > 1;

    // With many rounds selected, per-round chips become a wall - collapse to
    // one summary chip per match (× clears that match's rounds).
    if (selectedRounds.length > LEGEND_CHIP_CAP) {
        const byMatch = new Map();
        for (const sel of selectedRounds) byMatch.set(sel.m, (byMatch.get(sel.m) || 0) + 1);
        for (const [mi, n] of [...byMatch].sort((a, b) => a[0] - b[0])) {
            const item = document.createElement('div');
            item.className = 'leg-item';
            item.innerHTML = `<span class="leg-dot" style="background:${matchColor(mi)}"></span>
                M${mi + 1} <span class="leg-sub">${n} rounds</span>
                <span class="leg-x" title="Remove this match's rounds">×</span>`;
            item.querySelector('.leg-x').onclick = () => clearMatchRounds(mi);
            legendEl.appendChild(item);
        }
        return;
    }
    selectedRounds.forEach((sel, k) => {
        const M = MATCHES[sel.m];
        const r = M.roundByNum.get(sel.rn);
        const item = document.createElement('div');
        item.className = 'leg-item';
        const len = tracks[keyOf(sel)] ? (tracks[keyOf(sel)].len / TICKRATE).toFixed(0) : '?';
        const lab = multiMatch ? `M${sel.m + 1}·R${sel.rn}` : `R${sel.rn}`;
        item.innerHTML = `<span class="leg-dot" style="background:${selColor(sel, k)}"></span>
            ${lab} <span class="leg-sub">${(r && r.winner ? FmtLogic.esc(String(r.winner).toUpperCase()) : '')} · ${len}s</span>
            <span class="leg-x" title="Remove this round">×</span>`;
        item.querySelector('.leg-x').onclick = () => toggleRound(sel.m, sel.rn);
        legendEl.appendChild(item);
    });
}

function toggleRound(mi, rn) {
    const i = selectedRounds.findIndex(s => s.m === mi && s.rn === rn);
    if (i >= 0) selectedRounds.splice(i, 1);
    else selectedRounds.push({ m: mi, rn });
    syncSelectionUI();
    rebuild();
}

function syncSelectionUI() {
    document.querySelectorAll('.rbtn').forEach(b => {
        const mi = Number(b.dataset.mi), rn = Number(b.dataset.rn);
        const i = selectedRounds.findIndex(s => s.m === mi && s.rn === rn);
        b.classList.toggle('sel', i >= 0);
        b.style.setProperty('--rc', i >= 0 ? selColor(selectedRounds[i], i) : 'transparent');
    });
    MATCHES.forEach((M, mi) => {
        const el = document.getElementById('mcount-' + mi);
        if (el) {
            const n = selectedRounds.filter(s => s.m === mi).length;
            el.textContent = n ? `${n} sel` : '';
        }
        syncRoundFilterCheckboxes(mi);
    });
    document.querySelectorAll('.player-row').forEach(row => {
        const name = decodeURIComponent(row.dataset.name);
        row.classList.toggle('sel', selectedPlayers.has(name));
        row.classList.toggle('focused', focusedPlayers.has(name));
        row.classList.toggle('util-only', utilityOwners.has(name));
        const box = row.querySelector('input');
        if (box) box.checked = selectedPlayers.has(name);
    });
    const pc = document.getElementById('player-count');
    if (pc) pc.textContent = roster.length ? `- ${selectedPlayers.size}/${roster.length} shown` : '';
    const cf = document.getElementById('btnClearFocus');
    if (cf) cf.style.display = focusedPlayers.size ? '' : 'none';
    if (tabRoundsNEl) tabRoundsNEl.textContent = selectedRounds.length ? String(selectedRounds.length) : '';
    renderFlow();
}

function syncSliders() {
    if (viewMode === 'density') {
        timelineA.style.display = '';
        timelineA.value = winA;
        timeline.value  = winB;
    } else {
        timelineA.style.display = 'none';
        timeline.value = relTick;
    }
    syncPlayed();
}

// ═══════════════════════════════════════════════════════════════════════════
// Controls
// ═══════════════════════════════════════════════════════════════════════════
/**
 * Switch the sidebar to one tab - same pattern as the stats page's
 * .tab-bar/.tab-btn: only one .tab-panel shows at a time. `reveal` also
 * scrolls the sidebar into view, for a click that came from elsewhere on the
 * page (the flow strip, the empty-map card); a tab-bar click never scrolls.
 */
function showSideTab(name, reveal) {
    const panel = document.getElementById('side-tab-' + name);
    if (!panel) return;
    document.querySelectorAll('.tab-btn[data-side-tab]').forEach(b =>
        b.classList.toggle('active', b.dataset.sideTab === name));
    document.querySelectorAll('.tab-panel').forEach(p => p.classList.toggle('active', p === panel));
    if (reveal) {
        const side = document.getElementById('side');
        if (side) side.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
    }
}

// ═══════════════════════════════════════════════════════════════════════════
// Flow strip + empty-map card (static/analyserflow.logic.js)
// ═══════════════════════════════════════════════════════════════════════════
// The page's steps: 1 Matches (the Matches tab) → 2 Find → 3 Results → 4
// Insight (breakdown · heatmap · rounds replayed on the map). A query never
// draws anything by itself; the strip and the empty-map card say so, and offer
// the step that connects them.
function onQueryResults(res) {
    lastResults = res;
    renderFlow();
}

function renderFlow() {
    if (typeof AnalyserFlowLogic === 'undefined') return;
    const spec = (typeof Analyser !== 'undefined') ? Analyser.getSpec() : null;
    const input = {
        describe: spec ? QueryLogic.describe(spec, Analyser.getFields()) : '',
        conditionCount: spec ? QueryLogic.conditionCount(spec) : 0,
        results: lastResults,
        overlayRounds: selectedRounds.length,
        heatOn: !!(lastResults && lastResults.heatOn),
        groupByLabel: (lastResults && lastResults.groupByLabel) || '',
        // The radar the canvas draws - the overlay skips every other map.
        map: mapName || (SCOPE_CTX.map ? MapsLogic.canonical(SCOPE_CTX.map) : ''),
        mapLabel: MapsLogic.label(mapName || SCOPE_CTX.map) || '',
    };
    const steps = AnalyserFlowLogic.steps(input);
    for (const key of ['find', 'results', 'map']) {
        const btn = document.querySelector(`.flow-step[data-flow="${key}"]`);
        const val = document.getElementById('flow-' + key);
        if (!btn || !val) continue;
        const st = steps[key];
        val.textContent = st.text;
        // The Find value ellipses on a narrow strip; the tooltip carries it whole.
        btn.title = key === 'find' ? `${st.text}\n\n${st.title}` : st.title;
        ['done', 'next', 'warn', 'idle'].forEach(c => btn.classList.toggle(c, c === st.state));
    }
    const mapBtn = document.querySelector('.flow-step[data-flow="map"]');
    if (mapBtn && steps.map.state === 'next' && lastMapState !== 'next') {
        // Restart the animation: removing and re-adding the class in one
        // frame would be coalesced, so force a reflow between them.
        mapBtn.classList.remove('pulse');
        void mapBtn.offsetWidth;
        mapBtn.classList.add('pulse');
    }
    lastMapState = steps.map.state;
    // Step 1 is the scope, said the way the Matches tab's buttons say it.
    const mv = document.getElementById('flow-matches');
    if (mv && scopeState) {
        mv.textContent = ScopeLogic.label(scopeState.kind, scopeState.ctx, scopeState.counts);
        mv.parentElement.title = 'Which matches the search and the map draw from - change it in the Matches tab.';
    }

    const card = AnalyserFlowLogic.emptyCard(input);
    const text = document.getElementById('map-empty-text');
    const ov = document.getElementById('me-overlay');
    const heat = document.getElementById('me-heat');
    if (text) text.textContent = card.text;
    if (ov) {
        ov.style.display = card.overlayRounds ? '' : 'none';
        ov.textContent = `▶ Put ${card.overlayRounds} round${card.overlayRounds === 1 ? '' : 's'} on the map`;
    }
    if (heat) heat.style.display = card.canHeat ? '' : 'none';
}

function wireFlow() {
    document.querySelectorAll('.flow-step[data-flow]').forEach(btn => btn.addEventListener('click', () => {
        const step = btn.dataset.flow;
        if (step === 'matches') showSideTab('matches', true);
        else if (step === 'find') showSideTab('find', true);
        else if (step === 'map') {
            // Insight lives in the panel at the head of the results.
            const ins = document.getElementById('q-insight');
            if (ins) ins.scrollIntoView({ block: 'center', behavior: 'smooth' });
        } else if (step === 'results') {
            const r = document.getElementById('results-wrap');
            if (r) r.scrollIntoView({ block: 'start', behavior: 'smooth' });
        }
    }));
    const ov = document.getElementById('me-overlay');
    if (ov) ov.addEventListener('click', () => { if (typeof Analyser !== 'undefined') Analyser.overlayAll(); });
    const heat = document.getElementById('me-heat');
    if (heat) heat.addEventListener('click', () => { if (typeof Analyser !== 'undefined') Analyser.setHeat(true); });
    const byHand = document.getElementById('me-rounds');
    if (byHand) byHand.addEventListener('click', () => showSideTab('rounds', true));
    renderFlow();
}

function wireControls() {
    document.querySelectorAll('.tab-btn[data-side-tab]').forEach(btn => {
        btn.addEventListener('click', () => showSideTab(btn.dataset.sideTab));
    });
    wireFlow();

    // Shared pan/zoom (wheel = zoom-at-cursor, drag = pan, dbl-click = reset).
    // Redraw on interaction while paused; the play loop already redraws each frame.
    Viewport.bindPanZoom(canvas, view, () => { if (!isPlaying) render(); });

    document.getElementById('btnPlay').onclick  = play;
    document.getElementById('btnPause').onclick = pause;
    document.getElementById('btnStop').onclick  = () => { pause(); relTick = 0; render(); };

    timeline.oninput = e => {
        const v = Number(e.target.value);
        if (viewMode === 'density') winB = v;
        else relTick = v;
        render();
    };
    timelineA.oninput = e => { winA = Number(e.target.value); render(); };

    // A moment marker jumps the playhead to it (in Density view: pulls the
    // window's end there, the handle that plays the part of the playhead).
    if (timelineMarksEl) timelineMarksEl.addEventListener('click', e => {
        const mk = e.target.closest('.tl-mark');
        if (!mk) return;
        const rel = Math.max(0, Math.min(maxLen, Number(mk.dataset.rel)));
        if (viewMode === 'density') winB = rel;
        else { pause(); relTick = rel; }
        syncSliders();
        render();
    });

    // The legend under the timeline: "Colour by" switches what a marker's
    // colour means; a group entry hides or shows its markers.
    if (timelineLegendEl) timelineLegendEl.addEventListener('click', e => {
        const mode = e.target.closest('[data-by]');
        if (mode) {
            if (mode.dataset.by === markColourBy) return;
            markColourBy = mode.dataset.by;
            hiddenMarkGroups.clear();
            try { localStorage.setItem(MARK_COLOUR_KEY, markColourBy); }
            catch (err) { /* storage blocked - the switch still works this session */ }
            buildMomentMarks();
            return;
        }
        const g = e.target.closest('.tl-leg[data-key]');
        if (!g) return;
        const key = g.dataset.key;
        if (hiddenMarkGroups.has(key)) hiddenMarkGroups.delete(key); else hiddenMarkGroups.add(key);
        buildMomentMarks();
    });

    document.querySelectorAll('.speed-btn').forEach(b => b.onclick = function () {
        speedMult = parseFloat(this.dataset.speed);
        document.querySelectorAll('.speed-btn').forEach(x => x.classList.remove('active'));
        this.classList.add('active');
    });

    document.querySelectorAll('[data-view]').forEach(b => b.onclick = function () {
        viewMode = this.dataset.view;
        document.querySelectorAll('[data-view]').forEach(x => x.classList.toggle('active', x === this));
        if (viewMode === 'density') {
            pause();
            if (winB <= 0 || winB > maxLen) winB = maxLen;
        }
        syncViewOnly();
        syncSliders();
        render();
    });

    document.querySelectorAll('[data-util]').forEach(b => b.onclick = function () {
        const key = this.dataset.util;
        showUtil[key] = !showUtil[key];
        this.classList.toggle('active', showUtil[key]);
        this.classList.toggle('off', !showUtil[key]);
        // Switching trails ON may need the grenade trajectories the slim match
        // document leaves out - that's a fetch, so go through rebuild() rather
        // than render(). Every other toggle is pure display.
        if (key === 'nade' && showUtil.nade && selectedRounds.some(s => needsGrenades(MATCHES[s.m]))) {
            rebuild();
            return;
        }
        render();
    });

    document.querySelectorAll('[data-color]').forEach(b => b.onclick = function () {
        colorMode = this.dataset.color;
        document.querySelectorAll('[data-color]').forEach(x => x.classList.remove('active'));
        this.classList.add('active');
        syncSelectionUI();
        buildFeedKills();   // the feed's round tags take the round colour
        buildLegend();
        render();
    });

    document.querySelectorAll('[data-names]').forEach(b => b.onclick = function () {
        nameMode = this.dataset.names;
        document.querySelectorAll('[data-names]').forEach(x => x.classList.remove('active'));
        this.classList.add('active');
        render();
    });

    // HUD size. The slider carries whole percents; hudScale is the multiplier.
    // Seeded from the stored value BEFORE the listener is attached, or a
    // remembered 140% would render at 140% behind a control reading 100.
    const hudScaleEl  = document.getElementById('hud-scale');
    const hudScaleLbl = document.getElementById('hud-scale-val');
    const syncHudLbl  = () => {
        if (hudScaleLbl) hudScaleLbl.textContent = Math.round(hudScale * 100) + '%';
    };
    if (hudScaleEl) hudScaleEl.value = Math.round(hudScale * 100);
    syncHudLbl();
    if (hudScaleEl) hudScaleEl.oninput = e => {
        hudScale = (+e.target.value) / 100;
        syncHudLbl();
        try { localStorage.setItem(HUD_SCALE_KEY, String(hudScale)); } catch (err) { /* storage blocked - the session still works */ }
        render();
    };

    syncViewOnly();

    document.getElementById('chkTrails').onchange = e => {
        showTrails = e.target.checked;
        render();
    };

    const chkZoneLabels = document.getElementById('chkZoneLabels');
    const chkZoneOutlines = document.getElementById('chkZoneOutlines');
    if (chkZoneLabels) chkZoneLabels.onchange = e => { zoneLabels = e.target.checked; saveZonePrefs(); render(); };
    if (chkZoneOutlines) chkZoneOutlines.onchange = e => { zoneOutlines = e.target.checked; saveZonePrefs(); render(); };
    syncZoneControls();


    document.getElementById('chkFreeze').onchange = e => {
        includeFreeze = e.target.checked;
        relTick = 0;
        rebuild();
    };

    document.getElementById('chkFootsteps').onchange = e => {
        showFootsteps = e.target.checked;
        render();
    };

    playerSearch.oninput = applyPlayerSearch;
    playerSearch.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); addMatchingPlayers(); } });

    // Space = play/pause, ←/→ = step one tick (Shift = 1 second). Left alone
    // whenever a control that uses those keys itself has focus: a text box, a
    // dropdown (the unit/sort/break-down selects), or any slider other than
    // the timeline's own two - otherwise the HUD size slider's arrows would
    // move the playhead. A focused BUTTON is still ours: after clicking Play,
    // Space should pause, not press Play again.
    document.addEventListener('keydown', e => {
        const t = e.target, tag = t && t.tagName;
        if (tag === 'SELECT' || tag === 'TEXTAREA' || (t && t.isContentEditable)) return;
        if (tag === 'INPUT' && !(t === timeline || t === timelineA)) return;
        if (e.code === 'Space') {
            e.preventDefault();
            isPlaying ? pause() : play();
        } else if ((e.key === 'ArrowLeft' || e.key === 'ArrowRight') && viewMode === 'play') {
            e.preventDefault();
            const step = (e.shiftKey ? TICKRATE : 1) * (e.key === 'ArrowLeft' ? -1 : 1);
            relTick = Math.max(0, Math.min(maxLen, relTick + step));
            render();
        }
    });

    document.getElementById('btnAllPlayers').onclick = () => {
        selectedPlayers = new Set(roster.map(p => p.name));
        syncSelectionUI(); rebuild();
    };
    document.getElementById('btnNoPlayers').onclick = () => {
        selectedPlayers.clear(); focusedPlayers.clear();
        syncSelectionUI(); rebuild();
    };
    // Every ◎ spotlight off, with everyone left
    // on the map. "None" was the only reset, and it also hid every player.
    const clearFocusBtn = document.getElementById('btnClearFocus');
    if (clearFocusBtn) clearFocusBtn.onclick = () => {
        focusedPlayers.clear();
        syncSelectionUI(); render();
    };
    document.getElementById('btnClearRounds').onclick = clearOverlayRounds;

    const layerRow = document.getElementById('layer-row');
    if (layerRow) layerRow.addEventListener('click', (e) => {
        const btn = e.target.closest('[data-layer]');
        if (!btn) return;
        layerMode = btn.dataset.layer;
        shownLayer = MapLayersLogic.resolve(mapName, layerMode, playersOnScreen(), shownLayer);
        updateLayerButtons();
        render();
    });
    updateLayerButtons();
}

/** Grey out the Display options Density view cannot draw (trails, names,
 *  sound rings and the kill feed all need a playhead) instead of leaving them
 *  looking live and doing nothing. */
function syncViewOnly() {
    const na = viewMode === 'density';
    document.querySelectorAll('.pb-only').forEach(el => {
        el.classList.toggle('na', na);
        el.setAttribute('aria-disabled', na ? 'true' : 'false');
        el.querySelectorAll('input, button').forEach(c => { c.disabled = na; });
    });
}

// Take every round back off the map. Wired to the Rounds tab's "Clear all"
// and to the results header's "Clear overlay" (Analyser's onClearRounds hook),
// which is the counterpart to "+ Overlay all" - that button could fill the map
// from the results band but there was no way to empty it again without
// switching tabs.
function clearOverlayRounds() {
    selectedRounds = []; syncSelectionUI(); rebuild();
}

function play() {
    if (isPlaying || !selectedRounds.length || viewMode === 'density') return;
    if (relTick >= maxLen) relTick = 0;
    isPlaying = true;
    document.getElementById('btnPlay').classList.add('active');
    lastFrameTime = performance.now();
    requestAnimationFrame(animate);
}
function pause() {
    isPlaying = false;
    document.getElementById('btnPlay').classList.remove('active');
}
// Real time at 1x. The clock advances by exactly the ticks it consumed
// (`lastFrameTime += due * interval`), keeping the remainder: resetting it to
// `ts` threw away up to a tick per frame, so 1x ran ~6% slow at 60 Hz and ~25%
// slow at 144 Hz - the same defect the clip preview had (instantreplay.js).
// After a real stall (a backgrounded tab stops rAF) the clock resyncs instead
// of replaying the lost time in one jump.
const MAX_CATCHUP_SECONDS = 0.25;
function animate(ts) {
    if (!isPlaying) return;
    const interval = 1000 / (TICKRATE * speedMult);
    const due = Math.floor((ts - lastFrameTime) / interval);
    if (due > 0) {
        const cap = Math.max(1, Math.round(MAX_CATCHUP_SECONDS * TICKRATE * speedMult));
        if (due > cap) { relTick += cap; lastFrameTime = ts; }
        else { relTick += due; lastFrameTime += due * interval; }
        if (relTick >= maxLen) { relTick = maxLen; render(); pause(); return; }
        render();
    }
    requestAnimationFrame(animate);
}

// ═══════════════════════════════════════════════════════════════════════════
// Query results → overlay
// ═══════════════════════════════════════════════════════════════════════════

/**
 * Take moments matched by the query panel (static/analyser.js) and put their
 * rounds on the map.
 *
 * The overlay's selection unit is still a whole round, so a moment is added as
 * the round it happened in - the next pass makes a time *segment* the unit so
 * tracks can be aligned on the moment itself rather than on the round start.
 *
 * Two constraints the query side deliberately doesn't enforce, because they're
 * properties of the canvas rather than of the question:
 *   - the overlay draws one map, so rows from other maps are reported and
 *     skipped rather than silently drawn against the wrong radar;
 *   - a match the page wasn't opened with isn't loaded, and loading it is a
 *     fetch, so this is async.
 *
 * @param {Array<{match: string, round: number, players?: string[]}>} picks
 *        matched moment rows
 * @returns {Promise<void>} reports skipped rows through setStatus()
 */
async function addQueryRounds(picks) {
    if (!picks || !picks.length) return;
    const wanted = [], skipped = { map: 0, unknown: 0 };
    for (const p of picks) {
        const mi = MATCHES.findIndex(M => M.file === p.match);
        if (mi < 0) { skipped.unknown++; continue; }
        wanted.push({ mi, rn: p.round, map: p.map, moments: p.moments || [],
                      players: p.players || (p.player ? [p.player] : []),
                      named: p.named || [] });
    }
    if (!wanted.length) {
        setStatus(`Those moments are on another map - ${skipped.unknown} skipped. `
            + `The overlay draws ${SCOPE_CTX.map || 'one map'} only.`);
        return;
    }

    showLoading('Loading matched rounds…');
    // Expanding the section is what loads the match; forceOpen keeps the
    // round grid in sync with what's about to appear on the map.
    for (const mi of [...new Set(wanted.map(w => w.mi))]) {
        await toggleSection(mi, true);
    }

    let added = 0;
    for (const w of wanted) {
        const M = MATCHES[w.mi];
        if (!M.loaded) continue;
        // mapName latches to the first loaded match; anything else would be
        // drawn against the wrong radar. Compare canonical names, or two
        // spellings of one map read as two different maps.
        if (mapName && M.master && M.master.mapName &&
            MapsLogic.canonical(M.master.mapName) !== mapName) {
            skipped.map++;
            continue;
        }
        if (!M.roundByNum.has(w.rn)) continue;
        // Recorded even when the round is already on the map: overlaying a
        // second result from the same round adds its marker to that round.
        const k = keyOf({ m: w.mi, rn: w.rn });
        if (w.moments.length) roundMoments.set(k, (roundMoments.get(k) || []).concat(w.moments));
        // The players the round's moments name must be drawn at all, and
        // keep their names under Auto while their moment plays (roundNames) -
        // nothing else marks them; emphasis is the user's own ◎.
        w.players.forEach(n => selectedPlayers.add(n));
        if (w.named.length) roundNames.set(k, (roundNames.get(k) || []).concat(w.named));
        if (selectedRounds.some(s => s.m === w.mi && s.rn === w.rn)) continue;
        selectedRounds.push({ m: w.mi, rn: w.rn });
        added++;
    }

    hideLoading();
    syncSelectionUI();
    await rebuild();
    if (skipped.map || skipped.unknown) {
        setStatus(`${added} round${added === 1 ? '' : 's'} added · `
            + [skipped.map ? `${skipped.map} on another map` : '',
               skipped.unknown ? `${skipped.unknown} in unopened matches` : '']
              .filter(Boolean).join(', ') + ' skipped');
    }
}

// ═══════════════════════════════════════════════════════════════════════════
// Init
// ═══════════════════════════════════════════════════════════════════════════
if (typeof Analyser !== 'undefined') {
    Analyser.init({ onAddRounds: addQueryRounds, onClearRounds: clearOverlayRounds,
                    onHeat: setQueryHeat, onResults: onQueryResults,
                    onScope: onScopeChanged, onMapChange: goToMap });
    if (scopeSegsEl) {
        scopeSegsEl.addEventListener('click', e => {
            const seg = e.target.closest('.sb-seg');
            if (seg) Analyser.setScope(seg.dataset.kind);
        });
    }
    if (scopeMapEl) {
        scopeMapEl.addEventListener('change', () => {
            // Under an all-maps scope the picker only repoints the radar; under
            // any narrower scope it means "analyse that map".
            Analyser.requestMap(scopeMapEl.value,
                                scopeState && scopeState.kind === 'all');
        });
    }
}

// The sidebar tabs, the transport and the canvas gestures touch only static
// DOM, so they are wired even with nothing loaded - a page with no matches used
// to have no working tabs at all.
wireControls();

if (!MATCHES.length) {
    showLoading(SCOPE_CTX.map ? 'No processed matches for this map'
                              : 'No processed matches yet');
} else {
    buildMatchSections();
    const initIdx = Math.max(0, MATCHES.findIndex(M => M.file === SCOPE_CTX.entry));
    toggleSection(initIdx, true).then(() => {
        const M = MATCHES[initIdx];
        // A match still loads, because that is what latches the radar - but on
        // the general entry nobody asked for a particular round, and putting
        // one on the map would make an arbitrary match's tracks the page's
        // opening statement. The query's own result heatmap fills that space
        // instead.
        if (!SCOPE_CTX.entry) return;
        if (M.loaded && M.rounds.length) {
            selectedRounds = [{ m: initIdx, rn: M.rounds[0].round_num }];
            selectedPlayers = new Set(roster.map(p => p.name));
            syncSelectionUI();
            rebuild();
        }
    });
}
