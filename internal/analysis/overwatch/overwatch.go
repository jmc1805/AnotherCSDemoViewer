// Package overwatch is the Go destination for analysis/overwatch.py, per
// GO_MIGRATION.md's Phase 2: the orchestrator for the Overwatch tab - raw
// extract -> features -> rank-banded percentiles -> suspicion summary +
// reviewable moments. Caches per match.
//
// Output contract (consumed by the Overwatch tab in match.html): see
// Result/PlayerOut/FeatureRow/Moment below for the field-by-field shape.
// Levels are evidence-for-review indicators, never verdicts, and since
// Schema 6 they are CALIBRATED: each has a stated false-positive rate for a
// clean player (AlphaElevated, AlphaHigh), which the old "count the families
// past the 99th percentile" rule did not - it flagged about a third of clean
// players "elevated" by chance. See CLAUDE.md, "The level is calibrated
// against a null".
package overwatch

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/pymath"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

const (
	MinKillsForFlags    = 15 // moved to "flags need real evidence" gate
	MinBaselineForFlags = 20 // a feature is scored only against >= this many samples
	MinCheatBaseline    = 3  // confirmed cheaters are rare; 3 is enough to compare
	MaxMoments          = 12
)

// The level's error rates, for a clean player whose values are exchangeable
// with the baseline pool (which leaving the current match out provides):
//
//	elevated: P(clean player is elevated or high) <= AlphaElevated
//	high:     P(clean player is high)             <= AlphaHigh
//
// pNull is the family-wise p-value: the strongest family's p, Sidak-corrected
// for how many families were tested. "high" additionally needs a SECOND family
// at CorroborateP, so one trait can never make a player "high" on its own;
// that can only lower the false-positive rate below AlphaHigh.
//
// FlagP / WarnP mark a single feature (the red / amber row and the
// dashboard's cross-match persistence count). They are per-feature rates and
// say nothing about the player until corrected - which is what pNull is for.
const (
	AlphaElevated = 0.05
	AlphaHigh     = 0.005
	CorroborateP  = 0.05
	FlagP         = 0.01
	WarnP         = 0.05
)

// Schema invalidates cached .overwatch.json documents. The cache's only
// other guard is the raw extract's mtime, and plenty of what Analyze
// derives can change with no re-extraction at all - the moment list most of
// all, since it is built here rather than by cmd/overwatch. Without this,
// changing how a moment is shaped left every existing cache silently
// serving the old one. Bump it whenever the output changes; a cache with
// any other value (including a pre-schema cache, which decodes as 0) is
// rebuilt. Same contract as moments.MomentsSchema.
//
//	2 - occluded-tracking moments: overlapping streaks merged, round
//	    stamped from the tick, clip window given the same lead-in a kill
//	    moment gets.
//	3 - team-information features (occl_track_solo/_team, occl_info_lift,
//	    with their realistic-latency ends), the level counted per feature
//	    FAMILY, the composite corrected for measured feature correlation,
//	    and tracking moments ranked by how unexplained they were.
//	4 - Competitive/Wingman bands are skill TIERS ("mm_mg"), not single
//	    skill groups ("mm_12"). Recomputing moves the match's samples to
//	    the tier key, since UpdateMatch drops them from every band first.
//	5 - unranked players banded by server: "faceit", "other_server" or
//	    "unbanded" (baselines.BandForPlayer).
//	6 - the audit fixes (2026-09-26): scored against a pool that leaves the
//	    current match and every labelled player out; empirical p-values on
//	    shrunk values; a calibrated level (p_null) instead of counting
//	    families past a percentile; context-only features; gun damage only;
//	    pitch_corr within windows; occl_follow and occl_placebo_ratio.
//	7 - occl_surprise_ratio (uninformed hits scored in bits against the
//	    placebo prior), and tracking moments carry and rank by their bits.
const Schema = 7

// Correlation-aware scoring (OVERWATCH_TEAM_INFO_PLAN.md, maths 6-8).
// corrShrinkK shrinks a measured r toward 0 by n/(n+k); below corrMinN joint
// samples a pair counts as independent, i.e. the scoring falls back to
// exactly what it assumed before this existed.
const (
	corrShrinkK = 10.0
	corrMinN    = 30
)

// realCompanion maps a feature to its realistic-latency twin, shown as the
// other end of a range and never flagged on its own.
var realCompanion = map[string]string{
	"occl_track_solo": "occl_track_solo_real",
	"occl_track_team": "occl_track_team_real",
}

// pseudoN: empirical-Bayes-style shrinkage pseudo-counts per feature, used to
// pull a value toward its pool mean before it is scored for the level and
// composite_z_shrunk. weight = n_events /
// (n_events + pseudoN[key]) - tuned to roughly match each feature's own
// minimum-count gate in internal/analysis/features, so a feature exactly
// at its gate shrinks ~50% toward the baseline mean, and a well-supported
// feature is barely shrunk at all. Matches analysis/overwatch.py's
// PSEUDO_N verbatim.
var pseudoN = map[string]int{
	"flick_sniper": 3, "settle_sniper": 3,
	"flick_rifle": 5, "settle_rifle": 5, "flick_speed": 5,
	"settle_smooth": 5, "missing_badness": 5, "settle_signflips": 5,
	"first_bullet_hs": 5, "dumb_deaths": 5,
	"round_flick_cv": 5, "round_settle_cv": 5,
	"hits_moving": 10, "tot_median": 10,
	"first_sight_div": 8, "reaction_ms": 8,
	"hs_rate": 15, "smoke_kill_rate": 15, "wallbang_rate": 15, "blind_kill_rate": 15,
	"occl_streaks": 20, "pitch_corr": 50, "occl_track_rate": 2000,
	// n_events for the team-information features is ROUNDS (the bootstrap
	// unit), so the pseudo-count is in rounds too.
	"occl_track_solo": 10, "occl_track_team": 10, "occl_info_lift": 10,
	"occl_follow": 10, "occl_placebo_ratio": 10, "occl_surprise_ratio": 10,
}

const defaultPseudoN = 10

func fmtValue(val *float64, format string) *float64 {
	if val == nil {
		return nil
	}
	switch format {
	case "pct", "deg", "ms":
		v := stats.RoundTo(*val, 1)
		return &v
	default:
		v := stats.RoundTo(*val, 3)
		return &v
	}
}

// ── The subset of processed match JSON this package reads ────────────────
// Self-contained decode types, deliberately not importing
// internal/matchsummary or internal/analysis/utilityrating -
// analysis/overwatch.py itself imports neither match_summary.py nor
// utility_rating.py, just reads the proc dict directly for ranks/rounds.

