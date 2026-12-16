// Package utilityrating computes a Quantity/Quality/Combined utility score
// per player per match, sourced entirely from the already-parsed match JSON
// (processed_matches/<match>.json) - no 2nd-pass extractor, no re-parse.
//
// Reuses internal/analysis/baselines' rank-banded Store for Quality's
// population z-scores - the same baselines.json the Overwatch package
// writes to, just new feature keys. Intentional: Overwatch's statistical
// infrastructure is a shared suite (anti-cheat + utility/playstyle
// effectiveness), not something Utility Rating needs to keep independent
// from.
//
// Deliberate simplifications:
//   - No sqrt(matchesCount) inflation - a single-match snapshot, not a
//     longitudinal rolling average (stage-4 territory).
//   - Equal weighting across the 6 Quality sub-stats. The published
//     methodology this follows gives no weights of its own, so inventing a
//     ranking between them would be a guess dressed as a formula.
package utilityrating

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/pymath"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

// QualityFeature is one (feature key, "high"|"low" = good direction) entry.
type QualityFeature struct {
	Key       string
	Direction string
}

// QualityFeatures are the six Quality inputs, in display order.
var QualityFeatures = []QualityFeature{
	{"flash_assist_pct", "high"},
	{"enemies_flashed_per_flash", "high"},
	{"friends_flashed_per_flash", "low"},
	{"avg_blind_time_per_flash", "high"},
	{"he_dmg_per_he", "high"},
	{"he_team_dmg_per_he", "low"},
}

// Tickrate matches match.html's flash-assist window constant.
const Tickrate = 64

// ── Match data shapes (the subset of match JSON this package reads) ──────
// A self-contained decode type rather than reusing internal/matchsummary's
// MatchData: this package needs a different slice of the document
// (he/flashes/smokes/infernos/blind/ranks) that MatchData doesn't carry.

type Round struct {
	RoundNum *int     `json:"round_num,omitempty"`
	Start    *float64 `json:"start,omitempty"`
	End      *float64 `json:"end,omitempty"`
}

type NadeEvent struct {
	Tick        *float64 `json:"tick,omitempty"`
	ThrowerName string   `json:"thrower_name,omitempty"`
}

type BlindEvent struct {
	Tick          *float64 `json:"tick,omitempty"`
	AttackerName  string   `json:"attacker_name,omitempty"`
	AttackerSide  string   `json:"attacker_side,omitempty"`
	VictimName    string   `json:"victim_name,omitempty"`
	VictimSide    string   `json:"victim_side,omitempty"`
	BlindDuration float64  `json:"blind_duration,omitempty"`
}

type KillEvent struct {
	Tick         *float64 `json:"tick,omitempty"`
	VictimName   string   `json:"victim_name,omitempty"`
	AttackerName string   `json:"attacker_name,omitempty"`
	AttackerSide string   `json:"attacker_side,omitempty"`
}

type DamageEvent struct {
	AttackerName string `json:"attacker_name,omitempty"`
	VictimName   string `json:"victim_name,omitempty"`
	AttackerSide string `json:"attacker_side,omitempty"`
	VictimSide   string `json:"victim_side,omitempty"`
	Weapon       string `json:"weapon,omitempty"`
	DmgHealth    int    `json:"dmg_health,omitempty"`
}

type RankRow struct {
	Name     string `json:"name,omitempty"`
	SteamID  string `json:"steam_id,omitempty"`
	RankType int    `json:"rank_type,omitempty"`
	Rank     int    `json:"rank,omitempty"`
}

// MatchData is the subset of processed_matches/<match>.json this package
// reads.
type MatchData struct {
	Rounds   []Round       `json:"rounds,omitempty"`
	He       []NadeEvent   `json:"he,omitempty"`
	Flashes  []NadeEvent   `json:"flashes,omitempty"`
	Smokes   []NadeEvent   `json:"smokes,omitempty"`
	Infernos []NadeEvent   `json:"infernos,omitempty"`
	Blind    []BlindEvent  `json:"blind,omitempty"`
	Kills    []KillEvent   `json:"kills,omitempty"`
	Damage   []DamageEvent `json:"damage,omitempty"`
	Ranks    []RankRow     `json:"ranks,omitempty"`
	Server   string        `json:"server,omitempty"` // baselines.MatchSource
}

