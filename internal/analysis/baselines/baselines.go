// Package baselines keeps rank-banded population baselines for the Tier-1
// features (see internal/analysis/features) and scores values against them.
//
// Every analyzed match contributes its players' feature values to a local
// store (analysis_data/baselines.json), keyed by feature and rank band. A
// player's value is then scored as a percentile in the suspicious direction
// against their band. Rank-conditioning is the core defense against
// flagging legit high-skill players.
//
// LOCKING: every store operation, across ALL Store instances (including the
// separate cheater/suspicious pools), is serialized behind one
// package-level mutex rather than a per-instance one, so code that opens
// both the clean and the cheater store can never interleave writes.
package baselines

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/pymath"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// MinBandSamples: fall back to a wider pool below this many samples.
// MinSamplesForPct: report no percentile below this many samples.
const (
	MinBandSamples   = 8
	MinSamplesForPct = 5
)

type premierBucket struct {
	lo, hi int
}

// premierBuckets are the Premier rating bands, [lo, hi).
var premierBuckets = []premierBucket{
	{0, 5000}, {5000, 10000}, {10000, 15000},
	{15000, 20000}, {20000, 25000}, {25000, 1_000_000_000},
}

func premierBandKey(lo, hi int) string {
	if hi < 1_000_000_000 {
		return "premier_" + itoa(lo/1000) + "k_" + itoa(hi/1000) + "k"
	}
	return "premier_" + itoa(lo/1000) + "k_plus"
}

