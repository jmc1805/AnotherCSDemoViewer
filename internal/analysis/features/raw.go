// Package features is the Go destination for analysis/features.py, per
// GO_MIGRATION.md's Phase 2: Tier-1 statistical features per player,
// computed from overwatch_raw JSON (cmd/overwatch's output).
//
// Feature groups:
//
//	aim   - aim mechanics: ToT, snap/flick, settle-curve shape, pitch texture
//	incon - performance-skill inconsistency: first-bullet HS, divergence, TTK
//	info  - information advantage (soft wallhacks): occlusion tracking, prefires
//
// Every feature declares the direction that counts as suspicious; scoring
// against rank-banded baselines happens in internal/analysis/baselines.
package features

// This file mirrors the JSON shape cmd/overwatch/main.go's Output struct
// writes (overwatch_raw/<match>.json.br) - a fresh decode type rather than
// importing cmd/overwatch (an internal package importing a cmd package is
// not the Go dependency direction), matching how analysis/overwatch.py
// reads the same file as a plain dict independent of cmd/overwatch's own
// Go types.

// RawPlayer is one overwatch_raw players[] entry.
type RawPlayer struct {
	SteamID string `json:"steam_id"`
	Name    string `json:"name"`
}

// RawKill is one overwatch_raw kills[] entry - enriched (penetration,
// smoke, blind, noscope, distance) beyond the main match JSON's Kill.
type RawKill struct {
	Tick          int     `json:"tick"`
	Round         int     `json:"round"`
	AttackerID    string  `json:"attacker_id"`
	VictimID      string  `json:"victim_id"`
	Weapon        string  `json:"weapon"`
	Headshot      bool    `json:"headshot"`
	Penetrated    int     `json:"penetrated"`
	ThroughSmoke  bool    `json:"through_smoke"`
	AttackerBlind bool    `json:"attacker_blind"`
	NoScope       bool    `json:"noscope"`
	Distance      float64 `json:"distance"`
}

// RawDamage is one overwatch_raw damage[] entry - has hitgroup + attacker
// speed, unlike the main match JSON's Damage.
type RawDamage struct {
	Tick          int     `json:"tick"`
	Round         int     `json:"round"`
	AttackerID    string  `json:"attacker_id"`
	VictimID      string  `json:"victim_id"`
	Weapon        string  `json:"weapon"`
	HitGroup      int     `json:"hitgroup"` // 1 = head
	Dmg           int     `json:"dmg"`
	AttackerSpeed float64 `json:"attacker_speed"`
}

// RawWindow is one per-kill context window: 224 frames before / 32 after,
// each row ordered per cmd/overwatch's windowColumns (COL_* below).
type RawWindow struct {
	Kill      int         `json:"kill"` // index into RawExtract.Kills
	StartTick int         `json:"start_tick"`
	Rows      [][]float64 `json:"rows"`
}

// RawOccStreak is one sustained occluded-tracking streak.
type RawOccStreak struct {
	EnemyID   string  `json:"enemy_id"`
	StartTick int     `json:"start_tick"`
	EndTick   int     `json:"end_tick"`
	MeanAngle float64 `json:"mean_angle"`
	// Team-information model (cmd/overwatch/teaminfo.go); nil on older raws.
	UnknownFrac *float64      `json:"unknown_frac,omitempty"`
	ExplainedBy *RawExplained `json:"explained_by,omitempty"`
	// Mean surprisal per sampled frame against map knowledge; nil on older raws.
	Bits *float64 `json:"bits,omitempty"`
}

// RawExplained is the strongest cue behind a streak - see cmd/overwatch's
// OWExplained.
type RawExplained struct {
	Kind   string  `json:"kind"`
	By     string  `json:"by"`
	AgeMs  int     `json:"age_ms"`
	Weight float64 `json:"weight"`
}

// RawInfoSums is one weighted (track, total) pair - see cmd/overwatch's
// OWInfoSums.
type RawInfoSums struct {
	Track float64 `json:"track"`
	Total float64 `json:"total"`
}

// Rate is the weighted tracking rate in percent, false with no weight.
func (s RawInfoSums) Rate() (float64, bool) {
	if s.Total <= 0 {
		return 0, false
	}
	return 100 * s.Track / s.Total, true
}

