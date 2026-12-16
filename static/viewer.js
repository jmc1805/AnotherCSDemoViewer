/**
 * viewer.js - the 2D replayer (`/viewer`, templates/index.html).
 *
 * Plays one match back on a top-down radar: player positions and facing,
 * sprays, utility at true in-game radii, grenade trails, ground items, bomb
 * state, an in-canvas kill feed, per-player sidebars, and a round timeline.
 *
 * Shape of the file (the `// ─── X ───` banners below match this order):
 *   DOM + constants + state   module-level `let`s; there is no framework and
 *                             no store - render() reads these directly
 *   data load                 one fetch for the match JSON, then ChunkSource
 *                             for tick data
 *   render                    the frame loop (see the convention below)
 *   draw helpers              bomb, ground items, trails, utility, HE,
 *                             players, flash overlay
 *   sidebar                   DOM rows, updated in place (see below)
 *   playback / interaction    timeline, pan-zoom, follow-lock, controls
 *
 * Ticks come from static/chunks.js (`ChunkSource.create`), which decodes v2
 * binary chunks in the shared decoder Web Worker and hands back the same
 * tick-dict shape the earlier JSON format used - so nothing here knows about
 * the binary format. A `data.ticks` branch remains for older matches that
 * still carry flat ticks in their match JSON; current parses never do.
 *
 * Three conventions that are easy to break:
 *
 *   1. Render order. worldToCanvas() returns *base* (un-zoomed 1024²) coords.
 *      render() applies the viewport transform, draws the background and every
 *      world entity under it, then calls Viewport.clear(ctx) before drawing
 *      screen-space HUD (kill feed, scoreboard). Adding a world draw after the
 *      clear pins it to the screen instead of the map.
 *   2. Sidebar rows are updated IN PLACE, never rebuilt. A full innerHTML
 *      rebuild each frame broke click-to-follow during playback and made
 *      animation impossible.
 *   3. Per-player fade uses ctx.filter, not globalAlpha - the marker sets
 *      globalAlpha itself, so an outer value is simply overwritten.
 *
 * Guard every field the parser added later (`p.field != null`): old matches
 * are still expected to render.
 */

// ─── DOM ──────────────────────────────────────────────────────────────────
const canvas          = document.getElementById('mapCanvas');
const ctx             = canvas.getContext('2d');
const timeline        = document.getElementById('timeline');
const tickDisplay     = document.getElementById('tickDisplay');
const frameDisplay    = document.getElementById('frameDisplay');
const roundLabel      = document.getElementById('roundLabel');
const timeLabel       = document.getElementById('timeLabel');
const loadingEl       = document.getElementById('loading');
const timelineProg    = document.getElementById('timeline-progress');
// Team panels: fixed team identity (team1 = first-half CT, left; team2 = right).
const team1List       = document.getElementById('team1-list');
const team2List       = document.getElementById('team2-list');
const team1MoneyEl    = document.getElementById('team1-money');
const team2MoneyEl    = document.getElementById('team2-money');
const team1NameEl     = document.getElementById('team1-name');
const team2NameEl     = document.getElementById('team2-name');
const roundBtnScroll  = document.getElementById('round-btn-scroll');
const roundClockEl    = document.getElementById('round-clock');
const timelineSegs    = document.getElementById('timeline-segments');

// ─── Map Library (shared with multi.js/match.html - static/match2d.logic.js) ──
const MAP_LIBRARY = Match2DLogic.MAP_LIBRARY;

// ─── Constants ────────────────────────────────────────────────────────────
const TICKRATE             = Match2DLogic.TICKRATE;
const SPRAY_DURATION_TICKS = Match2DLogic.SPRAY_DURATION_TICKS;
const HE_FADE_TICKS        = Match2DLogic.HE_FADE_TICKS;
const TRAIL_LOOKBACK_TICKS = 20;
const KILL_FEED_MAX        = 8;
const KILL_FRESH_TICKS     = 192;
const BOMB_TIME_TICKS      = 40  * TICKRATE;   // 40s fuse
const ROUND_TIME_TICKS     = 115 * TICKRATE;   // 1:55 regulation
const FREEZE_TIME_TICKS    = 15  * TICKRATE;   // 15s freeze
// Audibility (Display toggle). The radii, the silent-movement cutoff and the
// fade band all live in static/sound.logic.js, which also covers the sounds
// that are not footsteps - gunfire, detonations, the bomb. Speed is smoothed
// over a long backward-looking window (below) because raw per-tick velocity is
// noisy enough to make the ring flicker on and off at the threshold.
const FOOTSTEP_SMOOTH_WINDOW = 32;  // index-steps back to average (~1s, same loose convention as PLAYER_TRAIL_TICKS)
const REGULATION_HALF      = Match2DLogic.REGULATION_HALF;
const REGULATION_ROUNDS    = Match2DLogic.REGULATION_ROUNDS;
const OT_HALF_LEN          = Match2DLogic.OT_HALF_LEN;

// ─── State ────────────────────────────────────────────────────────────────
let matchData    = null;   // active chunk window: {tickStr: [players]}
let sortedTicks  = [];
let allRounds    = [];
let matchHalf    = REGULATION_HALF;   // 8 for Wingman (Match2DLogic.halfFor)
let allKills     = [];
let allShots     = [];
let allSmokes    = [];
let allInfernos  = [];
let allFlashes   = [];
let allHE        = [];
let allGrenades  = [];
let allBomb      = [];
let allItems     = [];    // dropped weapons/utility on the ground (grounditems.logic.js)
let infernoWeapons = [];   // 'Molotov' | 'Incendiary' per allInfernos entry (utilfx)
let allFizzles   = [];     // molotovs that died without igniting (parser, additive)

let currentIdx    = 0;
let isPlaying     = false;
let otStartSwapped = null;  // null=undetected; true=OT1 first half has same sides as reg second half
let lastFrameTime = 0;
let speedMult     = 1.0;

let mapImg        = new Image();
let mapConfig     = null;
let mapImageReady = false;
// Canonical map name for this match. Module-scoped because the multi-level
// layer code needs it on every frame, not just at load.
let mapName       = '';

// Shared pan/zoom view transform (static/viewport.js). worldToCanvas() keeps
// returning base-space coords; render() applies this as the ctx transform around
// world drawing so every dot/trail/util inherits zoom for free. Bound to the
// canvas below; onChange re-renders (needed while paused).
const view = ViewportLogic.create({ minScale: 1, maxScale: 8 });

// ── Display / interaction state (same shape multi.js uses) ───────────────────
// Layer toggles, all read directly by render().
//   util   utility (smokes/molotovs/flashes) at true in-game radii
//   trails recent movement paths
//   sound  audibility rings - every audible event, not just footsteps
//          (static/sound.logic.js owns the radii)
//   drops  weapons/utility lying on the ground
//   freeze where clicking a round lands: false = round.freeze_end (live),
//          true = round.start (the buy)
const display = { util: true, trails: false, sound: false, drops: true, freeze: false,
                  bomb: true };   // plant/defuse ring + the HUD strip
const HUD_SCALE_KEY = 'cs2viewer.hudScale';

// ── Multi-level maps (Nuke, Vertigo) ─────────────────────────────────────────
// `layerMode` is what the user asked for ('auto' | 'upper' | 'lower');
// `shownLayer` is what that resolves to for the current frame, and is null on
// every single-level map - which is what keeps all of this inert everywhere
// else. See static/maplayers.logic.js.
let layerMode  = 'auto';
let shownLayer = null;
// The lower-floor radar is a second image, loaded lazily the first time that
// floor is shown so a flat map never fetches one.
const mapImgLower = new Image();
let mapImgLowerReady = false, mapImgLowerRequested = false;
const hiddenPlayers = new Set();                 // names opted out of rendering
let grenadeLookback  = TRAIL_LOOKBACK_TICKS;     // utility-time slider (10..160)
// In-canvas HUD scale (scoreboard + kill feed), 0.6..2.0 from the Display box.
// Persisted because it is a per-USER display preference - someone on a 4K
// panel wants a bigger HUD every session - unlike the other Display toggles,
// which are per-analysis and deliberately reset.
let hudScale = (() => {
    try {
        const v = parseFloat(localStorage.getItem(HUD_SCALE_KEY));
        return (isFinite(v) && v >= 0.6 && v <= 2) ? v : 1;
    } catch (e) { return 1; }   // private mode / blocked storage → default
})();
const PLAYER_TRAIL_TICKS = Match2DLogic.PLAYER_TRAIL_TICKS;   // ~1.5 s
let lockedName = null;                           // follow/POV lock target, or null
let panZoom    = null;                           // Viewport.bindPanZoom handle
let telestrator = null;                          // telestration overlay (lazy)

// ─── Chunk state ──────────────────────────────────────────────────────────
let chunkSource  = null;        // ChunkSource (chunks.js) - v2 binary or JSON chunks
let chunkIndex   = [];          // unified chunk index from the source
let chunkCache   = new Map();   // chunkIdx -> tick-dict object
let globalTicks  = [];          // [{tick, chunkIdx}] - virtual full-match timeline
// globalTicks' ticks as plain numbers (tickNums()), for TimelineLogic's binary
// search. Declared up here, not beside tickNums(): render() calls it, and a
// `let` further down would be in its temporal dead zone for an early render.
// globalTicks is built once per load and never mutated, so the cache is keyed
// on the array's identity.
let timelineTickNums = null, timelineTickSrc = null;
// The round the timeline band shows. The band is ONE round
// (its window from TimelineLogic.roundWindow, as global-frame indexes
// bandLo..bandHi), not the match. Up here for the same reason as above:
// render() reads it on every frame.
let bandRound = -1, bandWin = null, bandLo = 0, bandHi = 1;
// What the band spans: 'round' (the playhead's round) or 'match' (the whole
// match - the Round / Match switch). viewWin is the tick span drawn: bandWin
// in round mode, first..last tick in match mode. bandBuiltFor keys what the
// band's markers were last built for, so match mode does not rebuild ~1,000
// markers every time playback crosses a round.
const BAND_MODE_KEY = 'cs2viewer.bandMode';
let bandMode = (() => {
    try { return localStorage.getItem(BAND_MODE_KEY) === 'match' ? 'match' : 'round'; }
    catch (e) { return 'round'; }
})();
let viewWin = null, bandBuiltFor = null;
let activeChipIdx = -1;        // the round chip last highlighted
let bandCounts = {};           // events per layer in the band's round (chip counts)
let clipMarksRedraw = null;    // set by the custom-clip panel: its marks follow the band
let loadedChunks = new Set();

const PREFETCH_AHEAD = 1;       // chunks to fetch ahead of playhead

// ─── URL params ───────────────────────────────────────────────────────────
const urlParams = new URLSearchParams(window.location.search);
const matchFile = urlParams.get('match');

// ─── Weapon classification ────────────────────────────────────────────────
const WEAPON_CLASS = {
    ak47:'rifle', m4a1:'rifle', m4a4:'rifle', m4a1_silencer:'rifle', awp:'sniper',
    sg556:'rifle', aug:'rifle', famas:'rifle', galilar:'rifle', ssg08:'sniper',
    g3sg1:'sniper', scar20:'sniper', xm1014:'heavy', nova:'heavy', mag7:'heavy',
    sawedoff:'heavy', m249:'heavy', negev:'heavy',
    mp9:'smg', mp7:'smg', mp5sd:'smg', ump45:'smg', p90:'smg', bizon:'smg', mac10:'smg',
    glock:'pistol', usps:'pistol', usp_silencer:'pistol', p2000:'pistol', hkp2000:'pistol', p250:'pistol',
    deagle:'pistol', revolver:'pistol', tec9:'pistol', fiveseven:'pistol', cz75a:'pistol', dual_berettas:'pistol',
    flashbang:'util', smokegrenade:'util', hegrenade:'util',
    molotov:'util', incgrenade:'util', decoy:'util',
    c4explosive:'bomb', knife:'knife', knife_t:'knife', deserteagle:'pistol'
};

function classifyWeapon(raw) {
    if (!raw || typeof raw !== 'string') return 'unknown';
    const cleanKey = raw.toLowerCase()
                        .replace('weapon_', '')
                        .replace(/[\s-]/g, '');
    return WEAPON_CLASS[cleanKey] || 'unknown';
}

// Short, fixed-width-friendly labels (≤4 chars) so tags never overflow their slot.
const EQUIP_LABELS = {
    weapon_ak47:'AK',  weapon_m4a1_silencer:'M4S', weapon_m4a1:'M4A1', weapon_m4a4:'M4A4',
    weapon_sg556:'SG', weapon_aug:'AUG', weapon_famas:'FAM', weapon_galilar:'GAL',
    weapon_awp:'AWP',  weapon_ssg08:'SSG', weapon_g3sg1:'G3', weapon_scar20:'S20',
    weapon_xm1014:'XM', weapon_nova:'NOV', weapon_mag7:'MAG', weapon_sawedoff:'SAW',
    weapon_m249:'M249', weapon_negev:'NEG',
    weapon_mp9:'MP9', weapon_mp7:'MP7', weapon_mp5sd:'MP5',
    weapon_ump45:'UMP', weapon_p90:'P90', weapon_bizon:'BIZ', weapon_mac10:'MAC',
    weapon_glock:'GLK', weapon_usp_silencer:'USP', weapon_usps:'USP',
    weapon_hkp2000:'P2K', weapon_p2000:'P2K', weapon_p250:'P250',
    weapon_fiveseven:'FN', weapon_cz75a:'CZ', weapon_tec9:'T9',
    weapon_dual_berettas:'DUAL', weapon_deagle:'DEAG', weapon_revolver:'R8',
    weapon_smokegrenade:'SMK', weapon_flashbang:'FL', weapon_hegrenade:'HE',
    weapon_molotov:'MOL', weapon_incgrenade:'MOL', weapon_decoy:'DEC',
};
function formatWeaponLabel(raw) {
    if (!raw) return '';
    const key = String(raw).toLowerCase();
    return EQUIP_LABELS[key] ?? key.replace('weapon_', '').replace(/_/g, '').toUpperCase().slice(0, 4);
}
function formatWeaponFeed(raw) {
    if (!raw) return '?';
    return raw.replace('weapon_', '').replace(/_/g, ' ').toUpperCase();
}

// ─── Helpers ─────────────────────────────────────────────────────────────
function formatTime(seconds) {
    const m = Math.floor(seconds / 60);
    const s = Math.floor(seconds % 60).toString().padStart(2, '0');
    return `${m}:${s}`;
}
function worldToCanvas(wx, wy) { return Match2DLogic.worldToCanvas(mapConfig, wx, wy); }
function isOnCanvas(pos, margin = 40) {
    // View-aware: a base point is visible only after the pan/zoom transform, so
    // culling must test the transformed (screen) position, not the base one.
    return ViewportLogic.isVisible(view, pos.x, pos.y, canvas.width, canvas.height, margin);
}
const easeOut = Match2DLogic.easeOut;

function showLoading(msg) {
    loadingEl.innerText     = msg || 'Loading...';
    loadingEl.style.display = 'block';
}
function hideLoading() { loadingEl.style.display = 'none'; }

// ─── Round / Bomb lookups ─────────────────────────────────────────────────
function getRoundNum(tick) {
    for (let i = allRounds.length - 1; i >= 0; i--) {
        if (allRounds[i].start <= tick) return allRounds[i].round_num;
    }
    return null;
}
function getRound(tick) {
    for (let i = allRounds.length - 1; i >= 0; i--) {
        if (allRounds[i].start != null && allRounds[i].start <= tick) return allRounds[i];
    }
    return null;
}
/**
 * Bomb state at a tick, round-scoped.
 * @param {number} currentTick
 * @returns {{state: string, x?: number, y?: number, player?: string}}
 *   state is 'carried' | 'drop' | 'plant' | 'defuse' | 'none'; x/y are world
 *   coords and are only meaningful for 'drop' and 'plant'.
 */
// `bomb[]` is ONE timeline carrying TWO kinds of entry: where the bomb is
// (plant / defuse / pickup / drop / detonate) and what someone is doing to it
// (plant_begin / plant_abort / defuse_start / defuse_abort).
//
// This function is a last-event-wins scan, so it MUST ignore the action
// events. Without the filter a `defuse_start` - which by definition arrives
// after the `plant` - would become "the bomb state", `bombPlantTick` would go
// null, and the HUD would drop the PLANTED label and the 40 s countdown at
// the exact moment they matter most; drawBombOnMap() would stop drawing the
// bomb too, since it gates on plant/drop. Ask getBombAction() for the other
// half. (internal/analysis/moments and sound.logic.js filter by explicit
// event name, so they need no equivalent.)
function getBombState(currentTick) {
    // Scope to the current round so stale events from previous rounds don't bleed through.
    const roundStart = currentRoundStart(currentTick);
    let state = null;
    for (const b of allBomb) {
        if (b.tick < roundStart) continue;
        if (b.tick > currentTick) break;
        if (!BombActionLogic.isStateEvent(b.event)) continue;
        state = b;
    }
    return state;
}