// dedupeFlashes drops the second copy of each flash in a parse made before
// cmd/parser de-duplicated them (demoinfocs dispatched FlashExplode from both
// the game event and the projectile's destroy). Every such parse carried
// exactly 2x its flashes, which doubled Quantity's flash count and halved every
// per-flash Quality input. Same rule as moments.DedupeFlashes: one thrower
// cannot detonate two flashes on one tick.
func dedupeFlashes(flashes []NadeEvent) []NadeEvent {
	type key struct {
		tick    float64
		thrower string
	}
	seen := make(map[key]bool, len(flashes))
	out := make([]NadeEvent, 0, len(flashes))
	for _, f := range flashes {
		if f.Tick != nil {
			k := key{*f.Tick, f.ThrowerName}
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, f)
	}
	return out
}

func isEnemy(aSide, vSide string) bool {
	a, v := strings.ToLower(aSide), strings.ToLower(vSide)
	return (a == "ct" && (v == "t" || v == "terrorist")) || ((a == "t" || a == "terrorist") && v == "ct")
}

func sameSide(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if a == "terrorist" {
		a = "t"
	}
	if b == "terrorist" {
		b = "t"
	}
	return (a == "ct" || a == "t") && a == b
}

// sameFlashTicks: one flash's blind[] rows land within a few frames of each
// other (moments' flashJoinTicks), and one player cannot throw two flashes
// that close together.
const sameFlashTicks = 16

func creditedFlash(ticks []float64, t float64) bool {
	for _, c := range ticks {
		if math.Abs(c-t) <= sameFlashTicks {
			return true
		}
	}
	return false
}

func isTeammate(aName, vName, aSide, vSide string) bool {
	if aName == vName {
		return false
	}
	a, v := strings.ToLower(aSide), strings.ToLower(vSide)
	return (a == "ct" && v == "ct") || ((a == "t" || a == "terrorist") && (v == "t" || v == "terrorist"))
}

// ComputeQuantity returns {name: quantity_rating (0-100)}: how much utility
// each player used, needing no baseline.
func ComputeQuantity(data *MatchData) map[string]float64 {
	numRounds := len(data.Rounds)
	counts := map[string]int{}
	addCounts := func(evs []NadeEvent) {
		for _, ev := range evs {
			if ev.ThrowerName != "" {
				counts[ev.ThrowerName]++
			}
		}
	}
	addCounts(data.He)
	addCounts(data.Flashes)
	addCounts(data.Smokes)
	addCounts(data.Infernos)

	out := map[string]float64{}
	for name, count := range counts {
		avg := 0.0
		if numRounds > 0 {
			avg = float64(count) / float64(numRounds)
		}
		ratio := math.Min(avg/3.0, 1.0)
		out[name] = stats.RoundTo(math.Pow(ratio, 2.0/3.0)*100, 1)
	}
	return out
}

