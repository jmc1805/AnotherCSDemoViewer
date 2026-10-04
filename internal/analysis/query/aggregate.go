package query

import (
	"math"
	"sort"

	"github.com/cs2viewer/demoinfocs/internal/pymath"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

// ── rates ────────────────────────────────────────────────────────────────

type rateDef struct {
	key, label string
	pred       func(a map[string]any) bool
	universe   func(a map[string]any) bool
}

// rates matches analysis/query.py's _RATES verbatim.
var rates = []rateDef{
	{"hs", "Headshot %", func(a map[string]any) bool { return truthy(a["hs"]) }, hsUniverse},
	{"opening", "Opening duel %", func(a map[string]any) bool { return truthy(a["opening"]) }, always},
	{"trade", "Trade kill %", func(a map[string]any) bool { return truthy(a["trade"]) }, always},
	{"traded", "Death traded %", func(a map[string]any) bool { return truthy(a["traded"]) }, always},
	{"won_round", "Round won %", func(a map[string]any) bool { return truthy(a["won_round"]) }, func(a map[string]any) bool { return a["won_round"] != nil }},
	{"through_smoke", "Through smoke %", func(a map[string]any) bool { return truthy(a["through_smoke"]) }, always},
	{"wallbang", "Wallbang %", func(a map[string]any) bool { return truthy(a["wallbang"]) }, always},
	{"bomb_planted", "Post-plant %", func(a map[string]any) bool { return truthy(a["bomb_planted"]) }, always},
}

func always(map[string]any) bool { return true }

func hsUniverse(a map[string]any) bool {
	wc, ok := a["weapon_class"]
	if !ok || wc == nil {
		return false
	}
	s, _ := wc.(string)
	switch s {
	case "nade", "bomb", "world":
		return false
	}
	return true
}

// ── distribution dimensions (facets + breakdowns) ─────────────────────────

type distDef struct {
	key, label string
	get        func(r *Row) any
	multi      bool
}

// dists matches analysis/query.py's _DISTS verbatim, same order.
var dists = []distDef{
	{"by_player", "Player", func(r *Row) any { return orNilStr(r.Player) }, false},
	{"by_mate", "With teammate", func(r *Row) any { return r.Attrs["mates"] }, true},
	{"by_opp", "Against", func(r *Row) any { return r.Attrs["opps"] }, true},
	{"by_team", "Team", func(r *Row) any {
		if r.Team == 0 {
			return nil
		}
		return r.Team
	}, false},
	{"by_weapon", "Weapon", func(r *Row) any { return r.Attrs["weapon_label"] }, false},
	{"by_weapon_class", "Weapon class", func(r *Row) any { return r.Attrs["weapon_class"] }, false},
	{"by_side", "Side", func(r *Row) any { return orNilStr(r.Side) }, false},
	{"by_situation", "Man count", func(r *Row) any { return r.Attrs["situation"] }, false},
	{"by_phase", "Round phase", func(r *Row) any { return r.Attrs["round_phase"] }, false},
	{"by_site", "Bomb site", func(r *Row) any { return r.Attrs["bomb_site"] }, false},
	{"by_zone", "Zone", func(r *Row) any { return r.Attrs["zone"] }, false},
	{"by_buy", "Buy type", func(r *Row) any { return r.Attrs["buy_self"] }, false},
	{"by_map", "Map", func(r *Row) any { return orNilStr(r.Map) }, false},
	{"by_match", "Match", func(r *Row) any { return orNilStr(r.MatchStem) }, false},
	{"by_kind", "Moment type", func(r *Row) any { return orNilStr(r.Kind) }, false},
}

// distValues matches analysis/query.py's _dist_values().
func distValues(d distDef, r *Row) []any {
	v := d.get(r)
	if d.multi {
		var out []any
		for _, x := range toAnySlice(v) {
			if x != nil && x != "" {
				out = append(out, x)
			}
		}
		return out
	}
	if v == nil || v == "" {
		return nil
	}
	return []any{v}
}

// ── aggregate ──────────────────────────────────────────────────────────────

type RateStat struct {
	Key   string      `json:"key"`
	Label string      `json:"label"`
	K     int         `json:"k"`
	N     int         `json:"n"`
	P     float64     `json:"p"`
	CI    *[2]float64 `json:"ci"`
}

type MeanStat struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	N     int     `json:"n"`
	Mean  float64 `json:"mean"`
	SD    float64 `json:"sd"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
}

type TimeHist struct {
	BinS int   `json:"bin_s"`
	Bins []int `json:"bins"`
}

// Aggregates matches analysis/query.py's aggregate() return dict. Value is
// only set when this Aggregates is one bucket of a Breakdown (matches
// breakdown()'s `agg['value'] = value` bolt-on).
type Aggregates struct {
	N        int        `json:"n"`
	NRounds  int        `json:"n_rounds"`
	NMatches int        `json:"n_matches"`
	NPlayers int        `json:"n_players"`
	Rates    []RateStat `json:"rates"`
	Means    []MeanStat `json:"means"`
	TimeHist *TimeHist  `json:"time_hist,omitempty"`
	Value    any        `json:"value,omitempty"`
}

type roundKey struct {
	match    string
	round    int
	hasRound bool
}

// aggregate matches analysis/query.py's aggregate().
func aggregate(rows []*Row) Aggregates {
	n := len(rows)
	roundSet := map[roundKey]bool{}
	matchSet := map[string]bool{}
	playerSet := map[string]bool{}
	for _, r := range rows {
		rk := roundKey{match: r.Match, hasRound: r.Round != nil}
		if r.Round != nil {
			rk.round = *r.Round
		}
		roundSet[rk] = true
		matchSet[r.Match] = true
		if r.Player != "" {
			playerSet[r.Player] = true
		}
	}
	out := Aggregates{N: n, NRounds: len(roundSet), NMatches: len(matchSet), NPlayers: len(playerSet)}
	if n == 0 {
		out.Rates = []RateStat{}
		out.Means = []MeanStat{}
		return out
	}

	for _, rd := range rates {
		var pool []*Row
		for _, r := range rows {
			if rd.universe(r.Attrs) {
				if _, ok := r.Attrs[rd.key]; ok {
					pool = append(pool, r)
				}
			}
		}
		if len(pool) == 0 {
			continue
		}
		k := 0
		for _, r := range pool {
			if rd.pred(r.Attrs) {
				k++
			}
		}
		lo, hi, ok := stats.WilsonInterval(k, len(pool), stats.Z95)
		var ci *[2]float64
		if ok {
			c := [2]float64{roundTo4(lo), roundTo4(hi)}
			ci = &c
		}
		out.Rates = append(out.Rates, RateStat{
			Key: rd.key, Label: rd.label, K: k, N: len(pool),
			P: float64(k) / float64(len(pool)), CI: ci,
		})
	}
	if out.Rates == nil {
		out.Rates = []RateStat{}
	}

	for _, mk := range []struct{ key, label string }{
		{"t_into_round", "Seconds into round"}, {"man_adv", "Man advantage"}, {"distance", "Distance"},
	} {
		var vals []float64
		for _, r := range rows {
			if v, ok := r.Attrs[mk.key]; ok && v != nil {
				if f, ok2 := toFloat(v); ok2 {
					vals = append(vals, f)
				}
			}
		}
		if len(vals) < 2 {
			continue
		}
		// Python's sum() is compensated since 3.12 - see internal/pymath.
		mean := pymath.Sum(vals) / float64(len(vals))
		sd := math.Sqrt(pymath.SumFunc(vals, func(v float64) float64 { d := v - mean; return d * d }) / float64(len(vals)-1))
		mn, mx := vals[0], vals[0]
		for _, v := range vals {
			if v < mn {
				mn = v
			}
			if v > mx {
				mx = v
			}
		}
		out.Means = append(out.Means, MeanStat{
			Key: mk.key, Label: mk.label, N: len(vals),
			Mean: roundTo2(mean), SD: roundTo2(sd), Min: roundTo2(mn), Max: roundTo2(mx),
		})
	}
	if out.Means == nil {
		out.Means = []MeanStat{}
	}

	var times []float64
	for _, r := range rows {
		if v, ok := r.Attrs["t_into_round"]; ok && v != nil {
			if f, ok2 := toFloat(v); ok2 && f >= 0 {
				times = append(times, f)
			}
		}
	}
	if len(times) > 0 {
		const binS = 5
		maxT := times[0]
		for _, t := range times {
			if t > maxT {
				maxT = t
			}
		}
		nb := int(math.Floor(maxT/binS)) + 1
		bins := make([]int, nb)
		for _, t := range times {
			idx := int(math.Floor(t / binS))
			if idx > nb-1 {
				idx = nb - 1
			}
			bins[idx]++
		}
		out.TimeHist = &TimeHist{BinS: binS, Bins: bins}
	}
	return out
}

func roundTo4(v float64) float64 { return roundToN(v, 4) }
func roundTo2(v float64) float64 { return roundToN(v, 2) }

// roundToN mimics Python's round(x, n) - round-half-to-even, per
// GO_MIGRATION.md's Risk #1.
//
// Exact since Phase 4 - see internal/stats.RoundTo for why the old
// scale/round/unscale version was replaced.
func roundToN(x float64, places int) float64 {
	return stats.RoundTo(x, places)
}

// ── facets ───────────────────────────────────────────────────────────────

type FacetValue struct {
	Value any `json:"value"`
	N     int `json:"n"`
}

type FacetBlock struct {
	Label    string       `json:"label"`
	Values   []FacetValue `json:"values"`
	Other    int          `json:"other"`
	Distinct int          `json:"distinct"`
	Multi    bool         `json:"multi,omitempty"`
	Rows     int          `json:"rows,omitempty"`
}

// facet matches analysis/query.py's facet().
func facet(rows []*Row, top int) map[string]FacetBlock {
	out := map[string]FacetBlock{}
	for _, d := range dists {
		type kv struct {
			val   any
			count int
		}
		countsMap := map[any]int{}
		var order []any
		nRows := 0
		for _, r := range rows {
			vals := distValues(d, r)
			if len(vals) > 0 {
				nRows++
			}
			for _, v := range vals {
				if _, ok := countsMap[v]; !ok {
					order = append(order, v)
				}
				countsMap[v]++
			}
		}
		if len(countsMap) == 0 {
			continue
		}
		items := make([]kv, 0, len(order))
		for _, v := range order {
			items = append(items, kv{v, countsMap[v]})
		}
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].count != items[j].count {
				return items[i].count > items[j].count
			}
			return toStr(items[i].val) < toStr(items[j].val)
		})
		values := make([]FacetValue, 0, top)
		otherSum := 0
		for i, it := range items {
			if i < top {
				values = append(values, FacetValue{Value: it.val, N: it.count})
			} else {
				otherSum += it.count
			}
		}
		block := FacetBlock{Label: d.label, Values: values, Other: otherSum, Distinct: len(items)}
		if d.multi {
			block.Multi = true
			block.Rows = nRows
		}
		out[d.key] = block
	}
	return out
}

// ── points ───────────────────────────────────────────────────────────────

type Point struct {
	X   float64 `json:"x"`
	Y   float64 `json:"y"`
	Map string  `json:"map"`
}

type PointsResult struct {
	Pts     []Point `json:"pts"`
	Missing int     `json:"missing"`
}

// points matches analysis/query.py's points().
func points(rows []*Row, cap int) PointsResult {
	out := []Point{}
	missing := 0
	for _, r := range rows {
		if r.X == nil || r.Y == nil {
			missing++
			continue
		}
		if len(out) >= cap {
			missing++
			continue
		}
		out = append(out, Point{X: *r.X, Y: *r.Y, Map: r.Map})
	}
	return PointsResult{Pts: out, Missing: missing}
}

// ── breakdown ────────────────────────────────────────────────────────────

// BreakdownResult matches analysis/query.py's breakdown() return dict.
type BreakdownResult struct {
	By         string       `json:"by"`
	Label      string       `json:"label"`
	Groups     []Aggregates `json:"groups"`
	Distinct   int          `json:"distinct"`
	Hidden     int          `json:"hidden"`
	Skipped    int          `json:"skipped"`
	Multi      bool         `json:"multi,omitempty"`
	NRows      int          `json:"n_rows,omitempty"`
	Placements int          `json:"placements,omitempty"`
}

// Breakdowns lists the dimensions a result set can be split by. Matches
// analysis/query.py's breakdowns().
func Breakdowns() []struct {
	Key   string
	Label string
	Multi bool
} {
	out := make([]struct {
		Key   string
		Label string
		Multi bool
	}, len(dists))
	for i, d := range dists {
		out[i] = struct {
			Key   string
			Label string
			Multi bool
		}{d.key, d.label, d.multi}
	}
	return out
}

// breakdown matches analysis/query.py's breakdown().
func breakdown(rows []*Row, by string, top int) (*BreakdownResult, error) {
	var dist *distDef
	for i := range dists {
		if dists[i].key == by {
			dist = &dists[i]
			break
		}
	}
	if dist == nil {
		names := make([]string, len(dists))
		for i, d := range dists {
			names[i] = d.key
		}
		return nil, queryErrorf("unknown breakdown %s (want one of %s)", pyval.Repr(by), joinComma(names))
	}

	type bucket struct {
		value any
		rows  []*Row
	}
	buckets := map[any]*bucket{}
	var order []any
	skipped := 0
	placements := 0
	for _, r := range rows {
		vals := distValues(*dist, r)
		if len(vals) == 0 {
			skipped++
			continue
		}
		for _, v := range vals {
			placements++
			b, ok := buckets[v]
			if !ok {
				b = &bucket{value: v}
				buckets[v] = b
				order = append(order, v)
			}
			b.rows = append(b.rows, r)
		}
	}

	groups := make([]Aggregates, 0, len(order))
	for _, v := range order {
		b := buckets[v]
		agg := aggregate(b.rows)
		agg.TimeHist = nil
		agg.Value = v
		groups = append(groups, agg)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].N != groups[j].N {
			return groups[i].N > groups[j].N
		}
		return toStr(groups[i].Value) < toStr(groups[j].Value)
	})

	hidden := len(groups) - top
	if hidden < 0 {
		hidden = 0
	}
	shown := groups
	if len(shown) > top {
		shown = shown[:top]
	}

	out := &BreakdownResult{
		By: by, Label: dist.label, Groups: shown,
		Distinct: len(groups), Hidden: hidden, Skipped: skipped,
	}
	if dist.multi {
		out.Multi = true
		out.NRows = len(rows)
		out.Placements = placements
	}
	return out, nil
}

func joinComma(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// ── field registry ─────────────────────────────────────────────────────────

// FieldInfo is one field_registry() entry - FieldDef minus its internal
// Path. Matches analysis/query.py's field_registry() per-field shape.
type FieldInfo struct {
	Label       string `json:"label"`
	Type        string `json:"type"`
	Group       string `json:"group"`
	Values      []any  `json:"values,omitempty"`
	RequiresCap string `json:"requires_cap,omitempty"`
	Help        string `json:"help,omitempty"`
}

// FieldRegistry matches analysis/query.py's field_registry().
func FieldRegistry(caps map[string]bool) map[string]FieldInfo {
	out := map[string]FieldInfo{}
	for name, fd := range Fields {
		if fd.RequiresCap != "" && !caps[fd.RequiresCap] {
			continue
		}
		out[name] = FieldInfo{
			Label: fd.Label, Type: fd.Type, Group: fd.Group,
			Values: fd.Values, RequiresCap: fd.RequiresCap, Help: fd.Help,
		}
	}
	return out
}

// ── sorting ──────────────────────────────────────────────────────────────

func epochOf(r *Row) int64 {
	if r.PlayedEpoch == nil {
		return 0
	}
	return *r.PlayedEpoch
}
func roundOf(r *Row) int {
	if r.Round == nil {
		return 0
	}
	return *r.Round
}
func tickOf(r *Row) int {
	if r.Tick == nil {
		return 0
	}
	return *r.Tick
}
func tIntoOf(r *Row) float64 {
	v, ok := r.Attrs["t_into_round"]
	if !ok || v == nil {
		return 1e9
	}
	f, _ := toFloat(v)
	return f
}
func magnitudeOf(r *Row) float64 {
	for _, key := range []string{"clutch_n", "multikill_n", "util_n"} {
		if v, ok := r.Attrs[key]; ok && v != nil {
			if f, ok2 := toFloat(v); ok2 {
				return f
			}
		}
	}
	return 0
}

var impactRank = map[string]int{
	"clutch": 0, "multikill": 1, "execute": 2, "kill": 3, "death": 3,
	"trade": 3, "support": 4, "crossfire": 5,
}

func rankOf(r *Row) int {
	if v, ok := impactRank[r.Kind]; ok {
		return v
	}
	return 6
}

// sortRows matches analysis/query.py's _sort_key() dispatch, applied as a
// stable in-place sort (Python's list.sort() is stable; sort.SliceStable
// preserves the same tie-breaking behavior for rows sharing a full key).
func sortRows(rows []*Row, mode string) {
	switch mode {
	case "chrono":
		sort.SliceStable(rows, func(i, j int) bool {
			if epochOf(rows[i]) != epochOf(rows[j]) {
				return epochOf(rows[i]) < epochOf(rows[j])
			}
			if roundOf(rows[i]) != roundOf(rows[j]) {
				return roundOf(rows[i]) < roundOf(rows[j])
			}
			return tickOf(rows[i]) < tickOf(rows[j])
		})
	case "impact":
		sort.SliceStable(rows, func(i, j int) bool {
			if rankOf(rows[i]) != rankOf(rows[j]) {
				return rankOf(rows[i]) < rankOf(rows[j])
			}
			if magnitudeOf(rows[i]) != magnitudeOf(rows[j]) {
				return magnitudeOf(rows[i]) > magnitudeOf(rows[j])
			}
			if epochOf(rows[i]) != epochOf(rows[j]) {
				return epochOf(rows[i]) > epochOf(rows[j])
			}
			return tickOf(rows[i]) < tickOf(rows[j])
		})
	case "t_into_round":
		sort.SliceStable(rows, func(i, j int) bool { return tIntoOf(rows[i]) < tIntoOf(rows[j]) })
	default: // "recent"
		sort.SliceStable(rows, func(i, j int) bool {
			if epochOf(rows[i]) != epochOf(rows[j]) {
				return epochOf(rows[i]) > epochOf(rows[j])
			}
			if roundOf(rows[i]) != roundOf(rows[j]) {
				return roundOf(rows[i]) < roundOf(rows[j])
			}
			return tickOf(rows[i]) < tickOf(rows[j])
		})
	}
}

// ── public row shape ───────────────────────────────────────────────────────

// PublicRow matches analysis/query.py's _public_row().
type PublicRow struct {
	Kind             string         `json:"kind"`
	Match            string         `json:"match"`
	MatchStem        string         `json:"match_stem"`
	Map              string         `json:"map"`
	Mode             string         `json:"mode"`
	MatchPlayedLabel string         `json:"match_played_label"`
	MatchPlayedEpoch *int64         `json:"match_played_epoch"`
	Round            *int           `json:"round"`
	Tick             *int           `json:"tick"`
	StartTick        *int           `json:"start_tick"`
	EndTick          *int           `json:"end_tick"`
	Player           string         `json:"player"`
	Side             string         `json:"side"`
	Team             int            `json:"team"`
	Other            string         `json:"other"`
	OtherSide        string         `json:"other_side"`
	OtherTeam        int            `json:"other_team"`
	Partner          any            `json:"partner"`
	PartnerTeam      any            `json:"partner_team"`
	X                *float64       `json:"x"`
	Y                *float64       `json:"y"`
	Label            string         `json:"label"`
	Detail           string         `json:"detail"`
	Type             string         `json:"type"`
	Attrs            map[string]any `json:"attrs"`
}

func publicRow(r *Row) PublicRow {
	return PublicRow{
		Kind: r.Kind, Match: r.Match, MatchStem: r.MatchStem, Map: r.Map, Mode: r.Mode,
		MatchPlayedLabel: r.PlayedLabel, MatchPlayedEpoch: r.PlayedEpoch,
		Round: r.Round, Tick: r.Tick, StartTick: r.StartTick, EndTick: r.EndTick,
		Player: r.Player, Side: r.Side, Team: r.Team,
		Other: r.Other, OtherSide: r.OtherSide, OtherTeam: r.OtherTeam,
		Partner: r.Attrs["partner"], PartnerTeam: r.Attrs["partner_team"],
		X: r.X, Y: r.Y, Label: r.Label, Detail: r.Detail, Type: r.Kind, Attrs: r.Attrs,
	}
}