type ProcRank struct {
	Name     string `json:"name,omitempty"`
	SteamID  string `json:"steam_id,omitempty"`
	RankType int    `json:"rank_type,omitempty"`
	Rank     int    `json:"rank,omitempty"`
}

type ProcRound struct {
	RoundNum *int `json:"round_num,omitempty"`
	Start    *int `json:"start,omitempty"`
	End      *int `json:"end,omitempty"`
}

type ProcData struct {
	Ranks  []ProcRank  `json:"ranks,omitempty"`
	Rounds []ProcRound `json:"rounds,omitempty"`
	Server string      `json:"server,omitempty"`
}

// LabelInfo mirrors one entry of analysis_data/labels.json - a local,
// independent copy of the same shape internal/analysis/utilityrating
// declares, matching how the two Python modules each just read a plain
// dict rather than sharing a type.
type LabelInfo struct {
	Label string `json:"label,omitempty"`
}

func labelSets(labels map[string]LabelInfo) (cheaters, pros, suspicious map[string]bool) {
	cheaters, pros, suspicious = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for sid, info := range labels {
		switch info.Label {
		case "cheater":
			cheaters[sid] = true
		case "professional":
			pros[sid] = true
		case "suspicious":
			suspicious[sid] = true
		}
	}
	return
}

// ── Output contract ────────────────────────────────────────────────────────

type Pooled struct {
	NPool      int         `json:"n_pool"`
	NMatches   int         `json:"n_matches"`
	CI         *[2]float64 `json:"ci"`
	Percentile *float64    `json:"percentile"`
}

type FeatureRow struct {
	Key             string      `json:"key"`
	Label           string      `json:"label"`
	Group           string      `json:"group"`
	Desc            string      `json:"desc"`
	Direction       string      `json:"direction"`
	Fmt             string      `json:"fmt"`
	Value           *float64    `json:"value"`
	Percentile      *float64    `json:"percentile"`
	NBaseline       int         `json:"n_baseline"`
	PeerZ           *float64    `json:"peer_z"`
	CheatPercentile *float64    `json:"cheat_percentile"`
	NCheatBaseline  int         `json:"n_cheat_baseline"`
	CI              *[2]float64 `json:"ci"`
	NEvents         *int        `json:"n_events"`
	Pooled          *Pooled     `json:"pooled"`
	// Family groups columns that measure one trait (features.FeatureFamily);
	// the level counts families, not columns.
	Family string `json:"family"`
	// P is the one-sided empirical p-value of the SHRUNK value against the
	// leave-this-match-out pool - what the level uses. nil when unscored.
	// Scored is false for a context-only feature (features.ContextOnly) and
	// for one below the kill or baseline gates.
	P       *float64 `json:"p"`
	Scored  bool     `json:"scored"`
	Context bool     `json:"context"`
	// The realistic-latency end of a team-information feature, and its
	// percentile against the realistic baseline. nil for other features.
	RealValue      *float64 `json:"real_value,omitempty"`
	RealPercentile *float64 `json:"real_percentile,omitempty"`
}

type Moment struct {
	Tick      int    `json:"tick"`
	Round     *int   `json:"round"`
	StartTick int    `json:"start_tick"`
	EndTick   int    `json:"end_tick"`
	Label     string `json:"label"`
	Detail    string `json:"detail"`
}

type PlayerOut struct {
	SteamID          string       `json:"steam_id"`
	Name             string       `json:"name"`
	Rank             int          `json:"rank"`
	RankType         int          `json:"rank_type"`
	Band             string       `json:"band"`
	Kills            int          `json:"kills"`
	Level            string       `json:"level"`
	CompositeZ       float64      `json:"composite_z"`
	CompositeZShrunk float64      `json:"composite_z_shrunk"`
	Features         []FeatureRow `json:"features"`
	Moments          []Moment     `json:"moments"`
	// PNull is the calibrated family-wise p-value behind Level: how often a
	// clean player would show a trait at least this extreme. nil when no
	// family was scorable. PFloor is the smallest PNull this baseline could
	// produce at all (1/(n+1) per feature, corrected the same way) - when it
	// is above an alpha, that level is unreachable and a note says so.
	PNull  *float64 `json:"p_null"`
	PFloor *float64 `json:"p_floor"`
	// Families is the per-trait evidence, strongest first: each family's
	// Sidak-corrected p and the column that carried it.
	Families []FamilyOut `json:"families"`
	// Notes carries caveats such as a result that only appears under the
	// realistic reaction-time model, or a baseline too small to resolve a level.
	Notes []string `json:"notes"`
}

// FamilyOut is one trait's evidence: P = 1-(1-min p)^m over its m scored
// columns, Key the column with the smallest p.
type FamilyOut struct {
	Family string  `json:"family"`
	P      float64 `json:"p"`
	Key    string  `json:"key"`
	Label  string  `json:"label"`
}

type Result struct {
	OK               bool        `json:"ok"`
	Match            string      `json:"match"`
	Schema           int         `json:"schema"`
	Generated        int64       `json:"generated"`
	MinKills         int         `json:"min_kills"`
	NLabeledCheaters int         `json:"n_labeled_cheaters"`
	NLabeledPros     int         `json:"n_labeled_pros"`
	IsProMatch       bool        `json:"is_pro_match"`
	NCheatPlayers    int         `json:"n_cheat_players"`
	Players          []PlayerOut `json:"players"`
	BaselineNote     string      `json:"baseline_note"`
}

// moment (internal) carries the sort weight Python pops before output.
type moment struct {
	Moment
	weight float64
}

// ── Analyze ────────────────────────────────────────────────────────────────

