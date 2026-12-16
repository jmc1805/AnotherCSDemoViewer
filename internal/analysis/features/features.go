package features

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/killmodel"
	"github.com/cs2viewer/demoinfocs/internal/analysis/weaponclass"
	"github.com/cs2viewer/demoinfocs/internal/pymath"
)

// Window row column indices - MUST match windowColumns in
// cmd/overwatch/main.go (rel_tick=0, a_yaw=1, a_pitch=2, a_speed=6,
// ang_to_victim=10, v_spotted=11, a_fired=12).
const (
	ColRel     = 0
	ColYaw     = 1
	ColPitch   = 2
	ColASpeed  = 6
	ColAng     = 10 // angle crosshair <-> victim; -1 when victim state unknown/dead
	ColSpotted = 11
	ColFired   = 12
)

const (
	HitgroupHead       = 1
	RunSpeed           = 130.0 // units/s - faster than walking => "moving"
	EngagementGapTicks = 128   // >2s between damage events => new engagement
	ReactionJoinTicks  = 64    // first sight -> first damage within 1s

	// Minimum WEIGHTED denominator for the team-information features
	// (occl_track_solo/_team, and the informed side of occl_info_lift) - the
	// same 2000 occl_track_rate uses. In a typical match every player carries
	// 118-157k weighted unknowable frames and 23-41k informed ones (of
	// 155-191k occluded), so the gate only ever removes a player with almost
	// no occluded time.
	infoMinWeight = 2000.0

	// followMinWeight: minimum weighted eligible pair-frames for occl_follow.
	// Eligibility (a hidden enemy moving 10°+ across the view in half a
	// second) is far rarer than being occluded at all: over 200 player-matches
	// the eligible weight was p10 49, median 201, p90 623, so 100 keeps most
	// players while one followed stretch (~32 frames) still cannot be the
	// whole denominator.
	followMinWeight = 100.0
)

// Weapon class buckets for stratified baselines. Keyed by the demoinfocs
// DISPLAY names cmd/overwatch writes (Equipment.String()).
//
// Note "M4A1", not "M4A1-S": demoinfocs displays the M4A1-S as "M4A1" (its
// econ name is weapon_m4a1_silencer, and weapon_m4a1 is the M4A4). Spelling
// it "M4A1-S" silently drops about half of all CT rifle kills from
// flick_rifle and settle_rifle; a test pins both sets to demoinfocs' names.
var (
	sniperWeapons = map[string]bool{"AWP": true, "SSG 08": true, "SCAR-20": true, "G3SG1": true}
	rifleWeapons  = map[string]bool{
		"AK-47": true, "M4A4": true, "M4A1": true, "FAMAS": true,
		"Galil AR": true, "SG 553": true, "AUG": true,
	}
)

// FeatureDef describes one Overwatch feature column: key, label, group,
// suspicious direction "high"|"low", display format and description.
type FeatureDef struct {
	Key       string
	Label     string
	Group     string // "aim" | "incon" | "info"
	Direction string // "high" | "low"
	Fmt       string // "pct" | "deg" | "ms" | "raw"
	Desc      string
}

// FeatureDefs lists every feature column in display order. Desc is shown on
// hover in match.html's ow-feat-label tooltip.
var FeatureDefs = []FeatureDef{
	{"hs_rate", "Headshot %", "incon", "high", "pct",
		"Share of this player's kills that were headshots. Elevated when a player lands " +
			"headshots far more often than same-rank peers."},
	{"first_bullet_hs", "First-hit HS %", "incon", "high", "pct",
		"Share of engagements whose first HIT was a headshot (bullets only; misses are not " +
			"recorded as damage, so it is the first hit, not the first bullet) - harder to " +
			"explain away with spray control alone than overall headshot %."},
	{"hits_moving", "Hits while moving %", "incon", "high", "pct",
		"Share of hits landed while the shooter was moving faster than a walk. Human accuracy " +
			"usually drops while strafing; elevated values mean it barely does."},
	{"first_sight_div", "Crosshair divergence (°)", "incon", "low", "deg",
		"How many degrees off-target the crosshair was the instant an enemy first became " +
			"visible. Small values mean the crosshair was already close before it should be " +
			"possible to know the enemy was there - but they are also simply good crosshair " +
			"placement, so this is context, not scored."},
	{"reaction_ms", "Sight→damage time (ms)", "incon", "low", "ms",
		"Time from first sight of an enemy to landing damage on them. Suspiciously fast values " +
			"leave less time than a typical human visual-reaction budget."},
	{"dumb_deaths", "Deaths w/o damaging killer %", "incon", "high", "pct",
		"Share of deaths where the player never damaged their killer at all that round - " +
			"context, not scored: a high value describes a role or a weak round as often as " +
			"anything else."},

	{"flick_speed", "Flick speed p90 (°/tick)", "aim", "high", "deg",
		"How fast the crosshair snaps onto the eventual target in the moment before a kill " +
			"(90th-percentile angular speed). Very fast, very consistent flicks across many kills " +
			"is the classic aim-assist signature."},
	{"flick_sniper", "Flick speed · sniper (p90)", "aim", "high", "deg",
		"Same flick-speed measure, restricted to sniper-rifle kills (scoped-in flicks behave " +
			"differently from hipfire)."},
	{"flick_rifle", "Flick speed · rifle (p90)", "aim", "high", "deg",
		"Same flick-speed measure, restricted to rifle kills."},
	{"settle_smooth", "Settle smoothness", "aim", "high", "raw",
		"How consistently the crosshair closes in on the target in one smooth motion before " +
			"firing, rather than overshooting and correcting. Unnaturally smooth settling across " +
			"many kills is a soft-aimbot signature."},
	{"settle_sniper", "Settle smoothness · sniper", "aim", "high", "raw",
		"Settle smoothness restricted to sniper-rifle kills."},
	{"settle_rifle", "Settle smoothness · rifle", "aim", "high", "raw",
		"Settle smoothness restricted to rifle kills."},
	{"settle_signflips", "Settle direction changes", "aim", "low", "raw",
		"How many times the crosshair reverses direction while closing in on a target. Very " +
			"few reversals across many kills means the aim path is unnaturally direct."},
	{"pitch_corr", "Pitch step correlation", "aim", "low", "raw",
		"Lag-1 autocorrelation of frame-to-frame pitch (up/down) movement inside each kill " +
			"window. Human mouse movement is smooth, so one frame's pitch step predicts the next " +
			"(median 0.87 over this corpus's 200 player-matches); near-zero correlation means the " +
			"aim moves in disconnected jumps."},
	{"missing_badness", "Worst-kill smoothness (p10)", "aim", "high", "raw",
		"The worst (10th-percentile) settle-smoothness value across a player's kills. Real " +
			"players have some genuinely bad aim moments; a suspiciously good worst case means " +
			"that lower tail is missing."},
	{"tot_median", "Time-on-target median (ticks)", "aim", "low", "raw",
		"Median time the crosshair stays on a visible enemy per episode. Short time-on-target " +
			"with high accuracy is one soft-aim reading, but a lock-on aimbot reads the other " +
			"way (long), so this is context, not scored."},
	// Round-by-round consistency. Context only: a toggler shows a
	// HIGH CV and an always-on assist a LOW one, so neither one-sided test is
	// right, and per-round means over 1-3 kills are mostly kill-count noise.
	{"round_flick_cv", "Flick consistency (CV)", "aim", "low", "raw",
		"Round-to-round variability in flick speed. Very low variability can mean assisted aim " +
			"and very high variability a cheat toggled on and off - both readings are plausible, " +
			"so this is context, not scored."},
	{"round_settle_cv", "Settle consistency (CV)", "aim", "low", "raw",
		"Round-to-round variability in settle smoothness - same idea as flick consistency, " +
			"context only."},

	{"occl_track_rate", "Occluded-enemy tracking %", "info", "high", "pct",
		"How often the crosshair tracks an enemy's position while no teammate has spotted " +
			"that enemy yet - a proxy for wallhack-style information advantage. Sight is " +
			"not the only legitimate channel, though: an enemy can be heard, seen a moment ago " +
			"or called out, so the Uninformed tracking % rows are the stricter versions."},
	{"occl_track_solo", "Uninformed tracking % (solo)", "info", "high", "pct",
		"Crosshair tracking of hidden enemies the player had no way of locating on their own: " +
			"not seen, not on the radar, not heard (footsteps, shots, a grenade throw, the bomb), " +
			"not revealed by where their utility came from. Each frame is weighted by how " +
			"little the player could know, so a stale or vague cue explains only part of it. " +
			"The value assumes no one on the team spoke - the range shows the realistic-reaction-time version."},
	{"occl_track_team", "Uninformed tracking % (team)", "info", "high", "pct",
		"The same measure, assuming every teammate called out everything they saw or heard " +
			"(as its Valve callout zone) and the kill feed. The strictest version: what is left " +
			"was unknowable to the whole team. The range shows it with realistic callout delay (~1 s)."},
	{"occl_info_lift", "Tracking without vs with info", "info", "high", "raw",
		"Tracking rate on enemies the team could not know about, divided by the rate on enemies " +
			"it could. Legitimate players track far better when informed (typically 0.4-0.7); a " +
			"value near or above 1 means information made no difference to where the crosshair was."},
	{"occl_follow", "Moving hidden-enemy follow %", "info", "high", "pct",
		"How often the crosshair stayed on a hidden, uninformed enemy for half a second while " +
			"that enemy moved far enough across the screen (10°+) that a crosshair parked on a " +
			"common angle could not have kept up. Holding an angle cannot produce this; " +
			"following someone through a wall can. Weighted by how little the team knew."},
	{"occl_placebo_ratio", "Tracking vs placebo enemies", "info", "high", "raw",
		"Uninformed tracking of the real hidden enemies divided by tracking of placebo enemies - " +
			"where the enemy side actually stood at the same moment of OTHER rounds. A legitimate " +
			"player's uninformed aim comes from knowing the map, which serves a placebo as well " +
			"as the real enemy (about 1); a wallhack favours the real one (well above 1)."},
	{"occl_surprise_ratio", "Surprise of uninformed tracking", "info", "high", "raw",
		"The placebo comparison measured in bits. Each uninformed hit on a hidden enemy is worth " +
			"log2(1/p), where p is how often the enemy side stood under that crosshair at the same " +
			"moment of other rounds: a hit on the angle everyone holds is worth little, a hit where " +
			"nobody would look is worth a lot. The bits the player collected divided by the bits " +
			"map knowledge alone predicts. Legitimate players sit a little above 1 (typically " +
			"1.0-1.9) because they know more than the map; far above that means the crosshair " +
			"keeps finding enemies in unlikely spots."},
	{"occl_streaks", "Occluded tracking streaks", "info", "high", "raw",
		"Number of sustained tracking streaks on unspotted enemies (see Occluded-enemy " +
			"tracking %) - repeated streaks are stronger evidence than a single one."},
	{"smoke_kill_rate", "Through-smoke kill %", "info", "high", "pct",
		"Share of kills landed on enemies obscured by smoke. Occasional through-smoke kills " +
			"are normal; a high rate across many kills is unusual."},
	{"wallbang_rate", "Wallbang kill %", "info", "high", "pct",
		"Share of kills landed by shooting through a wall or other solid object. Occasional " +
			"wallbangs are normal play; a high rate is unusual."},
	{"blind_kill_rate", "Kills while flashed %", "info", "high", "pct",
		"Share of kills the player landed while flashed themselves. Occasional flashed kills " +
			"happen from muscle memory; a high rate is unusual."},

	{"kill_model_rate", "Model-flagged kills %", "aim", "high", "pct",
		"Share of gun kills a small model, trained on CS2CD (a public set of CS2 matches with " +
			"VAC-confirmed, manually reviewed cheaters), rates as cheater-like from the 3.5 s " +
			"before the kill: how the crosshair moved, settled and stopped, and how long the " +
			"victim had been spotted. It sees no headshots, wallbangs or weapon choice - those " +
			"have their own rows. The cut-off is set so about 10% of a clean player's kills " +
			"cross it; like every row it is scored against same-rank players here, so it is " +
			"evidence for review, never a verdict on its own."},
}