// The plant or defuse in progress right now, or null. All the arithmetic -
// progress, remaining time, and whether a defuse beats the fuse - lives in
// static/bombaction.logic.js so it can be unit-tested without a canvas.
function getBombAction(currentTick) {
    return BombActionLogic.actionAt(allBomb, currentTick, currentRoundStart(currentTick));
}
function currentRoundStart(currentTick) {
    for (let i = allRounds.length - 1; i >= 0; i--) {
        if (allRounds[i].start != null && allRounds[i].start <= currentTick) return allRounds[i].start;
    }
    return 0;
}

// ─── OT side detection ───────────────────────────────────────────────────
// CS2 overtime (MR3): sides alternate every OT_HALF_LEN rounds after regulation.
// Which team starts OT as CT is decided in-game, so we detect it from player data
// rather than assuming. Detection is lazy - it succeeds only once the OT chunk is loaded.
function tryDetectOtSide() {
    if (otStartSwapped !== null) return;                         // already resolved
    if (!allRounds.some(r => r.round_num > 2 * matchHalf)) return;     // no OT in this match

    const r1   = allRounds[0];
    const otR1 = allRounds.find(r => r.round_num === 2 * matchHalf + 1);
    if (!r1 || !otR1) return;

    const findNearestPlayers = (refTick) => {
        if (refTick == null) return null;
        let best = null, bestDiff = Infinity;
        for (const t of sortedTicks) {
            const diff = Math.abs(Number(t) - refTick);
            if (diff < bestDiff) { bestDiff = diff; best = t; }
            if (Number(t) > refTick + 512) break;
        }
        return best && bestDiff <= 256 ? matchData[best] : null;
    };

    const r1Players  = findNearestPlayers(r1.freeze_end  ?? r1.start);
    const otPlayers  = findNearestPlayers(otR1.freeze_end ?? otR1.start);
    if (!r1Players || !otPlayers) return;  // OT chunk not loaded yet - try again later

    const r1Ct  = new Set(r1Players.filter(p => p.side === 'ct').map(p => p.name));
    const otCt  = new Set(otPlayers.filter(p => p.side === 'ct').map(p => p.name));
    const overlap = [...r1Ct].filter(n => otCt.has(n)).length;
    // If fewer than half the round-1 CTs are still CT in OT, sides have been swapped relative to round 1
    otStartSwapped = overlap < r1Ct.size / 2;
}

// Returns true when teamA (first-half CTs in round 1) is on the T side for the given round.
// Stable team identity across the halftime side-swap: team1 = the side that
// played CT in the first half, team2 = the first-half T side. Uses the same
// swap detection as the scoreboard so panels never shuffle at halftime.
/**
 * Fixed team identity for a side in a round - the thing that survives the
 * halftime swap, so Team 1 stays on the left panel all match.
 * @param {string} side 'ct' | 't'
 * @param {number} roundNum
 * @returns {1|2} 1 = first-half CT, 2 = first-half T
 */
function teamOf(side, roundNum) {
    const swapped = isSwappedAtRound(roundNum || 1);
    if (side === 'ct') return swapped ? 'team2' : 'team1';
    if (side === 't')  return swapped ? 'team1' : 'team2';
    return 'team1';
}

function isSwappedAtRound(roundNum) {
    if (roundNum <= matchHalf)     return false;
    if (roundNum <= 2 * matchHalf) return true;
    tryDetectOtSide();
    // Fallback while OT tick data not yet loaded: assume OT1 first half = same as regulation second half (swapped)
    const baseSwapped = otStartSwapped ?? true;
    const otHalfIdx   = Math.floor((roundNum - 2 * matchHalf - 1) / OT_HALF_LEN);
    return (otHalfIdx % 2 === 0) ? baseSwapped : !baseSwapped;
}

// ═══════════════════════════════════════════════════════════════════════════
// ─── Chunk helpers ────────────────────────────────────────────────────────
// ═══════════════════════════════════════════════════════════════════════════

function chunkIdxForTick(tick) {
    for (let i = 0; i < chunkIndex.length; i++) {
        const c = chunkIndex[i];
        if (tick >= c.tickStart && tick <= c.tickEnd) return i;
    }
    return -1;
}

async function fetchChunk(idx) {
    if (chunkCache.has(idx)) return chunkCache.get(idx);
    // ChunkSource handles both formats: v2 .bin.br via the decoder worker
    // (converted to the same tick-dict shape) or legacy JSON chunks.
    const data = await chunkSource.fetchDict(idx);
    chunkCache.set(idx, data);
    return data;
}

/**
 * Make sure the chunk containing `tick` (and its neighbour) is decoded and
 * merged into matchData. Calls run one at a time, in call order, so the last
 * caller's window is the one left loaded; currentIdx is kept on its tick
 * when the window changes under it.
 * @param {number} tick
 * @returns {Promise<boolean>} true when the window changed (sortedTicks
 *   indices shifted).
 */
let ensureChain = Promise.resolve();
function ensureChunksForTick(tick) {
    const run = ensureChain.then(() => loadWindowForTick(tick));
    ensureChain = run.catch(() => {});
    return run;
}

async function loadWindowForTick(tick) {
    const targetIdx = chunkIdxForTick(tick);
    if (targetIdx === -1) return false;

    const needed = new Set([targetIdx]);
    for (let i = 1; i <= PREFETCH_AHEAD; i++) {
        if (targetIdx + i < chunkIndex.length) needed.add(targetIdx + i);
    }

    let allPresent = true;
    for (const idx of needed) {
        if (!loadedChunks.has(idx)) { allPresent = false; break; }
    }
    if (allPresent) return false;

    await Promise.all([...needed].filter(i => !loadedChunks.has(i)).map(fetchChunk));

    const windowStart = Math.max(0, targetIdx - 1);
    const windowEnd   = targetIdx + PREFETCH_AHEAD;

    const curTick = Number(sortedTicks[currentIdx]);
    matchData = {};
    loadedChunks.clear();
    for (let i = windowStart; i <= windowEnd && i < chunkIndex.length; i++) {
        const cached = chunkCache.get(i);
        if (!cached) continue;
        Object.assign(matchData, cached);
        loadedChunks.add(i);
    }

    sortedTicks = Object.keys(matchData).sort((a, b) => Number(a) - Number(b));
    if (Number.isFinite(curTick)) {
        const i = sortedTicks.findIndex(t => Number(t) >= curTick);
        currentIdx = i === -1 ? sortedTicks.length - 1 : i;
    }
    return true;
}

let seekSeq = 0;   // a newer seek supersedes one still loading
async function seekToGlobalFrame(globalFrame) {
    const entry = globalTicks[globalFrame];
    if (!entry) return;
    const seq = ++seekSeq;

    showLoading('Loading round data...');
    try {
        await ensureChunksForTick(entry.tick);
    } catch (e) {
        console.error('Chunk load error:', e);
    }
    if (seq !== seekSeq) return;
    hideLoading();

    const tickStr  = String(entry.tick);
    let   localIdx = sortedTicks.indexOf(tickStr);
    if (localIdx === -1) {
        localIdx = sortedTicks.findIndex(t => Number(t) >= entry.tick);
        if (localIdx === -1) localIdx = sortedTicks.length - 1;
    }
    currentIdx     = localIdx;
    timeline.value = globalFrame;
    render();
}

// ═══════════════════════════════════════════════════════════════════════════
// ─── Data Load ────────────────────────────────────────────────────────────
// ═══════════════════════════════════════════════════════════════════════════

if (!matchFile) {
    showLoading('Error: No match file specified in URL (?match=...)');
} else {
    fetch(`/data/${encodeURIComponent(matchFile)}`)
        .then(r => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.json(); })
        .then(async data => {
            mapName = MapsLogic.canonical(data.mapName);
            mapConfig = Match2DLogic.mapConfigFor(mapName,
                canon => console.warn(`Map "${canon}" not in library - using the default calibration.`));

            // Hero band (map icon/name/mode, avg rank, rounds/kills/dmg pills) -
            // shared with the stats page / multi-round analyser via matchhero.js.
            if (window.MatchHero) {
                MatchHero.update({
                    mapRaw: mapName, mode: (matchFile.replace('.json','').split('_').pop())||'',
                    ranks: data.ranks, faceitId: data.faceitMatchId,
                    rounds: (data.rounds||[]).length, kills: (data.kills||[]).length,
                    totalDmg: window.MatchHeroLogic ? MatchHeroLogic.totalDamage(data.damage) : 0,
                });
                document.getElementById('match-hero').style.display = '';
            }

            // ── Non-tick data (never chunked) ──────────────────────────────
            allRounds   = (data.rounds   || []).sort((a, b) => a.start - b.start);
            matchHalf   = Match2DLogic.halfFor(data);
            allKills    = (data.kills    || []).sort((a, b) => a.tick - b.tick);
            allShots    = (data.shots    || []).sort((a, b) => a.tick - b.tick);
            // end_tick is clamped to the real burn/screen duration - the demo's
            // own SmokeExpired/InfernoExpired events fire well after the actual
            // visual effect ends (entity/ember lingering), not at 18s/7.03s.
            // start/end are the same pair under the names UtilFX reads.
            allSmokes = (data.smokes || []).map(s => {
                const end = UtilFXLogic.clampEnd(s.start_tick, s.end_tick, UtilFXLogic.SMOKE_LIFETIME_TICKS);
                return { ...s, end_tick: end, start: s.start_tick, end };
            });
            allInfernos = (data.infernos || []).map(s => {
                const end = UtilFXLogic.clampEnd(s.start_tick, s.end_tick, UtilFXLogic.FIRE_LIFETIME_TICKS);
                return { ...s, end_tick: end, start: s.start_tick, end };
            });
            allFizzles  = data.fizzles || [];
            // Written back so the timeline and every other reader of `data`
            // count each flash of an older, doubled parse once.
            data.flashes = Match2DLogic.dedupeFlashes(data.flashes);
            allFlashes  = data.flashes;
            allHE       = data.he        || [];
            allGrenades = data.grenades  || [];
            allBomb     = (data.bomb     || []).sort((a, b) => a.tick - b.tick);
            allItems    = GroundItemsLogic.prepare(data.items);

            window.grenadeTrails = new Map();
            for (const g of allGrenades) {
                if (g.entity_id == null) continue;
                if (!window.grenadeTrails.has(g.entity_id))
                    window.grenadeTrails.set(g.entity_id, []);
                window.grenadeTrails.get(g.entity_id).push(
                    { tick: g.tick, X: g.X, Y: g.Y, type: g.grenade_type }
                );
            }
            for (const trail of window.grenadeTrails.values())
                trail.sort((a, b) => a.tick - b.tick);

            // Molotov vs CT incendiary per inferno (parser `weapon` field on
            // new parses, trajectory correlation on old data) - drives fire
            // footprint size + rim colour in drawUtility.
            infernoWeapons = UtilFXLogic.classifyInfernos(allInfernos, allGrenades);
            allInfernos.forEach((inf, i) => { inf.weapon = infernoWeapons[i] || 'Molotov'; });

            // ── Chunked path (v6+) - v2 binary chunks preferred ────────────
            chunkSource = ChunkSource.create(data);
            if (chunkSource.entries.length > 0) {
                chunkIndex = chunkSource.entries;

                showLoading('Loading first round...');
                const firstChunk = await fetchChunk(0);
                hideLoading();

                matchData    = { ...firstChunk };
                loadedChunks.add(0);
                sortedTicks  = Object.keys(matchData).sort((a, b) => Number(a) - Number(b));

                globalTicks = [];
                for (let ci = 0; ci < chunkIndex.length; ci++) {
                    const c = chunkIndex[ci];
                    if (ci === 0) {
                        // Use real tick keys from the loaded chunk
                        for (const t of sortedTicks)
                            globalTicks.push({ tick: Number(t), chunkIdx: ci });
                    } else {
                        // Synthetic entries at stored-snapshot resolution for unloaded chunks
                        const step = chunkSource.step;
                        for (let t = c.tickStart; t <= c.tickEnd; t += step)
                            globalTicks.push({ tick: t, chunkIdx: ci });
                    }
                }

                timeline.max = globalTicks.length - 1;
                currentIdx   = 0;

            // ── Legacy flat-ticks path (v5 fallback) ──────────────────────
            } else if (data.ticks) {
                matchData   = data.ticks;
                sortedTicks = Object.keys(matchData).sort((a, b) => Number(a) - Number(b));
                globalTicks = sortedTicks.map(t => ({ tick: Number(t), chunkIdx: -1 }));
                timeline.max = sortedTicks.length - 1;
                currentIdx   = 0;

            } else {
                throw new Error('match_data.json contains neither ticks nor chunkIndex.');
            }

            showLoading('Loading map image...');
            mapImg.onload  = () => { mapImageReady = true;  hideLoading(); render(); };
            mapImg.onerror = () => { mapImageReady = false; hideLoading(); render(); };
            mapImg.src = MapsLogic.radarUrl(mapName);

            // Build UI after data is fully available. Round nav is built once
            // (not per-frame like the sidebar loadout), so it must wait for the
            // asset manifest itself rather than risk permanently rendering the
            // emoji fallback on a slow first load.
            if (window.Assets) await Assets.load();
            buildRoundNav();
            buildTimelineSegments();
            updateLayerButtons();   // mapName is only known now

            // Fallback re-measure for static/fitview.js: the hero band and
            // round nav (both watched via ResizeObserver) just reached their
            // final size, and the very first measurement - taken before this
            // fetch resolved - saw them at 0/empty. The ResizeObserver should
            // already catch this on its own; this is defense in depth for an
            // environment where that notification doesn't fire.
            window.__fitView?.refresh();

            // Deep link: /viewer?match=...&tick=N starts at the nearest frame
            // (used by the match-page frag links)
            const tickParam = parseInt(urlParams.get('tick'));
            if (!isNaN(tickParam) && globalTicks.length > 0) {
                let best = 0, bestDiff = Infinity;
                for (let i = 0; i < globalTicks.length; i++) {
                    const diff = Math.abs(globalTicks[i].tick - tickParam);
                    if (diff < bestDiff) { bestDiff = diff; best = i; }
                }
                await seekToGlobalFrame(best);
            }
        })
        .catch(err => {
            showLoading(`Error: ${err.message}`);
            console.error('Failed to load match data:', err);
        });
}

// Last view the annotation overlay was painted under. Compared rather than
// redrawn unconditionally: the overlay is only repainted when the map has
// actually moved, so a stationary camera costs nothing per frame.
const telesView = { scale: NaN, tx: NaN, ty: NaN };
function syncTelestrationView() {
    if (!telestrator || telestrator.isEmpty()) return;
    if (telesView.scale === view.scale && telesView.tx === view.tx && telesView.ty === view.ty) return;
    telesView.scale = view.scale; telesView.tx = view.tx; telesView.ty = view.ty;
    telestrator.redraw();
}

// One audibility ring, in world space. Colour says what made the noise
// (SoundLogic.COLORS, shared with the analyser); everything is drawn thin and
// mostly transparent so a true-to-scale 4100-unit bomb-plant circle still
// reads as an overlay rather than covering the map.

/**
 * The height of whoever we are drawing these rings FOR, or null for nobody.
 *
 * CS2 attenuates on a 3-D distance, so a sound fills a sphere and a ring on a
 * flat radar is only that sphere's widest slice. With a player locked, they are
 * the POV and their height is a real listener height, so the rings can be drawn
 * as the slice they actually hear (SoundLogic.sliceRadius). With nobody locked
 * there is no listener, the equator is the honest answer, and this returns null
 * so sliceRadius leaves every radius alone.
 *
 * Memoised on (frame, lock) because drawPlayerMarker asks once per player and
 * the answer is a roster scan.
 */
const listenerZCache = { idx: -1, name: null, z: null };
function listenerZ() {
    if (!lockedName) return null;
    if (listenerZCache.idx === currentIdx && listenerZCache.name === lockedName) {
        return listenerZCache.z;
    }
    const recs = matchData && matchData[sortedTicks[currentIdx]];
    const lp = recs && recs.find(p => p.name === lockedName);
    listenerZCache.idx = currentIdx;
    listenerZCache.name = lockedName;
    listenerZCache.z = lp && typeof lp.Z === 'number' ? lp.Z : null;
    return listenerZCache.z;
}