// Analyze is the orchestrator (analysis/overwatch.py's analyze() before the
// 2026-09-26 audit fixes changed the scoring). matchID is without the .json
// suffix. proMatches is every match flagged as professional: this match is
// one if it is in the set, and all of them are left out of the pool on read,
// so a flag set after a match was analysed still takes effect. Returns an
// error wrapping os.ErrNotExist when the raw extract is missing (caller
// decides how to produce it).
func Analyze(matchID, processedDir, rawDir, dataDir string, force bool, labels map[string]LabelInfo, proMatches map[string]bool) (*Result, error) {
	isProMatch := proMatches[matchID]
	rawPath := filepath.Join(rawDir, matchID+".json")
	cachePath := filepath.Join(processedDir, matchID+".overwatch.json")

	rawFile := jsonio.Resolve(rawPath)
	if rawFile == "" {
		return nil, &os.PathError{Op: "open", Path: rawPath, Err: os.ErrNotExist}
	}

	if !force {
		if cacheInfo, err := os.Stat(cachePath); err == nil {
			if srcInfo, err2 := os.Stat(rawFile); err2 == nil && !cacheInfo.ModTime().Before(srcInfo.ModTime()) {
				raw, err3 := os.ReadFile(cachePath)
				if err3 == nil {
					var cached Result
					// Schema as well as mtime: a cache written before this
					// version of Analyze is stale even though the raw
					// extract it came from has not moved.
					if err4 := json.Unmarshal(raw, &cached); err4 == nil && cached.Schema == Schema {
						return &cached, nil
					}
				}
			}
		}
	}

	var raw features.RawExtract
	if err := jsonio.Load(rawPath, &raw); err != nil {
		return nil, err
	}

	ranks := map[string]ProcRank{}
	roundStartByNum := map[int]int{}
	var roundsIdx roundIndex
	procPath := filepath.Join(processedDir, matchID+".json")
	server := ""
	if jsonio.Resolve(procPath) != "" {
		var proc ProcData
		if err := jsonio.Load(procPath, &proc); err == nil {
			server = proc.Server
			for _, r := range proc.Ranks {
				ranks[r.SteamID] = r
			}
			for _, rnd := range proc.Rounds {
				if rnd.RoundNum != nil && rnd.Start != nil {
					roundStartByNum[*rnd.RoundNum] = *rnd.Start
				}
			}
			roundsIdx = newRoundIndex(proc.Rounds)
		}
	}

	if labels == nil {
		labels = map[string]LabelInfo{}
	}
	cheaterIDs, proIDs, suspiciousIDs := labelSets(labels)

	feats, extras, featMeta := features.ComputeFeatures(&raw)
	names := map[string]string{}
	for _, p := range raw.Players {
		names[p.SteamID] = p.Name
	}
	kills := raw.Kills
	occl := raw.Occlusion

	store := baselines.NewStore(filepath.Join(dataDir, "baselines.json"))
	cheatStore := baselines.NewStore(filepath.Join(dataDir, "cheater_baselines.json"))

	type row struct {
		pid   string
		band  string
		feats map[string]float64
	}
	var rows []row
	source := baselines.MatchSource(matchID, server)
	for pid, f := range feats {
		r := ranks[pid]
		band := baselines.BandForPlayer(r.RankType, r.Rank, source)
		rows = append(rows, row{pid, band, f})
	}

	var cleanRows []baselines.PlayerRow
	if !isProMatch {
		for _, r := range rows {
			if cheaterIDs[r.pid] || proIDs[r.pid] || suspiciousIDs[r.pid] {
				continue
			}
			cleanRows = append(cleanRows, baselines.PlayerRow{SteamID: r.pid, Band: r.band, Feats: r.feats})
		}
	}
	if err := store.UpdateMatch(matchID, cleanRows, features.BaselineKeys); err != nil {
		return nil, err
	}
	var cheatRows []baselines.PlayerRow
	for _, r := range rows {
		if cheaterIDs[r.pid] {
			cheatRows = append(cheatRows, baselines.PlayerRow{SteamID: r.pid, Band: "all", Feats: r.feats})
		}
	}
	if len(cheatRows) > 0 {
		if err := cheatStore.UpdateMatch(matchID, cheatRows, features.BaselineKeys); err != nil {
			return nil, err
		}
	}

	// Option 3: within-match feature distributions for peer z-scores.
	matchFeatVals := map[string][]float64{}
	for _, r := range rows {
		for key, val := range r.feats {
			if key != "n_kills" {
				matchFeatVals[key] = append(matchFeatVals[key], val)
			}
		}
	}
	type meanStd struct{ mean, std float64 }
	matchStats := map[string]meanStd{}
	for key, vals := range matchFeatVals {
		if len(vals) < 3 {
			continue
		}
		m := pymath.Sum(vals) / float64(len(vals))
		s := math.Sqrt(pymath.SumFunc(vals, func(v float64) float64 { d := v - m; return d * d }) / float64(len(vals)))
		if s > 0 {
			matchStats[key] = meanStd{m, s}
		}
	}

	// Per-match flick p95 for moment labelling.
	var allFlicks []float64
	for _, ex := range extras {
		for _, kf := range ex.KillFlicks {
			allFlicks = append(allFlicks, kf.Flick)
		}
	}
	sort.Float64s(allFlicks)
	var flickP95 *float64
	if len(allFlicks) >= 20 {
		v := allFlicks[int(float64(len(allFlicks))*0.95)]
		flickP95 = &v
	}

	featKeys := make([]string, len(features.FeatureDefs))
	for i, d := range features.FeatureDefs {
		featKeys[i] = d.Key
	}
	// Everyone a label keeps out of the clean pool, applied on READ, plus the
	// current match and every pro-flagged match - see baselines.Query.
	excludeIDs := map[string]bool{}
	for _, set := range []map[string]bool{cheaterIDs, proIDs, suspiciousIDs} {
		for id := range set {
			excludeIDs[id] = true
		}
	}
	excludeMatches := map[string]bool{matchID: true}
	for m, on := range proMatches {
		if on {
			excludeMatches[m] = true
		}
	}
	q := baselines.Query{ExcludeIDs: excludeIDs, ExcludeMatches: excludeMatches,
		MinPool: MinBaselineForFlags}
	corr := sameFamilyUnmeasuredIsDuplicate(
		suspicionCorrelations(store.Correlations(featKeys, excludeIDs, corrShrinkK, corrMinN)))

	playersOut := make([]PlayerOut, 0, len(rows))
	for _, r := range rows {
		pid, band, f := r.pid, r.band, r.feats
		nKills := int(f["n_kills"])
		var featureRows []FeatureRow
		fams := map[string]*famAcc{}
		var compositeKeys []string
		var compositeParts, compositePartsShrunk, floorParts []float64
		var notes []string

		for _, def := range features.FeatureDefs {
			val, ok := f[def.Key]
			if !ok {
				continue
			}
			meta, hasMeta := featMeta[pid][def.Key]
			var nEvents *int
			if hasMeta {
				n := meta.N
				nEvents = &n
			}
			fam := features.FeatureFamily[def.Key]
			context := features.ContextOnly[def.Key]

			sc := store.Score(def.Key, band, val, def.Direction, q)
			shr, _ := store.ScoreShrunk(def.Key, band, val, nEvents, float64(pseudoNFor(def.Key)), def.Direction, q)
			pct, nBase := sc.Pct, sc.N
			scored := !context && shr.P != nil && nKills >= MinKillsForFlags && nBase >= MinBaselineForFlags
			if scored {
				a := fams[fam]
				if a == nil {
					a = &famAcc{minP: 2}
					fams[fam] = a
				}
				a.m++
				if *shr.P < a.minP {
					a.minP, a.key, a.label = *shr.P, def.Key, def.Label
				}
				if nBase > a.maxN {
					a.maxN = nBase
				}
				compositeKeys = append(compositeKeys, def.Key)
				compositeParts = append(compositeParts, pToZ(*sc.PMid, sc.N))
				compositePartsShrunk = append(compositePartsShrunk, pToZ(*shr.PMid, shr.N))
				// The most extreme reading this pool can rank: above all n.
				floorParts = append(floorParts, pToZ(0.5/float64(nBase+1), nBase))
			}

			// The realistic-latency end: shown as a range, never counted.
			var realVal, realPct *float64
			if rk, ok := realCompanion[def.Key]; ok {
				if rv, ok := f[rk]; ok {
					v := stats.RoundTo(rv, 1)
					realVal = &v
					rs := store.Score(rk, band, rv, def.Direction, q)
					if rs.Pct != nil {
						p := stats.RoundTo(*rs.Pct, 1)
						realPct = &p
						if nKills >= MinKillsForFlags && rs.N >= MinBaselineForFlags && *rs.P <= FlagP &&
							(sc.P == nil || *sc.P > FlagP) {
							notes = append(notes, def.Label+" is extreme (p ≤ 0.01) only under the "+
								"realistic reaction-time model - it depends on that model, so it is not a flag.")
						}
					}
				}
			}

			var peerZ *float64
			if ms, ok := matchStats[def.Key]; ok {
				rawZ := (val - ms.mean) / ms.std
				z := rawZ
				if def.Direction != "high" {
					z = -rawZ
				}
				z = stats.RoundTo(z, 2)
				peerZ = &z
			}

			// Against the cheater pool without this match - a labelled cheater
			// must not be compared against their own sample either.
			cs := cheatStore.Score(def.Key, "all", val, def.Direction,
				baselines.Query{ExcludeMatches: map[string]bool{matchID: true}})
			cheatPct, nCheat := cs.Pct, cs.N

			var ci *[2]float64
			if hasMeta {
				switch meta.Kind {
				case features.KindProp:
					lo, hi, ok := stats.WilsonInterval(meta.PropSucc, meta.PropTrials, stats.Z95)
					if ok {
						var c [2]float64
						if def.Fmt == "pct" {
							c = [2]float64{stats.RoundTo(lo*100, 1), stats.RoundTo(hi*100, 1)}
						} else {
							c = [2]float64{stats.RoundTo(lo, 3), stats.RoundTo(hi, 3)}
						}
						ci = &c
					}
				case features.KindCont:
					if fn, ok := features.ContStatFns[def.Key]; ok {
						blo, bhi, bok := stats.BootstrapCI(meta.ContRaw, fn, 300, 0.05,
							int64(stats.StableSeed(matchID, pid, def.Key)), 20)
						if bok {
							lo := fmtValue(&blo, def.Fmt)
							hi := fmtValue(&bhi, def.Fmt)
							if lo != nil && hi != nil {
								c := [2]float64{*lo, *hi}
								ci = &c
							}
						}
					}
				case features.KindCorr:
					blo, bhi, bok := stats.BootstrapCI(meta.CorrRaw, features.CorrStatFn, 300, 0.05,
						int64(stats.StableSeed(matchID, pid, def.Key)), 20)
					if bok {
						lo := fmtValue(&blo, def.Fmt)
						hi := fmtValue(&bhi, def.Fmt)
						if lo != nil && hi != nil {
							c := [2]float64{*lo, *hi}
							ci = &c
						}
					}
				case features.KindRoundBlocks:
					if fn, ok := features.RoundBlockStatFns[def.Key]; ok {
						blo, bhi, bok := stats.BootstrapCI(meta.RoundsRaw, fn, 300, 0.05,
							int64(stats.StableSeed(matchID, pid, def.Key)), 20)
						if bok {
							lo := fmtValue(&blo, def.Fmt)
							hi := fmtValue(&bhi, def.Fmt)
							if lo != nil && hi != nil {
								c := [2]float64{*lo, *hi}
								ci = &c
							}
						}
					}
				case features.KindCountBlocks:
					blo, bhi, bok := stats.BootstrapCI(meta.BlocksRaw, features.BlockSumStatFn, 300, 0.05,
						int64(stats.StableSeed(matchID, pid, def.Key)), 20)
					if bok {
						lo := fmtValue(&blo, def.Fmt)
						hi := fmtValue(&bhi, def.Fmt)
						if lo != nil && hi != nil {
							c := [2]float64{*lo, *hi}
							ci = &c
						}
					}
				}
			}

			// Pooled cross-match evidence.
			var pooled *Pooled
			poolVals, nPool, poolMatches := store.PlayerSamples(def.Key, pid, excludeMatches)
			if nPool >= MinBaselineForFlags {
				poolPoint, _ := pymath.Mean(poolVals) // statistics.mean
				pblo, pbhi, pbok := stats.BootstrapCI(poolVals, meanFn, 300, 0.05,
					int64(stats.StableSeed("pool", pid, def.Key)), 20)
				// Against everyone else: the pool holds this player's other
				// matches, which are what poolPoint is made of.
				selfOut := map[string]bool{pid: true}
				for id := range excludeIDs {
					selfOut[id] = true
				}
				poolPct := store.Score(def.Key, band, poolPoint, def.Direction,
					baselines.Query{ExcludeIDs: selfOut, ExcludeMatches: excludeMatches, MinPool: MinBaselineForFlags}).Pct
				var pci *[2]float64
				if pbok {
					c := [2]float64{stats.RoundTo(pblo, 3), stats.RoundTo(pbhi, 3)}
					pci = &c
				}
				var pPct *float64
				if poolPct != nil {
					v := stats.RoundTo(*poolPct, 1)
					pPct = &v
				}
				pooled = &Pooled{NPool: nPool, NMatches: len(poolMatches), CI: pci, Percentile: pPct}
			}

			var nEventsOut *int
			if hasMeta {
				n := meta.N
				nEventsOut = &n
			}
			var pctOut *float64
			if pct != nil {
				v := stats.RoundTo(*pct, 1)
				pctOut = &v
			}
			var cheatPctOut *float64
			if cheatPct != nil && nCheat >= MinCheatBaseline {
				v := stats.RoundTo(*cheatPct, 1)
				cheatPctOut = &v
			}

			vv := val
			featureRows = append(featureRows, FeatureRow{
				Key: def.Key, Label: def.Label, Group: def.Group, Desc: def.Desc,
				Direction: def.Direction, Fmt: def.Fmt,
				Value:           fmtValue(&vv, def.Fmt),
				Percentile:      pctOut,
				NBaseline:       nBase,
				PeerZ:           peerZ,
				CheatPercentile: cheatPctOut,
				NCheatBaseline:  nCheat,
				CI:              ci,
				NEvents:         nEventsOut,
				Pooled:          pooled,
				Family:          fam,
				RealValue:       realVal,
				RealPercentile:  realPct,
				P:               roundP(shr.P),
				Scored:          scored,
				Context:         context,
			})
		}

		compositeZ := correlatedStouffer(compositeParts, compositeKeys, corr)
		compositeZShrunk := correlatedStouffer(compositePartsShrunk, compositeKeys, corr)

		ev := evaluateFamilies(fams, compositeZShrunk, correlatedStouffer(floorParts, compositeKeys, corr))
		var level string
		switch {
		case isProMatch || proIDs[pid]:
			level = "verified_pro"
		case nKills < MinKillsForFlags:
			level = "insufficient"
		case ev.pNull == nil:
			level = "insufficient"
			notes = append(notes, "No scored feature has a baseline of "+itoa(MinBaselineForFlags)+
				" samples yet for this rank band - analyze more matches before reading a level.")
		default:
			level = ev.level()
			switch {
			case *ev.pFloor > AlphaElevated:
				notes = append(notes, "The baseline is still too small for any value to reach "+
					"'elevated' - even the most extreme possible reading could not. Analyze more matches.")
			case *ev.pFloor > AlphaHigh:
				notes = append(notes, "The baseline is still too small for any value to reach "+
					"'high' - the strongest possible reading stops at 'elevated'. Analyze more matches.")
			}
		}

		moments := buildMoments(pid, kills, extras[pid], flickP95, roundStartByNum, roundsIdx, occl, names)

		name := names[pid]
		if name == "" {
			if pr, ok := ranks[pid]; ok {
				name = pr.Name
			}
		}
		if name == "" {
			name = pid
		}

		playersOut = append(playersOut, PlayerOut{
			SteamID: pid, Name: name,
			Rank: ranks[pid].Rank, RankType: ranks[pid].RankType,
			Band: band, Kills: nKills, Level: level,
			PNull: roundP(ev.pNull), PFloor: roundP(ev.pFloor), Families: nonNilFamilies(ev.families),
			Notes:            nonNil(notes),
			CompositeZ:       stats.RoundTo(compositeZ, 2),
			CompositeZShrunk: stats.RoundTo(compositeZShrunk, 2),
			Features:         featureRows,
			Moments:          moments,
		})
	}

	levelOrder := map[string]int{"high": 0, "elevated": 1, "low": 2, "insufficient": 3, "verified_pro": 4}
	sort.SliceStable(playersOut, func(i, j int) bool {
		oi, oj := levelRank(levelOrder, playersOut[i].Level), levelRank(levelOrder, playersOut[j].Level)
		if oi != oj {
			return oi < oj
		}
		return playersOut[i].Kills > playersOut[j].Kills
	})

	nMatches := store.MatchCount()
	nCheatPlayers := cheatStore.UniquePlayerCount()

	baselineNote := "Baselines built from " + itoa(nMatches) + " analyzed match(es)."
	if len(cheaterIDs) > 0 {
		baselineNote += " " + itoa(len(cheaterIDs)) + " confirmed-cheater player(s) excluded from baselines."
	}
	if len(suspiciousIDs) > 0 {
		baselineNote += " " + itoa(len(suspiciousIDs)) + " suspicious player(s) excluded from baselines."
	}
	if isProMatch {
		baselineNote += " This match is marked as a professional match - all players excluded from baselines."
	} else if len(proIDs) > 0 {
		baselineNote += " " + itoa(len(proIDs)) + " professional player(s) excluded from baselines " +
			"(their elite stats would inflate population norms)."
	}
	baselineNote += " Every player is scored against a pool that leaves this match out. " +
		"Levels are calibrated: a clean player is 'elevated' or 'high' at most " +
		itoaFloat1(AlphaElevated*100) + "% of the time and 'high' at most " + itoaFloat1(AlphaHigh*100) +
		"% (p_null is the chance a clean player shows a trait this extreme). " +
		"A small baseline cannot reach those levels at all, and the card says so. " +
		"Indicators are evidence for review, never a verdict."

	result := &Result{
		OK: true, Match: matchID, Schema: Schema, Generated: time.Now().Unix(),
		MinKills: MinKillsForFlags, NLabeledCheaters: len(cheaterIDs), NLabeledPros: len(proIDs),
		IsProMatch: isProMatch, NCheatPlayers: nCheatPlayers,
		Players: playersOut, BaselineNote: baselineNote,
	}

	if err := os.MkdirAll(processedDir, 0o755); err != nil {
		return nil, err
	}
	// Python-style floats, so a cache Python reads keeps 0.0 a float.
	encoded, err := pyval.Marshal(result)
	if err != nil {
		return nil, err
	}
	tmp := cachePath + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, cachePath); err != nil {
		return nil, err
	}
	return result, nil
}

