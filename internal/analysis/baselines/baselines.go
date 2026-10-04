// Package baselines is the Go destination for analysis/baselines.py, per
// GO_MIGRATION.md's Phase 2: rank-banded population baselines for Tier-1
// features (see internal/analysis/features).
//
// Every analyzed match contributes its players' feature values to a local
// store (analysis_data/baselines.json), keyed by feature and rank band. A
// player's value is then scored as a percentile in the suspicious direction
// against their band. Rank-conditioning is the core defense against
// flagging legit high-skill players.
//
// LOCKING NOTE: analysis/baselines.py serializes every store operation -
// across ALL BaselineStore instances, including the separate cheater/
// suspicious pools - behind one module-level threading.Lock(). This
// package mirrors that with a single package-level sync.Mutex rather than
// a per-instance one, so a Go port that opens both the clean and cheater
// stores still serializes exactly the way the Python original does.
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
// Matches analysis/baselines.py's MIN_BAND_SAMPLES / MIN_SAMPLES_FOR_PCT.
const (
	MinBandSamples   = 8
	MinSamplesForPct = 5
)

type premierBucket struct {
	lo, hi int
}

// premierBuckets matches analysis/baselines.py's _PREMIER_BUCKETS.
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
	hi   int // exclusive, Python range(lo, hi)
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
// Diverges from analysis/baselines.py's _SKILL_TIERS, which banded per
// skill group and only pooled a tier (with Global inside "elite") as a
// fallback. Samples stored under the old per-group keys ("mm_12") still
// count: bandMembers folds them into their tier.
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
// together. Matches analysis/baselines.py's _mode_pool_bands().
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
// Field names ("m","p","v") match the on-disk JSON of
// analysis/baselines.py's BaselineStore, byte-for-byte - see this
// package's cache-artifact parity requirement in GO_MIGRATION.md §5.
type sample struct {
	M string  `json:"m"`
	P string  `json:"p"`
	V float64 `json:"v"`
}

type storeData struct {
	Samples map[string]map[string][]sample `json:"samples"`
	// featOrder and bandOrder are the dict orders Python keeps: file order on
	// load, new keys appended. They decide the order of the flat and mode
	// pools (whose float sums are order-sensitive) and of the file itself,
	// which the Overwatch dashboard reads band by band - Phase 4's --cross
	// parity run caught a Go rewrite of a Python-written baselines.json
	// reordering the dashboard's tied baseline rows.
	featOrder []string
	bandOrder map[string][]string
}

// bands returns a feature's bands in dict order.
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

// storeMu is the single package-level lock every Store shares, mirroring
// analysis/baselines.py's module-level _LOCK (see package doc).
var storeMu sync.Mutex

// PlayerRow is one player's per-match contribution: (steamID, band,
// features). Matches the update_match(match_id, player_rows) tuple shape
// in analysis/baselines.py, where player_rows is [(steamid, band,
// {feature: value})].
type PlayerRow struct {
	SteamID string
	Band    string
	Feats   map[string]float64
}

// Store is an accumulating population baseline, keyed by rank band then
// feature. Backed by one JSON file (analysis_data/baselines.json for the
// clean pool, or a sibling for the cheater/suspicious pools). Matches
// analysis/baselines.py's BaselineStore.
type Store struct {
	path string
	data *storeData // lazily loaded, cached like Python's self._data
}

// NewStore matches analysis/baselines.py's BaselineStore(path).
func NewStore(path string) *Store {
	return &Store{path: path}
}

// load is the non-locking half of analysis/baselines.py's _load() - callers
// must hold storeMu.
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
						rows = append(rows, sample{M: pyval.Str(d.GetOr("m", "")), P: pyval.Str(d.GetOr("p", "")), V: v})
					}
					data.Samples[feature][band] = rows
				}
			}
		}
	}
	s.data = data
	return s.data
}