/**
 * @param {number} srcZ  world height of the source, or null/undefined when the
 *   parse recorded none - which must NOT be read as ground level.
 * @param {number} lisZ  listener height from listenerZ(), or null.
 */
function drawSoundRing(x, y, radiusUnits, kind, alpha, srcZ, lisZ) {
    if (!mapConfig || !(alpha > 0)) return;
    const dz = (srcZ == null || lisZ == null) ? null : srcZ - lisZ;
    radiusUnits = SoundLogic.sliceRadius(radiusUnits, dz);
    if (!(radiusUnits > 0)) return;   // the listener is above/below its reach
    const rgb = SoundLogic.COLORS[kind] || SoundLogic.COLORS.footstep;
    const rPx = radiusUnits / mapConfig.scale;
    ctx.beginPath();
    ctx.arc(x, y, rPx, 0, Math.PI * 2);
    ctx.fillStyle = `rgba(${rgb},${(0.06 * alpha).toFixed(3)})`;
    ctx.fill();
    ctx.strokeStyle = `rgba(${rgb},${(0.5 * alpha).toFixed(3)})`;
    ctx.lineWidth = 1.5;
    ctx.stroke();
}

// Gunfire, grenade detonations and the bomb. Not per player: these are world
// events with their own positions, and a shot is heard from where it was
// fired even after the shooter has moved or died.
function drawSoundEvents(currentTick) {
    if (!display.sound || !mapConfig) return;
    const round = getRound(currentTick);
    const sources = SoundLogic.events({
        tick: currentTick,
        roundStart: round ? (round.start ?? null) : null,
        shots: allShots, he: allHE, flashes: allFlashes,
        infernos: allInfernos, bomb: allBomb,
    });
    const lisZ = listenerZ();
    for (const s of sources) {
        const pos = worldToCanvas(s.x, s.y);
        drawSoundRing(pos.x, pos.y, s.radius, s.kind, s.alpha, s.z, lisZ);
    }
}

// ── Multi-level maps ────────────────────────────────────────────────────────
// Resolve layerMode to the floor actually shown this frame, and make sure the
// matching radar image is loaded. In 'auto' the floor follows wherever most of
// the living players are, holding steady on a tie so a 5-5 split doesn't make
// the view flicker (MapLayersLogic.autoLayer).
/**
 * Resolve layerMode ('auto'|'upper'|'lower') to the floor shown this frame and
 * lazily load that floor's radar. Sets shownLayer to null on single-level maps,
 * which is what keeps the whole feature inert everywhere else.
 */
function resolveLayer() {
    if (!MapLayersLogic.isLayered(mapName)) { shownLayer = null; return; }
    const players = matchData ? (matchData[sortedTicks[currentIdx]] || []) : [];
    const next = MapLayersLogic.resolve(mapName, layerMode, players, shownLayer);
    if (next !== shownLayer) {
        shownLayer = next;
        updateLayerButtons();
    }
    if (shownLayer === MapLayersLogic.LOWER && !mapImgLowerRequested) {
        mapImgLowerRequested = true;
        mapImgLower.onload  = () => { mapImgLowerReady = true;  render(); };
        mapImgLower.onerror = () => { mapImgLowerReady = false; render(); };
        mapImgLower.src = MapsLogic.radarUrl(MapLayersLogic.radarName(mapName, MapLayersLogic.LOWER));
    }
}

// The radar to draw for the floor on show. Falls back to the base image if the
// lower one is missing or still loading, so a map whose _lower.png the user
// never saved degrades to today's behaviour instead of a blank canvas.
function currentRadar() {
    if (shownLayer === MapLayersLogic.LOWER && mapImgLowerReady) return mapImgLower;
    return mapImageReady ? mapImg : null;
}

// Opacity for one player given the floor on show. Off-floor players are dimmed,
// never hidden - they are still alive and still about to matter.
/**
 * Opacity multiplier for a player at world height `z` on a multi-level map.
 * @param {number|null|undefined} z  null/undefined on pre-Z parses
 * @returns {number} 1 on a flat map, on the shown floor, or when z is unknown;
 *   dimmed otherwise. Off-floor players are faded, never hidden.
 */
function layerAlpha(z) {
    return MapLayersLogic.alphaFor(mapName, z, shownLayer);
}

// Show the Layer control only on a map that has floors, and keep the segmented
// buttons in step with both the mode and (in 'auto') the resolved floor.
function updateLayerButtons() {
    const box = document.getElementById('layer-box');
    if (!box) return;
    const layered = MapLayersLogic.isLayered(mapName);
    box.style.display = layered ? '' : 'none';
    if (!layered) return;
    box.querySelectorAll('[data-layer]').forEach(b => {
        b.classList.toggle('active', b.dataset.layer === layerMode);
    });
    const auto = box.querySelector('[data-layer="auto"]');
    // In auto mode the button says which floor it settled on, so the map is
    // never showing a level the UI doesn't name.
    if (auto) auto.textContent = layerMode === 'auto' && shownLayer
        ? 'Auto · ' + (shownLayer === MapLayersLogic.LOWER ? 'lower' : 'upper')
        : 'Auto';
}

// ─── Render ───────────────────────────────────────────────────────────────
/**
 * Draw one frame. Order is load-bearing:
 *   applyLockFollow() -> Viewport.apply(ctx, view) -> background + every world
 *   entity (all using base 1024² coords) -> Viewport.clear(ctx) -> screen-space
 *   HUD (kill feed, scoreboard).
 * A world draw added after the clear is pinned to the screen, not the map.
 */
function render() {
    if (!matchData || sortedTicks.length === 0) return;
    currentIdx = Math.max(0, Math.min(currentIdx, sortedTicks.length - 1));

    ctx.clearRect(0, 0, canvas.width, canvas.height);
    // Follow/POV lock: recenter the view on the locked player before the
    // transform is applied, so zooming keeps them centred ("zoom while locked").
    applyLockFollow();
    // Annotations are pinned to the map, and a follow lock moves the map every
    // frame - so the overlay (a separate canvas that never repaints with
    // playback) has to be repainted whenever the transform actually changed.
    syncTelestrationView();
    // Which floor of a multi-level map is on show. Resolved once here so the
    // radar image, the players and the utility all agree within one frame.
    resolveLayer();
    // World space: background + all map entities draw under the pan/zoom
    // transform. Cleared back to identity before the screen-space HUD below.
    Viewport.apply(ctx, view);
    const radar = currentRadar();
    if (radar) {
        ctx.drawImage(radar, 0, 0, canvas.width, canvas.height);
    } else {
        ctx.fillStyle = '#0d1117';
        ctx.fillRect(0, 0, canvas.width, canvas.height);
    }

    const tickKey     = sortedTicks[currentIdx];
    const currentTick = Number(tickKey);
    const players     = matchData[tickKey];

    // HUD
    tickDisplay.innerText  = tickKey;
    frameDisplay.innerText = `${currentIdx + 1} / ${sortedTicks.length}`;
    const firstTick = globalTicks.length > 0 ? globalTicks[0].tick : 0;
    timeLabel.innerText = formatTime(Math.max(0, currentTick - firstTick) / TICKRATE);

    // The band follows the round the playhead is in: crossing into another
    // round (playback, a skip, a chip) re-zooms it. Binary search, not
    // findIndex: this runs every frame, and a linear scan of ~150k samples
    // 60 times a second was the most expensive line in render().
    const nums   = tickNums();
    const gLow   = TimelineLogic.indexOfTick(nums, currentTick);
    const gIdx   = gLow;   // global index; currentIdx is local to the loaded window
    if (syncBand(currentTick) && isPlaying && !display.freeze && bandWin && currentTick < bandWin.live) {
        // Playback ran into the next round's freeze time, which the band does
        // not show (Display → Freeze time): carry on from the moment it goes live.
        seekToGlobalFrame(TimelineLogic.indexOfTick(nums, bandWin.live));
    }
    timeline.value = gIdx;
    const span = bandHi - bandLo;
    const pct = span > 0 ? Math.max(0, Math.min(100, ((gIdx - bandLo) / span) * 100)) : 0;
    timelineProg.style.width = `${pct}%`;
    updateRoundClock(currentTick);

    // Round number
    const roundNum = getRoundNum(currentTick);
    if (roundNum != null) {
        roundLabel.innerText = roundNum;
    } else if (players && players.length > 0) {
        const r = players.find(p => p.round_num != null);
        roundLabel.innerText = r ? r.round_num : '-';
    } else {
        roundLabel.innerText = '-';
    }

    if (!players || players.length === 0) { Viewport.clear(ctx); return; }

    // Resolved once per frame and read by both drawPlayerMarker() (the ring on
    // the actor) and drawScoreboard() (the HUD line). Scanning bomb[] twice a
    // frame would be harmless - it is a few hundred rows - but one value means
    // the ring and the readout can never disagree about what is happening.
    bombAction = display.bomb ? getBombAction(currentTick) : null;

    if (display.util) {
        drawGrenadeTails(currentTick);
        drawUtility(currentTick);
        drawHEExplosions(currentTick);
    }
    drawBombOnMap(currentTick);
    drawGroundItems(currentTick);
    drawSoundEvents(currentTick);   // gunfire / detonations / bomb - under the players
    if (display.trails) drawPlayerTrails(currentTick);
    drawPlayers(players, currentTick);
    drawFlashOverlay(currentTick);   // localized flash blooms at map positions - world space
    // Back to screen space for the HUD (scoreboard + in-canvas kill feed).
    Viewport.clear(ctx);
    if (window.KillFeed)
        withHudScale(canvas.width, 0, () =>          // pinned to the top-right corner
            KillFeed.draw(ctx, { kills: allKills, tick: currentTick, canvasW: canvas.width, weaponLabel: formatWeaponFeed }));

    // Group by FIXED team identity so each panel stays on its side across the
    // halftime swap. team1 → left panel, team2 → right; the panel colour follows
    // the team's CURRENT side (so it matches the map dots) and the title shows it.
    const byName = (a, b) => a.name.localeCompare(b.name);
    const roundForTeams = getRoundNum(currentTick) ?? 1;
    const swapped   = isSwappedAtRound(roundForTeams);
    const team1Side = swapped ? 't' : 'ct';           // team1's current side
    const CT = '#4a9eff', T = '#ffaa22';
    const team1Color = team1Side === 'ct' ? CT : T;
    const team2Color = team1Side === 'ct' ? T : CT;
    const team1 = players.filter(p => teamOf(p.side, roundForTeams) === 'team1').sort(byName);
    const team2 = players.filter(p => teamOf(p.side, roundForTeams) === 'team2').sort(byName);
    const stats = computeStats(currentTick);
    updateSidebar(team1List, team1, team1Color, stats, team1MoneyEl);
    updateSidebar(team2List, team2, team2Color, stats, team2MoneyEl);
    if (team1NameEl) team1NameEl.textContent = 'TEAM 1 · ' + team1Side.toUpperCase();
    if (team2NameEl) team2NameEl.textContent = 'TEAM 2 · ' + (team1Side === 'ct' ? 'T' : 'CT');
    withHudScale(canvas.width / 2, 0, () => drawScoreboard(currentTick));   // pinned to top-centre
}

// ─── Bomb ─────────────────────────────────────────────────────────────────
// The plant/defuse in progress on the current frame, or null. Set by render().
let bombAction = null;

function drawBombOnMap(currentTick) {
    const state = getBombState(currentTick);
    if (!state || !state.X || !state.Y) return;
    if (state.event !== 'plant' && state.event !== 'drop') return;
    const pos = worldToCanvas(state.X, state.Y);
    if (!isOnCanvas(pos)) return;
    const planted = state.event === 'plant';
    // A defuse in progress makes the site marker beat faster - the same cue
    // the ring gives on the player, for when the camera is not on them.
    const beingDefused = !!(bombAction && bombAction.kind === 'defuse');
    const pulse   = 1 + 0.2 * Math.sin(Date.now() / (beingDefused ? 110 : 300));
    ctx.beginPath();
    ctx.arc(pos.x, pos.y, (planted ? 14 : 8) * pulse, 0, Math.PI * 2);
    ctx.fillStyle = planted ? 'rgba(255,50,50,0.25)' : 'rgba(255,170,0,0.2)';
    ctx.fill();
    ctx.beginPath();
    ctx.arc(pos.x, pos.y, planted ? 7 : 5, 0, Math.PI * 2);
    ctx.fillStyle = planted ? '#ff3333' : '#ffaa22';
    ctx.fill();
    ctx.strokeStyle = 'white'; ctx.lineWidth = 1.5; ctx.stroke();
    ctx.fillStyle   = 'white';
    ctx.font        = 'bold 10px ' + FmtLogic.FONT_NARROW;   // player name
    ctx.shadowColor = 'rgba(0,0,0,0.95)'; ctx.shadowBlur = 4;
    ctx.textAlign   = 'center';
    ctx.fillText(planted ? 'C4' : 'C4', pos.x, pos.y - 11);
    ctx.textAlign = 'left'; ctx.shadowBlur = 0;
}

// ─── Dropped weapons / utility on the ground ───────────────────────────────
function drawGroundItems(currentTick) {
    if (!display.drops || !allItems.length) return;
    const roundStart = currentRoundStart(currentTick);
    const items = GroundItemsLogic.resolveGroundItems(allItems, currentTick, roundStart);
    GroundItems.draw(ctx, { items, worldToCanvas, isOnCanvas, labelFn: formatWeaponLabel });
}

// ─── Grenade Trails ───────────────────────────────────────────────────────
const GRENADE_COLORS = {
    Flashbang:    '#ffffaa', HEGrenade:   '#ff6633',
    SmokeGrenade: '#aaccaa', Molotov:     '#ff8800',
    Incendiary:   '#ff8800', Decoy:       '#aaaaff',
};

function drawGrenadeTails(currentTick) {
    if (!window.grenadeTrails) return;
    for (const trail of window.grenadeTrails.values()) {
        const points = trail.filter(
            p => p.tick <= currentTick && p.tick >= currentTick - grenadeLookback
        );
        if (points.length < 2) continue;
        const color = GRENADE_COLORS[points[0].type] || '#ffffff';
        ctx.save();
        ctx.lineJoin = 'round'; ctx.lineCap = 'round';
        for (let i = 1; i < points.length; i++) {
            const p0 = worldToCanvas(points[i-1].X, points[i-1].Y);
            const p1 = worldToCanvas(points[i].X,   points[i].Y);
            if (!isOnCanvas(p0) && !isOnCanvas(p1)) continue;
            const alpha = Math.max(0, 1 - (currentTick - points[i].tick) / grenadeLookback);
            ctx.beginPath(); ctx.moveTo(p0.x, p0.y); ctx.lineTo(p1.x, p1.y);
            ctx.strokeStyle = color; ctx.globalAlpha = alpha * 0.85;
            ctx.lineWidth = 2; ctx.stroke();
        }
        const head = points[points.length - 1];
        const hpos = worldToCanvas(head.X, head.Y);
        if (isOnCanvas(hpos)) {
            ctx.globalAlpha = 1;
            ctx.beginPath(); ctx.arc(hpos.x, hpos.y, 4, 0, Math.PI * 2);
            ctx.fillStyle = color; ctx.fill();
            ctx.strokeStyle = 'rgba(255,255,255,0.6)'; ctx.lineWidth = 1; ctx.stroke();
        }
        ctx.globalAlpha = 1; ctx.restore();
    }
}

// ─── Utility ──────────────────────────────────────────────────────────────
/**
 * Smokes, molotovs and how they meet, at true world-unit geometry.
 * @param {number} currentTick
 * A smoke is drawn as its real footprint - the game's own voxel fill on new
 * parses, a flood fill over the radar's floor on old ones - with HE holes and
 * bullet tunnels cut out; fire cells a smoke put out go out with a puff of
 * steam. Geometry and lifetimes come from UtilFXLogic (utilfx.logic.js); the
 * display duration is clamped to the real game values at load time.
 */
function drawUtility(currentTick) {
    const walkable = utilWalkable();
    const env = {
        tick: currentTick, toCanvas: worldToCanvas, scale: mapConfig.scale,
        he: allHE, shots: shotsNear(currentTick), walkable,
        coveredAt: UtilFX.coverageFn(allSmokes, walkable),
    };
    for (const smoke of allSmokes) {
        if (currentTick < smoke.start || currentTick > smoke.end) continue;
        if (!isOnCanvas(worldToCanvas(smoke.X, smoke.Y))) continue;
        UtilFX.drawSmoke(ctx, smoke, { ...env, label: true });
    }
    for (const inf of allInfernos) {
        if (currentTick < inf.start || currentTick > inf.end) continue;
        if (!isOnCanvas(worldToCanvas(inf.X, inf.Y))) continue;
        UtilFX.drawInferno(ctx, inf, env);
    }
    for (const f of allFizzles) {
        if (currentTick < f.tick || currentTick > f.tick + UtilFXLogic.FIZZLE_TICKS) continue;
        UtilFX.drawFizzle(ctx, f, env);
    }
}

