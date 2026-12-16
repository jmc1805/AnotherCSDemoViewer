package query

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/maps"
)

// ── value helpers over `any` - the seam where genuine dynamic typing is
// unavoidable (see types.go's package doc note) ──────────────────────────

func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil
	}
	return 0, false
}

func isBoolVal(v any) bool { _, ok := v.(bool); return ok }
func asBoolVal(v any) bool { b, _ := v.(bool); return b }

func isNumericVal(v any) bool {
	switch v.(type) {
	case float64, int, int64:
		return true
	}
	return false
}

func toStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		if t == math.Trunc(t) && !math.IsInf(t, 0) {
			return strconv.FormatFloat(t, 'f', -1, 64)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	}
	return ""
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		return t != ""
	case []string:
		return len(t) > 0
	case []any:
		return len(t) > 0
	}
	return true
}

func toAnySlice(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	}
	return nil
}

// asStringSlice reads a playerlist attr. A freshly built index holds
// []string, but one loaded back from its .moments.json cache holds []any -
// encoding/json's only shape for a list under map[string]any - and both
// must answer has/nhas/contains alike.
func asStringSlice(v any) ([]string, bool) {
	switch t := v.(type) {
	case []string:
		return t, true
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// eqv: equality that doesn't trip over "1" vs 1 coming back from a URL,
// and compares strings case-insensitively.
func eqv(got, want any) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	if isBoolVal(got) || isBoolVal(want) {
		return asBoolVal(got) == asBoolVal(want)
	}
	if isNumericVal(got) {
		gf, _ := toFloat(got)
		wf, ok := toFloat(want)
		if !ok {
			return false
		}
		return gf == wf
	}
	return strings.EqualFold(toStr(got), toStr(want))
}

// cmpNum compares a and b numerically with op; false when either is not a
// number.
func cmpNum(a, b any, op string) bool {
	af, ok1 := toFloat(a)
	bf, ok2 := toFloat(b)
	if !ok1 || !ok2 {
		return false
	}
	switch op {
	case "gt":
		return af > bf
	case "gte":
		return af >= bf
	case "lt":
		return af < bf
	case "lte":
		return af <= bf
	}
	return false
}

// resolve reads a dotted field path off a flattened row. found=false only
// for an attrs.* key absent from the map (top-level fields are always
// "present", possibly nil).
func resolve(row *Row, path string) (val any, found bool) {
	if strings.HasPrefix(path, "attrs.") {
		v, ok := row.Attrs[path[6:]]
		return v, ok
	}
	switch path {
	case "kind":
		return orNilStr(row.Kind), true
	case "player":
		return orNilStr(row.Player), true
	case "other":
		return orNilStr(row.Other), true
	case "side":
		return orNilStr(row.Side), true
	case "team":
		return row.Team, true
	case "round":
		return optIntPtr(row.Round), true
	case "map":
		return orNilStr(row.Map), true
	case "mode":
		return orNilStr(row.Mode), true
	case "match":
		return orNilStr(row.Match), true
	case "played_epoch":
		if row.PlayedEpoch == nil {
			return nil, true
		}
		return *row.PlayedEpoch, true
	}
	return nil, false
}

func orNilStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func optIntPtr(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// testLeaf evaluates one leaf against a row. It panics with a *QueryError
// on an unknown field/operator; Evaluate recovers it at its boundary, so
// the recursive matches() needn't thread an error through every call.
func testLeaf(row *Row, node *Node) bool {
	field, ok := Fields[node.F]
	if !ok {
		panic(queryErrorf("unknown field %s", pyval.Repr(node.F)))
	}
	op := node.Op
	if op == "" {
		op = "eq"
	}
	want := node.V
	got, found := resolve(row, field.Path)

	if op == "exists" {
		present := found && got != nil
		if want == nil || want == true {
			return present
		}
		return !present
	}
	if !found {
		got = nil
	}

	switch op {
	case "is":
		if want == nil {
			return got == nil
		}
		if got == nil {
			return false
		}
		return truthy(got) == truthy(want)
	case "eq":
		return eqv(got, want)
	case "ne":
		return !eqv(got, want)
	case "in":
		for _, w := range toAnySlice(want) {
			if eqv(got, w) {
				return true
			}
		}
		return false
	case "nin":
		for _, w := range toAnySlice(want) {
			if eqv(got, w) {
				return false
			}
		}
		return true
	case "gt", "gte", "lt", "lte":
		return got != nil && cmpNum(got, want, op)
	case "between":
		bounds := toAnySlice(want)
		if got == nil || len(bounds) != 2 {
			return false
		}
		return cmpNum(got, bounds[0], "gte") && cmpNum(got, bounds[1], "lte")
	case "has", "nhas":
		lst, ok := asStringSlice(got)
		if !ok {
			return false
		}
		hit := false
		for _, g := range lst {
			if eqv(g, want) {
				hit = true
				break
			}
		}
		if op == "has" {
			return hit
		}
		return !hit
	case "contains":
		if got == nil {
			return false
		}
		needle := strings.ToLower(toStr(want))
		if lst, ok := asStringSlice(got); ok {
			for _, g := range lst {
				if strings.Contains(strings.ToLower(g), needle) {
					return true
				}
			}
			return false
		}
		return strings.Contains(strings.ToLower(toStr(got)), needle)
	}
	panic(queryErrorf("unknown operator %s", pyval.Repr(op)))
}

// matches evaluates one boolean node against one row. An empty/absent
// node matches everything.
func matches(row *Row, node *Node) bool {
	if node.isEmpty() {
		return true
	}
	if node.All != nil {
		for i := range *node.All {
			if !matches(row, &(*node.All)[i]) {
				return false
			}
		}
		return true
	}
	if node.Any != nil {
		clauses := *node.Any
		if len(clauses) == 0 {
			return true
		}
		for i := range clauses {
			if matches(row, &clauses[i]) {
				return true
			}
		}
		return false
	}
	if node.Not != nil {
		return !matches(row, node.Not)
	}
	return testLeaf(row, node)
}

// flatten returns the moment rows of one match index, each stamped with its
// match context.
func flatten(index *moments.Index) []Row {
	out := make([]Row, 0, len(index.Moments))
	for _, m := range index.Moments {
		out = append(out, Row{
			Kind: m.Kind, Match: index.Match, MatchStem: index.Stem,
			Map: index.Map, MapKey: index.MapKey, Mode: index.Mode,
			PlayedEpoch: index.PlayedEpoch, PlayedLabel: index.PlayedLabel, Caps: index.Caps,
			Round: m.Round, Tick: m.Tick, StartTick: m.StartTick, EndTick: m.EndTick,
			Player: m.Player, Side: m.Side, Team: m.Team,
			Other: m.Other, OtherSide: m.OtherSide, OtherTeam: m.OtherTeam,
			X: m.X, Y: m.Y, Z: m.Z, Label: m.Label, Detail: m.Detail, Attrs: m.Attrs,
		})
	}
	return out
}

// scopeOk reports whether a match index is inside the query's scope (files,
// maps, modes, played-at range).
func scopeOk(index *moments.Index, scope *Scope) bool {
	if scope == nil {
		return true
	}
	if len(scope.Files) > 0 && !containsStrQ(scope.Files, index.Match) {
		return false
	}
	if len(scope.Maps) > 0 {
		wanted := map[string]bool{}
		for _, m := range scope.Maps {
			wanted[maps.Canonical(m)] = true
		}
		if !wanted[maps.Canonical(index.Map)] && !wanted[maps.Canonical(index.MapKey)] {
			return false
		}
	}
	if len(scope.Modes) > 0 && !containsStrQ(scope.Modes, index.Mode) {
		return false
	}
	ep := int64(0)
	if index.PlayedEpoch != nil {
		ep = *index.PlayedEpoch
	}
	if scope.PlayedFrom != 0 && ep < scope.PlayedFrom {
		return false
	}
	if scope.PlayedTo != 0 && ep > scope.PlayedTo {
		return false
	}
	return true
}

func containsStrQ(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}

// Result is Evaluate()'s return shape.
type Result struct {
	Rows        []PublicRow           `json:"rows"`
	Total       int                   `json:"total"`
	Truncated   bool                  `json:"truncated"`
	Scanned     int                   `json:"scanned"`
	Aggregates  Aggregates            `json:"aggregates"`
	Facets      map[string]FacetBlock `json:"facets"`
	Breakdown   *BreakdownResult      `json:"breakdown,omitempty"`
	Points      *PointsResult         `json:"points,omitempty"`
	PointsTotal int                   `json:"points_total,omitempty"`
}

// Evaluate runs spec over indexes.
func Evaluate(spec *Spec, indexes []*moments.Index) (result *Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			if qe, ok := r.(*QueryError); ok {
				err = qe
				return
			}
			panic(r)
		}
	}()

	if spec == nil {
		spec = &Spec{}
	}
	unit := spec.Unit
	if unit == "" {
		unit = "kill"
	}
	unitKinds, ok := Units[unit]
	if !ok {
		names := make([]string, 0, len(Units))
		for k := range Units {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, queryErrorf("unknown unit %s (want one of %s)", pyval.Repr(unit), strings.Join(names, ", "))
	}
	kindSet := map[string]bool{}
	kindsToUse := spec.Kinds
	if len(kindsToUse) == 0 {
		kindsToUse = unitKinds
	}
	for _, k := range kindsToUse {
		kindSet[k] = true
	}

	limit := spec.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}

	// Multi-select facets: a field the query already filters on by value
	// keeps offering its OTHER values, counted as if its own condition were
	// not there. Otherwise picking "B Site" collapses the Zone list to that
	// one value and a second zone can never be added (see multiSelectFacets).
	ms := multiSelectFacets(spec.Where)
	msRows := make([][]*Row, len(ms))
	var top []Node
	if len(ms) > 0 {
		top = *spec.Where.All
	}
	pass := make([]bool, len(top))

	// "Duels won %" needs both sides of the duel: on a kills query the
	// deaths matching the same filter, and the reverse. Collected in the same
	// scan, over kill AND death rows, with top-level `kind` conditions
	// dropped so a Kills chip under "Both" doesn't read 100%.
	duelUnit := len(kindSet) > 0
	for k := range kindSet {
		if k != "kill" && k != "death" {
			duelUnit = false
		}
	}
	duelWhere := spec.Where
	if duelUnit {
		duelWhere = withoutKindLeaves(spec.Where)
	}
	var duelRows []*Row

	var hits []*Row
	scanned := 0
	for _, index := range indexes {
		if !scopeOk(index, spec.Scope) {
			continue
		}
		rows := flatten(index)
		for i := range rows {
			scanned++
			r := &rows[i]
			if duelUnit && (r.Kind == "kill" || r.Kind == "death") && matches(r, duelWhere) {
				duelRows = append(duelRows, r)
			}
			if !kindSet[r.Kind] {
				continue
			}
			if len(ms) == 0 {
				if matches(r, spec.Where) {
					hits = append(hits, r)
				}
				continue
			}
			failed := 0
			for j := range top {
				pass[j] = matches(r, &top[j])
				if !pass[j] {
					failed++
				}
			}
			if failed == 0 {
				hits = append(hits, r)
			}
			// A row counts toward facet k when the only conditions it fails
			// are k's own (failed <= len(own) is a cheap pre-check).
			for k, f := range ms {
				if failed > len(f.own) {
					continue
				}
				ok := true
				for j := range top {
					if !pass[j] && !f.own[j] {
						ok = false
						break
					}
				}
				if ok {
					msRows[k] = append(msRows[k], r)
				}
			}
		}
	}

	sortRows(hits, spec.Sort)
	aggregates := aggregate(hits)
	if duelUnit && len(hits) > 0 {
		if rs := duelRate(duelRows); rs != nil {
			aggregates.Rates = append(aggregates.Rates, *rs)
		}
	}
	facetTop := FacetTop
	if spec.FacetsAll {
		facetTop = FacetAllCap
	}
	facets := facet(hits, facetTop)
	for k, f := range ms {
		if b, ok := facet(msRows[k], facetTop)[f.dist]; ok {
			facets[f.dist] = b
		} else {
			delete(facets, f.dist)
		}
	}

	page := hits
	if len(page) > limit {
		page = page[:limit]
	}
	publicRows := make([]PublicRow, len(page))
	for i, r := range page {
		publicRows[i] = publicRow(r)
	}

	out := &Result{
		Rows: publicRows, Total: len(hits), Truncated: len(hits) > limit,
		Scanned: scanned, Aggregates: aggregates, Facets: facets,
	}
	if spec.GroupBy != "" {
		b, err := breakdown(hits, spec.GroupBy, BreakdownTop)
		if err != nil {
			return nil, err
		}
		if duelUnit {
			attachDuelRates(b, duelRows)
		}
		out.Breakdown = b
	}
	if spec.Points {
		p := points(hits, PointsCap)
		out.Points = &p
		out.PointsTotal = len(hits)
	}
	return out, nil
}

