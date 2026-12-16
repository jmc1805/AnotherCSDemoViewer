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

// rates are the yes/no attributes reported as a percentage over the rows
// where they apply (the last func is the denominator's filter).
var rates = []rateDef{
	{"hs", "Headshot %", func(a map[string]any) bool { return truthy(a["hs"]) }, hsUniverse},
	{"opening", "Opening duel %", func(a map[string]any) bool { return truthy(a["opening"]) }, always},
	{"trade", "Trade kill %", func(a map[string]any) bool { return truthy(a["trade"]) }, always},
	{"traded", "Death traded %", func(a map[string]any) bool { return truthy(a["traded"]) }, always},
	{"won_round", "Round won %", func(a map[string]any) bool { return truthy(a["won_round"]) }, func(a map[string]any) bool { return a["won_round"] != nil }},
	{"through_smoke", "Through smoke %", func(a map[string]any) bool { return truthy(a["through_smoke"]) }, always},
	{"wallbang", "Wallbang %", func(a map[string]any) bool { return truthy(a["wallbang"]) }, always},
	{"bomb_planted", "Post-plant %", func(a map[string]any) bool { return truthy(a["bomb_planted"]) }, always},
	// Utility outcomes. The keys exist only on the kinds they describe
	// (moments/utility.go seeds them to a real 0), so a kill query never
	// grows these rows.
	{"enemies_flashed", "Flash blinded enemy %", func(a map[string]any) bool { return truthy(a["enemies_flashed"]) }, always},
	{"friends_flashed", "Team-flash %", func(a map[string]any) bool { return truthy(a["friends_flashed"]) }, always},
	{"enabled_kills", "Flash led to kill %", func(a map[string]any) bool { return truthy(a["enabled_kills"]) }, always},
	{"damage", "Nade did damage %", func(a map[string]any) bool { return truthy(a["damage"]) }, nadeUniverse},
	// Smoke effect (moments/smokeeffect.go): did it face anyone, and did
	// it make one of them give the angle up. The second rate is over the
	// smokes that faced someone - a smoke nobody looked at had nobody to deny.
	{"enemies_facing", "Smoke cut an enemy's angle %", func(a map[string]any) bool { return truthy(a["enemies_facing"]) }, always},
	{"enemies_gave_up", "Enemy gave up the angle %", func(a map[string]any) bool { return truthy(a["enemies_gave_up"]) },
		func(a map[string]any) bool { return truthy(a["enemies_facing"]) }},
	// Zone visits: how the stay ended. Both keys exist only on zone_visit rows.
	{"kills_here", "Got a kill from the zone %", func(a map[string]any) bool { return truthy(a["kills_here"]) }, always},
	{"died_here", "Died in the zone %", func(a map[string]any) bool { return truthy(a["died_here"]) }, always},
}

// Computed rates - a ratio over the rows' kinds or sums rather than one
// attribute per row, so they live outside `rates`.
const (
	// wonDuelKey: kill rows over kill + death rows. Rows are subject-
	// relative, so under a player filter it is that player's duel win rate;
	// with no subject at all every duel counts once each way (~50%).
	wonDuelKey   = "won_duel"
	wonDuelLabel = "Duels won %"
	// zoneDuelKey: on zone visits, kills made from the zone over those kills
	// plus deaths in it - every duel the player took from there.
	zoneDuelKey   = "zone_duel"
	zoneDuelLabel = "Duels won from the zone %"
)

// rateStat builds one RateStat with its Wilson interval, or nil when n is 0.
func rateStat(key, label string, k, n int) *RateStat {
	if n <= 0 {
		return nil
	}
	lo, hi, ok := stats.WilsonInterval(k, n, stats.Z95)
	var ci *[2]float64
	if ok {
		c := [2]float64{roundTo4(lo), roundTo4(hi)}
		ci = &c
	}
	return &RateStat{Key: key, Label: label, K: k, N: n, P: float64(k) / float64(n), CI: ci}
}

// duelRate is "Duels won %" over kill and death rows (others ignored).
func duelRate(rows []*Row) *RateStat {
	k, n := 0, 0
	for _, r := range rows {
		switch r.Kind {
		case "kill":
			k++
			n++
		case "death":
			n++
		}
	}
	return rateStat(wonDuelKey, wonDuelLabel, k, n)
}

// zoneDuelRate is "Duels won from the zone %" over zone_visit rows.
func zoneDuelRate(rows []*Row) *RateStat {
	k, n := 0, 0
	for _, r := range rows {
		if r.Kind != "zone_visit" {
			continue
		}
		kills := asIntQ(r.Attrs["kills_here"])
		k += kills
		n += kills
		if truthy(r.Attrs["died_here"]) {
			n++
		}
	}
	return rateStat(zoneDuelKey, zoneDuelLabel, k, n)
}

func asIntQ(v any) int {
	f, ok := toFloat(v)
	if !ok || f < 0 {
		return 0
	}
	return int(f)
}