// The radar's floor, for smokes on parses without voxel data. Upper radar
// only: on a layered map a lower-floor smoke would be flooded over the wrong
// floor's outline, so there it stays null and the fallback is a disc.
function utilWalkable() {
    if (!mapImageReady || MapLayersLogic.isLayered(mapName)) return null;
    return UtilFX.walkableFn(UtilFX.walkMask(mapImg), worldToCanvas);
}

// Shots recent enough to still hold a tunnel open (allShots is tick-sorted).
function shotsNear(tick) {
    const lo = tick - UtilFXLogic.TUNNEL_TICKS;
    let a = 0, b = allShots.length;
    while (a < b) { const m = (a + b) >> 1; if (allShots[m].tick < lo) a = m + 1; else b = m; }
    const out = [];
    for (let i = a; i < allShots.length && allShots[i].tick <= tick; i++) out.push(allShots[i]);
    return out;
}

// ─── HE Explosions ────────────────────────────────────────────────────────
function drawHEExplosions(currentTick) {
    for (const he of allHE) {
        const age = currentTick - he.tick;
        if (age < 0 || age > HE_FADE_TICKS) continue;
        const pos = worldToCanvas(he.X, he.Y);
        if (!isOnCanvas(pos)) continue;
        const t = age / HE_FADE_TICKS;
        const alpha = easeOut(1 - t);
        const r     = 10 + easeOut(t) * 38;
        ctx.beginPath(); ctx.arc(pos.x, pos.y, r, 0, Math.PI * 2);
        ctx.strokeStyle = `rgba(255,180,60,${alpha * 0.9})`; ctx.lineWidth = 3; ctx.stroke();
        ctx.beginPath(); ctx.arc(pos.x, pos.y, r * 0.6, 0, Math.PI * 2);
        ctx.fillStyle = `rgba(255,230,100,${alpha * 0.4})`; ctx.fill();
        if (age < 20) {
            ctx.fillStyle = `rgba(255,220,100,${alpha})`;
            ctx.font = 'bold 10px ' + FmtLogic.FONT_MONO;   // damage number
            ctx.textAlign = 'center';
            ctx.fillText('HE', pos.x, pos.y - r - 4);
            ctx.textAlign = 'left';
        }
    }
}

// Average a player's speed over a short backward-looking window ending at
// currentIdx, to smooth out per-tick velocity noise (footstep circle would
// otherwise visibly jitter frame to frame). Pure function of currentIdx, so
// it stays rewind-safe like drawPlayerTrails' own backward scan below.
/**
 * Player speed in units/s, averaged over nearby frames.
 * @param {string} name
 * @param {number} atIdx  index into sortedTicks
 * @returns {number} units/s; derived from position deltas because
 *   demoinfocs v5 exposes no velocity on Player.
 */
function smoothedSpeed(name, atIdx) {
    const start = Math.max(0, atIdx - FOOTSTEP_SMOOTH_WINDOW);
    let sum = 0, n = 0;
    for (let i = start; i <= atIdx; i++) {
        const rec = (matchData[sortedTicks[i]] || []).find(p => p.name === name);
        if (!rec || rec.speed == null || rec.health <= 0) continue;
        sum += rec.speed; n++;
    }
    return n ? sum / n : null;
}

// ─── Player trails ───────────────────────────────────────────────────────────
// Short movement trail per living player, built from the loaded tick window
// (matchData is keyed by tick). Gated behind the "Trails" display toggle.
function drawPlayerTrails(currentTick) {
    const start = Math.max(0, currentIdx - PLAYER_TRAIL_TICKS);
    ctx.save();
    ctx.lineWidth = 2; ctx.lineJoin = 'round'; ctx.lineCap = 'round';
    for (const player of matchData[sortedTicks[currentIdx]] || []) {
        if (hiddenPlayers.has(player.name)) continue;
        const col = player.side === 'ct' ? '#4a9eff' : '#ffaa22';
        let prev = null, drew = false;
        for (let i = start; i <= currentIdx; i++) {
            const rec = (matchData[sortedTicks[i]] || []).find(p => p.name === player.name);
            if (!rec || rec.health <= 0) { prev = null; continue; }
            const pt = worldToCanvas(rec.X, rec.Y);
            if (prev) {
                if (!drew) { ctx.beginPath(); ctx.moveTo(prev.x, prev.y); drew = true; }
                ctx.lineTo(pt.x, pt.y);
            }
            prev = pt;
        }
        if (drew) { ctx.strokeStyle = col; ctx.globalAlpha = 0.5; ctx.stroke(); }
    }
    ctx.globalAlpha = 1; ctx.restore();
}

// ─── Players ──────────────────────────────────────────────────────────────
/**
 * Draw every visible player for this frame.
 * @param {Array<Object>} players  tick records: {name, X, Y, Z, health, ...}
 * @param {number} currentTick
 * Skips hidden players and anything off-canvas, applies the multi-level fade,
 * then defers each marker to drawPlayerMarker().
 */
function drawPlayers(players, currentTick) {
    const firingPlayers = new Set();
    for (let i = allShots.length - 1; i >= 0; i--) {
        const s = allShots[i];
        if (s.tick > currentTick) continue;
        if (currentTick - s.tick > SPRAY_DURATION_TICKS) break;
        firingPlayers.add(s.player_name);
    }
    players.forEach(player => {
        if (hiddenPlayers.has(player.name)) return;
        const pos = worldToCanvas(player.X, player.Y);
        if (!isOnCanvas(pos)) return;
        // Multi-level maps: a player standing on the floor that is NOT on show
        // is faded rather than hidden - they are alive and about to matter, so
        // hiding them would make the replay lie. Always 1 on a flat map.
        //
        // Applied with ctx.filter rather than ctx.globalAlpha: the marker below
        // sets globalAlpha itself (the lock ring's pulse, the death cross), and
        // globalAlpha does not compose, so a value set here would simply be
        // overwritten. filter multiplies into every draw made while it is set.
        const lAlpha = layerAlpha(player.Z);
        ctx.save();
        if (lAlpha < 1) ctx.filter = `opacity(${Math.round(lAlpha * 100)}%)`;
        drawPlayerMarker(player, pos, currentTick, firingPlayers);
        ctx.restore();
    });
}

// One player's marker - lock ring, death cross or dot + direction + label.
// Lifted out of drawPlayers' loop body unchanged so the multi-level fade above
// can wrap the whole marker in one filter.
/**
 * One player's dot, facing cone, name and state ring.
 * @param {Object} player          tick record
 * @param {{x: number, y: number}} pos  base-space canvas coords
 * @param {number} currentTick
 * @param {Set<string>} firingPlayers  names shooting on this tick
 *
 * Split out of drawPlayers so the caller can wrap it in a ctx.filter for the
 * off-floor fade: this sets globalAlpha itself (lock-ring pulse, death cross)
 * and globalAlpha does not compose.
 */
function drawPlayerMarker(player, pos, currentTick, firingPlayers) {
        // Planting / defusing: a sweeping progress arc around the actor.
        //
        // Geometry and colours come from BombAction so this and the
        // analyser's ring are literally the same drawing. Radius 11 clears
        // the 7px player dot and still sits well inside the 16px lock ring
        // below, where a radius of 19 would crowd it.
        //
        // BombAction.drawRing sets no globalAlpha, because this function owns
        // it (lock-ring pulse, death cross) and the multi-level floor fade has
        // to use ctx.filter for exactly that reason.
        if (bombAction && bombAction.player === player.name && player.health > 0) {
            BombAction.drawRing(ctx, {
                x: pos.x, y: pos.y,
                kind: bombAction.kind, progress: bombAction.progress,
            });
        }
        // Locked (follow/POV) player gets a pulsing ring so it reads at a glance.
        if (player.name === lockedName && player.health > 0) {
            ctx.save();
            ctx.strokeStyle = '#ffd35c';
            ctx.globalAlpha = 0.6 + 0.4 * Math.sin(currentTick * 0.15);
            ctx.lineWidth = 2;
            ctx.beginPath(); ctx.arc(pos.x, pos.y, 16, 0, Math.PI * 2); ctx.stroke();
            ctx.restore();
        }
        // Dead players: draw a small × death marker where they fell (matches the
        // multi-round overlay) instead of hiding them.
        if (player.health <= 0) {
            const teamCol = player.side === 'ct' ? '#4a9eff' : '#ffaa22';
            ctx.save();
            ctx.strokeStyle = teamCol;
            ctx.globalAlpha = 0.8;
            ctx.lineWidth = 2;
            ctx.beginPath();
            ctx.moveTo(pos.x - 4, pos.y - 4); ctx.lineTo(pos.x + 4, pos.y + 4);
            ctx.moveTo(pos.x + 4, pos.y - 4); ctx.lineTo(pos.x - 4, pos.y + 4);
            ctx.stroke();
            ctx.restore();
            ctx.globalAlpha = 1;
            return;
        }
        const isCT      = player.side === 'ct';
        const baseColor = isCT ? '#4a9eff' : '#ffaa22';
        let intensity   = 0;
        if (player.flash_duration > 0)
            intensity = Math.pow(Math.min(player.flash_duration / 2.5, 1.0), 0.8);
        let activeColor = baseColor;
        if (intensity > 0) {
            const r = isCT ? 74 : 255, g = isCT ? 158 : 170, b = isCT ? 255 : 34;
            activeColor = `rgb(${Math.round(r+(255-r)*intensity)},${Math.round(g+(255-g)*intensity)},${Math.round(b+(255-b)*intensity)})`;
        }
        // Movement audibility: a circle at the real hearing range (world units
        // / mapConfig.scale, same convention as the utility radii) whenever
        // the player's smoothed ground speed is near/above CS2's
        // silent-movement cutoff. Radius and fade come from the shared
        // audibility model (static/sound.logic.js); the non-movement sounds
        // that model also covers - gunfire, detonations, molotov ignition, the
        // bomb - are drawn once per frame in drawSoundEvents(), not per player.
        // The circle is the widest slice of a sphere: while a player is locked
        // it shrinks to what THAT player can hear at their height, and with
        // nobody locked it stays the full equator (see drawSoundRing).
        const mv = display.sound ? SoundLogic.movement(smoothedSpeed(player.name, currentIdx)) : null;
        if (mv) drawSoundRing(pos.x, pos.y, mv.radius, mv.kind, mv.alpha, player.Z, listenerZ());
        if (firingPlayers.has(player.name)) drawSpray(pos, activeColor, player.yaw);
        ctx.beginPath();
        ctx.arc(pos.x, pos.y, 13 + intensity * 5, 0, Math.PI * 2);
        ctx.fillStyle = intensity > 0
            ? `rgba(255,255,255,${intensity * 0.35})`
            : (isCT ? 'rgba(74,158,255,0.15)' : 'rgba(255,170,34,0.15)');
        ctx.fill();
        ctx.beginPath(); ctx.arc(pos.x, pos.y, 7, 0, Math.PI * 2);
        ctx.fillStyle   = activeColor; ctx.fill();
        ctx.strokeStyle = intensity > 0.4 ? 'white' : 'rgba(255,255,255,0.85)';
        ctx.lineWidth   = 1.5 + intensity * 1.5; ctx.stroke();
        // ── Direction triangle ──────────────────────────────────────────────
        if (player.yaw != null) {
            const yawRad   = (-player.yaw) * (Math.PI / 180);
            const circleR  = 7;          // matches the arc radius above
            const tipDist  = circleR + 5; // tip of triangle beyond circle edge
            const baseHalf = 3.5;        // half-width of triangle base on circle edge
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
            ctx.fillStyle   = activeColor;
            ctx.strokeStyle = intensity > 0.4 ? 'white' : 'rgba(255,255,255,0.85)';
            ctx.lineWidth   = 1;
            ctx.fill();
            ctx.stroke();
            ctx.restore();
        }
        // ────────────────────────────────────────────────────────────────────
        ctx.fillStyle   = 'white';
        ctx.font        = 'bold 11px ' + FmtLogic.FONT_NARROW;   // player name
        ctx.shadowColor = 'rgba(0,0,0,0.95)'; ctx.shadowBlur = 4;
        ctx.fillText(player.name, pos.x + 10, pos.y + 4);
        ctx.shadowBlur  = 0;
}

function drawSpray(pos, color, yaw) { Match2D.drawSpray(ctx, pos, color, yaw); }

// ─── Flash Overlay ────────────────────────────────────────────────────────
function drawFlashOverlay(currentTick) {
    const MAX_VISUAL_RADIUS = 50;
    const FLASH_FADE_TICKS  = TICKRATE * 1.5;
    for (const f of allFlashes) {
        const age = currentTick - f.tick;
        if (age < 0 || age > FLASH_FADE_TICKS) continue;
        const pos           = worldToCanvas(f.X, f.Y);
        if (!isOnCanvas(pos)) continue;
        const currentRadius = MAX_VISUAL_RADIUS * (0.4 + 0.6 * easeOut(Math.min(age / 10, 1)));
        const baseAlpha     = easeOut(1 - age / FLASH_FADE_TICKS);
        const alpha         = baseAlpha * (0.85 + Math.sin(age * 0.04) * 0.15);
        const grad = ctx.createRadialGradient(pos.x, pos.y, 0, pos.x, pos.y, currentRadius);
        grad.addColorStop(0,   `rgba(255,255,255,${alpha})`);
        grad.addColorStop(0.5, `rgba(235,245,255,${alpha * 0.5})`);
        grad.addColorStop(1,   `rgba(200,230,255,0)`);
        ctx.beginPath(); ctx.arc(pos.x, pos.y, currentRadius, 0, Math.PI * 2);
        ctx.fillStyle = grad; ctx.fill();
        if (age < 20) {
            ctx.beginPath(); ctx.arc(pos.x, pos.y, currentRadius * 0.2, 0, Math.PI * 2);
            ctx.fillStyle = `rgba(255,255,255,${(1 - age / 20) * 0.9})`;
            ctx.shadowBlur = 15; ctx.shadowColor = 'white'; ctx.fill(); ctx.shadowBlur = 0;
        }
        if (age < 45) {
            ctx.globalAlpha = baseAlpha;
            ctx.fillStyle   = 'white';
            ctx.font        = 'bold 10px ' + FmtLogic.FONT_MONO;   // damage number
            ctx.textAlign   = 'center';
            ctx.fillText('FLASH', pos.x, pos.y - currentRadius - 8);
            ctx.globalAlpha = 1; ctx.textAlign = 'left';
        }
    }
}

// ─── Sidebar ──────────────────────────────────────────────────────────────
// Buy-strength thresholds: green = full buy money, yellow = force, red = eco.
function moneyClass(m) {
    if (m >= 4000) return 'money-full';
    if (m >= 1500) return 'money-force';
    return 'money-eco';
}
const formatMoney = FmtLogic.money;

// Damage-flash timing on the health bar. Long enough to notice mid-playback,
// short enough that consecutive hits in one spray don't stack into a smear.
//
// The 700ms version was a flick rather than a fade: at 1x the ghost had come
// and gone before the eye finished moving to the row that changed, which reads
// as a flicker instead of as damage. 1.6s was still gone too quickly to follow
// during playback; it runs over 3s now, and the ghost starts partly
// transparent so the effect is a wash rather than a red bar briefly replacing
// the health bar.
const HP_FLASH_MS = 3000;
// The ghost holds its tint, then drops away at the end (ease-in), instead of
// starting to disappear the instant it appears (ease-out). The shrink keeps
// ease-out - the travel should be quick and the landing gentle.
const HP_FLASH_SHRINK_EASE = 'cubic-bezier(.22,.61,.36,1)';
const HP_FLASH_FADE_EASE = 'ease-in';
// Peak opacity of the ghost. Below 1 so the bar underneath still reads through
// it and the flash never looks like a state change.
const HP_FLASH_ALPHA = 0.62;