// withoutKindLeaves is where minus its top-level `kind` conditions (the
// editable `all` form only; anything else is returned as is).
func withoutKindLeaves(where *Node) *Node {
	if where == nil || where.All == nil {
		return where
	}
	kept := make([]Node, 0, len(*where.All))
	for _, n := range *where.All {
		if n.F == "kind" {
			continue
		}
		kept = append(kept, n)
	}
	return &Node{All: &kept}
}

// facetFields maps a facet dimension to the field its chips filter on - the
// server side of static/analyser.js's FACET_FIELD, for the single-valued
// dimensions only. The teamplay pair lists (by_mate, by_opp) append `has`
// conditions rather than widening one, and by_map / by_match are scope.
var facetFields = map[string]string{
	"by_player": "player", "by_weapon": "weapon", "by_weapon_class": "weapon_class",
	"by_side": "side", "by_situation": "situation", "by_phase": "round_phase",
	"by_site": "bomb_site", "by_zone": "zone", "by_buy": "buy_self",
	"by_kind": "kind", "by_team": "team",
}

// multiSelect is one facet dimension whose field the query filters on:
// own[j] marks the top-level conditions that belong to that field.
type multiSelect struct {
	dist string
	own  []bool
}

// multiSelectFacets finds the facet dimensions to count "as if unfiltered on
// themselves" (disjunctive faceting): fields with a top-level value condition
// - eq / in / ne / nin, the operators a facet click writes. Only the editable
// `all` form is considered; anything nested (an OR group, a negation) is a
// hand-built query and keeps the plain faceting.
func multiSelectFacets(where *Node) []multiSelect {
	if where == nil || where.All == nil {
		return nil
	}
	top := *where.All
	var out []multiSelect
	for _, dist := range sortedKeys(facetFields) {
		field := facetFields[dist]
		own := make([]bool, len(top))
		found := false
		for j, n := range top {
			if n.F == field && (n.Op == "eq" || n.Op == "in" || n.Op == "ne" || n.Op == "nin") {
				own[j], found = true, true
			}
		}
		if found {
			out = append(out, multiSelect{dist: dist, own: own})
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