// FeatureIndex is FeatureDefs keyed by Key.
var FeatureIndex = func() map[string]FeatureDef {
	m := make(map[string]FeatureDef, len(FeatureDefs))
	for _, f := range FeatureDefs {
		m[f.Key] = f
	}
	return m
}()

// ContextOnly names the features that are shown and baselined but never
// scored - they reach neither the level nor the composite. Each has no
// defensible ONE-SIDED suspicious direction on its own:
//
//   - first_sight_div, dumb_deaths: the "performance-skill inconsistency"
//     idea is a CONJUNCTION (plays badly AND shoots inhumanly). Scored alone,
//     a large divergence or many no-damage deaths flags weak players, and a
//     small divergence flags good crosshair placement.
//   - tot_median: short time-on-target is one soft-aim reading, a lock-on
//     aimbot the opposite one.
//   - round_flick_cv, round_settle_cv: a toggler raises the CV, always-on
//     assistance lowers it, so neither direction is right on its own.
//   - flick_speed, flick_rifle: on CS2CD's 545 cheater
//     player-matches the per-kill flick is more extreme at BOTH ends - a
//     fatter snap tail (q99 6.9 vs 5.3 °/tick) and four times the still
//     kills (≤ 0.02 °/tick for the last 10 ticks: 7.3% vs 2.0%; locally
//     5.7% vs 0.5%) - so a p90 sits between them and ranked cheaters BELOW
//     clean players (AUC 0.47 / 0.47). The still kills are already scored
//     through kill_model_rate (adding them as a column moved CV AUC 0.9300 →
//     0.9307). flick_sniper stays scored: it separates (AUC 0.59).
//
// Until a two-sided or interaction test is built for them (and labelled data
// exists to check it), they are context.
//
// One more is context for a different reason - it is SUPERSEDED, not
// undirected:
//
//   - occl_placebo_ratio: occl_surprise_ratio scores the same frames against
//     the same placebo prior, weighting each hit by its bits instead of
//     counting it once, and the two correlate at r = 0.94 over 240
//     player-matches. Scoring both would count one trait twice; the rate ratio
//     stays visible because it is the easier of the two to read.
var ContextOnly = map[string]bool{
	"first_sight_div": true, "dumb_deaths": true, "tot_median": true,
	"round_flick_cv": true, "round_settle_cv": true,
	"occl_placebo_ratio": true,
	"flick_speed": true, "flick_rifle": true,
}

// CountFeatures are the rates whose trials are close to independent, so a
// beta-binomial can score the count itself (baselines.ScoreCount): a kill is
// a headshot or not, an engagement's first hit is or is not. The store keeps
// their trial count beside the value.
//
// Left out on purpose:
//   - hits_moving: its trials are HITS, and the hits of one spray share one
//     movement state - binomial noise over them would be far too small and
//     every strafing spray would read as evidence.
//   - occl_track_rate: its trials are frames, autocorrelated within a hold
//     (the reason the team-information features bootstrap by round).
//   - dumb_deaths: context only.
var CountFeatures = map[string]bool{
	"hs_rate": true, "first_bullet_hs": true,
	"smoke_kill_rate": true, "wallbang_rate": true, "blind_kill_rate": true,
	// kill_model_rate: one trial per gun kill. The model reads each kill's own
	// window, so kills are as independent as hs_rate's are.
	"kill_model_rate": true,
}

// nonGunWeapons are the demoinfocs display names (what cmd/overwatch writes
// into damage[].weapon) of damage that is not a bullet: grenades, fire, the
// knife, the zeus, the bomb. 16% of the corpus's damage rows were these, and
// every one entered hits_moving (a molotov burning while its thrower runs
// away is a "hit while moving") and could open an engagement for
// first_bullet_hs with a hitgroup that is never the head.
var nonGunWeapons = map[string]bool{
	"HE Grenade": true, "Molotov": true, "Incendiary Grenade": true, "Flashbang": true,
	"Smoke Grenade": true, "Decoy Grenade": true, "Zeus x27": true, "C4": true, "World": true,
}

// An EMPTY weapon name (the extractor's nil Equipment) is kept: unknown is
// not evidence of a grenade, the same rule GunDamage applies to a row the
// kill graph cannot place.