/**
 * Write one team's sidebar, updating rows IN PLACE.
 *
 * @param {HTMLElement} container  team list element; owns `_rosterKey`/`_rows`
 * @param {Array<Object>} players  this frame's tick records for the team
 * @param {string} color           team colour, for the dot and name
 * @param {Object} stats           name -> {kills, deaths, assists}
 * @param {HTMLElement} moneyEl    team-total money element
 *
 * Rows are rebuilt ONLY when the roster changes (new round, disconnect);
 * otherwise every field is written onto the existing nodes through the
 * write-only-if-changed helpers. Do not replace this with an innerHTML
 * rebuild - this runs up to 60×/s, and destroying rows breaks two things:
 * a click needs its mousedown and mouseup on the same element (follow-lock
 * stops working during playback), and nothing can animate across frames
 * (the damage flash below depends on it).
 */
function updateSidebar(container, players, color, stats, moneyEl) {
    const key = players.map(p => p.name).join('\u0000');
    if (container._rosterKey !== key) {
        container._rosterKey = key;
        container._rows = new Map();
        container.innerHTML = '';
        players.forEach(p => {
            const row = document.createElement('div');
            row.className = 'player-row';
            row.dataset.name = p.name;
            row.title = 'Click to lock/follow \u00b7 eye = show/hide on map';
            // Compact card: (1) the name over the health bar -
            // the bar is the line's background - with the HP number, (2) K/D/A
            // and money, (3) the loadout, which a dead player's card drops.
            row.innerHTML = `
            <div class="player-line1">
                <div class="hp-bar-wrap">
                    <div class="hp-bar-ghost"></div>
                    <div class="hp-bar"></div>
                    <div class="hp-mark"></div>
                </div>
                <div class="player-dot"></div>
                <span class="player-name"></span>
                <span class="player-hp"></span>
                <span class="player-vis" title="Show/hide on map"></span>
            </div>
            <div class="player-line2">
                <span class="player-kda"><span class="kda-k"></span><span class="kda-sep">/</span><span class="kda-d"></span><span class="kda-sep">/</span><span class="kda-a"></span></span>
                <span class="player-money"></span>
            </div>
            <div class="player-equip">
                <span class="equip-tags"></span>
            </div>`;
            container.appendChild(row);
            container._rows.set(p.name, {
                row,
                dot:   row.querySelector('.player-dot'),
                name:  row.querySelector('.player-name'),
                vis:   row.querySelector('.player-vis'),
                k:     row.querySelector('.kda-k'),
                d:     row.querySelector('.kda-d'),
                a:     row.querySelector('.kda-a'),
                hp:    row.querySelector('.player-hp'),
                bar:   row.querySelector('.hp-bar'),
                ghost: row.querySelector('.hp-bar-ghost'),
                mark:  row.querySelector('.hp-mark'),
                money: row.querySelector('.player-money'),
                equip: row.querySelector('.equip-tags'),
                lastHp: null,
                flashUntil: 0,
            });
        });
    }

    const now = performance.now();
    let teamMoney = 0, hasMoney = false;
    players.forEach(p => {
        const r = container._rows.get(p.name);
        if (!r) return;
        const hp = Math.max(0, p.health);
        const dead = hp <= 0;
        const st = stats[p.name] || { kills: 0, deaths: 0, assists: 0 };
        if (p.money != null) { teamMoney += p.money; hasMoney = true; }

        setClass(r.row, 'locked', p.name === lockedName);
        setClass(r.row, 'dead', dead);
        setClass(r.row, 'hidden-player', hiddenPlayers.has(p.name));
        setStyle(r.dot, 'background', dead ? '#333' : color);
        setText(r.name, p.name);
        setStyle(r.name, 'color', dead ? '#445' : 'inherit');
        setText(r.vis, hiddenPlayers.has(p.name) ? '\ud83d\udeab' : '\ud83d\udc41');
        setStyle(r.k, 'color', color);
        setText(r.k, st.kills); setText(r.d, st.deaths); setText(r.a, st.assists);
        setText(r.hp, hp);
        setClass(r.hp, 'dead', dead);
        setStyle(r.bar, 'width', hp + '%');
        setStyle(r.bar, 'background', color);

        // ── Damage flash ───────────────────────────────────────────────────
        // On a drop in health: the ghost is planted at the OLD health with no
        // transition, a marker line is drawn at the NEW health, and then the
        // ghost is released to shrink down to the marker. So the eye sees how
        // much was taken and where it landed, then both disappear.
        //
        // Health going UP (a seek backwards, a new round, a medishot) is not
        // damage and is applied silently.
        if (r.lastHp != null && hp < r.lastHp) {
            r.ghost.style.transition = 'none';
            r.ghost.style.width = r.lastHp + '%';
            r.ghost.style.opacity = String(HP_FLASH_ALPHA);
            r.mark.style.left = hp + '%';
            r.mark.style.opacity = String(HP_FLASH_ALPHA);
            // Force a reflow so the browser sees the from-value before the
            // to-value; without it both writes coalesce and nothing animates.
            void r.ghost.offsetWidth;
            r.ghost.style.transition = `width ${HP_FLASH_MS}ms ${HP_FLASH_SHRINK_EASE},`
                + ` opacity ${HP_FLASH_MS}ms ${HP_FLASH_FADE_EASE}`;
            r.ghost.style.width = hp + '%';
            r.ghost.style.opacity = '0';
            r.mark.style.transition = `opacity ${HP_FLASH_MS}ms ${HP_FLASH_FADE_EASE}`;
            r.mark.style.opacity = '0';
            r.flashUntil = now + HP_FLASH_MS;
        } else if (r.lastHp != null && hp > r.lastHp && now > r.flashUntil) {
            // Cancel a stale flash rather than letting it finish over a bar
            // that has since jumped elsewhere.
            r.ghost.style.transition = 'none';
            r.ghost.style.opacity = '0';
            r.mark.style.opacity = '0';
        }
        r.lastHp = hp;

        setText(r.money, p.money != null ? formatMoney(p.money) : '');
        // Money survives death (it matters for the next buy), so it sits on the
        // stats row - not on the loadout row that gets dimmed for dead players.
        setAttr(r.money, 'class', 'player-money' + (p.money != null ? ' ' + moneyClass(p.money) : ''));

        setClass(r.equip, 'dead', dead);
        setHtml(r.equip, buildEquipTags(p));
    });
    if (moneyEl) moneyEl.innerText = hasMoney ? formatMoney(teamMoney) : '';
}

// Write-only-if-changed helpers. At 60fps the sidebar is otherwise re-laying
// out text that has not moved; more importantly, rewriting innerHTML that is
// already correct would restart the equipment icons' decode every frame.
function setText(el, v) { const t = String(v); if (el.textContent !== t) el.textContent = t; }
function setHtml(el, v) { if (el._html !== v) { el._html = v; el.innerHTML = v; } }
function setStyle(el, prop, v) { if (el.style[prop] !== v) el.style[prop] = v; }
function setClass(el, cls, on) { if (el.classList.contains(cls) !== !!on) el.classList.toggle(cls, !!on); }
function setAttr(el, name, v) { if (el.getAttribute(name) !== v) el.setAttribute(name, v); }

// Render equipment as FIXED slots so each weapon class always sits in the same
// place on every row and never reshuffles as the demo plays. Empty slots get a
// dim placeholder. The weapon the player is actively holding at the current tick
// gets a subtle glow (the `active` class → box-shadow in CSS).
function buildEquipTags(player) {
    const activeRaw = (player.active_weapon || '').toLowerCase();
    const inv = new Set((Array.isArray(player.inventory) ? player.inventory : [])
        .map(w => (w || '').toLowerCase()));
    if (activeRaw) inv.add(activeRaw);

    // Real equipment icon (static/assets/equipment/) when present, else the text
    // label - the fixed-slot layout is identical either way.
    const equipIcon = (key) => (key && window.Assets && Assets.available()) ? Assets.url('equipment', key) : null;
    const slot = (cls, label, active, empty, title, iconKey) => {
        let inner = label;
        if (!empty) {
            const u = equipIcon(iconKey);
            if (u) inner = `<img class="equip-ico" src="${u}" alt="${label}">`;
        }
        return `<span class="equip-tag ${cls}${active ? ' active' : ''}${empty ? ' slot-empty' : ''}"${title ? ` title="${title}"` : ''}>${inner}</span>`;
    };

    // First inventory item matching any of the given classes (fixed scan order).
    const findFirst = (...classes) => {
        for (const item of inv) {
            if (classes.includes(classifyWeapon(item))) return item;
        }
        return null;
    };

    const tags = [];

    // Slot 1 - primary (rifle / sniper / heavy / smg)
    const primary = findFirst('rifle', 'sniper', 'heavy', 'smg');
    tags.push(primary
        ? slot(`${classifyWeapon(primary)} slot-primary`, formatWeaponLabel(primary), primary === activeRaw, false, formatWeaponFeed(primary), primary)
        : slot('slot-primary slot-empty', '-', false, true));

    // Slot 2 - pistol
    const pistol = findFirst('pistol');
    tags.push(pistol
        ? slot('pistol slot-pistol', formatWeaponLabel(pistol), pistol === activeRaw, false, formatWeaponFeed(pistol), pistol)
        : slot('slot-pistol slot-empty', '-', false, true));

    // Slot 3 - armor (kevlar / kevlar+helmet). Old chunks lack the field;
    // armor stays undefined there and the slot renders as an empty placeholder.
    const hasArmor = (player.armor ?? 0) > 0;
    tags.push(hasArmor
        ? slot('armor slot-armor', player.helmet ? 'K+H' : 'KEV', false, false, player.helmet ? 'Kevlar + Helmet' : 'Kevlar', player.helmet ? 'armor_helmet' : 'kevlar')
        : slot('slot-armor slot-empty', '-', false, true));

    // Slots 4-7 - grenades (always shown; dim placeholder when not held).
    // The first nade slot carries `nade-first` to open a visual gap between
    // the gun/armor group and the utility group.
    const NADE_SLOTS = [
        { keys: ['weapon_smokegrenade'],                 label: 'SMK', title: 'Smoke' },
        { keys: ['weapon_flashbang'],                    label: 'FL',  title: 'Flashbang' },
        { keys: ['weapon_hegrenade'],                    label: 'HE',  title: 'HE Grenade' },
        { keys: ['weapon_molotov', 'weapon_incgrenade'], label: 'MOL', title: 'Molotov / Incendiary' },
    ];
    NADE_SLOTS.forEach((s, i) => {
        const held   = s.keys.find(k => inv.has(k)) || null;
        const active = held != null && held === activeRaw;
        tags.push(slot(`util slot-nade${i === 0 ? ' nade-first' : ''}`, s.label, active, held == null, s.title, held || s.keys[0]));
    });

    // One reserved trailing "carry" slot so EVERY row is the same width (the box
    // never resizes as loadouts change): defuse kit (CT) or C4 (T) or an empty
    // placeholder. A player can hold at most one of the two, so a single slot
    // covers both.
    if (player.defuse_kit)   tags.push(slot('kit slot-carry', 'KIT', false, false, 'Defuse Kit', 'defuser'));
    else if (player.has_c4)  tags.push(slot('bomb slot-carry', 'C4', activeRaw === 'weapon_c4', false, 'C4', 'weapon_c4'));
    else                     tags.push(slot('slot-carry slot-empty', '', false, true));

    return tags.join('');
}

// ─── Player Stats (K/D/A) ─────────────────────────────────────────────────
function computeStats(currentTick) {
    const stats = {}; // name -> {kills, deaths, assists}
    const ensure = name => { if (name && !stats[name]) stats[name] = {kills:0, deaths:0, assists:0}; };
    for (const k of allKills) {
        if (k.tick > currentTick) break;
        ensure(k.attacker_name);  if (k.attacker_name) stats[k.attacker_name].kills++;
        ensure(k.victim_name);    if (k.victim_name)   stats[k.victim_name].deaths++;
        ensure(k.assister_name);  if (k.assister_name) stats[k.assister_name].assists++;
    }
    return stats;
}

// The kill feed is drawn on the canvas itself (top-right) by
// static/killfeed.js - see the KillFeed.draw() call in render(), which runs in
// screen space after Viewport.clear() so the feed does not pan or zoom with
// the map.

// ─── Playback ─────────────────────────────────────────────────────────────
function animate(timestamp) {
    if (!isPlaying) return;
    // Pace by the real tick distance to the next stored snapshot so playback is
    // real-time regardless of snapshot rate (JSON chunks: 64 Hz; v2: 32 Hz).
    // Clamp the delta so gaps between rounds/chunks skip in ≤0.25 s instead of
    // stalling for the gap's real duration.
    //
    // The clock advances by each consumed interval (`lastFrameTime +=`), and
    // several snapshots may be consumed in one frame. Resetting to
    // `timestamp` and advancing at most one snapshot per frame would drop the
    // remainder every time: 32 Hz snapshots on a 60 Hz display would run ~7%
    // slow, ~11% at 144 Hz, and 2x at 60 Hz could never exceed one snapshot a
    // frame.
    // Same fix as instantreplay.js; MAX_CATCHUP_FRAMES resyncs after a stall
    // (a backgrounded tab) instead of fast-forwarding through it.
    const MAX_CATCHUP_FRAMES = 8;
    const intervalAt = i => {
        let dtTicks = Number(sortedTicks[i + 1]) - Number(sortedTicks[i]);
        if (!(dtTicks >= 1)) dtTicks = 1;
        if (dtTicks > TICKRATE / 4) dtTicks = TICKRATE / 4;
        return (dtTicks / TICKRATE) * 1000 / speedMult;
    };
    if (currentIdx >= sortedTicks.length - 1) {
        pause();
        return;
    }
    let advanced = 0;
    while (currentIdx < sortedTicks.length - 1) {
        const interval = intervalAt(currentIdx);
        if (timestamp - lastFrameTime < interval) break;
        currentIdx++;
        lastFrameTime += interval;
        if (++advanced >= MAX_CATCHUP_FRAMES) { lastFrameTime = timestamp; break; }
    }
    if (advanced) {
        if (chunkIndex.length > 0 && sortedTicks.length - 1 - currentIdx < 64) {
            const nextTick = Number(sortedTicks[currentIdx]);
            ensureChunksForTick(nextTick).catch(e => console.error('Chunk load error:', e));
        }
        render();
    }
    requestAnimationFrame(animate);
}

// ─── Pan / zoom + follow lock ────────────────────────────────────────────────
// Wheel = zoom at cursor, drag = pan, double-click = reset. While paused the
// render loop is idle, so re-render on change; while playing the next frame
// picks it up anyway. Clamped so the map can't be zoomed out past fit or panned
// off-frame (viewport.logic.js).
panZoom = Viewport.bindPanZoom(canvas, view, () => {
    // The annotation overlay is a separate canvas that does NOT repaint with
    // playback, so it has to be told when the view moves under it.
    if (telestrator) telestrator.redraw();
    if (!isPlaying) render();
});

// Follow/POV lock: keep the locked player centred each frame (zoom still works).
function applyLockFollow() {
    if (!lockedName) return;
    const recs = matchData && matchData[sortedTicks[currentIdx]];
    const lp = recs && recs.find(p => p.name === lockedName);
    if (!lp) return;
    const b = worldToCanvas(lp.X, lp.Y);
    view.tx = canvas.width / 2 - b.x * view.scale;
    view.ty = canvas.height / 2 - b.y * view.scale;
    ViewportLogic.clampPan(view, canvas.width, canvas.height);
}

function setLock(name) {
    lockedName = (name && name !== lockedName) ? name : null;
    if (lockedName && view.scale < 2.5) view.scale = 3;   // zoom in on first lock
    if (!lockedName) ViewportLogic.reset(view);           // release → back to full map
    document.body.classList.toggle('locked', !!lockedName);
    buildTimelineHighlights();                            // refresh per-player highlights
    if (clipPanelRefresh) clipPanelRefresh();             // the clip POV follows the lock
    render();
}

// Click (not drag) on a player dot toggles the lock on that player.
//
// The hit test runs against the frame that was on screen when the button went
// DOWN, not the one showing when the click resolves. During playback those are
// different frames and the dot has moved several pixels between them, so
// clicking a moving player mostly missed - which is why locking appeared to
// work only while paused.
let pressIdx = null;
canvas.addEventListener('pointerdown', (ev) => {
    if (ev.button === 0) pressIdx = currentIdx;
});
canvas.addEventListener('click', (ev) => {
    if (panZoom && panZoom.didDrag()) return;             // ignore the click ending a pan
    const idx = pressIdx != null ? pressIdx : currentIdx;
    pressIdx = null;
    const recs = matchData && matchData[sortedTicks[idx]];
    if (!recs) return;
    const p = Viewport.eventToCanvas(canvas, ev);
    const base = ViewportLogic.screenToBase(view, p.x, p.y);
    let best = null, bestD = 18 / view.scale;             // ~18 screen px hit radius
    for (const rec of recs) {
        if (rec.health <= 0) continue;
        const b = worldToCanvas(rec.X, rec.Y);
        const d = Math.hypot(b.x - base.x, b.y - base.y);
        if (d < bestD) { bestD = d; best = rec.name; }
    }
    if (best) setLock(best);
    else if (lockedName) setLock(null);      // click empty space → unlock
});