// suspicionCorrelations turns raw feature correlations into correlations
// between SUSPICION z-scores: each z points in its own feature's suspicious
// direction, so r is multiplied by the product of the two direction signs. A
// raw -0.68 between a "high" and a "low" feature is +0.68 here (they agree),
// while the same raw value between two "high" features means they pull
// opposite ways - measured cases of both exist (tools/featurecorr).
func suspicionCorrelations(raw map[[2]string]baselines.Corr) map[[2]string]baselines.Corr {
	sign := func(key string) float64 {
		if features.FeatureIndex[key].Direction == "low" {
			return -1
		}
		return 1
	}
	out := make(map[[2]string]baselines.Corr, len(raw))
	for k, c := range raw {
		c.R *= sign(k[0]) * sign(k[1])
		out[k] = c
	}
	return out
}

// famAcc gathers one family's scored columns for a player.
type famAcc struct {
	minP       float64 // smallest shrunk p among its columns
	m          int     // scored columns
	maxN       int     // largest pool among them - sets the smallest reachable p
	key, label string  // the column with minP
}

// famEval is a player's family-wise evidence.
type famEval struct {
	pNull, pFloor *float64
	families      []FamilyOut
}

// sidak is the probability that the smallest of k independent uniform
// p-values is <= p: the correction that makes "the best of k" a p-value
// again. For positively correlated tests it is conservative.
func sidak(p float64, k int) float64 {
	if p >= 1 {
		return 1
	}
	return -math.Expm1(float64(k) * math.Log1p(-p))
}