func isGunWeapon(w string) bool {
	if nonGunWeapons[w] {
		return false
	}
	lw := strings.ToLower(w)
	return !strings.Contains(lw, "knife") && !strings.Contains(lw, "bayonet") && !strings.Contains(lw, "grenade")
}

// teamsFromKills splits the match's players into two teams by 2-colouring the
// kill graph: cmd/overwatch drops team kills, so every kill joins two
// opponents, and team membership is fixed for a whole match (sides swap, teams
// do not). Returns nil when the graph is not 2-colourable - a player who
// changed team mid-match - so callers keep every row rather than guess.
func teamsFromKills(kills []RawKill) map[string]int {
	adj := map[string][]string{}
	for _, k := range kills {
		if k.AttackerID == "" || k.VictimID == "" || k.AttackerID == k.VictimID {
			continue
		}
		adj[k.AttackerID] = append(adj[k.AttackerID], k.VictimID)
		adj[k.VictimID] = append(adj[k.VictimID], k.AttackerID)
	}
	ids := make([]string, 0, len(adj))
	for id := range adj {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	team := map[string]int{}
	comp := 0
	for _, start := range ids {
		if _, ok := team[start]; ok {
			continue
		}
		// Each connected component gets its own pair of colours, so two
		// components never claim to be the same team.
		team[start] = 2 * comp
		queue := []string{start}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			for _, nb := range adj[id] {
				want := team[id] ^ 1
				if got, ok := team[nb]; ok {
					if got != want {
						return nil
					}
					continue
				}
				team[nb] = want
				queue = append(queue, nb)
			}
		}
		comp++
	}
	return team
}

// GunDamage is the damage rows that are bullets fired at an opponent - what
// hits_moving, first_bullet_hs and the engagement grouping mean by a "hit".
// Team damage is recognised from the kill graph (teamsFromKills); a row
// between players the graph cannot place is kept.
func GunDamage(raw *RawExtract) []RawDamage {
	team := teamsFromKills(raw.Kills)
	out := make([]RawDamage, 0, len(raw.Damage))
	for _, d := range raw.Damage {
		if !isGunWeapon(d.Weapon) {
			continue
		}
		if team != nil {
			ta, okA := team[d.AttackerID]
			tv, okV := team[d.VictimID]
			if okA && okV && ta == tv {
				continue
			}
		}
		out = append(out, d)
	}
	return out
}

// baselineOnlyKeys are the feature keys ComputeFeatures contributes to a
// baseline store WITHOUT declaring a FeatureDefs column: the realistic-latency
// twins of the tracking rates, baselined so they can be scored but never shown
// as a column of their own (in the team-information model the realistic end
// is shown as a range and a note, never as a level).
var baselineOnlyKeys = []string{"occl_track_solo_real", "occl_track_team_real"}

// BaselineKeys is every feature key this package may write into a
// baselines.Store - FeatureDefs plus baselineOnlyKeys. It is what
// internal/analysis/overwatch passes as its owned set to Store.UpdateMatch,
// so that replacing one match's Overwatch samples cannot touch the utility
// rating's samples for the same match. A new feature must be listed here:
// the store is shared, so an unlisted key is a sample that never gets
// replaced (a test fails on any emitted key missing from this list).
var BaselineKeys = func() []string {
	keys := make([]string, 0, len(FeatureDefs)+len(baselineOnlyKeys))
	for _, f := range FeatureDefs {
		keys = append(keys, f.Key)
	}
	keys = append(keys, baselineOnlyKeys...)
	return keys
}()

// ── small math helpers ───────────────────────────────────────────────────

// pctile is a linear-interpolation percentile over its own sorted copy of
// vals (same formula as stats.percentile). ok=false on an empty slice.
func pctile(vals []float64, q float64) (float64, bool) {
	if len(vals) == 0 {
		return 0, false
	}
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	if len(sorted) == 1 {
		return sorted[0], true
	}
	pos := float64(len(sorted)-1) * q
	lo := int(math.Floor(pos))
	hi := lo + 1
	if hi > len(sorted)-1 {
		hi = len(sorted) - 1
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac, true
}

// corr is Pearson's r over paired samples; ok=false below 8 pairs or a
// zero-variance side.
func corr(xs, ys []float64) (float64, bool) {
	n := len(xs)
	if n < 8 {
		return 0, false
	}
	// Each sum is compensated (internal/pymath), so the result is stable.
	mx, my := pymath.Sum(xs)/float64(n), pymath.Sum(ys)/float64(n)
	sq := func(vals []float64, m float64) float64 {
		return pymath.SumFunc(vals, func(v float64) float64 { d := v - m; return d * d })
	}
	sx, sy := math.Sqrt(sq(xs, mx)), math.Sqrt(sq(ys, my))
	if sx == 0 || sy == 0 {
		return 0, false
	}
	dots := make([]float64, n)
	for i := 0; i < n; i++ {
		dots[i] = (xs[i] - mx) * (ys[i] - my)
	}
	return pymath.Sum(dots) / (sx * sy), true
}

// wrapDeg wraps an angle difference into [-180, 180): ((d+180) mod 360) -
// 180, with a floored (never negative) modulo - Go's math.Mod returns a
// negative result for a negative dividend, hence pyMod.
func wrapDeg(d float64) float64 {
	return pyMod(d+180.0, 360.0) - 180.0
}

func pyMod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m < 0 {
		m += b
	}
	return m
}

// cv is the coefficient of variation (population std / mean); ok=false
// below 4 samples or a near-zero mean.
func cv(vals []float64) (float64, bool) {
	if len(vals) < 4 {
		return 0, false
	}
	mean := pymath.Sum(vals) / float64(len(vals))
	if mean < 1e-6 {
		return 0, false
	}
	std := math.Sqrt(pymath.SumFunc(vals, func(v float64) float64 { d := v - mean; return d * d }) / float64(len(vals)))
	return std / mean, true
}

// streakBlockCounts partitions streak start-ticks into fixed-width tick
// blocks and counts streaks per block - a genuine resampling unit for
// bootstrapping occl_streaks (resampling the streak list itself to its own
// length always returns a same-length list, a zero-width CI). Callers use
// blockTicks=1024.
func streakBlockCounts(streaks []RawOccStreak, blockTicks int) []int {
	if len(streaks) == 0 {
		return nil
	}
	starts := make([]int, len(streaks))
	hi := streaks[0].EndTick
	for i, s := range streaks {
		starts[i] = s.StartTick
		if s.EndTick > hi {
			hi = s.EndTick
		}
	}
	sort.Ints(starts)
	lo := starts[0]
	nBlocks := (hi-lo)/blockTicks + 1
	if nBlocks < 1 {
		nBlocks = 1
	}
	counts := make([]int, nBlocks)
	for _, t := range starts {
		idx := (t - lo) / blockTicks
		if idx > nBlocks-1 {
			idx = nBlocks - 1
		}
		counts[idx]++
	}
	return counts
}

// ── Bootstrap reducers, split by the raw-value type each one consumes ────
//
// Each feature's point estimate is recomputed on resampled raw values to
// get its confidence interval. The raw shapes differ ([]float64, (x, y)
// pairs, block counts, per-round rows), so the reducers live in one map or
// function per FeatMeta.Kind; overwatch.go's bootstrap-CI dispatch picks
// the right one by (kind, key).

// ContStatFns are the reducers over a raw []float64 sample list
// (FeatMeta.ContRaw of the KindCont features).
var ContStatFns = map[string]func([]float64) (float64, bool){
	"flick_speed":      func(vs []float64) (float64, bool) { return pctile(vs, 0.9) },
	"flick_sniper":     func(vs []float64) (float64, bool) { return pctile(vs, 0.9) },
	"flick_rifle":      func(vs []float64) (float64, bool) { return pctile(vs, 0.9) },
	"settle_smooth":    meanStatFn,
	"settle_sniper":    meanStatFn,
	"settle_rifle":     meanStatFn,
	"settle_signflips": meanStatFn,
	"missing_badness":  func(vs []float64) (float64, bool) { return pctile(vs, 0.1) },
	"tot_median":       func(vs []float64) (float64, bool) { return pctile(vs, 0.5) },
	"first_sight_div":  func(vs []float64) (float64, bool) { return pctile(vs, 0.5) },
	"reaction_ms":      func(vs []float64) (float64, bool) { return pctile(vs, 0.5) },
	"round_flick_cv":   cv,
	"round_settle_cv":  cv,
}