// save is the non-locking half of _save() - callers must hold storeMu.
func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	// json.dump(self._data, f): dict order, default separators.
	samples := pyval.NewDict()
	for _, feature := range s.data.featOrder {
		byBand := pyval.NewDict()
		for _, band := range s.data.bandOrder[feature] {
			rows := make([]any, 0, len(s.data.Samples[feature][band]))
			for _, sm := range s.data.Samples[feature][band] {
				rows = append(rows, pyval.NewDict("m", sm.M, "p", sm.P, "v", sm.V))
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
// samples for the features this producer owns. Matches
// analysis/baselines.py's update_match(). n_kills is never stored (raw
// signal, not a scored feature), nor is a nil/absent value - callers simply
// omit a feature from Feats rather than storing a sentinel, which is what
// Python's "val is None: continue" guards against.
//
// owned is the set of feature keys the caller is responsible for, and the
// replace is scoped to it. TWO PRODUCERS SHARE baselines.json - Overwatch's
// Tier-1 features (features.BaselineKeys) and the utility rating's six
// Quality inputs (utilityrating.QualityFeatures) - both keyed by the SAME
// match id. Python's update_match() dropped every sample for the match id
// across ALL features and re-added only the caller's, so whichever analyzer
// ran second silently erased the other's samples for that match. Measured on
// this repo's store 2026-09-19: all 174 matches carried Overwatch features
// and NONE carried utility features, so every utility Quality score in the
// app was None. Scoping the replace to owned is what keeps the two producers
// from annihilating each other.
//
// A nil owned means "every feature in the store", i.e. the pre-fix
// behaviour. That is correct only for a single-producer store; both real
// callers pass their key set explicitly.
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
		// Python walks the feats dict in computation order; a Go map has
		// none, so new feature keys are added in sorted order - stable, and
		// only ever visible on a feature the file has never seen.
		keys := make([]string, 0, len(row.Feats))
		for key := range row.Feats {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if key == "n_kills" {
				continue
			}
			data.addSample(key, row.Band, sample{M: matchID, P: row.SteamID, V: row.Feats[key]})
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
// and so are the other nine players of the same lobby. Two consequences, both
// live until 2026-09-26: the best reachable percentile was 100 - 50/n, so the
// 99th was unreachable in any band under 50 samples; and in a small store a
// "population" percentile was largely a within-lobby one. Leaving out the
// whole current match is leave-one-out at the unit the samples were drawn in.
//
// ExcludeIDs is every label that keeps a player out of the clean pool
// (cheater, suspicious, professional), applied at READ time. UpdateMatch
// filters them only when a match is written, so a label given afterwards
// used to leave that player's older samples in the pool until each of those
// matches was re-analysed; only cheaters were ever excluded on read.
type Query struct {
	ExcludeIDs     map[string]bool
	ExcludeMatches map[string]bool
	// MinPool is how many samples a pool must hold before the cascade stops
	// widening (0 means MinBandSamples, the old rule). A scorer that needs n
	// samples to score at all should ask for n: with the cascade stopping at
	// 8 while scoring needs 20, a band holding 8-19 samples never widened and
	// never scored - 117 of 200 player-matches in a 20-match corpus.
	MinPool int
}

func (q Query) minPool() int {
	if q.MinPool > 0 {
		return q.MinPool
	}
	return MinBandSamples
}

func (q Query) keeps(sm sample) bool {
	return !q.ExcludeIDs[sm.P] && !q.ExcludeMatches[sm.M]
}

// poolQ is pool with the exclusions applied BEFORE the fallback cascade, so a
// band that is thin once the current match is gone widens like any other thin
// band. (pool filters after choosing the band, which let an exclusion leave a
// band under MinBandSamples without widening it.) Callers must hold storeMu.
func (s *Store) poolQ(feature, band string, q Query) []sample {
	data := s.load()
	feat := data.Samples[feature]
	collect := func(bands []string) []sample {
		var out []sample
		for _, b := range bands {
			for _, sm := range feat[b] {
				if q.keeps(sm) {
					out = append(out, sm)
				}
			}
		}
		return out
	}
	need := q.minPool()
	pool := collect(bandMembers(band))
	if len(pool) < need {
		if siblings := tierSiblings(band); siblings != nil {
			pool = collect(siblings)
		}
	}
	if len(pool) < need {
		if modeBands := modePoolBands(band, data.bands(feature)); modeBands != nil {
			pool = collect(modeBands)
		}
	}
	if len(pool) < need {
		pool = collect(data.bands(feature))
	}
	return pool
}

func (s *Store) poolValues(feature, band string, q Query) []float64 {
	storeMu.Lock()
	pool := s.poolQ(feature, band, q)
	storeMu.Unlock()
	vals := make([]float64, len(pool))
	for i, sm := range pool {
		vals[i] = sm.V
	}
	return vals
}

// Scored is one value read against its pool: the display percentile, the
// empirical p-value, the pool's mean, and the pool size. Pct/P/Mean are nil
// below MinSamplesForPct.
type Scored struct {
	Pct  *float64
	P    *float64
	Mean *float64
	N    int
	// PMid is the mid-rank p: (#strictly more extreme + half the ties + 0.5)
	// / (n + 1). Not a valid p on its own (ties can make it too small), but
	// its z is centred on 0 for a tie-heavy feature, where P puts every value
	// in the big tie at p ~ 1 - which is what a Stouffer SUM needs.
	PMid *float64
}

// Score reads value against the pool for (feature, band) under q.
//
// P is the one-sided empirical p-value in the suspicious direction,
// (1 + #{pool samples at least as extreme}) / (n + 1) - the permutation
// p-value, valid (never smaller than it should be) whenever the value and
// the pool are exchangeable under the null, which is what leaving the
// current match out buys. Its floor is 1/(n+1): a pool of n samples cannot
// say anything rarer than that, and the level (internal/analysis/overwatch)
// reports when that floor is what stops it.
//
// Pct is the old mid-rank percentile (ties count half), kept for display.
func (s *Store) Score(feature, band string, value float64, direction string, q Query) Scored {
	vals := s.poolValues(feature, band, q)
	return scoreAgainst(vals, value, direction)
}

// ScoreShrunk is Score for a value pulled toward the pool mean by n/(n+priorN)
// first, so a value resting on a handful of events stops reaching the tail on
// noise alone. nEvents nil means no shrinkage. Returns the shrunk value
// alongside the score.
//
// The reported P is max(raw p, shrunk p): shrinkage may only ever make a
// player look LESS suspicious. Taking the shrunk p alone is not valid, and
// the first real-data run showed it: on a mostly-zero feature
// (blind_kill_rate, occl_follow) the mean sits above nearly the whole pool,
// so shrinking a ZERO toward it moved it up into the tail - 11.8% of clean
// players came out at p <= 0.05. The raw p is valid on its own, and the max
// of it and anything else is still valid.
func (s *Store) ScoreShrunk(feature, band string, value float64, nEvents *int, priorN float64, direction string, q Query) (Scored, float64) {
	vals := s.poolValues(feature, band, q)
	raw := scoreAgainst(vals, value, direction)
	if raw.P == nil || nEvents == nil || *nEvents <= 0 {
		return raw, value
	}
	w := float64(*nEvents) / (float64(*nEvents) + priorN)
	shrunk := w*value + (1-w)*(*raw.Mean)
	sc := scoreAgainst(vals, shrunk, direction)
	if *raw.P > *sc.P {
		sc.P = raw.P
	}
	if *raw.PMid > *sc.PMid {
		sc.PMid = raw.PMid
	}
	return sc, shrunk
}

func scoreAgainst(vals []float64, value float64, direction string) Scored {
	n := len(vals)
	out := Scored{N: n}
	if n < MinSamplesForPct {
		return out
	}
	var below, eq, extreme float64
	for _, v := range vals {
		if direction == "high" {
			if v < value {
				below++
			}
			if v >= value {
				extreme++
			}
		} else {
			if v > value {
				below++
			}
			if v <= value {
				extreme++
			}
		}
		if v == value {
			eq++
		}
	}
	pct := 100.0 * (below + 0.5*eq) / float64(n)
	p := (1 + extreme) / float64(n+1)
	pMid := (0.5 + (extreme - eq) + 0.5*eq) / float64(n+1)
	mean := pymath.Sum(vals) / float64(n)
	out.Pct, out.P, out.Mean, out.PMid = &pct, &p, &mean, &pMid
	return out
}

// Percentile is the percentile of value in the suspicious direction
// ("high"|"low") against the band's samples (global pool fallback).
// Returns (nil, n) below MinSamplesForPct. excludeIDs: steam IDs to omit
// (e.g. confirmed cheaters). Matches analysis/baselines.py's percentile().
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

// FeatureStats returns (mean, std, n) for the feature pool - population std
// (÷n), a deliberate, documented inconsistency with query.py's sample std
// (÷n-1); see GO_MIGRATION.md §5's preserve-as-inconsistency list. Used for
// Option 2's composite z-score. Matches analysis/baselines.py's
// feature_stats(). Returns (nil, nil, n) below MinSamplesForPct.
func (s *Store) FeatureStats(feature, band string, excludeIDs map[string]bool) (mean, std *float64, n int) {
	storeMu.Lock()
	pool := s.pool(feature, band, excludeIDs)
	storeMu.Unlock()

	n = len(pool)
	if n < MinSamplesForPct {
		return nil, nil, n
	}
	// Python's sum() is compensated since 3.12 - see internal/pymath.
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
// Matches analysis/baselines.py's player_samples().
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
// and bands. Matches analysis/baselines.py's unique_player_count().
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
// bands - analysis/overwatch.py's analyze() reaches directly into
// BaselineStore._load()["samples"] for exactly this count (there is no
// dedicated Python method for it); exposed here as a proper method instead
// of a second package reaching into Store's internals.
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
// population: for each pair, Pearson's r over every (match, player) that has
// a value for both, pooled across ALL bands - how features covary is a
// property of the measures themselves and far more stable than their levels,
// which is what the bands exist to separate. excludeIDs are left out, as in
// Percentile.
//
// r is shrunk toward 0 by n/(n+shrinkK), and a pair with fewer than minN
// joint samples reports R = 0: an unmeasured correlation is treated as
// independence, which is exactly what the scoring assumed before, so thin
// data degrades to the old behaviour rather than to a noisy guess. The
// diagonal is always 1. See OVERWATCH_TEAM_INFO_PLAN.md, maths §6.
func (s *Store) Correlations(keys []string, excludeIDs map[string]bool, shrinkK float64, minN int) map[[2]string]Corr {
	storeMu.Lock()
	data := s.load()
	type mp struct{ m, p string }
	vals := make([]map[mp]float64, len(keys))
	for i, k := range keys {
		vals[i] = map[mp]float64{}
		for _, b := range data.bands(k) {
			for _, sm := range data.Samples[k][b] {
				if excludeIDs[sm.P] {
					continue
				}
				vals[i][mp{sm.M, sm.P}] = sm.V
			}
		}
	}
	storeMu.Unlock()

	out := map[[2]string]Corr{}
	for i, a := range keys {
		out[[2]string{a, a}] = Corr{R: 1, N: len(vals[i])}
		for j := i + 1; j < len(keys); j++ {
			b := keys[j]
			var xs, ys []float64
			for key, x := range vals[i] {
				if y, ok := vals[j][key]; ok {
					xs = append(xs, x)
					ys = append(ys, y)
				}
			}
			c := Corr{N: len(xs)}
			if len(xs) >= minN {
				if r, ok := pearson(xs, ys); ok {
					c.R = r * float64(len(xs)) / (float64(len(xs)) + shrinkK)
				}
			}
			out[[2]string{a, b}] = c
			out[[2]string{b, a}] = c
		}
	}
	return out
}

func pearson(xs, ys []float64) (float64, bool) {
	n := float64(len(xs))
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= n
	my /= n
	var sxy, sxx, syy float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	if sxx <= 0 || syy <= 0 {
		return 0, false
	}
	return sxy / math.Sqrt(sxx*syy), true
}