// evaluateFamilies turns per-family minima into the calibrated evidence.
//
// Within a family the m columns measure one trait, so its p is the best
// column's, Sidak-corrected for m. Across the K families two tests are run,
// each valid on its own:
//
//   - min-p: the strongest family, Sidak-corrected for K. Catches ONE trait
//     far outside the pool (an aimbot's flicks). Its resolution is limited by
//     the pool: no column can say anything rarer than 1/(n+1), so with 13
//     families a pool needs ~260 samples before any value can reach 0.05.
//   - Stouffer: the correlation-corrected sum of every scored column's z
//     (composite_z_shrunk, from mid-rank p-values so a feature's big tie at
//     zero sits in the middle rather than at p = 1). Catches SEVERAL traits
//     all moderately off - and, because a sum can go far past any single
//     z, it is not bounded by pool resolution. Correlated columns count once
//     through the measured r (sameFamilyUnmeasuredIsDuplicate covers the
//     case where r is not measured yet).
//
// pNull = min(1, 2 min(p_minp, p_stouffer)): the factor 2 is Bonferroni for
// having looked at both, so P(pNull <= alpha) <= alpha for a clean player.
// pFloor is pNull for the most extreme reading the pools allow (every column
// above its whole pool); zFloor is the Stouffer z of that reading.
func evaluateFamilies(fams map[string]*famAcc, z, zFloor float64) famEval {
	var ev famEval
	if len(fams) == 0 {
		return ev
	}
	minFam, minFloor := 1.0, 1.0
	for name, a := range fams {
		p := sidak(a.minP, a.m)
		floor := sidak(1/float64(a.maxN+1), a.m)
		ev.families = append(ev.families, FamilyOut{Family: name, P: roundPVal(p), Key: a.key, Label: a.label})
		minFam = math.Min(minFam, p)
		minFloor = math.Min(minFloor, floor)
	}
	sort.Slice(ev.families, func(i, j int) bool {
		if ev.families[i].P != ev.families[j].P {
			return ev.families[i].P < ev.families[j].P
		}
		return ev.families[i].Family < ev.families[j].Family
	})
	k := len(fams)
	combine := func(pMin, z float64) float64 {
		return math.Min(1, 2*math.Min(sidak(pMin, k), 1-stats.NormalCDF(z)))
	}
	pn, pf := combine(minFam, z), combine(minFloor, zFloor)
	ev.pNull, ev.pFloor = &pn, &pf
	return ev
}