// ComputeQualityInputs returns {name: {feature_key: value}}, one player-row
// per thrower/flasher seen this match. Missing/zero-denominator features
// are simply absent from a player's map (never coerced to 0).
func ComputeQualityInputs(data *MatchData) map[string]map[string]float64 {
	flashesThrown := map[string]int{}
	heThrown := map[string]int{}
	for _, ev := range data.Flashes {
		if ev.ThrowerName != "" {
			flashesThrown[ev.ThrowerName]++
		}
	}
	for _, ev := range data.He {
		if ev.ThrowerName != "" {
			heThrown[ev.ThrowerName]++
		}
	}

	flashAssists := map[string]int{}
	enemiesFlashed := map[string]int{}
	friendsFlashed := map[string]int{}
	enemyBlindTime := map[string]float64{}
	// assisted: blind ticks already credited as an assist, per flasher, so
	// one flash that sets up two kills counts once and flash_assist_pct
	// stays a share of flashes thrown (it could pass 100 before).
	assisted := map[string][]float64{}

	for _, b := range data.Blind {
		if b.AttackerName == "" {
			continue
		}
		aName, vName := b.AttackerName, b.VictimName
		aSide, vSide := b.AttackerSide, b.VictimSide
		dur := b.BlindDuration

		if isEnemy(aSide, vSide) {
			enemiesFlashed[aName]++
			enemyBlindTime[aName] += dur
		} else if isTeammate(aName, vName, aSide, vSide) {
			friendsFlashed[aName]++
		}

		// Flash-assist: same window/logic as match.html's flashAssists pass -
		// an ENEMY blinded, then killed by one of the flasher's teammates
		// (not the flasher) within a duration-scaled tick window, after the
		// blind. Without the enemy, side and after-the-blind checks, a
		// teammate you flashed and an enemy then killed would score as your
		// assist, as would a kill up to 0.5 s before the flash.
		if dur >= 0.5 && isEnemy(aSide, vSide) {
			window := stats.RoundHalfEven(dur*Tickrate) + 32
			bTick := 0.0
			if b.Tick != nil {
				bTick = *b.Tick
			}
			for _, k := range data.Kills {
				if k.VictimName != vName {
					continue
				}
				kTick := 0.0
				if k.Tick != nil {
					kTick = *k.Tick
				}
				if kTick < bTick || kTick-bTick > window {
					continue
				}
				if k.AttackerName != aName && sameSide(k.AttackerSide, aSide) && !creditedFlash(assisted[aName], bTick) {
					flashAssists[aName]++
					assisted[aName] = append(assisted[aName], bTick)
				}
				break
			}
		}
	}

	heEnemyDmg := map[string]int{}
	heTeamDmg := map[string]int{}
	for _, d := range data.Damage {
		aName, vName := d.AttackerName, d.VictimName
		if aName == "" || aName == vName {
			continue
		}
		wep := strings.ToLower(strings.ReplaceAll(d.Weapon, "weapon_", ""))
		if wep != "hegrenade" {
			continue
		}
		if isEnemy(d.AttackerSide, d.VictimSide) {
			heEnemyDmg[aName] += d.DmgHealth
		} else if isTeammate(aName, vName, d.AttackerSide, d.VictimSide) {
			heTeamDmg[aName] += d.DmgHealth
		}
	}

	names := map[string]bool{}
	for n := range flashesThrown {
		names[n] = true
	}
	for n := range heThrown {
		names[n] = true
	}

	out := map[string]map[string]float64{}
	for name := range names {
		feats := map[string]float64{}
		nf := flashesThrown[name]
		nh := heThrown[name]
		if nf > 0 {
			feats["flash_assist_pct"] = 100.0 * float64(flashAssists[name]) / float64(nf)
			feats["enemies_flashed_per_flash"] = float64(enemiesFlashed[name]) / float64(nf)
			feats["friends_flashed_per_flash"] = float64(friendsFlashed[name]) / float64(nf)
			feats["avg_blind_time_per_flash"] = enemyBlindTime[name] / float64(nf)
		}
		if nh > 0 {
			feats["he_dmg_per_he"] = float64(heEnemyDmg[name]) / float64(nh)
			feats["he_team_dmg_per_he"] = float64(heTeamDmg[name]) / float64(nh)
		}
		if len(feats) > 0 {
			out[name] = feats
		}
	}
	return out
}

// LabelInfo mirrors one entry of analysis_data/labels.json.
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

// PlayerResult is one player's row of the Analyze result.
type PlayerResult struct {
	Name     string   `json:"name"`
	SteamID  string   `json:"steam_id"`
	Quantity float64  `json:"quantity"`
	Quality  *float64 `json:"quality"`
	Combined *float64 `json:"combined"`
}

// Schema is written into every .utility.json; a cache carrying any other
// value (one from before it existed decodes as 0) is recomputed, the same
// contract as moments.MomentsSchema. The cache was guarded on the source's
// mtime alone, so a change to how a rating is computed never reached a match
// that had already been rated.
// 1: flashes are counted once (dedupeFlashes), not twice.
// 2: a flash assist needs an enemy victim, a kill after the blind by the
// flasher's teammate, and counts once per flash.
const Schema = 3 // 3: the scored match and labelled players are left out of the pool

// Result is Analyze's output, cached per match as <match>.utility.json.
type Result struct {
	Schema  int            `json:"schema"`
	OK      bool           `json:"ok"`
	Match   string         `json:"match"`
	Players []PlayerResult `json:"players"`
}