// meanStatFn is the correctly rounded mean, not a float running sum (see
// internal/pymath).
func meanStatFn(vs []float64) (float64, bool) {
	return pymath.Mean(vs)
}

// CorrStatFn is pitch_corr's reducer (the only KindCorr feature), over
// resampled (x, y) pairs.
func CorrStatFn(pairs [][2]float64) (float64, bool) {
	xs := make([]float64, len(pairs))
	ys := make([]float64, len(pairs))
	for i, p := range pairs {
		xs[i], ys[i] = p[0], p[1]
	}
	return corr(xs, ys)
}

// RoundBlockStatFns reduce resampled per-round rows (KindRoundBlocks). A rate
// row is [track, total]; a lift row is [uninformed track, uninformed total,
// informed track, informed total].
var RoundBlockStatFns = map[string]func([][]float64) (float64, bool){
	"occl_track_solo":     roundRate,
	"occl_track_team":     roundRate,
	"occl_info_lift":      roundLift,
	"occl_follow":         roundRate,
	"occl_placebo_ratio":  roundLift,  // real uninformed rate / placebo rate: the same shape
	"occl_surprise_ratio": roundRatio, // [observed bits, expected bits]
}

// roundRatio reduces [numerator, denominator] rows to Σnum / Σden.
func roundRatio(rows [][]float64) (float64, bool) {
	var a, b float64
	for _, r := range rows {
		a += r[0]
		b += r[1]
	}
	if b <= 0 {
		return 0, false
	}
	return a / b, true
}

func roundRate(rows [][]float64) (float64, bool) {
	var t, n float64
	for _, r := range rows {
		t += r[0]
		n += r[1]
	}
	if n <= 0 {
		return 0, false
	}
	return 100 * t / n, true
}

func roundLift(rows [][]float64) (float64, bool) {
	var ut, un, it, in float64
	for _, r := range rows {
		ut += r[0]
		un += r[1]
		it += r[2]
		in += r[3]
	}
	if un <= 0 || in <= 0 || it <= 0 {
		return 0, false
	}
	return (ut / un) / (it / in), true
}

// BlockSumStatFn is occl_streaks' reducer (the only KindCountBlocks
// feature): the sum of resampled per-block streak counts.
func BlockSumStatFn(blocks []int) (float64, bool) {
	sum := 0
	for _, b := range blocks {
		sum += b
	}
	return float64(sum), true
}

// ── Window-derived per-kill metrics ──────────────────────────────────────

// windowMetrics holds the flick/settle metrics for one kill window.
// Smooth/Flips are nil when fewer than 6 settle-eligible frames exist,
// independent of whether the window qualified at all (len(pre) >= 8).
type windowMetrics struct {
	Flick      float64
	Smooth     *float64
	Flips      *int
	StepsYaw   []float64
	StepsPitch []float64
	// PitchPairs are (step, next step) pairs of ADJACENT pitch steps in this
	// window - pitch_corr's input. Pairing neighbours of StepsPitch
	// concatenated across windows would pair the last step of one kill with
	// the first of the next and bridge every gap.
	PitchPairs [][2]float64
}

// windowRow is one row of a RawWindow.Rows entry, indexed by the Col*
// constants above. Input is trusted to be well-formed (cmd/overwatch writes
// fixed-width rows): a short row panics rather than every access being
// bounds-checked.
type windowRow = []float64

// computeWindowMetrics returns nil when the window doesn't qualify (fewer
// than 8 pre-kill frames in [-30, 0]).
func computeWindowMetrics(rows [][]float64) *windowMetrics {
	pre := make([]windowRow, 0, len(rows))
	for _, r := range rows {
		if r[ColRel] >= -30 && r[ColRel] <= 0 {
			pre = append(pre, r)
		}
	}
	sort.Slice(pre, func(i, j int) bool { return pre[i][ColRel] < pre[j][ColRel] })
	if len(pre) < 8 {
		return nil
	}

	// Flick speed: max combined angular step over the last 10 frames pre-kill.
	var flick float64
	var stepsYaw, stepsPitch []float64
	var pitchPairs [][2]float64
	var prev windowRow
	lastStepEnd, lastPitch := math.NaN(), 0.0
	for _, r := range pre {
		if prev != nil && r[ColRel]-prev[ColRel] == 1 {
			dy := wrapDeg(r[ColYaw] - prev[ColYaw])
			dp := r[ColPitch] - prev[ColPitch]
			stepsYaw = append(stepsYaw, dy)
			stepsPitch = append(stepsPitch, dp)
			// A lag-1 pair only when this step starts where the last one ended.
			if prev[ColRel] == lastStepEnd {
				pitchPairs = append(pitchPairs, [2]float64{lastPitch, dp})
			}
			lastStepEnd, lastPitch = r[ColRel], dp
			if r[ColRel] >= -10 {
				if h := math.Hypot(dy, dp); h > flick {
					flick = h
				}
			}
		}
		prev = r
	}

	// Settle curve: angle-to-victim over the last 15 frames before the shot.
	type pt struct {
		rel, ang float64
	}
	var settle []pt
	for _, r := range pre {
		if r[ColRel] >= -15 && r[ColAng] >= 0 {
			settle = append(settle, pt{r[ColRel], r[ColAng]})
		}
	}
	var smooth *float64
	var flips *int
	if len(settle) >= 6 {
		var moving []float64
		for i := 0; i < len(settle)-1; i++ {
			moving = append(moving, settle[i+1].ang-settle[i].ang)
		}
		var movingNZ []float64
		for _, d := range moving {
			if math.Abs(d) > 1e-6 {
				movingNZ = append(movingNZ, d)
			}
		}
		if len(movingNZ) > 0 {
			neg := 0
			for _, d := range movingNZ {
				if d < 0 {
					neg++
				}
			}
			s := float64(neg) / float64(len(movingNZ))
			smooth = &s

			signs := make([]bool, len(movingNZ))
			for i, d := range movingNZ {
				signs[i] = d > 0
			}
			f := 0
			for i := 0; i < len(signs)-1; i++ {
				if signs[i] != signs[i+1] {
					f++
				}
			}
			flips = &f
		}
	}

	return &windowMetrics{Flick: flick, Smooth: smooth, Flips: flips, StepsYaw: stepsYaw, StepsPitch: stepsPitch,
		PitchPairs: pitchPairs}
}

// ── FeatMeta ──────────────────────────────────────────────────────────────

// FeatMetaKind says which raw shape backs a feature's point estimate and
// which reducer (if any) replicates it during bootstrapping.
type FeatMetaKind string

const (
	KindProp        FeatMetaKind = "prop"         // raw: (successes, trials) -> Wilson interval
	KindCont        FeatMetaKind = "cont"         // raw: []float64 -> ContStatFns[key]
	KindCorr        FeatMetaKind = "corr"         // raw: [][2]float64 -> CorrStatFn
	KindCountBlocks FeatMetaKind = "count_blocks" // raw: []int -> BlockSumStatFn
	KindRoundBlocks FeatMetaKind = "round_blocks" // raw: [][]float64 per round -> RoundBlockStatFns[key]
)

// FeatMeta is one feature's sample size and underlying raw values/counts,
// used by internal/analysis/overwatch to attach confidence intervals. A
// feature missing from a player's FeatMeta map has no CI (e.g. it wasn't
// computed for that player at all).
type FeatMeta struct {
	Kind FeatMetaKind
	N    int

	PropSucc   int // Kind == KindProp
	PropTrials int

	ContRaw []float64 // Kind == KindCont

	CorrRaw [][2]float64 // Kind == KindCorr

	BlocksRaw []int // Kind == KindCountBlocks

	// Kind == KindRoundBlocks: one row of weighted sums per round. Pair-frames
	// inside a round are heavily autocorrelated, so the round - not the frame -
	// is the resampling unit; a Wilson interval over frames would overstate
	// certainty by orders of magnitude.
	RoundsRaw [][]float64
}

// Extras carries the per-kill flick values used for moment ranking in
// internal/analysis/overwatch (the per-match flick-p95 threshold and each
// flagged kill's own flick value).
type Extras struct {
	KillFlicks []KillFlick
	// KillModel: each gun kill's kill-model probability, for the "model"
	// reason on a reviewable kill moment. Empty when no model is loaded.
	KillModel []KillModelScore
}