// sameFamilyUnmeasuredIsDuplicate sets r = 1 for two columns of the SAME
// family whose correlation the store could not measure yet (fewer than
// corrMinN joint samples reads as r = 0). Treating two measures of one trait
// as independent would count that trait twice in the Stouffer sum; assuming
// they are duplicates until measured errs the other way, which is the side
// a false-positive bound has to err on.
func sameFamilyUnmeasuredIsDuplicate(corr map[[2]string]baselines.Corr) map[[2]string]baselines.Corr {
	for _, a := range features.FeatureDefs {
		for _, b := range features.FeatureDefs {
			if a.Key == b.Key || features.FeatureFamily[a.Key] != features.FeatureFamily[b.Key] {
				continue
			}
			k := [2]string{a.Key, b.Key}
			if c := corr[k]; c.N < corrMinN {
				c.R = 1
				corr[k] = c
			}
		}
	}
	return corr
}

// level reads the calibrated evidence: high needs pNull <= AlphaHigh AND a
// second family at CorroborateP; elevated needs pNull <= AlphaElevated.
func (ev famEval) level() string {
	corroborating := 0
	for _, f := range ev.families {
		if f.P <= CorroborateP {
			corroborating++
		}
	}
	switch {
	case *ev.pNull <= AlphaHigh && corroborating >= 2:
		return "high"
	case *ev.pNull <= AlphaElevated:
		return "elevated"
	}
	return "low"
}

// pToZ turns a one-sided p into the z it corresponds to under the null, so a
// clean player's composite is centred on 0 instead of the old clamped sum's
// ~+1.8. p is kept half a step inside (0, 1) so the extremes stay finite.
func pToZ(p float64, n int) float64 {
	eps := 0.5 / float64(n+1)
	p = math.Min(math.Max(p, eps), 1-eps)
	return stats.NormalQuantile(1 - p)
}

func roundPVal(p float64) float64 {
	if p < 0.001 {
		return stats.RoundTo(p, 6)
	}
	return stats.RoundTo(p, 4)
}

func roundP(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := roundPVal(*p)
	return &v
}

// correlatedStouffer combines per-feature suspicion z-scores as
// sum(z) / sqrt(sum_ij max(r_ij, 0)) over the features present - Stouffer's
// method with the variance of a sum of correlated z-scores in the
// denominator. With every r_ij = 0 (i != j) it is exactly sum(z)/sqrt(n); m
// perfectly correlated copies of one z give that z back once instead of
// sqrt(m) times it. keys[i] names parts[i].
//
// Since Schema 6 the z's come from pToZ, unclamped, so a clean player's
// composite is roughly N(0, 1). The old z-scores were clamped at 0 first,
// which put a clean player's expected composite near +1.8 - a "warm" badge
// fired for about one clean player in ten.
//
// A NEGATIVE r is still counted as 0: a correction for double counting must
// never make anyone look MORE suspicious than the independent sum does. See
// OVERWATCH_TEAM_INFO_PLAN.md, maths 7.
func correlatedStouffer(parts []float64, keys []string, corr map[[2]string]baselines.Corr) float64 {
	if len(parts) == 0 {
		return 0
	}
	varSum := 0.0
	// By position, not by key: parts[i] is its own variance-1 term even when
	// two entries share a key (the diagonal is i == j, nothing else).
	for i, a := range keys {
		for j, b := range keys {
			if i == j {
				varSum++
				continue
			}
			if r := corr[[2]string{a, b}].R; r > 0 {
				varSum += r
			}
		}
	}
	return pymath.Sum(parts) / math.Sqrt(varSum)
}

func nonNil(ss []string) []string {
	if ss == nil {
		return []string{}
	}
	return ss
}

func nonNilFamilies(fs []FamilyOut) []FamilyOut {
	if fs == nil {
		return []FamilyOut{}
	}
	return fs
}

func levelRank(order map[string]int, level string) int {
	if v, ok := order[level]; ok {
		return v
	}
	return 5
}

func pseudoNFor(key string) int {
	if n, ok := pseudoN[key]; ok {
		return n
	}
	return defaultPseudoN
}

// meanFn is statistics.mean (see internal/pymath).
func meanFn(vs []float64) (float64, bool) {
	return pymath.Mean(vs)
}

// ── occluded-tracking moments ──────────────────────────────────────────────

// roundSpan is one round's tick range.
type roundSpan struct {
	num, start int
	end        int  // where the round stops for lookup purposes
	endKnown   bool // ...and whether that came from the round's own end
}