// attachDuelRates adds each breakdown group's "Duels won %", counted over
// the duel rows (kills AND deaths matching the filter) that fall in the
// group's bucket. A bucket the duel rows have but the result does not is not
// added - the table's rows are the result's.
func attachDuelRates(b *BreakdownResult, duelRows []*Row) {
	if b == nil {
		return
	}
	var dist *distDef
	for i := range dists {
		if dists[i].key == b.By {
			dist = &dists[i]
			break
		}
	}
	if dist == nil {
		return
	}
	buckets := map[any][]*Row{}
	for _, r := range duelRows {
		for _, v := range distValues(*dist, r) {
			buckets[v] = append(buckets[v], r)
		}
	}
	for i := range b.Groups {
		if rs := duelRate(buckets[b.Groups[i].Value]); rs != nil {
			b.Groups[i].Rates = append(b.Groups[i].Rates, *rs)
		}
	}
}

// nadeUniverse keeps a crossfire's damage (the same attr name) out of the
// HE/molotov hit rate.
func nadeUniverse(a map[string]any) bool {
	k, _ := a["util_kind"].(string)
	return k == "he" || k == "molotov"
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

// dists are the dimensions rows can be faceted and broken down by, in
// display order. multi marks a dimension whose value is a list (a row
// counts once per element).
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

// distValues returns the dimension's values for one row: the list for a
// multi dimension, else the single value.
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

// Aggregates summarises a set of rows: counts, rates, means and the
// time-into-round histogram. Value is only set when this Aggregates is one
// bucket of a Breakdown (the bucket's dimension value).
type Aggregates struct {
	N        int        `json:"n"`
	NRounds  int        `json:"n_rounds"`
	NMatches int        `json:"n_matches"`
	NPlayers int        `json:"n_players"`
	Rates    []RateStat `json:"rates"`
	Means    []MeanStat `json:"means"`
	TimeHist *TimeHist  `json:"time_hist,omitempty"`
	// Kinds counts the moments per kind, largest first - "120 smokes, 80
	// flashes" on a utility query. nil on a breakdown bucket.
	Kinds []FacetValue `json:"kinds,omitempty"`
	Value any          `json:"value,omitempty"`
}

type roundKey struct {
	match    string
	round    int
	hasRound bool
}

// aggregate computes the Aggregates of rows.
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
	if n > 0 {
		out.Kinds = facetValues(rows, func(r *Row) any { return orNilStr(r.Kind) })
	}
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
	if rs := zoneDuelRate(rows); rs != nil {
		out.Rates = append(out.Rates, *rs)
	}
	if out.Rates == nil {
		out.Rates = []RateStat{}
	}

	for _, mk := range []struct{ key, label string }{
		{"t_into_round", "Seconds into round"}, {"man_adv", "Man advantage"}, {"distance", "Distance"},
		// Like the utility rates, present only on the kinds they measure,
		// so each unit gets the means that describe it.
		{"enemies_flashed", "Enemies blinded"}, {"blind_time", "Blind time (s)"},
		{"damage", "Damage"}, {"enemies_hit", "Enemies hit"},
		{"util_n", "Utility in execute"}, {"trade_latency", "Trade delay (s)"},
		{"support_lead", "Flash lead (s)"}, {"crossfire_gap", "Crossfire gap (s)"},
		{"enemies_facing", "Enemies holding toward it"}, {"enemies_gave_up", "Enemies gave up"},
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
		// Compensated sums (internal/pymath), so the result is order-stable.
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

// roundToN is stats.RoundTo: exact decimal rounding, ties to even.
func roundToN(x float64, places int) float64 {
	return stats.RoundTo(x, places)
}

// facetValues counts one single-valued dimension over rows, largest first
// (ties by value) - facet()'s ordering, without its top-N cut.
func facetValues(rows []*Row, get func(r *Row) any) []FacetValue {
	counts := map[any]int{}
	var order []any
	for _, r := range rows {
		v := get(r)
		if v == nil || v == "" {
			continue
		}
		if _, ok := counts[v]; !ok {
			order = append(order, v)
		}
		counts[v]++
	}
	out := make([]FacetValue, 0, len(order))
	for _, v := range order {
		out = append(out, FacetValue{Value: v, N: counts[v]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return toStr(out[i].Value) < toStr(out[j].Value)
	})
	return out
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

// facet counts every dimension's values over rows, keeping the top values
// per dimension.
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

// points collects up to cap map positions for the scatter plot; rows
// without a position, or past cap, count as missing.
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

// BreakdownResult is rows split by one dimension, one Aggregates per value.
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

// Breakdowns lists the dimensions a result set can be split by.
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

// breakdown splits rows by the dimension named by, keeping the top groups.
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
		agg.Kinds = nil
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

// FieldInfo is one FieldRegistry entry - FieldDef minus its internal Path.
type FieldInfo struct {
	Label       string `json:"label"`
	Type        string `json:"type"`
	Group       string `json:"group"`
	Values      []any  `json:"values,omitempty"`
	RequiresCap string `json:"requires_cap,omitempty"`
	Help        string `json:"help,omitempty"`
}

// FieldRegistry is the field list sent to the client, leaving out fields
// whose required capability is not in caps.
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

// sortRows sorts rows in place by the named mode. The sort is stable, so
// rows sharing a full key keep their index order.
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

// PublicRow is the row shape sent to the client.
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