// Sidebar: click a row to lock/follow; click its eye to opt the player in/out.
function toggleHidden(name) {
    if (!name) return;
    if (hiddenPlayers.has(name)) hiddenPlayers.delete(name); else hiddenPlayers.add(name);
    if (!isPlaying) render();
}
function onSidebarClick(e) {
    if (e.button !== undefined && e.button !== 0) return;
    const row = e.target.closest('.player-row');
    if (!row) return;
    if (e.target.closest('.player-vis')) toggleHidden(row.dataset.name);
    else setLock(row.dataset.name);
}
// pointerdown, not click. Rows are now updated in place rather than rebuilt
// (see updateSidebar), so `click` would work again - but pointerdown is also
// simply the right event for a control whose target is a moving target, and it
// keeps this correct if the rows ever go back to being re-created.
[team1List, team2List].forEach(c => c && c.addEventListener('pointerdown', onSidebarClick));

// ── Display controls: utility/trails toggles, utility-time, telestration ──────
(function bindDisplayControls() {
    const on = (id, ev, fn) => { const el = document.getElementById(id); if (el) el.addEventListener(ev, fn); };
    on('opt-util',      'change', (e) => { display.util      = e.target.checked; if (!isPlaying) render(); });
    on('opt-trails',    'change', (e) => { display.trails    = e.target.checked; if (!isPlaying) render(); });
    on('opt-sound',     'change', (e) => { display.sound     = e.target.checked; if (!isPlaying) render(); });
    on('opt-drops',     'change', (e) => { display.drops     = e.target.checked; if (!isPlaying) render(); });
    on('opt-bomb',      'change', (e) => { display.bomb      = e.target.checked; if (!isPlaying) render(); });
    // Freeze time changes where a round click lands AND where the band starts.
    on('opt-freeze',    'change', (e) => {
        display.freeze = e.target.checked;
        if (bandRound >= 0) setBandRound(bandRound);
        if (!isPlaying) render();
    });
    const layerBox = document.getElementById('layer-box');
    if (layerBox) layerBox.addEventListener('click', (e) => {
        const btn = e.target.closest('[data-layer]');
        if (!btn) return;
        layerMode = btn.dataset.layer;
        // Manual choices take effect immediately; 'auto' re-resolves on the
        // next frame, which render() does for us.
        shownLayer = MapLayersLogic.resolve(mapName, layerMode,
            matchData ? (matchData[sortedTicks[currentIdx]] || []) : [], shownLayer);
        updateLayerButtons();
        render();
    });
    updateLayerButtons();
    on('util-time',  'input',  (e) => {
        grenadeLookback = +e.target.value;
        const lbl = document.getElementById('util-time-val');
        if (lbl) lbl.textContent = (grenadeLookback / TICKRATE).toFixed(1) + 's';
        if (!isPlaying) render();
    });
    // HUD size. The slider carries whole percents; hudScale is the multiplier.
    const hudScaleEl  = document.getElementById('hud-scale');
    const hudScaleLbl = document.getElementById('hud-scale-val');
    const paintHudScaleLabel = () => {
        if (hudScaleLbl) hudScaleLbl.textContent = Math.round(hudScale * 100) + '%';
    };
    // Reflect the persisted value into the control before wiring it, or a
    // remembered 140% would show a slider sitting at 100.
    if (hudScaleEl) hudScaleEl.value = Math.round(hudScale * 100);
    paintHudScaleLabel();
    on('hud-scale', 'input', (e) => {
        hudScale = (+e.target.value) / 100;
        paintHudScaleLabel();
        try { localStorage.setItem(HUD_SCALE_KEY, String(hudScale)); } catch (err) { /* storage blocked - the session still works */ }
        if (!isPlaying) render();
    });

    // Telestration overlay (analytical drawing). Tool buttons toggle the active
    // tool; when none is active the overlay is click-through so pan/zoom works.
    const drawEl = document.getElementById('drawCanvas');
    if (drawEl && window.Telestration) {
        // Share the map's pan/zoom so annotations are pinned to the map
        // rather than to the screen (static/telestration.js).
        telestrator = Telestration.create(drawEl, { getView: () => view });
        document.querySelectorAll('.tele-tool').forEach(btn => btn.addEventListener('click', () => {
            const next = telestrator.getTool() === btn.dataset.tool ? null : btn.dataset.tool;
            telestrator.setTool(next);
            document.querySelectorAll('.tele-tool').forEach(b => b.classList.toggle('active', b === btn && !!next));
        }));
        on('tele-color', 'input', (e) => telestrator.setColor(e.target.value));
        on('btn-tele-clear', 'click', () => telestrator.clear());
    }
})();

// ─── Controls ─────────────────────────────────────────────────────────────
// One Play/Pause toggle (Space). Stop is gone: ⏮ goes back to the round's start.
function setPlayingUI(on) {
    const b = document.getElementById('btnPlay');
    if (!b) return;
    b.classList.toggle('active', on);
    b.textContent = on ? '❚❚' : '▶';
    b.title = on ? 'Pause (Space)' : 'Play (Space)';
}
function play() {
    if (isPlaying || !matchData) return;
    isPlaying = true;
    setPlayingUI(true);
    lastFrameTime = performance.now();
    requestAnimationFrame(animate);
}
function pause() {
    isPlaying = false;
    setPlayingUI(false);
}
function togglePlay() { if (isPlaying) pause(); else play(); }
document.getElementById('btnPlay').onclick = togglePlay;
timeline.oninput = async e => {
    await seekToGlobalFrame(parseInt(e.target.value));
};
document.querySelectorAll('.speed-btn').forEach(btn => {
    btn.onclick = function () {
        speedMult = parseFloat(this.dataset.speed);
        document.querySelectorAll('.speed-btn').forEach(b => b.classList.remove('active'));
        this.classList.add('active');
    };
});

// ─── Display & Draw popover ────────────────────────────────────────────────
// Off the control bar rather than stacked under Team 2's roster, so it never
// competes with the roster for the map's height budget (see .dd-popover).
(function () {
    const btn = document.getElementById('btnDisplayDraw');
    const pop = document.getElementById('dd-popover');
    if (!btn || !pop) return;
    const close = () => { pop.style.display = 'none'; btn.classList.remove('active'); };
    const open  = () => { pop.style.display = ''; btn.classList.add('active'); };
    btn.onclick = (e) => {
        e.stopPropagation();
        if (pop.style.display === 'none') open(); else close();
    };
    // Click anywhere outside the popover (and its own toggle) closes it.
    document.addEventListener('click', (e) => {
        if (pop.style.display !== 'none' && !pop.contains(e.target) && e.target !== btn) close();
    });
    document.addEventListener('keydown', (e) => { if (e.key === 'Escape') close(); });
    // A resize can leave the popover mis-anchored relative to its wrapper's
    // new position (e.g. a responsive tier change) - closing is simpler and
    // safer than trying to re-clamp it.
    window.addEventListener('resize', close);
})();

// ─── Skip ±5 s (Shift: 15 s) and previous / next round ───────────────────
const SKIP_TICKS      = 5  * TICKRATE;
const SKIP_LONG_TICKS = 15 * TICKRATE;

const playheadTick = () => Number(sortedTicks[currentIdx]);

// From the playhead, not the slider: the slider is clamped to the band's
// round, so in freeze time (not shown) its value is not where playback is.
async function skipByTicks(deltaTicks) {
    if (!globalTicks.length) return;
    const t = playheadTick();
    if (!Number.isFinite(t)) return;
    await seekToGlobalFrame(TimelineLogic.indexOfTick(tickNums(), t + deltaTicks));
}
const skipSize = e => (e && e.shiftKey ? SKIP_LONG_TICKS : SKIP_TICKS);
document.getElementById('btnSkipBack').onclick = e => skipByTicks(-skipSize(e));
document.getElementById('btnSkipFwd').onclick  = e => skipByTicks(+skipSize(e));

// ⏮: back to this round's start; pressed again within 2 s of it, the round before.
function prevRound() {
    if (bandRound < 0) return;
    const t = playheadTick();
    const intoRound = t - roundJumpTick(allRounds[bandRound]);
    jumpToRound(intoRound > 2 * TICKRATE || bandRound === 0 ? bandRound : bandRound - 1);
}
function nextRound() {
    if (bandRound + 1 < allRounds.length) jumpToRound(bandRound + 1);
}
document.getElementById('btnPrevRound').onclick = prevRound;
document.getElementById('btnNextRound').onclick = nextRound;

// ─── Rosters beside the map: hide / show (⇔ Rosters, H) ───────────────────
// A per-user preference like hudScale, so it persists; storage failing just
// means it starts shown.
const ROSTERS_KEY = 'cs2viewer.rostersHidden';
function setRostersHidden(hidden, save) {
    const row = document.querySelector('.main-layout');
    if (!row) return;
    row.classList.toggle('rosters-hidden', hidden);
    const b = document.getElementById('btnRosters');
    if (b) { b.classList.toggle('active', hidden); b.setAttribute('aria-pressed', String(hidden)); }
    if (save) {
        try { localStorage.setItem(ROSTERS_KEY, hidden ? '1' : '0'); }
        catch (err) { /* storage blocked - the toggle still works this session */ }
    }
    window.__fitView?.refresh();
}
function toggleRosters() {
    const row = document.querySelector('.main-layout');
    setRostersHidden(!(row && row.classList.contains('rosters-hidden')), true);
}
document.getElementById('btnRosters').onclick = toggleRosters;
document.getElementById('btnBandRound').onclick = () => setBandMode('round', true);
document.getElementById('btnBandMatch').onclick = () => setBandMode('match', true);
setBandMode(bandMode, false);
try { setRostersHidden(localStorage.getItem(ROSTERS_KEY) === '1', false); }
catch (err) { /* storage blocked - rosters stay shown */ }

// ─── Keyboard ─────────────────────────────────────────────────────────────
// Space play/pause · ←/→ 5 s (Shift 15 s) · [ ] previous/next round ·
// H rosters · M round / match timeline. Never while typing (the clip name), and never with a modifier;
// the clip panel's own I / O keys are untouched.
document.addEventListener('keydown', (e) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const t = e.target;
    if (t && t !== timeline && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
    switch (e.key) {
        case ' ':          e.preventDefault(); togglePlay(); break;
        case 'ArrowLeft':  e.preventDefault(); skipByTicks(-skipSize(e)); break;
        case 'ArrowRight': e.preventDefault(); skipByTicks(+skipSize(e)); break;
        case '[':          prevRound(); break;
        case ']':          nextRound(); break;
        case 'h': case 'H': toggleRosters(); break;
        case 'm': case 'M': setBandMode(bandMode === 'match' ? 'round' : 'match', true); break;
        default: return;
    }
});

// ─── Jump into the real demo ─────────────────────────────────────────────
// Opens the original .dem in CS2 at whatever tick is on screen, spectating
// the followed/POV-locked player when there is one (click a dot or a sidebar
// row to lock) - otherwise CS2 opens there in free-roam.
document.getElementById('btnOpenCS2').onclick = function () {
    const tick = Number(sortedTicks[currentIdx]);
    if (!Number.isFinite(tick)) return;
    DemoJump.launch({ match: matchFile, tick, focusPlayer: lockedName || '', button: this });
};

// ─── Custom clips ─────────────────────────────────────────────────────────
// Mark in / mark out on the timeline, follow a player for the POV, save the
// window by name; "Save & record" also records it through the same HLAE
// pipeline every moment row uses. The saved list sits under the controls
// (static/customclips.js), shared with the match page's Highlights tab.
let clipPanelRefresh = null;    // called by setLock: the POV follows the lock
(function () {
    const btn = document.getElementById('btnClip');
    const pop = document.getElementById('clip-popover');
    const listEl = document.getElementById('my-clips-list');
    if (!btn || !pop || !listEl || !matchFile || typeof CustomClips === 'undefined') return;
    const info = document.getElementById('clip-mark-info');
    const nameEl = document.getElementById('clip-name');
    const msg = document.getElementById('clip-pop-msg');
    const saveBtn = document.getElementById('btnClipSave');
    const saveRecBtn = document.getElementById('btnClipSaveRec');
    const esc = FmtLogic.esc;
    let markIn = null, markOut = null;

    const clips = CustomClips.mount(listEl, {
        matchFile, idPrefix: 'vc', actions: ['record', 'demo', 'delete'],
        onChange: rows => { document.getElementById('my-clips').style.display = rows.length ? '' : 'none'; },
    });
    clips.load().catch(() => {});   // no list is not worth an error on the replay page

    // A saved clip's name or round tag seeks the replay to its start.
    listEl.addEventListener('click', (e) => {
        if (!e.target.closest('.m-label, .m-round')) return;
        const row = clips.rowOf(e.target);
        if (row && globalTicks.length) seekToGlobalFrame(TimelineLogic.indexOfTick(tickNums(), row.start_tick));
    });

    const curTick = () => Number(sortedTicks[currentIdx]);
    const where = (tick) => {
        const off = ClipMarkLogic.roundOffsetOfTick(allRounds, tick);
        return off ? `R${off.round} ${ClipMarkLogic.fmtClock(off.seconds)}` : `tick ${tick}`;
    };

    function drawMarks() {
        const box = document.getElementById('timeline-clip');
        if (!box) return;
        box.innerHTML = '';
        if (!globalTicks.length) return;
        const pct = t => tickToPct(t);   // the band shows one round
        if (markIn != null && markOut != null) {
            const a = pct(Math.min(markIn, markOut)), b = pct(Math.max(markIn, markOut));
            box.innerHTML = `<div class="tl-clip-range" style="left:${a}%;width:${Math.max(b - a, 0.2)}%"></div>`;
        } else if (markIn != null || markOut != null) {
            box.innerHTML = `<div class="tl-clip-mark" style="left:${pct(markIn != null ? markIn : markOut)}%"></div>`;
        }
    }

    function refresh() {
        const n = ClipMarkLogic.normalize(markIn, markOut);
        const lines = [];
        lines.push(`In <b>${markIn != null ? esc(where(markIn)) : '-'}</b> → Out <b>${markOut != null ? esc(where(markOut)) : '-'}</b>`
            + (n.start != null ? ` · ${ClipMarkLogic.fmtDuration(n.end - n.start)}` : ''));
        lines.push(lockedName ? `POV <b>${esc(lockedName)}</b>`
            : '<span class="clip-err">Click a player to set the point of view.</span>');
        if (markIn != null && markOut != null && n.error) lines.push(`<span class="clip-err">${esc(n.error)}</span>`);
        info.innerHTML = lines.join('<br>');
        nameEl.placeholder = n.start != null ? ClipMarkLogic.defaultName(allRounds, n.start, lockedName) : 'Name';
        const ready = n.start != null && !n.error && !!lockedName;
        saveBtn.disabled = saveRecBtn.disabled = !ready;
        drawMarks();
    }
    clipPanelRefresh = () => { if (pop.style.display !== 'none') refresh(); };
    clipMarksRedraw = drawMarks;

    const say = (text, isErr) => { msg.textContent = text || ''; msg.classList.toggle('clip-err', !!isErr); };
    const open  = () => { pop.style.display = ''; btn.classList.add('active'); say(''); refresh(); };
    const close = () => { pop.style.display = 'none'; btn.classList.remove('active'); };
    btn.onclick = (e) => { e.stopPropagation(); if (pop.style.display === 'none') open(); else close(); };
    document.getElementById('clip-pop-close').onclick = close;

    const mark = (which) => {
        const t = curTick();
        if (!Number.isFinite(t)) return;
        if (which === 'in') markIn = t; else markOut = t;
        say('');
        refresh();
    };
    document.getElementById('btnMarkIn').onclick = () => mark('in');
    document.getElementById('btnMarkOut').onclick = () => mark('out');
    document.getElementById('btnMarkClear').onclick = () => { markIn = markOut = null; say(''); refresh(); };

    // I / O mark while the panel is open, unless the name field has focus.
    document.addEventListener('keydown', (e) => {
        if (pop.style.display === 'none') return;
        if (e.key === 'Escape') { close(); return; }
        if (e.target === nameEl || e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.key === 'i' || e.key === 'I') mark('in');
        else if (e.key === 'o' || e.key === 'O') mark('out');
    });

    function save(record) {
        const n = ClipMarkLogic.normalize(markIn, markOut);
        if (n.start == null || n.error || !lockedName) return;
        saveBtn.disabled = saveRecBtn.disabled = true;
        say('Saving…');
        clips.save({
            name: nameEl.value.trim() || nameEl.placeholder,
            start_tick: n.start, end_tick: n.end, focus_player: lockedName,
        }, record).then(clip => {
            say(record ? `Saved "${clip.label}" - recording below.` : `Saved "${clip.label}".`);
            markIn = markOut = null;
            nameEl.value = '';
            refresh();
            if (record) document.getElementById('my-clips').scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        }).catch(e => { say(e.message, true); refresh(); });
    }
    saveBtn.onclick = () => save(false);
    saveRecBtn.onclick = () => save(true);
})();