// roundIndex answers "which round is this tick in".
//
// A kill moment gets its round from the kill row, but an occluded-tracking
// streak carries only ticks - so it was stamped Round: nil and the moment
// row rendered a bare "·" where every other row names its round, which is
// the first thing you need to line a clip up against the match.
type roundIndex []roundSpan

// newRoundIndex builds the lookup from the match JSON's rounds[]. A round
// whose own end is missing (an old parse, or the last round of a demo that
// stops mid-round) runs to the next round's start, so lookup still works;
// endKnown records that the boundary was inferred, and only a real end is
// ever used to clamp a clip.
func newRoundIndex(rounds []ProcRound) roundIndex {
	var ri roundIndex
	for _, r := range rounds {
		if r.RoundNum == nil || r.Start == nil {
			continue
		}
		s := roundSpan{num: *r.RoundNum, start: *r.Start}
		if r.End != nil {
			s.end, s.endKnown = *r.End, true
		}
		ri = append(ri, s)
	}
	sort.Slice(ri, func(i, j int) bool { return ri[i].start < ri[j].start })
	for i := range ri {
		if ri[i].endKnown {
			continue
		}
		if i+1 < len(ri) {
			ri[i].end = ri[i+1].start - 1
		} else {
			ri[i].end = math.MaxInt32
		}
	}
	return ri
}

// at returns the round number containing tick, plus the start and the REAL
// end to clamp a clip window with. Every result is nil when the tick falls
// in no round - an absent round stays absent rather than becoming a guess.
func (ri roundIndex) at(tick int) (num, start, end *int) {
	for i := range ri {
		s := ri[i]
		if tick < s.start || tick > s.end {
			continue
		}
		n, st := s.num, s.start
		if !s.endKnown {
			return &n, &st, nil
		}
		e := s.end
		return &n, &st, &e
	}
	return nil, nil, nil
}

// occStreakLabel names an occluded-tracking moment. Shared with the tests,
// which have to tell one apart from a kill moment.
const occStreakLabel = "Tracked unspotted enemy"

// occSpan is one merged stretch of occluded tracking.
type occSpan struct {
	startTick, endTick int
	enemyIDs           []string
	meanAngle          float64
	// Team-information model: the length-weighted share of the span nobody on
	// the team had a cue for (nil on raws without it), and the strongest cue
	// behind the rest.
	unknownFrac *float64
	explained   *features.RawExplained
	// Length-weighted mean surprisal against map knowledge, in bits; nil on
	// raws without it.
	bits *float64
}

// mergeOccStreaks unions streaks that overlap in time.
//
// cmd/overwatch tracks a streak per (observer, ENEMY) pair, which is right
// for the rate features but wrong for a list of things to watch: one stretch
// of a player holding an angle with two enemies behind the same wall becomes
// two streaks over almost the same ticks, and so two moments, two rows, and
// two CS2 launches to record what is the same footage. Measured on
// de_mirage_20260917_2220_mm, one player's six listed streaks were really
// four stretches - 83907-84154 overlapped 84025-84190, and 84238-84573
// wholly contained 84267-84491.
//
// Merging happens HERE and not in the extractor on purpose: the per-pair
// counters feed occl_track_rate and must keep counting pairs, and doing it
// on the read side means existing overwatch_raw/ files need no re-extraction.
//
// Only genuine overlap merges - no gap tolerance - so two separate holds a
// second apart stay two moments. The merged offset is weighted by each
// streak's own length, because a 335-tick streak should not be averaged
// evenly against a 40-tick one.
func mergeOccStreaks(streaks []features.RawOccStreak) []occSpan {
	if len(streaks) == 0 {
		return nil
	}
	sorted := append([]features.RawOccStreak(nil), streaks...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].StartTick != sorted[j].StartTick {
			return sorted[i].StartTick < sorted[j].StartTick
		}
		return sorted[i].EndTick < sorted[j].EndTick
	})

	var out []occSpan
	var sumWeighted, sumWeight, sumPlain float64
	var nPlain int
	var sumUnknown, wUnknown float64
	var sumBits, wBits float64
	flush := func() {
		if len(out) == 0 {
			return
		}
		if sumWeight > 0 {
			out[len(out)-1].meanAngle = sumWeighted / sumWeight
		} else if nPlain > 0 {
			out[len(out)-1].meanAngle = sumPlain / float64(nPlain)
		}
		if wUnknown > 0 {
			u := sumUnknown / wUnknown
			out[len(out)-1].unknownFrac = &u
		}
		if wBits > 0 {
			b := sumBits / wBits
			out[len(out)-1].bits = &b
		}
	}
	for _, s := range sorted {
		w := float64(s.EndTick - s.StartTick)
		if cur := len(out) - 1; cur >= 0 && s.StartTick <= out[cur].endTick {
			if s.EndTick > out[cur].endTick {
				out[cur].endTick = s.EndTick
			}
			if !containsString(out[cur].enemyIDs, s.EnemyID) {
				out[cur].enemyIDs = append(out[cur].enemyIDs, s.EnemyID)
			}
		} else {
			flush()
			out = append(out, occSpan{startTick: s.StartTick, endTick: s.EndTick,
				enemyIDs: []string{s.EnemyID}})
			sumWeighted, sumWeight, sumPlain, nPlain = 0, 0, 0, 0
			sumUnknown, wUnknown = 0, 0
			sumBits, wBits = 0, 0
		}
		cur := &out[len(out)-1]
		if s.UnknownFrac != nil {
			lw := math.Max(w, 1)
			sumUnknown += lw * *s.UnknownFrac
			wUnknown += lw
		}
		if s.Bits != nil {
			lw := math.Max(w, 1)
			sumBits += lw * *s.Bits
			wBits += lw
		}
		if s.ExplainedBy != nil && (cur.explained == nil || s.ExplainedBy.Weight > cur.explained.Weight) {
			cur.explained = s.ExplainedBy
		}
		if w > 0 {
			sumWeighted += w * s.MeanAngle
			sumWeight += w
		}
		sumPlain += s.MeanAngle
		nPlain++
	}
	flush()
	return out
}

// explainedPhrase says, for a reviewer, which cue could explain a streak:
// "Bob heard footsteps 0.8 s before".
func explainedPhrase(e *features.RawExplained, names map[string]string) string {
	who := "kill feed"
	if e.By != "" {
		who = names[e.By]
		if who == "" {
			who = "a teammate"
		}
	}
	verb := map[string]string{
		"sight": "saw them", "radar": "had them on radar", "footstep": "heard footsteps",
		"gunshot": "heard a shot", "throw": "heard a grenade throw", "utility": "saw where utility came from",
		"kill": "revealed the killer", "bomb": "heard the bomb",
	}[e.Kind]
	if verb == "" {
		verb = e.Kind
	}
	if e.By == "" {
		return "the kill feed " + verb + " " + itoaFloat1(float64(e.AgeMs)/1000) + " s before"
	}
	return who + " " + verb + " " + itoaFloat1(float64(e.AgeMs)/1000) + " s before"
}