func itoa(n int) string {
	// Small, non-negative inputs only (bucket boundaries) - avoids importing
	// strconv purely for this; kept trivial on purpose.
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

var premierBandKeys = func() []string {
	keys := make([]string, len(premierBuckets))
	for i, b := range premierBuckets {
		keys[i] = premierBandKey(b.lo, b.hi)
	}
	return keys
}()

type skillTier struct {
	name string
	lo   int // inclusive
	hi   int // exclusive
}

// skillTiers are the Competitive/Wingman bands: a band is a named tier, not
// a single skill group. One skill group is too thin a pool to score against
// (18 groups × 2 modes spread a small corpus over 36 bands), and the tier is
// the grouping players themselves use. Silver (S1-SEM), Gold Nova (GN1-GNM),
// Master Guardian (MG1-DMG), the eagles (LE, LEM, Supreme) and Global Elite
// alone - the top group is kept apart because pooling it with Supreme would
// score the best players against weaker ones, the one mistake banding exists
// to prevent.
//
// Samples stored under older per-skill-group keys ("mm_12") still count:
// bandMembers folds them into their tier.
var skillTiers = []skillTier{
	{"silver", 1, 7}, {"gold", 7, 11}, {"mg", 11, 15}, {"eagle", 15, 18}, {"global", 18, 19},
}

// SkillTierLabels names each tier for display, keyed by skillTier.name.
var SkillTierLabels = map[string]string{
	"silver": "Silver", "gold": "Gold Nova", "mg": "Master Guardian",
	"eagle": "LE–Supreme", "global": "Global Elite",
}

func skillTierNamed(name string) (skillTier, bool) {
	for _, t := range skillTiers {
		if t.name == name {
			return t, true
		}
	}
	return skillTier{}, false
}

func skillTierFor(n int) (skillTier, bool) {
	for _, t := range skillTiers {
		if n >= t.lo && n < t.hi {
			return t, true
		}
	}
	return skillTier{}, false
}

// BandForRank is the baseline bucket a player belongs to.
//
// rankType: 11 Premier, 12 Competitive, 7 Wingman.
// rank: Premier rating, or skill-group number.
// -> e.g. "premier_15k_20k", "mm_mg", "wingman_silver", or "unbanded" when
// the rank is missing/unknown. A skill group outside every tier keeps its
// number ("mm_19"). Banding is non-negotiable for scoring: a global
// baseline just flags good players as anomalous.
func BandForRank(rankType, rank int) string {
	switch {
	case rankType == 11 && rank > 0:
		for _, b := range premierBuckets {
			if b.lo <= rank && rank < b.hi {
				return premierBandKey(b.lo, b.hi)
			}
		}
	case rankType == 12 && rank > 0:
		return skillBand("mm_", rank)
	case rankType == 7 && rank > 0:
		return skillBand("wingman_", rank)
	}
	return "unbanded"
}

// MatchSource is who ran a match's server: "valve", "faceit", "other", or
// "" when unknown. server is the match JSON's "server" field (the parser
// reads it from the demo header); a parse from before that field existed
// falls back to the filename's mode token, which has always said FACEIT.
// It cannot say ESL - an old ESL parse is token "mm" - so that stays "".
func MatchSource(matchID, server string) string {
	if server != "" {
		return server
	}
	if hasSuffix(matchID, "_faceit") {
		return "faceit"
	}
	return ""
}

// BandForPlayer is BandForRank with the unranked split by where the match
// was played: a player with no usable rank is banded "faceit" (FACEIT
// demos carry no elo), "other_server" (ESL, leagues, community servers) or
// "unbanded" (unranked Valve players, and any match whose source is
// unknown). Each is its own pool, so a FACEIT player is not scored against
// an unranked Valve smurf or an ESL pro. None has a mode pool to fall back
// to, so a thin one goes straight to every band.
func BandForPlayer(rankType, rank int, source string) string {
	band := BandForRank(rankType, rank)
	if band != "unbanded" {
		return band
	}
	switch source {
	case "faceit":
		return "faceit"
	case "other":
		return "other_server"
	}
	return "unbanded"
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

func skillBand(prefix string, group int) string {
	if t, ok := skillTierFor(group); ok {
		return prefix + t.name
	}
	return prefix + itoaSigned(group)
}

// bandMembers is every stored band key whose samples belong to band's pool
// before any fallback: the band itself, plus - for a Competitive/Wingman
// tier - the per-skill-group keys ("mm_11".."mm_14" for "mm_mg") that
// stores written before tier banding hold. Those keys disappear from a
// store once each match is re-analysed (UpdateMatch drops a match's samples
// from every band) or the baseline is rebuilt.
func bandMembers(band string) []string {
	for _, prefix := range []string{"mm_", "wingman_"} {
		if !hasPrefix(band, prefix) {
			continue
		}
		t, ok := skillTierNamed(band[len(prefix):])
		if !ok {
			return []string{band}
		}
		out := []string{band}
		for i := t.lo; i < t.hi; i++ {
			out = append(out, prefix+itoaSigned(i))
		}
		return out
	}
	return []string{band}
}

func itoaSigned(n int) string {
	if n < 0 {
		return "-" + itoa(-n)
	}
	return itoa(n)
}

// tierSiblings returns the Premier bands paired with band (fallback level
// 1: 0-10k, 10-20k, 20k+) - keeps fallback rank-monotonic instead of
// jumping straight to a pool dominated by whichever band has the most
// samples. Competitive/Wingman bands are already whole tiers, so they have
// no sibling level. Returns nil when band isn't a Premier band.
func tierSiblings(band string) []string {
	for idx, k := range premierBandKeys {
		if k == band {
			tier := idx / 2
			out := []string{}
			for i, k2 := range premierBandKeys {
				if i/2 == tier {
					out = append(out, k2)
				}
			}
			return out
		}
	}
	return nil
}

// modePoolBands returns every stored band sharing band's mode prefix
// (fallback level 2) - never mixes Premier/Competitive/Wingman samples
// together.
func modePoolBands(band string, allBands []string) []string {
	for _, prefix := range []string{"mm_", "wingman_", "premier_"} {
		if hasPrefix(band, prefix) {
			out := []string{}
			for _, b := range allBands {
				if hasPrefix(b, prefix) {
					out = append(out, b)
				}
			}
			return out
		}
	}
	return nil
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// sample is one player's recorded value for one feature in one match.
// Field names ("m","p","v") are the on-disk JSON keys of baselines.json.
//
// N ("n", written only when > 0) is the trial count behind a count feature's
// rate - kills behind hs_rate, engagements behind first_bullet_hs - which
// ScoreCount's beta-binomial needs. A sample written before it existed has
// none and the feature is scored as a plain value until its match is
// re-analysed.
type sample struct {
	M string  `json:"m"`
	P string  `json:"p"`
	V float64 `json:"v"`
	N int     `json:"n,omitempty"`
}

type storeData struct {
	Samples map[string]map[string][]sample `json:"samples"`
	// featOrder and bandOrder are the key orders: file order on load, new
	// keys appended. They decide the order of the flat and mode pools (whose
	// float sums are order-sensitive) and of the file itself, which the
	// Overwatch dashboard reads band by band - a rewrite must not reorder
	// the dashboard's tied baseline rows.
	featOrder []string
	bandOrder map[string][]string
}

// bands returns a feature's bands in stored order.
func (d *storeData) bands(feature string) []string { return d.bandOrder[feature] }

func (d *storeData) addSample(feature, band string, sm sample) {
	if d.Samples[feature] == nil {
		d.Samples[feature] = map[string][]sample{}
		d.featOrder = append(d.featOrder, feature)
	}
	if _, ok := d.Samples[feature][band]; !ok {
		d.bandOrder[feature] = append(d.bandOrder[feature], band)
	}
	d.Samples[feature][band] = append(d.Samples[feature][band], sm)
}

// storeMu is the single package-level lock every Store shares (see package
// doc).
var storeMu sync.Mutex

// PlayerRow is one player's per-match contribution: (steamID, band,
// features).
type PlayerRow struct {
	SteamID string
	Band    string
	Feats   map[string]float64
	// Trials is the trial count behind each count feature (see sample.N);
	// a feature absent here is stored without one.
	Trials map[string]int
}

// Store is an accumulating population baseline, keyed by rank band then
// feature. Backed by one JSON file (analysis_data/baselines.json for the
// clean pool, or a sibling for the cheater/suspicious pools).
type Store struct {
	path string
	data *storeData // lazily loaded, then cached
}

// NewStore returns the store backed by the JSON file at path (loaded on
// first use; a missing file is an empty store).
func NewStore(path string) *Store {
	return &Store{path: path}
}

// load reads the file on first use - callers must hold storeMu.
func (s *Store) load() *storeData {
	if s.data != nil {
		return s.data
	}
	data := &storeData{Samples: map[string]map[string][]sample{}, bandOrder: map[string][]string{}}
	if raw, err := os.ReadFile(s.path); err == nil {
		if doc, err := pyval.Loads(raw); err == nil {
			root, _ := doc.(*pyval.Dict)
			samples, _ := root.GetOr("samples", nil).(*pyval.Dict)
			for _, feature := range samples.Keys() {
				fv, _ := samples.Get(feature)
				byBand, ok := fv.(*pyval.Dict)
				if !ok {
					continue
				}
				data.Samples[feature] = map[string][]sample{}
				data.featOrder = append(data.featOrder, feature)
				for _, band := range byBand.Keys() {
					bv, _ := byBand.Get(band)
					list, _ := bv.([]any)
					data.bandOrder[feature] = append(data.bandOrder[feature], band)
					rows := []sample{}
					for _, item := range list {
						d, ok := item.(*pyval.Dict)
						if !ok {
							continue
						}
						v, _ := pyval.AsFloat(d.GetOr("v", nil))
						n, _ := pyval.AsInt(d.GetOr("n", int64(0)))
						rows = append(rows, sample{M: pyval.Str(d.GetOr("m", "")), P: pyval.Str(d.GetOr("p", "")), V: v, N: int(n)})
					}
					data.Samples[feature][band] = rows
				}
			}
		}
	}
	s.data = data
	return s.data
}

// save writes the store - callers must hold storeMu.
func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	// Stored key order, json.dump's default separators.
	samples := pyval.NewDict()
	for _, feature := range s.data.featOrder {
		byBand := pyval.NewDict()
		for _, band := range s.data.bandOrder[feature] {
			rows := make([]any, 0, len(s.data.Samples[feature][band]))
			for _, sm := range s.data.Samples[feature][band] {
				if sm.N > 0 {
					rows = append(rows, pyval.NewDict("m", sm.M, "p", sm.P, "v", sm.V, "n", int64(sm.N)))
				} else {
					rows = append(rows, pyval.NewDict("m", sm.M, "p", sm.P, "v", sm.V))
				}
			}
			byBand.Set(band, rows)
		}
		samples.Set(feature, byBand)
	}
	text, err := pyval.Dumps(pyval.NewDict("samples", samples), pyval.DumpOptions{ItemSep: ", ", KeySep: ": ", EnsureASCII: true})
	if err != nil {
		return err
	}
	encoded := []byte(text)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// UpdateMatch is idempotent per match - re-analyzing replaces that match's
// samples for the features this producer owns. n_kills is never stored (raw
// signal, not a scored feature), nor is an absent value - callers simply
// omit a feature from Feats rather than storing a sentinel.
//
// owned is the set of feature keys the caller is responsible for, and the
// replace is scoped to it. TWO PRODUCERS SHARE baselines.json - Overwatch's
// Tier-1 features (features.BaselineKeys) and the utility rating's six
// Quality inputs (utilityrating.QualityFeatures) - both keyed by the SAME
// match id. Dropping every sample for the match id across ALL features
// would let whichever analyzer ran second silently erase the other's
// samples for that match (and leave every utility Quality score empty).
// Scoping the replace to owned keeps the two producers apart.
//
// A nil owned means "every feature in the store". That is correct only for
// a single-producer store; both real callers pass their key set explicitly.
func (s *Store) UpdateMatch(matchID string, playerRows []PlayerRow, owned []string) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	data := s.load()
	var ownedSet map[string]bool
	if owned != nil {
		ownedSet = make(map[string]bool, len(owned))
		for _, key := range owned {
			ownedSet[key] = true
		}
	}
	for feature, bandLists := range data.Samples {
		if ownedSet != nil && !ownedSet[feature] {
			continue
		}
		for band, lst := range bandLists {
			kept := lst[:0]
			for _, sm := range lst {
				if sm.M != matchID {
					kept = append(kept, sm)
				}
			}
			bandLists[band] = kept
		}
	}
	for _, row := range playerRows {
		// A Go map has no order, so new feature keys are added in sorted
		// order - stable, and only ever visible on a feature the file has
		// never seen.
		keys := make([]string, 0, len(row.Feats))
		for key := range row.Feats {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if key == "n_kills" {
				continue
			}
			data.addSample(key, row.Band, sample{M: matchID, P: row.SteamID, V: row.Feats[key], N: row.Trials[key]})
		}
	}
	return s.save()
}

// pool returns the sample pool for a feature, cascading from the exact band
// out to wider pools only as needed: the band (with its legacy per-group
// keys, see bandMembers) -> Premier sibling band -> same-mode pool
// (Premier/Competitive/Wingman kept separate) -> fully flat (every band,
// last resort). Callers must hold storeMu.
func (s *Store) pool(feature, band string, excludeIDs map[string]bool) []sample {
	data := s.load()
	feat := data.Samples[feature]
	var pool []sample
	for _, b := range bandMembers(band) {
		pool = append(pool, feat[b]...)
	}
	if len(pool) < MinBandSamples {
		if siblings := tierSiblings(band); siblings != nil {
			pool = nil
			for _, b := range siblings {
				pool = append(pool, feat[b]...)
			}
		}
	}
	if len(pool) < MinBandSamples {
		if modeBands := modePoolBands(band, data.bands(feature)); modeBands != nil {
			pool = nil
			for _, b := range modeBands {
				pool = append(pool, feat[b]...)
			}
		}
	}
	if len(pool) < MinBandSamples {
		pool = nil
		for _, b := range data.bands(feature) {
			pool = append(pool, feat[b]...)
		}
	}
	if len(excludeIDs) > 0 {
		filtered := make([]sample, 0, len(pool))
		for _, sm := range pool {
			if !excludeIDs[sm.P] {
				filtered = append(filtered, sm)
			}
		}
		pool = filtered
	}
	return pool
}

// Query says which samples a scoring read must leave out of the pool.
//
// ExcludeMatches exists because a player must never be scored against a pool
// that holds their own sample. Analyze writes a match's samples BEFORE it
// scores the match, so without it the player being scored is in the pool,
// and so are the other nine players of the same lobby. The best reachable
// percentile would be 100 - 50/n (the 99th unreachable in any band under 50
// samples), and in a small store a "population" percentile would largely be
// a within-lobby one. Leaving out the whole current match is leave-one-out
// at the unit the samples were drawn in.
//
// ExcludeIDs is every label that keeps a player out of the clean pool
// (cheater, suspicious, professional), applied at READ time. UpdateMatch
// filters them only when a match is written, so without this a label given
// afterwards would leave that player's older samples in the pool until each
// of those matches was re-analysed.
type Query struct {
	ExcludeIDs     map[string]bool
	ExcludeMatches map[string]bool
}

func (q Query) keeps(sm sample) bool {
	return !q.ExcludeIDs[sm.P] && !q.ExcludeMatches[sm.M]
}

// Scored is one value read against its reference (see reference.go): the
// display percentile, the one-sided p, the expected value at the player's mode
// and skill, and the pool size. Pct/P/Mean are nil below MinSamplesForPct
// players.
type Scored struct {
	Pct  *float64
	P    *float64
	Mean *float64
	// N is the pool size in PLAYERS - every sample is weighted by 1/(that
	// player's samples), so players are the unit a p-value resolves in.
	// NSamples is the raw sample count, for display.
	N        int
	NSamples int
	// PMid is the mid-rank p: (players strictly more extreme + half the ties
	// + 0.5) / (n + 1), or the model's mid-p. Not a valid p on its own (ties
	// can make it too small), but its z is centred on 0 for a tie-heavy
	// feature, where P puts every value in the big tie at p ~ 1 - which is
	// what a Stouffer SUM needs.
	PMid *float64
	// Floor is the smallest P this column could produce at all: 1/(n+1) for
	// an empirical-only pool, 0 when a fitted tail or the beta-binomial can
	// reach past the pool. Model names which method produced P.
	Floor float64
	Model string
}

// Percentile is the percentile of value in the suspicious direction
// ("high"|"low") against the band's samples (global pool fallback).
// Returns (nil, n) below MinSamplesForPct. excludeIDs: steam IDs to omit
// (e.g. confirmed cheaters).
func (s *Store) Percentile(feature, band string, value float64, direction string, excludeIDs map[string]bool) (pct *float64, n int) {
	storeMu.Lock()
	pool := s.pool(feature, band, excludeIDs)
	storeMu.Unlock()

	n = len(pool)
	if n < MinSamplesForPct {
		return nil, n
	}
	var below, eq float64
	for _, sm := range pool {
		switch direction {
		case "high":
			if sm.V < value {
				below++
			}
		default:
			if sm.V > value {
				below++
			}
		}
		if sm.V == value {
			eq++
		}
	}
	p := 100.0 * (below + 0.5*eq) / float64(n)
	return &p, n
}

// FeatureStats returns (mean, std, n) for the feature pool - deliberately
// the population std (÷n), unlike the query engine's sample std (÷n-1).
// Returns (nil, nil, n) below MinSamplesForPct.
func (s *Store) FeatureStats(feature, band string, excludeIDs map[string]bool) (mean, std *float64, n int) {
	return s.FeatureStatsFor(feature, band, Query{ExcludeIDs: excludeIDs})
}

// FeatureStatsFor is FeatureStats with a full Query: labelled players and
// whole matches (the one being scored) left out of the pool.
func (s *Store) FeatureStatsFor(feature, band string, q Query) (mean, std *float64, n int) {
	storeMu.Lock()
	pool := s.pool(feature, band, q.ExcludeIDs)
	storeMu.Unlock()
	if len(q.ExcludeMatches) > 0 {
		kept := pool[:0:0]
		for _, sm := range pool {
			if q.keeps(sm) {
				kept = append(kept, sm)
			}
		}
		pool = kept
	}

	n = len(pool)
	if n < MinSamplesForPct {
		return nil, nil, n
	}
	// Compensated sums (internal/pymath), so the result is order-stable.
	vals := make([]float64, n)
	for i, sm := range pool {
		vals[i] = sm.V
	}
	m := pymath.Sum(vals) / float64(n)
	sd := math.Sqrt(pymath.SumFunc(vals, func(v float64) float64 { d := v - m; return d * d }) / float64(n))
	return &m, &sd, n
}

// PlayerSamples returns all of one player's own raw samples for `feature`
// across every match currently in the store, regardless of band, plus the
// sorted set of contributing match IDs. excludeMatches: e.g. the match
// currently being scored, so its own value isn't pooled against itself.
func (s *Store) PlayerSamples(feature, steamID string, excludeMatches map[string]bool) (vals []float64, n int, matches []string) {
	storeMu.Lock()
	data := s.load()
	feat := data.Samples[feature]
	storeMu.Unlock()

	matchSet := map[string]bool{}
	for _, b := range data.bands(feature) {
		for _, sm := range feat[b] {
			if sm.P != steamID {
				continue
			}
			if len(excludeMatches) > 0 && excludeMatches[sm.M] {
				continue
			}
			vals = append(vals, sm.V)
			matchSet[sm.M] = true
		}
	}
	matches = make([]string, 0, len(matchSet))
	for m := range matchSet {
		matches = append(matches, m)
	}
	sort.Strings(matches)
	return vals, len(vals), matches
}

// UniquePlayerCount counts distinct steam IDs stored across all features
// and bands.
func (s *Store) UniquePlayerCount() int {
	storeMu.Lock()
	defer storeMu.Unlock()
	data := s.load()
	seen := map[string]bool{}
	for _, bandLists := range data.Samples {
		for _, lst := range bandLists {
			for _, sm := range lst {
				seen[sm.P] = true
			}
		}
	}
	return len(seen)
}

// MatchCount counts distinct match IDs stored across all features and
// bands.
func (s *Store) MatchCount() int {
	storeMu.Lock()
	defer storeMu.Unlock()
	data := s.load()
	seen := map[string]bool{}
	for _, bandLists := range data.Samples {
		for _, lst := range bandLists {
			for _, sm := range lst {
				seen[sm.M] = true
			}
		}
	}
	return len(seen)
}

// Corr is one measured correlation between two features: the shrunk
// coefficient and the number of (match, player) samples both features had.
type Corr struct {
	R float64
	N int
}

// Correlations measures how the given features move together across the
// population, on the scale the Stouffer sum adds on: each sample's normal
// score (Ref.normalScores - the normal quantile of its weighted rank after the
// mode-and-skill location-scale model), joined on (match, player), with each
// joint sample weighted by 1/(that player's joint samples).
//
// Why not Pearson on raw values: a zero-heavy feature (89% of
// blind_kill_rate is 0) would correlate through its outliers; two features
// that both rise with skill would read as correlated just because the bands
// were pooled; and the corpus owner's team, in most matches, would set the
// correlations.
//
// r is shrunk toward 0 by n/(n+shrinkK), and a pair with fewer than minN
// joint samples reports R = 0: an unmeasured correlation is treated as
// independence. The diagonal is always 1.
func (s *Store) Correlations(keys []string, excludeIDs map[string]bool, shrinkK float64, minN int) map[[2]string]Corr {
	q := Query{ExcludeIDs: excludeIDs}
	vals := make([]map[[2]string]float64, len(keys))
	storeMu.Lock()
	for i, k := range keys {
		vals[i] = s.buildRef(k, q).normalScores()
	}
	storeMu.Unlock()

	out := map[[2]string]Corr{}
	for i, a := range keys {
		out[[2]string{a, a}] = Corr{R: 1, N: len(vals[i])}
		for j := i + 1; j < len(keys); j++ {
			b := keys[j]
			var xs, ys []float64
			var ids []string
			for key, x := range vals[i] {
				if y, ok := vals[j][key]; ok {
					xs = append(xs, x)
					ys = append(ys, y)
					ids = append(ids, key[1])
				}
			}
			c := Corr{N: len(xs)}
			if len(xs) >= minN {
				cnt := map[string]int{}
				for _, id := range ids {
					cnt[id]++
				}
				ws := make([]float64, len(ids))
				for k, id := range ids {
					ws[k] = 1 / float64(cnt[id])
				}
				if r, ok := weightedPearson(xs, ys, ws); ok {
					c.R = r * float64(len(xs)) / (float64(len(xs)) + shrinkK)
				}
			}
			out[[2]string{a, b}] = c
			out[[2]string{b, a}] = c
		}
	}
	return out
}

func weightedPearson(xs, ys, ws []float64) (float64, bool) {
	var w, mx, my float64
	for i := range xs {
		w += ws[i]
		mx += ws[i] * xs[i]
		my += ws[i] * ys[i]
	}
	if w <= 0 {
		return 0, false
	}
	mx /= w
	my /= w
	var sxy, sxx, syy float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		sxy += ws[i] * dx * dy
		sxx += ws[i] * dx * dx
		syy += ws[i] * dy * dy
	}
	if sxx <= 0 || syy <= 0 {
		return 0, false
	}
	return sxy / math.Sqrt(sxx*syy), true
}