// KillModelScore is one kill's probability from internal/analysis/killmodel,
// and whether it reached that model's threshold (counted in kill_model_rate).
type KillModelScore struct {
	KillIdx int
	Prob    float64
	Flagged bool
}

// KillFlick is one (kill index into RawExtract.Kills, flick speed) pair.
type KillFlick struct {
	KillIdx int
	Flick   float64
}

// ── Main entry ────────────────────────────────────────────────────────────

// ComputeFeatures computes every Overwatch feature for every player of one
// extracted match. feats = {steamid: {feature: value}}
// (feats[pid]["n_kills"] is always present as a plain count); extras =
// per-player kill metrics for moment ranking; featMeta = {steamid:
// {feature: FeatMeta}}.
func ComputeFeatures(raw *RawExtract) (feats map[string]map[string]float64, extras map[string]*Extras, featMeta map[string]map[string]FeatMeta) {
	players := make(map[string]bool, len(raw.Players))
	for _, p := range raw.Players {
		players[p.SteamID] = true
	}

	feats = make(map[string]map[string]float64, len(players))
	extras = make(map[string]*Extras, len(players))
	featMeta = make(map[string]map[string]FeatMeta, len(players))
	for pid := range players {
		feats[pid] = map[string]float64{}
		extras[pid] = &Extras{}
		featMeta[pid] = map[string]FeatMeta{}
	}
	ensure := func(pid string) {
		if _, ok := feats[pid]; !ok {
			feats[pid] = map[string]float64{}
		}
		if _, ok := extras[pid]; !ok {
			extras[pid] = &Extras{}
		}
		if _, ok := featMeta[pid]; !ok {
			featMeta[pid] = map[string]FeatMeta{}
		}
	}

	// ── Kill-event rates ──
	type killRef struct {
		idx int
		k   RawKill
	}
	byAttacker := map[string][]killRef{}
	deaths := map[string][]RawKill{}
	for i, k := range raw.Kills {
		byAttacker[k.AttackerID] = append(byAttacker[k.AttackerID], killRef{i, k})
		deaths[k.VictimID] = append(deaths[k.VictimID], k)
	}

	for pid := range players {
		pk := byAttacker[pid]
		n := len(pk)
		feats[pid]["n_kills"] = float64(n)
		if n > 0 {
			var hsN, smokeN, wallbangN, blindN int
			for _, kr := range pk {
				if kr.k.Headshot {
					hsN++
				}
				if kr.k.ThroughSmoke {
					smokeN++
				}
				if kr.k.Penetrated > 0 {
					wallbangN++
				}
				if kr.k.AttackerBlind {
					blindN++
				}
			}
			feats[pid]["hs_rate"] = 100.0 * float64(hsN) / float64(n)
			feats[pid]["smoke_kill_rate"] = 100.0 * float64(smokeN) / float64(n)
			feats[pid]["wallbang_rate"] = 100.0 * float64(wallbangN) / float64(n)
			feats[pid]["blind_kill_rate"] = 100.0 * float64(blindN) / float64(n)
			featMeta[pid]["hs_rate"] = FeatMeta{Kind: KindProp, N: n, PropSucc: hsN, PropTrials: n}
			featMeta[pid]["smoke_kill_rate"] = FeatMeta{Kind: KindProp, N: n, PropSucc: smokeN, PropTrials: n}
			featMeta[pid]["wallbang_rate"] = FeatMeta{Kind: KindProp, N: n, PropSucc: wallbangN, PropTrials: n}
			featMeta[pid]["blind_kill_rate"] = FeatMeta{Kind: KindProp, N: n, PropSucc: blindN, PropTrials: n}
		}
	}

	// ── Damage-derived ──
	// Bullets at opponents only: see GunDamage. dumb_deaths below still reads
	// every row, because a molotov on the killer is damage dealt to them.
	gunDmg := GunDamage(raw)
	dmgSorted := append([]RawDamage(nil), gunDmg...)
	sort.SliceStable(dmgSorted, func(i, j int) bool {
		a, b := dmgSorted[i], dmgSorted[j]
		if a.AttackerID != b.AttackerID {
			return a.AttackerID < b.AttackerID
		}
		if a.VictimID != b.VictimID {
			return a.VictimID < b.VictimID
		}
		return a.Tick < b.Tick
	})
	type pairKey struct{ a, v string }
	var engFirst []RawDamage
	var prevKey pairKey
	prevTick := 0
	first := true
	for _, d := range dmgSorted {
		key := pairKey{d.AttackerID, d.VictimID}
		if first || key != prevKey || d.Tick-prevTick > EngagementGapTicks {
			engFirst = append(engFirst, d)
		}
		prevKey, prevTick, first = key, d.Tick, false
	}

	fbByP := map[string][]bool{}
	hitsByP := map[string][]bool{}
	for _, d := range engFirst {
		fbByP[d.AttackerID] = append(fbByP[d.AttackerID], d.HitGroup == HitgroupHead)
	}
	for _, d := range gunDmg {
		if d.AttackerSpeed >= 0 {
			hitsByP[d.AttackerID] = append(hitsByP[d.AttackerID], d.AttackerSpeed > RunSpeed)
		}
	}
	for pid := range players {
		fb := fbByP[pid]
		if len(fb) >= 5 {
			fbN := countTrue(fb)
			feats[pid]["first_bullet_hs"] = 100.0 * float64(fbN) / float64(len(fb))
			featMeta[pid]["first_bullet_hs"] = FeatMeta{Kind: KindProp, N: len(fb), PropSucc: fbN, PropTrials: len(fb)}
		}
		hits := hitsByP[pid]
		if len(hits) >= 10 {
			hitsN := countTrue(hits)
			feats[pid]["hits_moving"] = 100.0 * float64(hitsN) / float64(len(hits))
			featMeta[pid]["hits_moving"] = FeatMeta{Kind: KindProp, N: len(hits), PropSucc: hitsN, PropTrials: len(hits)}
		}
	}

	// Dumb deaths: died without ever damaging the killer that round.
	type dealtKey struct {
		a, v string
		r    int
	}
	dealt := map[dealtKey]bool{}
	for _, d := range raw.Damage {
		dealt[dealtKey{d.AttackerID, d.VictimID, d.Round}] = true
	}
	for pid := range players {
		dd := deaths[pid]
		if len(dd) >= 5 {
			noDmg := 0
			for _, k := range dd {
				if !dealt[dealtKey{pid, k.AttackerID, k.Round}] {
					noDmg++
				}
			}
			feats[pid]["dumb_deaths"] = 100.0 * float64(noDmg) / float64(len(dd))
			featMeta[pid]["dumb_deaths"] = FeatMeta{Kind: KindProp, N: len(dd), PropSucc: noDmg, PropTrials: len(dd)}
		}
	}

	// ── Window-derived aim mechanics ──
	wmByP := map[string][]*windowMetrics{}
	wmByPByRound := map[string]map[int][]*windowMetrics{}
	// wmRoundOrder is each player's rounds in first-seen order. The order of
	// the per-round means reaches cv's float sums (and the bootstrap's raw
	// list), where a Go map's random order would make the result drift.
	wmRoundOrder := map[string][]int{}
	wmByPByClass := map[string]map[string][]*windowMetrics{}

	for _, w := range raw.Windows {
		if w.Kill >= len(raw.Kills) {
			continue
		}
		k := raw.Kills[w.Kill]
		m := computeWindowMetrics(w.Rows)
		if m == nil {
			continue
		}
		pid := k.AttackerID
		ensure(pid)
		wmByP[pid] = append(wmByP[pid], m)
		if wmByPByRound[pid] == nil {
			wmByPByRound[pid] = map[int][]*windowMetrics{}
		}
		if _, seen := wmByPByRound[pid][k.Round]; !seen {
			wmRoundOrder[pid] = append(wmRoundOrder[pid], k.Round)
		}
		wmByPByRound[pid][k.Round] = append(wmByPByRound[pid][k.Round], m)
		extras[pid].KillFlicks = append(extras[pid].KillFlicks, KillFlick{w.Kill, m.Flick})

		wclass := ""
		if sniperWeapons[k.Weapon] {
			wclass = "sniper"
		} else if rifleWeapons[k.Weapon] {
			wclass = "rifle"
		}
		if wclass != "" {
			if wmByPByClass[pid] == nil {
				wmByPByClass[pid] = map[string][]*windowMetrics{}
			}
			wmByPByClass[pid][wclass] = append(wmByPByClass[pid][wclass], m)
		}
	}

	// Aggregate aim mechanics (all weapons).
	for pid, ms := range wmByP {
		if _, ok := feats[pid]; !ok {
			continue
		}
		var flicks, smooths []float64
		var flipsList []int
		for _, m := range ms {
			flicks = append(flicks, m.Flick)
			if m.Smooth != nil {
				smooths = append(smooths, *m.Smooth)
			}
			if m.Flips != nil {
				flipsList = append(flipsList, *m.Flips)
			}
		}
		sort.Float64s(flicks)
		sort.Float64s(smooths)
		if len(flicks) >= 5 {
			v, _ := pctile(flicks, 0.9)
			feats[pid]["flick_speed"] = v
			featMeta[pid]["flick_speed"] = FeatMeta{Kind: KindCont, N: len(flicks), ContRaw: append([]float64(nil), flicks...)}
		}
		if len(smooths) >= 5 {
			mv, _ := meanStatFn(smooths)
			feats[pid]["settle_smooth"] = mv
			p10, _ := pctile(smooths, 0.1)
			feats[pid]["missing_badness"] = p10
			featMeta[pid]["settle_smooth"] = FeatMeta{Kind: KindCont, N: len(smooths), ContRaw: append([]float64(nil), smooths...)}
			featMeta[pid]["missing_badness"] = FeatMeta{Kind: KindCont, N: len(smooths), ContRaw: append([]float64(nil), smooths...)}
		}
		if len(flipsList) >= 5 {
			flipsF := make([]float64, len(flipsList))
			for i, f := range flipsList {
				flipsF[i] = float64(f)
			}
			// statistics.mean over ints: the exact mean, as Mean computes.
			feats[pid]["settle_signflips"], _ = pymath.Mean(flipsF)
			featMeta[pid]["settle_signflips"] = FeatMeta{Kind: KindCont, N: len(flipsList), ContRaw: flipsF}
		}
		var pairs [][2]float64
		for _, m := range ms {
			pairs = append(pairs, m.PitchPairs...)
		}
		if len(pairs) >= 49 {
			if c, ok := CorrStatFn(pairs); ok {
				feats[pid]["pitch_corr"] = c
				featMeta[pid]["pitch_corr"] = FeatMeta{Kind: KindCorr, N: len(pairs), CorrRaw: pairs}
			}
		}
	}

	// Round-by-round variance.
	for pid := range players {
		rndMap := wmByPByRound[pid]
		var rndFlickMeans, rndSmoothMeans []float64
		for _, rnd := range wmRoundOrder[pid] {
			ms := rndMap[rnd]
			if len(ms) == 0 {
				continue
			}
			rndFlickMeans = append(rndFlickMeans,
				pymath.SumFunc(ms, func(m *windowMetrics) float64 { return m.Flick })/float64(len(ms)))
			var sm []float64
			for _, m := range ms {
				if m.Smooth != nil {
					sm = append(sm, *m.Smooth)
				}
			}
			if len(sm) > 0 {
				rndSmoothMeans = append(rndSmoothMeans, pymath.Sum(sm)/float64(len(sm)))
			}
		}
		if cvF, ok := cv(rndFlickMeans); ok {
			feats[pid]["round_flick_cv"] = cvF
			featMeta[pid]["round_flick_cv"] = FeatMeta{Kind: KindCont, N: len(rndFlickMeans), ContRaw: rndFlickMeans}
		}
		if cvS, ok := cv(rndSmoothMeans); ok {
			feats[pid]["round_settle_cv"] = cvS
			featMeta[pid]["round_settle_cv"] = FeatMeta{Kind: KindCont, N: len(rndSmoothMeans), ContRaw: rndSmoothMeans}
		}
	}

	// Weapon-stratified flick + settle.
	for pid := range players {
		for _, wclass := range []string{"sniper", "rifle"} {
			ms := wmByPByClass[pid][wclass]
			var flicks, smooths []float64
			for _, m := range ms {
				flicks = append(flicks, m.Flick)
				if m.Smooth != nil {
					smooths = append(smooths, *m.Smooth)
				}
			}
			sort.Float64s(flicks)
			sort.Float64s(smooths)
			if len(flicks) >= 3 {
				v, _ := pctile(flicks, 0.9)
				feats[pid]["flick_"+wclass] = v
				featMeta[pid]["flick_"+wclass] = FeatMeta{Kind: KindCont, N: len(flicks), ContRaw: append([]float64(nil), flicks...)}
			}
			if len(smooths) >= 3 {
				mv, _ := meanStatFn(smooths)
				feats[pid]["settle_"+wclass] = mv
				featMeta[pid]["settle_"+wclass] = FeatMeta{Kind: KindCont, N: len(smooths), ContRaw: append([]float64(nil), smooths...)}
			}
		}
	}

	// ── Kill model (internal/analysis/killmodel) ──
	// No model (or one trained on other feature names) = no opinion, never a
	// guess: the row is simply absent, like any feature without enough data.
	if km, err := killmodel.Default(KillVectorNames); err == nil {
		succ, trials := map[string]int{}, map[string]int{}
		for _, kv := range KillVectors(raw) {
			if !players[kv.AttackerID] {
				continue
			}
			ensure(kv.AttackerID)
			p := km.Prob(kv.X)
			flagged := p >= km.Threshold
			trials[kv.AttackerID]++
			if flagged {
				succ[kv.AttackerID]++
			}
			extras[kv.AttackerID].KillModel = append(extras[kv.AttackerID].KillModel,
				KillModelScore{KillIdx: kv.KillIdx, Prob: p, Flagged: flagged})
		}
		for pid := range players {
			n := trials[pid]
			if n == 0 {
				continue
			}
			feats[pid]["kill_model_rate"] = 100.0 * float64(succ[pid]) / float64(n)
			featMeta[pid]["kill_model_rate"] = FeatMeta{Kind: KindProp, N: n, PropSucc: succ[pid], PropTrials: n}
		}
	}

	// ── ToT ──
	for pid := range players {
		eps := append([]int(nil), raw.TotEpisodes[pid]...)
		sort.Ints(eps)
		if len(eps) >= 10 {
			epsF := make([]float64, len(eps))
			for i, e := range eps {
				epsF[i] = float64(e)
			}
			v, _ := pctile(epsF, 0.5)
			feats[pid]["tot_median"] = v
			featMeta[pid]["tot_median"] = FeatMeta{Kind: KindCont, N: len(eps), ContRaw: epsF}
		}
	}

	// ── Occlusion ──
	for pid := range players {
		o, ok := raw.Occlusion[pid]
		if ok && o.TotalFrames >= 2000 {
			feats[pid]["occl_track_rate"] = 100.0 * float64(o.TrackFrames) / float64(o.TotalFrames)
			feats[pid]["occl_streaks"] = float64(len(o.Streaks))
			featMeta[pid]["occl_track_rate"] = FeatMeta{Kind: KindProp, N: o.TotalFrames, PropSucc: o.TrackFrames, PropTrials: o.TotalFrames}
			blockCounts := streakBlockCounts(o.Streaks, 1024)
			if len(blockCounts) > 0 {
				featMeta[pid]["occl_streaks"] = FeatMeta{Kind: KindCountBlocks, N: len(blockCounts), BlocksRaw: blockCounts}
			}
		}
		if ok && o.Info != nil {
			infoFeatures(pid, o, feats, featMeta)
		}
	}

	// ── First sight: divergence + reaction ──
	type dmgPairKey struct{ a, v string }
	dmgByPair := map[dmgPairKey][]int{}
	// Sight -> BULLET damage: a grenade landing on someone within a second of
	// spotting them is not a reaction time.
	for _, d := range gunDmg {
		key := dmgPairKey{d.AttackerID, d.VictimID}
		dmgByPair[key] = append(dmgByPair[key], d.Tick)
	}
	for k := range dmgByPair {
		sort.Ints(dmgByPair[k])
	}
	divByP := map[string][]float64{}
	reactByP := map[string][]float64{}
	tickrate := raw.Tickrate
	if tickrate == 0 {
		tickrate = 64.0
	}
	for _, s := range raw.FirstSights {
		key := dmgPairKey{s.ObserverID, s.EnemyID}
		var hitTick *int
		for _, t := range dmgByPair[key] {
			if s.Tick <= t && t <= s.Tick+ReactionJoinTicks {
				tCopy := t
				hitTick = &tCopy
				break
			}
		}
		if hitTick != nil {
			divByP[s.ObserverID] = append(divByP[s.ObserverID], s.Divergence)
			reactByP[s.ObserverID] = append(reactByP[s.ObserverID], 1000.0*float64(*hitTick-s.Tick)/tickrate)
		}
	}
	for pid := range players {
		dv := append([]float64(nil), divByP[pid]...)
		sort.Float64s(dv)
		if len(dv) >= 8 {
			v, _ := pctile(dv, 0.5)
			feats[pid]["first_sight_div"] = v
			featMeta[pid]["first_sight_div"] = FeatMeta{Kind: KindCont, N: len(dv), ContRaw: dv}
		}
		rc := append([]float64(nil), reactByP[pid]...)
		sort.Float64s(rc)
		if len(rc) >= 8 {
			v, _ := pctile(rc, 0.5)
			feats[pid]["reaction_ms"] = v
			featMeta[pid]["reaction_ms"] = FeatMeta{Kind: KindCont, N: len(rc), ContRaw: rc}
		}
	}

	return feats, extras, featMeta
}