// bitsPhrase says how surprising a streak was: "7.6 bits, ~1 in 190 from map
// knowledge" - the chance that map knowledge alone put the crosshair on a
// hidden enemy there, per sampled frame.
func bitsPhrase(b float64) string {
	return itoaFloat1(b) + " bits, ~1 in " + itoa(int(math.Round(math.Pow(2, b)))) + " from map knowledge"
}

func containsString(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

// buildMoments matches analysis/overwatch.py's per-player reviewable-moments
// block: flagged kills + longest occluded-tracking streaks.
func buildMoments(pid string, kills []features.RawKill, extras *features.Extras, flickP95 *float64,
	roundStartByNum map[int]int, rounds roundIndex, occl map[string]features.RawOcclusion,
	names map[string]string) []Moment {

	flickByKill := map[int]float64{}
	if extras != nil {
		for _, kf := range extras.KillFlicks {
			flickByKill[kf.KillIdx] = kf.Flick
		}
	}

	var killMoments []moment
	for i, k := range kills {
		if k.AttackerID != pid {
			continue
		}
		var reasons []string
		if k.ThroughSmoke {
			reasons = append(reasons, "through smoke")
		}
		if k.Penetrated > 0 {
			reasons = append(reasons, "wallbang")
		}
		if k.AttackerBlind {
			reasons = append(reasons, "while flashed")
		}
		if k.NoScope {
			reasons = append(reasons, "noscope")
		}
		if flick, ok := flickByKill[i]; ok && flickP95 != nil && flick >= *flickP95 {
			reasons = append(reasons, itoaFloat(flick)+"°/tick flick")
		}
		if k.Headshot && len(reasons) > 0 {
			reasons = append(reasons, "HS")
		}
		if len(reasons) == 0 {
			continue
		}
		var roundStart *int
		if rs, ok := roundStartByNum[k.Round]; ok {
			roundStart = &rs
		}
		startTick, endTick := clipwindow.ForKill(k.Tick, roundStart)
		weight := float64(len(reasons))
		if k.ThroughSmoke || k.AttackerBlind {
			weight += 2
		}
		round := k.Round
		killMoments = append(killMoments, moment{
			Moment: Moment{
				Tick: k.Tick, Round: &round, StartTick: startTick, EndTick: endTick,
				Label: "Kill (" + k.Weapon + ")", Detail: joinComma(reasons),
			},
			weight: weight,
		})
	}

	var streakMoments []moment
	if o, ok := occl[pid]; ok {
		for _, s := range mergeOccStreaks(o.Streaks) {
			dur := s.endTick - s.startTick
			who := make([]string, 0, len(s.enemyIDs))
			for _, id := range s.enemyIDs {
				n := names[id]
				if n == "" {
					n = "?"
				}
				who = append(who, n)
			}
			// The clip gets the same lead-in a kill moment gets. A streak
			// clip used to start on the first tracked frame, so the thing
			// being judged was already underway at frame 0 - and the
			// re-asserted POV does not even land until frame 8. ForKillSpan
			// is the right shape for it: one before/after buffer around a
			// span, clamped to the round.
			rnd, roundStart, roundEnd := rounds.at(s.startTick)
			startTick, endTick := clipwindow.ForKillSpan(s.startTick, s.endTick, roundStart, roundEnd)
			// Ranked by how long it lasted AND how unexplained it was: a
			// streak on an enemy a teammate had just called out is ordinary
			// play and belongs below one nobody could have known about.
			detail := strings.Join(who, ", ") + " · " + itoa(dur) + " ticks at " + itoaFloat1(s.meanAngle) + "° mean offset"
			weight := float64(dur) / 64.0
			if s.unknownFrac != nil {
				weight *= *s.unknownFrac
				detail += " · " + itoa(int(math.Round(*s.unknownFrac*100))) + "% unexplained"
			}
			if e := s.explained; e != nil && e.Weight >= 0.5 {
				detail += " · " + explainedPhrase(e, names)
			}
			// Surprise against map knowledge already folds in how unexplained
			// the frames were (each is weighted by team uninformedness), so it
			// replaces the unknown share in the ranking rather than stacking
			// on it: seconds x bits, the information the streak carried.
			if s.bits != nil {
				weight = float64(dur) / 64.0 * *s.bits
				detail += " · " + bitsPhrase(*s.bits)
			}
			streakMoments = append(streakMoments, moment{
				Moment: Moment{
					Tick: s.startTick, Round: rnd, StartTick: startTick, EndTick: endTick,
					Label:  occStreakLabel,
					Detail: detail,
				},
				weight: weight,
			})
		}
	}

	sort.SliceStable(killMoments, func(i, j int) bool { return killMoments[i].weight > killMoments[j].weight })
	sort.SliceStable(streakMoments, func(i, j int) bool { return streakMoments[i].weight > streakMoments[j].weight })

	half := MaxMoments / 2
	take2 := half
	if len(streakMoments) < half {
		take2 = len(streakMoments)
	}
	take1 := MaxMoments - take2
	if take1 > len(killMoments) {
		take1 = len(killMoments)
	}

	out := make([]Moment, 0, MaxMoments)
	for i := 0; i < take1; i++ {
		out = append(out, killMoments[i].Moment)
	}
	for i := 0; i < half && i < len(streakMoments); i++ {
		out = append(out, streakMoments[i].Moment)
	}
	if len(out) > MaxMoments {
		out = out[:MaxMoments]
	}
	return out
}

func joinComma(ss []string) string {
	return strings.Join(ss, ", ")
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

// itoaFloat formats a flick speed with Python's f"{flick:.0f}" rounding
// (round-half-to-even at the ones place) - built on RoundHalfEven rather
// than fmt's own rounding so this stays pinned to the same Python-parity
// rule as every other rounded value in this port (see GO_MIGRATION.md's
// Risk #1).
func itoaFloat(f float64) string {
	return itoa(int(stats.RoundHalfEven(f)))
}

// itoaFloat1 formats a mean angle with Python's f"{v:.1f}" (one decimal,
// round-half-to-even).
func itoaFloat1(f float64) string {
	return strconv.FormatFloat(stats.RoundTo(f, 1), 'f', 1, 64)
}