// ─── Round strip ──────────────────────────────────────────────────────────
// Every round as one equal chip (a tab as wide as its block on a
// whole-match band makes a short round a sliver); the band shows one round,
// so rounds are picked here.

/** Where a jump to a round lands: the go-live, or the buy with Freeze time on. */
function roundJumpTick(round) {
    return display.freeze ? (round.start ?? round.freeze_end) : (round.freeze_end ?? round.start);
}

async function jumpToRound(i) {
    const round = allRounds[i];
    if (!round || !globalTicks.length) return;
    await seekToGlobalFrame(TimelineLogic.indexOfTick(tickNums(), roundJumpTick(round)));
}

/** Do the sides swap before round i? Half-time and each overtime half, from
 *  isSwappedAtRound, so it follows the OT side detection. */
function isSwapBefore(i) {
    const round = allRounds[i], prev = allRounds[i - 1];
    return !!(round && prev && isSwappedAtRound(round.round_num) !== isSwappedAtRound(prev.round_num));
}

function buildRoundNav() {
    roundBtnScroll.innerHTML = '';
    activeChipIdx = -1;
    if (!allRounds.length) return;

    allRounds.forEach((round, i) => {
        if (isSwapBefore(i)) {
            const div = document.createElement('div');
            div.className = 'round-divider';
            div.title = 'Sides swap';
            roundBtnScroll.appendChild(div);
        }

        const btn = document.createElement('button');
        btn.className = 'round-btn';
        btn.dataset.roundIdx = i;

        const winner     = (round.winner || '').toLowerCase();
        const site       = getRoundSite(round);
        const reasonIcon = roundReasonIcon(round.reason);
        const reasonTxt  = roundReasonLabel(round.reason);
        const sideLetter = winner === 'ct' ? 'C' : winner === 't' ? 'T' : '';

        btn.style.setProperty('--wc', winner === 'ct' ? 'var(--ct)' : winner === 't' ? 'var(--t)' : 'transparent');
        btn.innerHTML = (reasonIcon ? `<span class="rreason">${reasonIcon}</span>` : '') +
            `<span class="rnum">${round.round_num}</span>` +
            (sideLetter ? `<span class="rside ${winner}">${sideLetter}</span>` : '');
        btn.title = `Round ${round.round_num} - ${winner.toUpperCase()} win${site ? ' · site ' + site.toUpperCase() : ''}${reasonTxt ? ' · ' + reasonTxt : ''}`;
        btn.onclick = () => jumpToRound(i);
        roundBtnScroll.appendChild(btn);
    });
    updateActiveRoundBtn();
}

/** Determine the bomb site from bomb events within this round */
function getRoundSite(round) {
    const idx       = allRounds.indexOf(round);
    const nextRound = allRounds[idx + 1];
    const endTick   = round.end ?? nextRound?.start ?? Infinity;
    for (const b of allBomb) {
        if (b.tick < (round.start ?? 0)) continue;
        if (b.tick > endTick) break;
        if (b.event === 'plant' && b.bombsite) return b.bombsite;
    }
    if (round.reason) {
        const wr = round.reason.toString().toLowerCase();
        if (wr.includes('_a')) return 'A';
        if (wr.includes('_b')) return 'B';
    }
    return null;
}

// Win-condition icon/label for a round's `reason` field - see
// Match2DLogic.roundReasonIcon/Label (static/match2d.logic.js) for the mapping
// rationale, shared with multi.js and templates/match.html.
function roundReasonIcon(reason)  { return Match2DLogic.roundReasonIcon(reason, window.Assets); }
function roundReasonLabel(reason) { return Match2DLogic.roundReasonLabel(reason); }

/**
 * Highlight the band's round chip and keep it in view.
 *
 * MUST NOT scroll the page. An older version called scrollIntoView() on the
 * active button from render(), ~60 times a second, and on a quarter window -
 * where the nav sits below the fold - that dragged the page back down every
 * frame. Only the strip itself is scrolled here (scrollLeft), and only when
 * the band's round actually changes.
 */
function updateActiveRoundBtn() {
    if (activeChipIdx === bandRound) return;
    activeChipIdx = bandRound;
    let active = null;
    roundBtnScroll.querySelectorAll('.round-btn').forEach(btn => {
        const on = Number(btn.dataset.roundIdx) === bandRound;
        btn.classList.toggle('active-round', on);
        if (on) active = btn;
    });
    if (!active) return;
    const sb = roundBtnScroll.getBoundingClientRect(), ab = active.getBoundingClientRect();
    if (ab.left < sb.left) roundBtnScroll.scrollLeft -= (sb.left - ab.left) + 8;
    else if (ab.right > sb.right) roundBtnScroll.scrollLeft += (ab.right - sb.right) + 8;
}

// ─── Round band ───────────────────────────────────────────────────────────
/** Re-zoom the band when the playhead's round changes. true when it did. */
function syncBand(tick) {
    const i = TimelineLogic.roundIndexAt(allRounds, tick);
    if (i === bandRound) return false;
    setBandRound(i);
    return true;
}

/** Point the band at round i: its tick window, the slider's frame range, and
 *  everything drawn on the band. */
function setBandRound(i) {
    bandRound = i;
    const nums = tickNums();
    const n = nums.length;
    bandWin = (i >= 0 && n) ? TimelineLogic.roundWindow(allRounds, i, { freeze: display.freeze, lastTick: nums[n - 1] }) : null;
    if (bandMode === 'match') {
        bandLo = 0;
        bandHi = Math.max(1, n - 1);
        viewWin = n ? { from: nums[0], to: nums[n - 1] } : null;
    } else if (bandWin) {
        bandLo = TimelineLogic.indexOfTick(nums, bandWin.from);
        // The next round's first sample is not this round's.
        let hi = TimelineLogic.indexOfTick(nums, bandWin.to);
        if (nums[hi] >= bandWin.to && hi > bandLo + 1) hi--;
        bandHi = Math.max(bandLo + 1, hi);
        viewWin = bandWin;
    } else {
        bandLo = 0;
        bandHi = Math.max(1, n - 1);
        viewWin = null;
    }
    timeline.min = bandLo;
    timeline.max = bandHi;
    const key = bandMode === 'match' ? 'match' : `r${i}${display.freeze ? 'f' : ''}`;
    if (key !== bandBuiltFor) {
        bandBuiltFor = key;
        buildTimelineBase();
        buildTimelineEvents();
        buildTimelineHighlights();
        if (clipMarksRedraw) clipMarksRedraw();
    }
    updateActiveRoundBtn();
}

/** Round / Match: what the band spans. Remembered, like the layer chips. */
function setBandMode(mode, persist) {
    bandMode = mode === 'match' ? 'match' : 'round';
    document.getElementById('btnBandRound')?.classList.toggle('active', bandMode === 'round');
    document.getElementById('btnBandMatch')?.classList.toggle('active', bandMode === 'match');
    if (persist) {
        try { localStorage.setItem(BAND_MODE_KEY, bandMode); }
        catch (e) { /* storage blocked - the switch still works this session */ }
    }
    bandBuiltFor = null;
    if (globalTicks.length) setBandRound(bandRound);
    if (!isPlaying) render();
}

/** "R5 0:37" for any tick - the round it is in and that round's clock. */
function roundStamp(tick) {
    const i = TimelineLogic.roundIndexAt(allRounds, tick);
    const nums = tickNums();
    const w = i >= 0 ? TimelineLogic.roundWindow(allRounds, i, { lastTick: nums[nums.length - 1] }) : null;
    return w ? `R${allRounds[i].round_num} ${TimelineLogic.roundClock(tick, w.live, TICKRATE)}` : '';
}

/** "R5 · 0:37 / 1:55" - the band's round, the playhead's round time, its length. */
function updateRoundClock(tick) {
    if (!roundClockEl) return;
    const round = allRounds[bandRound];
    if (!round || !bandWin) { setText(roundClockEl, 'R- · 0:00'); return; }
    const len = round.end != null ? round.end : bandWin.to;
    setText(roundClockEl, `R${round.round_num} · ${TimelineLogic.roundClock(tick, bandWin.live, TICKRATE)}`
        + ` / ${TimelineLogic.roundClock(len, bandWin.live, TICKRATE)}`);
}

// ─── Segmented Timeline ───────────────────────────────────────────────────
// Three layers, each rebuilt only when its own input changes:
//   #timeline-segments  round ticks + labels            (once per load)
//   #timeline-events    the match's events, by layer    (load, layer toggle)
//   #timeline-hl        the locked player's kills/deaths (lock change)
// See static/timeline.logic.js: on this bar colour is SIDE and shape is TYPE.

// globalTicks' ticks as plain numbers, for TimelineLogic's binary search -
// the cache lives beside globalTicks (top of file), because render() uses it.
function tickNums() {
    if (timelineTickSrc !== globalTicks) {
        timelineTickSrc  = globalTicks;
        timelineTickNums = globalTicks.map(g => g.tick);
    }
    return timelineTickNums;
}

/** Where a tick sits on the band (its round's window), in percent. */
function tickToPct(tick) {
    return TimelineLogic.windowFrac(tickNums(), bandLo, bandHi, tick) * 100;
}

/** Is a tick inside what the band shows (its round, or the whole match)? */
function inBand(tick) {
    return !!viewWin && tick >= viewWin.from && tick <= viewWin.to;
}

const TIMELINE_LAYERS_KEY = 'cs2viewer.timelineLayers';
// Which event layers are on. A per-user display preference, like hudScale -
// so it persists, and storage failing (private mode) just means defaults.
let timelineLayers = (() => {
    try { return TimelineLogic.layerState(JSON.parse(localStorage.getItem(TIMELINE_LAYERS_KEY))); }
    catch (err) { return TimelineLogic.layerState(null); }
})();
let timelineEvents = null;    // TimelineLogic.viewerEvents(...), built lazily per load
let timelineShown  = [];      // [{frac, title, tick}] of drawn events: hover readout + click-to-seek

function buildTimelineSegments() {
    bandBuiltFor = null;
    buildTimelineBase();
    timelineEvents = null;    // new match data - re-derive
    buildTimelineEvents();
    buildTimelineHighlights();
}

/**
 * The band's round itself: tinted by who won it, freeze time (when shown) and
 * post-round time hatched, the bomb's remaining fuse shaded on the bomb lane
 * after a plant, and a gridline every 15 s labelled with its round time.
 */
function buildTimelineBase() {
    timelineSegs.innerHTML = '';
    if (bandMode === 'match') { buildMatchBase(); return; }
    const round = allRounds[bandRound];
    if (!round || !bandWin || !globalTicks.length) return;
    const pct = t => tickToPct(t).toFixed(3);
    const winner = (round.winner || '').toLowerCase();
    const side = winner === 'ct' || winner === 't' ? winner : '';
    let html = `<div class="tl-round ${side}" style="left:0;width:100%"></div>`;
    if (bandWin.from < bandWin.live)
        html += `<div class="tl-freeze" style="left:0;width:${pct(bandWin.live)}%"></div>`;
    if (round.end != null && round.end < bandWin.to)
        html += `<div class="tl-post" style="left:${pct(round.end)}%;right:0"></div>`;
    const plant = allBomb.find(b => b.event === 'plant' && inBand(b.tick));
    if (plant) {
        const stop = allBomb.find(b => (b.event === 'defuse' || b.event === 'detonate') && b.tick > plant.tick && inBand(b.tick));
        const endT = Math.min(plant.tick + BOMB_TIME_TICKS, stop ? stop.tick : Infinity, round.end ?? bandWin.to);
        const w = Math.max(0, tickToPct(endT) - tickToPct(plant.tick));
        html += `<div class="tl-fuse" style="left:${pct(plant.tick)}%;width:${w.toFixed(3)}%"></div>`;
    }
    const secs = Math.max(0, (bandWin.to - bandWin.live) / TICKRATE);
    for (const sec of TimelineLogic.gridSeconds(secs, 10)) {
        const t = bandWin.live + sec * TICKRATE;
        html += `<div class="tl-grid" style="left:${pct(t)}%"><span>${TimelineLogic.roundClock(t, bandWin.live, TICKRATE)}</span></div>`;
    }
    timelineSegs.innerHTML = html;
}

/**
 * Match mode: every round a block tinted by who won it (its chip above says
 * how), with a dashed divider at each side swap - the whole-match view, one
 * switch away from the round band.
 */
function buildMatchBase() {
    if (!allRounds.length || !globalTicks.length) return;
    const nums = tickNums();
    const last = nums[nums.length - 1];
    let html = '';
    allRounds.forEach((round, i) => {
        const next = allRounds[i + 1];
        const endTick = round.end ?? (next ? next.start : last);
        const from = tickToPct(round.start), to = tickToPct(endTick);
        if (!(to > from)) return;
        const winner = (round.winner || '').toLowerCase();
        const side = winner === 'ct' || winner === 't' ? winner : '';
        html += `<div class="tl-round ${side}" style="left:${from.toFixed(3)}%;width:${(to - from).toFixed(3)}%"></div>`;
        if (isSwapBefore(i)) {
            const prev = allRounds[i - 1];
            const at = (tickToPct(prev.end ?? round.start) + from) / 2;
            html += `<div class="tl-half" style="left:${at.toFixed(3)}%"></div>`;
        }
    });
    timelineSegs.innerHTML = html;
}

/**
 * The band round's events, one element per event of every layer that is on:
 * kills coloured by the killer's side (a white head for a headshot), utility
 * by the thrower's side, and the bomb's plant / defuse / detonation - each in
 * its lane. The tip names each with its round time.
 */
function buildTimelineEvents() {
    const box = document.getElementById('timeline-events');
    timelineShown = [];
    bandCounts = {};
    if (!box) return;
    if (!globalTicks.length || !viewWin) { box.innerHTML = ''; renderTimelineLayerChips(); return; }
    if (!timelineEvents) {
        timelineEvents = TimelineLogic.viewerEvents({
            kills: allKills, shots: allShots, flashes: allFlashes, smokes: allSmokes,
            he: allHE, infernos: allInfernos, bomb: allBomb,
        }, {
            roundAt: ChunksLogic.buildRoundLookup(allRounds),
            isSwapped: r => isSwappedAtRound(r),
        });
    }
    let html = '';
    for (const e of timelineEvents) {
        if (!inBand(e.tick)) continue;
        bandCounts[e.layer] = (bandCounts[e.layer] || 0) + 1;
        if (!timelineLayers[e.layer]) continue;
        const frac = tickToPct(e.tick) / 100;
        const rest = String(e.title).replace(/^R\d+ · /, '');
        const title = bandMode === 'match'
            ? `${roundStamp(e.tick)} · ${rest}`
            : `${TimelineLogic.roundClock(e.tick, bandWin.live, TICKRATE)} · ${rest}`;
        timelineShown.push({ frac, title, tick: e.tick });
        const hs = e.shape === 'kill' && /, HS\)$/.test(e.title) ? ' hs' : '';
        html += `<i class="tl-ev g-${e.shape} ${e.side || 'unk'}${hs}" style="left:${(frac * 100).toFixed(3)}%"></i>`;
    }
    box.innerHTML = html;
    renderTimelineLayerChips();
}

/** The locked player's own kills (green) and deaths (red), taller than the
 *  event layer and clickable to seek. Its own container, so locking a player
 *  doesn't rebuild the ~1,000 event markers. */
function buildTimelineHighlights() {
    const box = document.getElementById('timeline-hl');
    if (!box) return;
    box.innerHTML = '';
    if (!lockedName || !globalTicks.length || !viewWin) return;
    const ticks = tickNums();
    for (const k of allKills) {
        if (k.attacker_name !== lockedName && k.victim_name !== lockedName) continue;
        if (!inBand(k.tick)) continue;
        const gf = TimelineLogic.indexOfTick(ticks, k.tick);
        const m = document.createElement('div');
        m.className = k.attacker_name === lockedName ? 'seg-hl seg-hl-kill' : 'seg-hl seg-hl-death';
        m.style.left = tickToPct(k.tick) + '%';
        m.title = `${k.attacker_name || '?'} › ${k.victim_name || '?'}`;
        m.style.cursor = 'pointer';
        m.addEventListener('click', () => seekToGlobalFrame(gf));
        box.appendChild(m);
    }
}