// Analyze builds (or loads from cache) one match's utility rating. matchID
// is without the .json suffix. Returns an error wrapping os.ErrNotExist
// when the processed match JSON is missing (like internal/analysis/
// overwatch's Analyze).
func Analyze(matchID, processedDir, dataDir string, force bool, labels map[string]LabelInfo, isProMatch bool) (*Result, error) {
	procPath := filepath.Join(processedDir, matchID+".json")
	cachePath := filepath.Join(processedDir, matchID+".utility.json")

	srcFile := jsonio.Resolve(procPath)
	if srcFile == "" {
		return nil, &os.PathError{Op: "open", Path: procPath, Err: os.ErrNotExist}
	}

	if !force {
		if cacheInfo, err := os.Stat(cachePath); err == nil {
			if srcInfo, err2 := os.Stat(srcFile); err2 == nil && !cacheInfo.ModTime().Before(srcInfo.ModTime()) {
				var cached Result
				raw, err3 := os.ReadFile(cachePath)
				if err3 == nil {
					if err4 := json.Unmarshal(raw, &cached); err4 == nil && cached.Schema == Schema {
						return &cached, nil
					}
				}
			}
		}
	}

	var data MatchData
	if err := jsonio.Load(procPath, &data); err != nil {
		return nil, err
	}
	data.Flashes = dedupeFlashes(data.Flashes)

	quantity := ComputeQuantity(&data)
	qualityInputs := ComputeQualityInputs(&data)

	ranks := map[string]RankRow{}
	steamIDs := map[string]string{}
	for _, r := range data.Ranks {
		if r.Name != "" {
			ranks[r.Name] = r
			steamIDs[r.Name] = r.SteamID
		}
	}

	cheaterIDs, proIDs, suspiciousIDs := labelSets(labels)

	names := map[string]bool{}
	for n := range quantity {
		names[n] = true
	}
	for n := range qualityInputs {
		names[n] = true
	}

	sidOrName := func(name string) string {
		if sid := steamIDs[name]; sid != "" {
			return sid
		}
		return name
	}

	bands := map[string]string{}
	source := baselines.MatchSource(matchID, data.Server)
	for name := range names {
		r := ranks[name]
		bands[name] = baselines.BandForPlayer(r.RankType, r.Rank, source)
	}

	store := baselines.NewStore(filepath.Join(dataDir, "baselines.json"))

	var cleanRows []baselines.PlayerRow
	if !isProMatch {
		for name, feats := range qualityInputs {
			id := sidOrName(name)
			if cheaterIDs[id] || proIDs[id] || suspiciousIDs[id] {
				continue
			}
			cleanRows = append(cleanRows, baselines.PlayerRow{SteamID: id, Band: bands[name], Feats: feats})
		}
	}
	// Scoped to the six Quality keys: baselines.json is shared with
	// Overwatch's Tier-1 features under the same match id, and an unscoped
	// replace erases them (see baselines.Store.UpdateMatch).
	if err := store.UpdateMatch(matchID, cleanRows, qualityKeys()); err != nil {
		return nil, err
	}

	sortedNames := make([]string, 0, len(names))
	for n := range names {
		sortedNames = append(sortedNames, n)
	}
	sortStrings(sortedNames)

	// Scored against everyone else: this match's own samples (just written
	// above) and every labelled player are left out of the pool, as
	// Overwatch does (see baselines.Query) - otherwise each player is
	// partly compared with themselves and their own lobby.
	excluded := map[string]bool{}
	for _, set := range []map[string]bool{cheaterIDs, proIDs, suspiciousIDs} {
		for id, on := range set {
			if on {
				excluded[id] = true
			}
		}
	}
	poolQuery := baselines.Query{ExcludeIDs: excluded, ExcludeMatches: map[string]bool{matchID: true}}

	playersOut := make([]PlayerResult, 0, len(sortedNames))
	for _, name := range sortedNames {
		band := bands[name]
		feats := qualityInputs[name]

		var zParts []float64
		for _, qf := range QualityFeatures {
			val, ok := feats[qf.Key]
			if !ok {
				continue
			}
			mean, std, _ := store.FeatureStatsFor(qf.Key, band, poolQuery)
			if mean == nil || std == nil || *std == 0 {
				continue
			}
			var z float64
			if qf.Direction == "high" {
				z = (val - *mean) / *std
			} else {
				z = (*mean - val) / *std
			}
			zParts = append(zParts, z)
		}

		var quality *float64
		if len(zParts) > 0 {
			zCombined := pymath.Sum(zParts) / math.Sqrt(float64(len(zParts)))
			q := stats.RoundTo(stats.NormalCDF(zCombined)*100, 1)
			quality = &q
		}

		q := quantity[name] // 0.0 for a player with no Quantity row
		var combined *float64
		if quality != nil {
			c := stats.RoundTo(math.Sqrt(q*(*quality)), 1)
			combined = &c
		}

		playersOut = append(playersOut, PlayerResult{
			Name:     name,
			SteamID:  steamIDs[name],
			Quantity: q,
			Quality:  quality,
			Combined: combined,
		})
	}

	result := &Result{Schema: Schema, OK: true, Match: matchID, Players: playersOut}

	if err := os.MkdirAll(processedDir, 0o755); err != nil {
		return nil, err
	}
	// pyval.Marshal keeps integral floats as "0.0", so they read back as
	// floats.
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

// sortStrings is a tiny insertion sort to avoid importing sort solely for
// this - kept trivial on purpose (name lists here are per-match, at most a
// few dozen entries).
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// qualityKeys is this package's owned key set for baselines.Store.UpdateMatch -
// the six Quality inputs and nothing else, so replacing a match's utility
// samples leaves the Overwatch Tier-1 samples for that match alone.
func qualityKeys() []string {
	keys := make([]string, 0, len(QualityFeatures))
	for _, qf := range QualityFeatures {
		keys = append(keys, qf.Key)
	}
	return keys
}