func countTrue(bs []bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// ── Timing metrics + spotted-shot accuracy - player-page metrics ─────────
// Deliberately separate from ComputeFeatures above: no rank-banded
// baseline, no confidence intervals, no anti-cheat percentile framing.
// a_fired is only known for the LIVE frame, so a kill window's
// reconstructed pre-kill portion always reads a_fired back as 0;
// ComputeTimingFeatures therefore cross-references the match's own shots[]
// by tick instead.

// MinTimingSamples: a couple of kills is noise, not a measurement.
const MinTimingSamples = 5

// gunClasses excludes grenades/knife/bomb/etc. - weaponclass.Class() values
// worth calling "accuracy".
var gunClasses = map[string]bool{
	"rifle": true, "sniper": true, "smg": true, "pistol": true, "shotgun": true, "lmg": true,
}

// TimingValue is a median-plus-sample-size pair.
type TimingValue struct {
	Value float64
	N     int
}

// TimingResult is one player's timing metrics. TimeToKill/Shoot/Damage are
// nil below MinTimingSamples - "not enough data" and "instant" must never
// look the same.
type TimingResult struct {
	TimeToKill   *TimingValue
	TimeToShoot  *TimingValue
	TimeToDamage *TimingValue
	SpottedAcc   map[string]TimingValue
	// SpottedAccOrder is SpottedAcc's keys in the order each weapon class
	// was first seen in this player's shots. The player page lists them in
	// this order.
	SpottedAccOrder []string
}

// ComputeTimingFeatures computes the player-page timing metrics. shots is
// this match's own shots[] (see above); nil simply skips
// time_to_shoot/spotted_acc rather than erroring. Returns medians in
// SECONDS (spotted_acc in %).
func ComputeTimingFeatures(raw *RawExtract, shots []ShotInput) map[string]TimingResult {
	tickrate := raw.Tickrate
	if tickrate == 0 {
		tickrate = 64.0
	}

	type pairKey struct{ a, v string }
	dmgByPair := map[pairKey][]int{}
	for _, d := range raw.Damage {
		dmgByPair[pairKey{d.AttackerID, d.VictimID}] = append(dmgByPair[pairKey{d.AttackerID, d.VictimID}], d.Tick)
	}
	for k := range dmgByPair {
		sort.Ints(dmgByPair[k])
	}

	type shotEntry struct {
		tick   int
		weapon string
	}
	shotsByID := map[string][]shotEntry{}
	if len(shots) > 0 {
		idByName := map[string]string{}
		for _, p := range raw.Players {
			idByName[p.Name] = p.SteamID
		}
		for _, s := range shots {
			pid, ok := idByName[s.PlayerName]
			if !ok || pid == "" || s.Tick == nil {
				continue
			}
			shotsByID[pid] = append(shotsByID[pid], shotEntry{*s.Tick, s.Weapon})
		}
		for k := range shotsByID {
			sort.Slice(shotsByID[k], func(i, j int) bool { return shotsByID[k][i].tick < shotsByID[k][j].tick })
		}
	}
	shotTicksByID := map[string][]int{}
	for pid, lst := range shotsByID {
		ticks := make([]int, len(lst))
		for i, e := range lst {
			ticks[i] = e.tick
		}
		shotTicksByID[pid] = ticks
	}

	killByP := map[string][]float64{}
	shootByP := map[string][]float64{}
	dmgTimeByP := map[string][]float64{}
	type accBucket struct{ shots, hits int }
	accByP := map[string]map[string]*accBucket{}
	accOrder := map[string][]string{} // first-seen class order per player

	for _, w := range raw.Windows {
		if w.Kill >= len(raw.Kills) {
			continue
		}
		k := raw.Kills[w.Kill]
		pid := k.AttackerID
		killTick := k.Tick

		var rows [][]float64
		for _, r := range w.Rows {
			if r[ColRel] <= 0 {
				rows = append(rows, r)
			}
		}
		if len(rows) == 0 {
			continue
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i][ColRel] < rows[j][ColRel] })

		firstSpotIdx := -1
		for i, r := range rows {
			if r[ColSpotted] != 0 {
				firstSpotIdx = i
				break
			}
		}
		if firstSpotIdx <= 0 {
			continue
		}
		firstSpotRel := int(rows[firstSpotIdx][ColRel])
		firstSpotAbs := killTick + firstSpotRel

		killByP[pid] = append(killByP[pid], float64(0-firstSpotRel)/tickrate)

		pairTicks := dmgByPair[pairKey{k.AttackerID, k.VictimID}]
		var dmgTick *int
		for _, t := range pairTicks {
			if t >= firstSpotAbs {
				tCopy := t
				dmgTick = &tCopy
				break
			}
		}
		if dmgTick != nil {
			dmgTimeByP[pid] = append(dmgTimeByP[pid], float64(*dmgTick-firstSpotAbs)/tickrate)
		}

		sTicks := shotTicksByID[pid]
		if len(sTicks) > 0 {
			i := sort.SearchInts(sTicks, firstSpotAbs)
			if i < len(sTicks) && sTicks[i] <= killTick+32 {
				shootByP[pid] = append(shootByP[pid], float64(sTicks[i]-firstSpotAbs)/tickrate)
			}
		}

		rowByRel := map[int][]float64{}
		for _, r := range rows {
			rowByRel[int(r[ColRel])] = r
		}
		for _, e := range shotsByID[pid] {
			rel := e.tick - killTick
			if rel < firstSpotRel || rel > 0 {
				continue
			}
			row, ok := rowByRel[rel]
			if !ok || row[ColSpotted] == 0 {
				continue
			}
			gclass := weaponclass.Class(e.weapon)
			if !gunClasses[gclass] {
				continue
			}
			if accByP[pid] == nil {
				accByP[pid] = map[string]*accBucket{}
			}
			b := accByP[pid][gclass]
			if b == nil {
				b = &accBucket{}
				accByP[pid][gclass] = b
				accOrder[pid] = append(accOrder[pid], gclass)
			}
			b.shots++
			for _, pTick := range pairTicks {
				if abs(pTick-e.tick) <= 2 {
					b.hits++
					break
				}
			}
		}
	}

	entry := func(vals []float64) *TimingValue {
		if len(vals) < MinTimingSamples {
			return nil
		}
		v, _ := pctile(vals, 0.5)
		return &TimingValue{Value: roundTo(v, 3), N: len(vals)}
	}

	pids := map[string]bool{}
	for pid := range killByP {
		pids[pid] = true
	}
	for pid := range shootByP {
		pids[pid] = true
	}
	for pid := range dmgTimeByP {
		pids[pid] = true
	}
	for pid := range accByP {
		pids[pid] = true
	}

	out := map[string]TimingResult{}
	for pid := range pids {
		spottedAcc := map[string]TimingValue{}
		var order []string
		for _, gclass := range accOrder[pid] {
			b := accByP[pid][gclass]
			if b.shots >= MinTimingSamples {
				spottedAcc[gclass] = TimingValue{Value: roundTo(100.0*float64(b.hits)/float64(b.shots), 1), N: b.shots}
				order = append(order, gclass)
			}
		}
		out[pid] = TimingResult{
			TimeToKill:      entry(killByP[pid]),
			TimeToShoot:     entry(shootByP[pid]),
			TimeToDamage:    entry(dmgTimeByP[pid]),
			SpottedAcc:      spottedAcc,
			SpottedAccOrder: order,
		}
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// roundTo is internal/stats.RoundTo (exact decimal rounding, ties to even;
// see its doc), duplicated so this package does not import internal/stats.
func roundTo(x float64, places int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', places, 64), 64)
	if err != nil {
		return x
	}
	return v
}

// infoFeatures computes the team-information features from one player's
// raw accounting (cmd/overwatch/teaminfo.go):
//
//	occl_track_solo / _team   weighted uninformed tracking rate, generous
//	                          latency - the values scoring and flags use
//	occl_track_*_real         the same with literature reaction/callout
//	                          latency; baselined like any feature, shown as
//	                          the other end of the range, never flagged alone
//	occl_info_lift            uninformed rate / informed rate (team, generous)
func infoFeatures(pid string, o RawOcclusion, feats map[string]map[string]float64, featMeta map[string]map[string]FeatMeta) {
	in := o.Info
	rows := func(pick func(RawInfo) RawInfoSums) [][]float64 {
		out := make([][]float64, 0, len(o.InfoRounds))
		for _, r := range o.InfoRounds {
			s := pick(r)
			out = append(out, []float64{s.Track, s.Total})
		}
		return out
	}
	rate := func(key string, s RawInfoSums, pick func(RawInfo) RawInfoSums) {
		minW := infoMinWeight
		if key == "occl_follow" {
			minW = followMinWeight
		}
		if s.Total < minW {
			return
		}
		v, _ := s.Rate()
		feats[pid][key] = v
		featMeta[pid][key] = FeatMeta{Kind: KindRoundBlocks, N: len(o.InfoRounds), RoundsRaw: rows(pick)}
	}
	rate("occl_track_solo", in.SoloGen, func(r RawInfo) RawInfoSums { return r.SoloGen })
	rate("occl_track_team", in.TeamGen, func(r RawInfo) RawInfoSums { return r.TeamGen })
	if in.SoloReal.Total >= infoMinWeight {
		feats[pid]["occl_track_solo_real"], _ = in.SoloReal.Rate()
	}
	if in.TeamReal.Total >= infoMinWeight {
		feats[pid]["occl_track_team_real"], _ = in.TeamReal.Rate()
	}
	if in.TeamGen.Total >= infoMinWeight && in.Informed.Total >= infoMinWeight && in.Informed.Track > 0 {
		lr := make([][]float64, 0, len(o.InfoRounds))
		for _, r := range o.InfoRounds {
			lr = append(lr, []float64{r.TeamGen.Track, r.TeamGen.Total, r.Informed.Track, r.Informed.Total})
		}
		if v, ok := roundLift([][]float64{{in.TeamGen.Track, in.TeamGen.Total, in.Informed.Track, in.Informed.Total}}); ok {
			feats[pid]["occl_info_lift"] = v
			featMeta[pid]["occl_info_lift"] = FeatMeta{Kind: KindRoundBlocks, N: len(o.InfoRounds), RoundsRaw: lr}
		}
	}

	rate("occl_follow", in.Follow, func(r RawInfo) RawInfoSums { return r.Follow })
	if in.TeamGen.Total >= infoMinWeight && in.Placebo.Total >= infoMinWeight && in.Placebo.Track > 0 {
		pr := make([][]float64, 0, len(o.InfoRounds))
		for _, r := range o.InfoRounds {
			pr = append(pr, []float64{r.TeamGen.Track, r.TeamGen.Total, r.Placebo.Track, r.Placebo.Total})
		}
		if v, ok := roundLift([][]float64{{in.TeamGen.Track, in.TeamGen.Total, in.Placebo.Track, in.Placebo.Total}}); ok {
			feats[pid]["occl_placebo_ratio"] = v
			featMeta[pid]["occl_placebo_ratio"] = FeatMeta{Kind: KindRoundBlocks, N: len(o.InfoRounds), RoundsRaw: pr}
		}
	}

	// Gated on the same populations as the placebo ratio: the surprise sums
	// are those frames, sampled at 8 Hz and scored against the placebo prior.
	if in.TeamGen.Total >= infoMinWeight && in.Placebo.Total >= infoMinWeight && in.Surprise.Exp > 0 {
		sr := make([][]float64, 0, len(o.InfoRounds))
		for _, r := range o.InfoRounds {
			sr = append(sr, []float64{r.Surprise.Obs, r.Surprise.Exp})
		}
		feats[pid]["occl_surprise_ratio"] = in.Surprise.Obs / in.Surprise.Exp
		featMeta[pid]["occl_surprise_ratio"] = FeatMeta{Kind: KindRoundBlocks, N: len(o.InfoRounds), RoundsRaw: sr}
	}
}

// FeatureFamily groups features that measure the same underlying trait, so
// the Overwatch level counts evidence per TRAIT rather than per column: a
// player whose flicks are fast is fast in the overall, rifle and sniper flick
// columns at once, and that is one observation, not three. Declared by
// meaning, then corrected against the correlations measured in the baseline
// population (direction-adjusted r, 230 player-matches from 23 matches).
// Four declared groupings did not survive:
//
//   - first_sight_div / reaction_ms      r = -0.16  -> sight_div, reaction
//   - round_flick_cv / round_settle_cv   r = -0.08  -> flick_cv, settle_cv
//   - settle_signflips vs the settle set r = -0.18..-0.45 -> settle_path
//   - occl_info_lift vs tracking rates   r = -0.08..+0.14 -> info_lift: a
//     genuinely independent piece of evidence, not a fourth tracking column
//
// What stayed together: the three tracking rates r = 0.93-0.95 and
// streaks 0.33-0.57 with them; settle_smooth / settle_rifle / missing_badness
// 0.59-0.70; hs_rate / first_bullet_hs 0.56; flicks 0.21-0.46 (sniper pairs on
// only 37-55 samples). Every FeatureDef must have a family - a test enforces
// it. The *_real companions are not scored and need none.
var FeatureFamily = map[string]string{
	"hs_rate": "hs", "first_bullet_hs": "hs",
	"hits_moving":     "movement_acc",
	"first_sight_div": "sight_div", "reaction_ms": "reaction",
	"dumb_deaths": "deaths",
	"flick_speed": "flick", "flick_sniper": "flick", "flick_rifle": "flick",
	"settle_smooth": "settle", "settle_sniper": "settle", "settle_rifle": "settle",
	"missing_badness":  "settle",
	"settle_signflips": "settle_path",
	"pitch_corr":       "pitch",
	"tot_median":       "tot",
	"round_flick_cv":   "flick_cv", "round_settle_cv": "settle_cv",
	"occl_track_rate": "occlusion", "occl_track_solo": "occlusion", "occl_track_team": "occlusion",
	"occl_streaks":   "occlusion",
	"occl_info_lift": "info_lift",
	// Declared apart from "occlusion" by meaning - following a MOVING enemy and
	// beating a placebo are different questions from sitting in a cone - and
	// measured apart (20 matches): placebo vs the tracking rates r = 0.31,
	// follow vs everything |r| <= 0.15.
	"occl_follow":        "follow",
	"occl_placebo_ratio": "placebo",
	// The bits refinement of the placebo ratio: r = 0.94 with it, so the same
	// family, and the ratio itself is context-only.
	"occl_surprise_ratio": "placebo",
	"smoke_kill_rate":     "smoke",
	"wallbang_rate":       "wallbang",
	"blind_kill_rate":     "blind",
	// Its own family: its correlation with flick/settle and the tracking
	// rates has not been measured yet.
	"kill_model_rate": "kill_model",
}