/** The layer toggles in the control row: glyph, name, how many the band's
 *  round has (counted whether the layer is on or off). */
function renderTimelineLayerChips() {
    const row = document.getElementById('timeline-layers');
    if (!row) return;
    const counts = bandCounts;
    const glyph = { kills: 'kill', flashes: 'flash', smokes: 'smoke', he: 'he',
                    molotovs: 'molotov', bomb: 'bomb-plant' };
    row.innerHTML = TimelineLogic.LAYERS.map(l =>
        `<button type="button" class="tl-layer${timelineLayers[l.key] ? ' on' : ''}" data-layer="${l.key}"`
        + ` aria-pressed="${timelineLayers[l.key]}" title="${l.label} this round - click to show / hide on the timeline">`
        + `<i class="tl-glyph g-${glyph[l.key]}"></i><span class="tl-lbl">${l.label}</span> <b>${FmtLogic.num(counts[l.key] || 0)}</b></button>`
    ).join('')
        + '<span class="tl-sides" title="Marker colour is the side that did it">'
        + '<i class="ct"></i>CT <i class="t"></i>T</span>';
}

function wireTimelineLayers() {
    const row = document.getElementById('timeline-layers');
    if (row) row.addEventListener('click', e => {
        const b = e.target.closest('.tl-layer');
        if (!b) return;
        timelineLayers[b.dataset.layer] = !timelineLayers[b.dataset.layer];
        try { localStorage.setItem(TIMELINE_LAYERS_KEY, JSON.stringify(timelineLayers)); }
        catch (err) { /* storage blocked - the toggle still works this session */ }
        buildTimelineEvents();
    });

    // Hover readout. The markers are pointer-events:none so the bar still
    // scrubs everywhere; instead the nearest drawn event within a few pixels
    // of the cursor is named in a small tip above the bar.
    const wrap = document.getElementById('timeline-wrap');
    const tip  = document.getElementById('timeline-tip');
    if (!wrap || !tip) return;
    wrap.addEventListener('mousemove', e => {
        const r = wrap.getBoundingClientRect();
        if (!r.width) { tip.hidden = true; return; }
        const x = e.clientX - r.left;
        let best = null, bestD = 5;
        for (const s of timelineShown) {
            const d = Math.abs(s.frac * r.width - x);
            if (d < bestD) { bestD = d; best = s; }
        }
        // No event under the cursor: the round and round time there instead.
        let text, at;
        if (best) { text = best.title; at = best.frac * r.width; }
        else {
            if (!viewWin) { tip.hidden = true; return; }
            const nums = tickNums();
            const idx = Math.round(bandLo + (x / r.width) * (bandHi - bandLo));
            const t = nums[Math.max(0, Math.min(nums.length - 1, idx))];
            text = roundStamp(t).replace(' ', ' · ');
            if (!text) { tip.hidden = true; return; }
            at = x;
        }
        tip.textContent = text;
        tip.hidden = false;
        // Kept inside the bar: a tip for an event at either end would
        // otherwise hang off the page and push it sideways.
        const w = tip.offsetWidth;
        tip.style.left = Math.max(0, Math.min(r.width - w, at - w / 2)) + 'px';
    });
    wrap.addEventListener('mouseleave', () => { tip.hidden = true; });
    // A click on (or within a few px of) a marker lands 2 s before that event,
    // so you see it happen. Only a CLICK, never the mousedown: the press always
    // goes to the slider, so a drag scrubs from anywhere. (Taking the mousedown
    // made the match band unscrubbable - ~1,000 markers across it leave hardly
    // a pixel that isn't within reach of one.)
    let downX = null;
    wrap.addEventListener('mousedown', e => { downX = e.button === 0 ? e.clientX : null; }, true);
    wrap.addEventListener('click', e => {
        if (downX == null || Math.abs(e.clientX - downX) > 3) return;   // that was a drag
        downX = null;
        if (e.target.closest('.seg-hl')) return;   // the locked player's mark seeks itself
        const r = wrap.getBoundingClientRect();
        const x = e.clientX - r.left;
        let best = null, bestD = 6;
        for (const s of timelineShown) {
            const d = Math.abs(s.frac * r.width - x);
            if (d < bestD) { bestD = d; best = s; }
        }
        if (!best) return;
        seekToGlobalFrame(TimelineLogic.indexOfTick(tickNums(), best.tick - 2 * TICKRATE));
    });
}

// ─── Canvas Scoreboard (round wins) ──────────────────────────────────────
function drawScoreboard(currentTick) {
    // ── Win counters with side-swap support (handles regulation + OT) ─────────
    let teamAWins = 0, teamBWins = 0;  // teamA = first-half CT, teamB = first-half T

    for (let i = 0; i < allRounds.length; i++) {
        const r = allRounds[i];
        const endTick = r.end ?? r.freeze_end ?? allRounds[i+1]?.start ?? null;
        if (endTick == null || endTick > currentTick) continue;
        const w = (r.winner || '').toLowerCase();
        if (!isSwappedAtRound(r.round_num)) {
            if (w === 'ct') teamAWins++;
            else if (w === 't') teamBWins++;
        } else {
            if (w === 'ct') teamBWins++;
            else if (w === 't') teamAWins++;
        }
    }

    const currentRound  = getRoundNum(currentTick) ?? 1;
    const sidesSwapped  = isSwappedAtRound(currentRound);
    const leftScore     = sidesSwapped ? teamBWins : teamAWins;
    const rightScore    = sidesSwapped ? teamAWins : teamBWins;

    // ── Scoreboard pill ──────────────────────────────────────────────────────
    const W = 220, H = 44;
    const x = Math.round((canvas.width - W) / 2);
    const y = 10;

    ctx.save();

    ctx.globalAlpha = 0.78;
    ctx.fillStyle = '#0a0c0f';
    roundRect(ctx, x, y, W, H, 6);
    ctx.fill();
    ctx.globalAlpha = 1;
    ctx.strokeStyle = '#1e2530';
    ctx.lineWidth = 1;
    roundRect(ctx, x, y, W, H, 6);
    ctx.stroke();

    const midX    = x + W / 2;
    const centerY = y + H / 2;

    // Two mirrored columns, each with its side label centred over its own
    // number, from one shared column offset - hand-picked offsets off a mixed
    // textAlign leave the labels misaligned with the score under them and the
    // whole pill reads as crooked.
    const COL = 34;                     // column centre, either side of the dash
    const drawSide = (cx, label, score, color) => {
        ctx.textAlign = 'center';
        ctx.font = 'bold 11px ' + FmtLogic.FONT_UI;   // side label
        ctx.fillStyle = '#8a9ab0';
        ctx.fillText(label, cx, centerY - 7);
        ctx.font = 'bold 22px ' + FmtLogic.FONT_MONO;            // score digits
        ctx.fillStyle = color;
        ctx.fillText(score, cx, centerY + 12);
    };
    drawSide(midX - COL, 'CT', leftScore,  '#4a9eff');
    drawSide(midX + COL, 'T',  rightScore, '#ffaa22');

    ctx.textAlign = 'center';
    ctx.font = 'bold 16px ' + FmtLogic.FONT_MONO;
    ctx.fillStyle = '#3a4658';
    ctx.fillText('-', midX, centerY + 9);

    ctx.textAlign = 'left';

    // ── Round clock pill (below scoreboard) ──────────────────────────────────
    const CW = 160, CH = 28;
    const cx = Math.round((canvas.width - CW) / 2);
    const cy = y + H + 4;

    // Find the current round object
    let round = null;
    for (let i = allRounds.length - 1; i >= 0; i--) {
        if (allRounds[i].start != null && allRounds[i].start <= currentTick) {
            round = allRounds[i];
            break;
        }
    }

    let clockText  = '';
    let clockColor = '#c8d8e8';
    let labelText  = '';
    // Hoisted out of the `if (round)` below: the plant/defuse strip needs the
    // plant tick to answer "does this defuse beat the fuse?", and null is a
    // legitimate answer there (no plant in scope -> no verdict drawn).
    let bombPlantTickForHud = null;

    if (round) {
        const freezeEnd    = round.freeze_end ?? (round.start + FREEZE_TIME_TICKS);
        // Clock counts down from 1:55 at freeze_end - CS2 round timer
        // always starts from the full 1:55 regardless of actual round end
        const clockEnd     = freezeEnd + ROUND_TIME_TICKS;

        // Check bomb state
        const bombState = getBombState(currentTick);
        const bombPlantTick = (bombState && bombState.event === 'plant') ? bombState.tick : null;
        bombPlantTickForHud = bombPlantTick;

        if (currentTick < freezeEnd) {
            // ── Freeze time ──
            const remaining = Math.max(0, freezeEnd - currentTick);
            const secs = Math.ceil(remaining / TICKRATE);
            clockText  = formatClockTime(secs);
            clockColor = '#aaccff';
            labelText  = 'FREEZE';
        } else if (bombPlantTick != null) {
            // ── Bomb planted - counts down from 40s ──
            const elapsed   = currentTick - bombPlantTick;
            const remaining = Math.max(0, BOMB_TIME_TICKS - elapsed);
            const secs = Math.ceil(remaining / TICKRATE);
            clockText  = formatClockTime(secs);
            clockColor = secs <= 10 ? '#ff4444' : '#ff8c00';
            labelText  = 'PLANTED';
        } else if (bombState && (bombState.event === 'defuse' || bombState.event === 'detonate')) {
            // ── Round ended via bomb resolution - clock is done ──
            clockText  = '0:00';
            clockColor = '#556070';
            labelText  = '';
        } else if (currentTick <= clockEnd) {
            // ── Normal round time - counts down from 1:55 at freeze_end ──
            const remaining = Math.max(0, clockEnd - currentTick);
            const secs = Math.ceil(remaining / TICKRATE);
            clockText  = formatClockTime(secs);
            clockColor = secs <= 10 ? '#ff6644' : '#c8d8e8';
            labelText  = '';
        } else {
            // Round over
            clockText  = '0:00';
            clockColor = '#556070';
            labelText  = '';
        }
    }

    // Draw clock background pill
    ctx.globalAlpha = 0.78;
    ctx.fillStyle = '#0a0c0f';
    roundRect(ctx, cx, cy, CW, CH, 6);
    ctx.fill();
    ctx.globalAlpha = 1;
    ctx.strokeStyle = '#1e2530';
    ctx.lineWidth = 1;
    roundRect(ctx, cx, cy, CW, CH, 6);
    ctx.stroke();

    const cmidX   = cx + CW / 2;
    const cmidY   = cy + CH / 2;

    if (labelText) {
        // Label + time side by side
        ctx.textAlign = 'center';
        ctx.font = 'bold 10px ' + FmtLogic.FONT_UI;   // phase label
        ctx.fillStyle = clockColor;
        ctx.globalAlpha = 0.7;
        ctx.fillText(labelText, cmidX - 18, cmidY + 4);
        ctx.globalAlpha = 1;
        ctx.font = 'bold 14px ' + FmtLogic.FONT_MONO;            // clock
        ctx.fillStyle = clockColor;
        ctx.fillText(clockText, cmidX + 28, cmidY + 5);
    } else {
        ctx.textAlign = 'center';
        ctx.font = 'bold 15px ' + FmtLogic.FONT_MONO;            // clock
        ctx.fillStyle = clockColor;
        ctx.fillText(clockText, cmidX, cmidY + 5);
    }

    // ── Plant / defuse strip, directly under the clock pill ───────────────
    //
    // Inside the same save()/restore() and the same withHudScale() transform
    // as the pill, so it grows from the same anchor and follows the HUD-size
    // slider without threading a multiplier through any of these numbers.
    //
    // The verdict is the point of the whole thing. A defuse is only
    // interesting relative to the fuse, and the answer is knowable: the plant
    // tick gives the 40 s deadline and BombDefuseStart's has_kit gives 5 s or
    // 10 s. Showing a bare progress bar and leaving the viewer to do that
    // arithmetic would waste the one piece of information the data uniquely
    // has. When it can't be known - a plant, or a defuse with no plant tick
    // in scope - nothing is claimed rather than a guess being drawn.
    if (bombAction) {
        const BW = CW, BH = 15, BX = cx, BY = cy + CH + 3;
        const isPlant = bombAction.kind === 'plant';
        // Same source as the ring, so the strip and the circle on the map can
        // never disagree about what colour a plant or a defuse is.
        const col = BombAction.ringColor(bombAction.kind);

        ctx.globalAlpha = 0.78;
        ctx.fillStyle = '#0a0c0f';
        roundRect(ctx, BX, BY, BW, BH, 6);
        ctx.fill();
        ctx.globalAlpha = 1;

        // Fill sweeps left to right behind the text, clipped to the pill so
        // its square end can't poke out of the rounded corner.
        ctx.save();
        roundRect(ctx, BX, BY, BW, BH, 6);
        ctx.clip();
        ctx.globalAlpha = 0.3;
        ctx.fillStyle = col;
        ctx.fillRect(BX, BY, BW * bombAction.progress, BH);
        ctx.globalAlpha = 1;
        ctx.restore();

        ctx.strokeStyle = col;
        ctx.lineWidth = 1;
        roundRect(ctx, BX, BY, BW, BH, 6);
        ctx.stroke();

        const verdict = BombActionLogic.defuseVerdict(bombAction, bombPlantTickForHud);
        const remain = BombActionLogic.remainingSeconds(bombAction, currentTick);

        ctx.textAlign = 'left';
        ctx.font = 'bold 9px ' + FmtLogic.FONT_UI;               // action label
        ctx.fillStyle = col;
        ctx.fillText(isPlant ? 'PLANTING' : 'DEFUSING', BX + 6, BY + 11);

        ctx.textAlign = 'right';
        ctx.font = 'bold 10px ' + FmtLogic.FONT_MONO;            // seconds left
        ctx.fillStyle = '#c8d8e8';
        ctx.fillText(remain.toFixed(1) + 's', BX + BW - 6, BY + 11);

        if (verdict) {
            ctx.textAlign = 'center';
            ctx.font = 'bold 9px ' + FmtLogic.FONT_UI;           // in time / short
            ctx.fillStyle = verdict.inTime ? '#3ddc84' : '#ff4444';
            ctx.fillText(
                verdict.inTime
                    ? 'IN TIME +' + verdict.marginSeconds.toFixed(1) + 's'
                    : Math.abs(verdict.marginSeconds).toFixed(1) + 's SHORT',
                BX + BW / 2 + 6, BY + 11);
        }
    }

    ctx.textAlign = 'left';
    ctx.restore();
}

function formatClockTime(totalSeconds) {
    const m = Math.floor(totalSeconds / 60);
    const s = (totalSeconds % 60).toString().padStart(2, '0');
    return `${m}:${s}`;
}

/**
 * Run `draw` with the context scaled by `hudScale` about a fixed anchor point.
 *
 * The HUD is drawn from ~30 hardcoded sizes - pill widths, font sizes, text
 * offsets, icon heights, row pitch, gaps. Threading a multiplier through every
 * one of them would be that many chances to miss one and leave a 12px label in
 * a box that grew. Scaling the transform instead is exact by construction:
 * fonts, images, line widths and spacing all follow, including the ones inside
 * killfeed.js, which needs no change at all.
 *
 * The anchor is why this is a transform and not just ctx.scale(): each HUD
 * element is pinned to an edge (the scoreboard to top-centre, the feed to
 * top-right) and must GROW FROM that edge rather than drift off it. Scaling
 * about the anchor keeps the pinned point fixed - anything drawn at `ax` stays
 * at `ax`, so killfeed.js can keep right-aligning against canvas.width and land
 * in the same place at every scale.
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

function roundRect(ctx, x, y, w, h, r) {
    ctx.beginPath();
    ctx.moveTo(x + r, y);
    ctx.lineTo(x + w - r, y);
    ctx.quadraticCurveTo(x + w, y, x + w, y + r);
    ctx.lineTo(x + w, y + h - r);
    ctx.quadraticCurveTo(x + w, y + h, x + w - r, y + h);
    ctx.lineTo(x + r, y + h);
    ctx.quadraticCurveTo(x, y + h, x, y + h - r);
    ctx.lineTo(x, y + r);
    ctx.quadraticCurveTo(x, y, x + r, y);
    ctx.closePath();
}
// Last, so every `let` the timeline handlers read has been initialised.
wireTimelineLayers();