// RawInfo is one player's (or one round's) team-information accounting -
// see cmd/overwatch's OWInfo for what each pair means.
type RawInfo struct {
	Round    int         `json:"round,omitempty"`
	SoloGen  RawInfoSums `json:"solo_gen"`
	SoloReal RawInfoSums `json:"solo_real"`
	TeamGen  RawInfoSums `json:"team_gen"`
	TeamReal RawInfoSums `json:"team_real"`
	Informed RawInfoSums `json:"informed"`
	// Follow: pair-frames where a hidden enemy's own movement carried them
	// 10°+ across the observer's view over the last half second, weighted by
	// team-uninformedness; Track = the crosshair stayed on them throughout.
	// Placebo: the same observer's crosshair against where the enemy side stood
	// at the same moment of OTHER rounds (unweighted - a placebo is unknowable
	// by construction). Both zero on raws written before they existed.
	Follow  RawInfoSums `json:"follow"`
	Placebo RawInfoSums `json:"placebo"`
	// Surprise: the real uninformed frames on placebo samples scored in bits
	// against the placebo prior - see cmd/overwatch's OWSurpriseSums. Zero on
	// raws written before it existed (Exp = 0 -> no opinion).
	Surprise RawSurpriseSums `json:"surprise"`
}

// RawSurpriseSums mirrors cmd/overwatch's OWSurpriseSums.
type RawSurpriseSums struct {
	Obs float64 `json:"obs"`
	Exp float64 `json:"exp"`
	W   float64 `json:"w"`
}

// RawCueAgeBin is one 100 ms bin of cue_age_hist.
type RawCueAgeBin struct {
	Track int `json:"track"`
	Total int `json:"total"`
}

// RawOcclusion is one player's occlusion-tracking aggregate.
type RawOcclusion struct {
	TrackFrames int            `json:"track_frames"`
	TotalFrames int            `json:"total_frames"`
	Streaks     []RawOccStreak `json:"streaks"`

	// Restricted to enemies the observer could neither see nor hear. Both are
	// 0 in a raw file written before cmd/overwatch computed them, which gives
	// a zero denominator and therefore no score - the same "no opinion" a
	// player with no such frames gets.
	SilentTrackFrames int `json:"silent_track_frames"`
	SilentTotalFrames int `json:"silent_total_frames"`

	// Team-information model; nil/empty on raws written before it, which
	// the features below read as "no opinion".
	Info       *RawInfo       `json:"info,omitempty"`
	InfoRounds []RawInfo      `json:"info_rounds,omitempty"`
	CueAgeHist []RawCueAgeBin `json:"cue_age_hist,omitempty"`
}

// RawFirstSight is one (observer, enemy) first-spotted event.
type RawFirstSight struct {
	Tick       int     `json:"tick"`
	ObserverID string  `json:"observer_id"`
	EnemyID    string  `json:"enemy_id"`
	Divergence float64 `json:"divergence"`
	Distance   float64 `json:"distance"`
}

// RawExtract is the full overwatch_raw/<match>.json document, as produced
// by cmd/overwatch. Matches analysis/features.py's `raw` parameter shape.
type RawExtract struct {
	Tickrate    float64                 `json:"tickrate"`
	Players     []RawPlayer             `json:"players"`
	Kills       []RawKill               `json:"kills"`
	Damage      []RawDamage             `json:"damage"`
	Windows     []RawWindow             `json:"windows"`
	TotEpisodes map[string][]int        `json:"tot_episodes"`
	Occlusion   map[string]RawOcclusion `json:"occlusion"`
	FirstSights []RawFirstSight         `json:"first_sights"`
}

// ShotInput is the subset of the main match JSON's shots[] entry that
// compute_timing_features() needs - passed in separately by the caller
// (from the already-cached .slim.json, per this file's module docstring in
// the Python source), never read from RawExtract. Tick is a pointer to
// preserve "s.get('tick') is not None" - see ComputeTimingFeatures.
type ShotInput struct {
	Tick       *int   `json:"tick,omitempty"`
	PlayerName string `json:"player_name,omitempty"`
	Weapon     string `json:"weapon,omitempty"`
}
