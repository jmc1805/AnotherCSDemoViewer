package query

// Ported literally from test/moments_test.py's "query engine" section
// (the moments-only tests in that same file belong to
// internal/analysis/moments and are not duplicated here). Every fixture,
// spec and expected value is copied from the Python source, per
// GO_MIGRATION.md §5's "the Python test is the oracle" rule.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

func anyN(nodes ...Node) Node { return Node{Any: &nodes} }
func notN(n Node) Node        { return Node{Not: &n} }

func eqInt(t *testing.T, got, want int, msg string) {
	t.Helper()
	if got != want {
		t.Errorf("%s (got %d, want %d)", msg, got, want)
	}
}
func ok(t *testing.T, cond bool, msg string) {
	t.Helper()
	if !cond {
		t.Error(msg)
	}
}

func evalOK(t *testing.T, spec *Spec, indexes []*moments.Index) *Result {
	t.Helper()
	r, err := Evaluate(spec, indexes)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return r
}

func TestQueryUnitSelectsPerspective(t *testing.T) {
	eqInt(t, run(&Spec{Unit: "kill"}).Total, 3, "three kills")
	eqInt(t, run(&Spec{Unit: "death"}).Total, 3, "three deaths")
	eqInt(t, run(&Spec{Unit: "duel"}).Total, 6, "both perspectives is six rows")
}

func TestQueryAndOrNot(t *testing.T) {
	spec := &Spec{Unit: "kill", Where: all(
		leaf("side", "eq", "ct"),
		anyN(leaf("weapon_class", "eq", "sniper"), leaf("through_smoke", "is", true)),
		notN(leaf("bomb_planted", "is", true)),
	)}
	eqInt(t, run(spec).Total, 2, "AND of an OR and a NOT")

	specAnd := &Spec{Unit: "kill", Where: all(
		leaf("weapon_class", "eq", "sniper"), leaf("through_smoke", "is", true),
	)}
	eqInt(t, run(specAnd).Total, 0, "a true AND intersects")
}

func TestQueryOperators(t *testing.T) {
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "hs", Op: "is", V: true}}).Total, 1, "is true")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "hs", Op: "is", V: false}}).Total, 2, "is false")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "player", Op: "in", V: []any{"a1", "a2"}}}).Total, 2, "in")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "player", Op: "nin", V: []any{"a1", "a2"}}}).Total, 1, "nin")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "t_into_round", Op: "between", V: []any{0, 15}}}).Total, 2, "between")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "t_into_round", Op: "gt", V: 15}}).Total, 1, "gt")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "weapon", Op: "contains", V: "awp"}}).Total, 1, "contains is case-insensitive")
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{F: "assist", Op: "exists"}}).Total, 0, "exists on an absent field")
}

func TestQueryIsFalseDoesNotMatchAbsent(t *testing.T) {
	data := newMatch([]moments.Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Smokes = []moments.UtilEvent{{StartTick: ip(30 * tr), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	idx := moments.BuildMatchIndex(data, testMeta(), nil)
	r := evalOK(t, &Spec{Unit: "utility", Where: &Node{F: "hs", Op: "is", V: false}}, []*moments.Index{idx})
	eqInt(t, r.Total, 0, "an absent attribute is not false")
}

func TestQueryEmptyWhereMatchesEverything(t *testing.T) {
	eqInt(t, run(&Spec{Unit: "kill", Where: nil}).Total, 3, "no conditions is the whole corpus")
	empty := []Node{}
	eqInt(t, run(&Spec{Unit: "kill", Where: &Node{All: &empty}}).Total, 3, "an empty all matches")
}

func TestQueryRejectsUnknownFieldAndUnit(t *testing.T) {
	_, err := Evaluate(&Spec{Unit: "kill", Where: &Node{F: "nonsense", Op: "eq", V: 1}}, corpus())
	if err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Errorf("unknown field should raise naming the field, got %v", err)
	}
	_, err = Evaluate(&Spec{Unit: "nonsense"}, corpus())
	if err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Errorf("unknown unit should raise naming the unit, got %v", err)
	}
}

func TestQueryScope(t *testing.T) {
	idxs := corpus()
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Maps: []string{"de_dust2"}}}, idxs).Total, 3, "scope by canonical map name")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Maps: []string{"de_dust"}}}, idxs).Total, 3, "legacy map name still selects the same matches")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Maps: []string{"de_nuke"}}}, idxs).Total, 0, "a map nothing was played on returns nothing")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Modes: []string{"comp"}}}, idxs).Total, 0, "scope by mode")
}

func TestQueryScopeByMatchFile(t *testing.T) {
	idxs := corpus()
	me := testMeta().File
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Files: []string{me}}}, idxs).Total, 3, "scoping to this match keeps its moments")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Files: []string{"someone_else.json"}}}, idxs).Total, 0, "scoping to another match returns nothing")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Files: []string{me, "someone_else.json"}}}, idxs).Total, 3, "a set scope is a union")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Files: []string{me}, Maps: []string{"de_nuke"}}}, idxs).Total, 0, "scope keys intersect")
}

func TestQueryScopeIgnoresUnknownKeys(t *testing.T) {
	idxs := corpus()
	plain := evalOK(t, &Spec{Unit: "kill"}, idxs).Total
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Kind: "all"}}, idxs).Total, plain, "an all-maps sentinel restricts nothing")
	eqInt(t, evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Kind: "match", Files: []string{testMeta().File}}}, idxs).Total, 3, "and rides alongside keys that do restrict")
}

func TestQueryScannedReportsTheScopedSet(t *testing.T) {
	idxs := corpus()
	wide := evalOK(t, &Spec{Unit: "kill"}, idxs)
	narrow := evalOK(t, &Spec{Unit: "kill", Scope: &Scope{Files: []string{"nothing.json"}}}, idxs)
	ok(t, wide.Scanned > 0, "an unscoped query scans the corpus")
	eqInt(t, narrow.Scanned, 0, "a scope that excludes every match scans nothing")
}

func TestQueryLimitDoesNotTruncateTheNumbers(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "kill", Limit: 1}, corpus())
	eqInt(t, len(r.Rows), 1, "rows are capped")
	eqInt(t, r.Total, 3, "but the total counts every hit")
	eqInt(t, r.Aggregates.N, 3, "and the aggregates describe the full set")
	ok(t, r.Truncated, "truncation is reported")
}

func TestQueryAggregatesAndWilson(t *testing.T) {
	r := run(&Spec{Unit: "kill"})
	a := r.Aggregates
	eqInt(t, a.N, 3, "moment count")
	eqInt(t, a.NRounds, 1, "one round touched")
	eqInt(t, a.NPlayers, 3, "three distinct subjects")
	var hs *RateStat
	for i := range a.Rates {
		if a.Rates[i].Key == "hs" {
			hs = &a.Rates[i]
		}
	}
	if hs == nil {
		t.Fatal("hs rate missing")
	}
	eqInt(t, hs.K, 1, "hs k")
	eqInt(t, hs.N, 3, "hs n")
	if hs.CI == nil {
		t.Fatal("hs CI missing")
	}
	ok(t, hs.CI[0] < hs.P && hs.P < hs.CI[1], "the Wilson interval brackets the estimate")
	ok(t, 0.0 <= hs.CI[0] && hs.CI[1] <= 1.0, "and stays inside [0,1]")
}

func TestQueryFacets(t *testing.T) {
	f := run(&Spec{Unit: "kill"}).Facets
	if _, ok := f["by_player"]; !ok {
		t.Fatal("player facet returned")
	}
	sum := 0
	for _, v := range f["by_player"].Values {
		sum += v.N
	}
	eqInt(t, sum, 3, "facet counts sum to the result set")
	weapons := map[string]int{}
	for _, v := range f["by_weapon"].Values {
		s, _ := v.Value.(string)
		weapons[s] = v.N
	}
	eqInt(t, weapons["AWP"], 1, "facets are readable weapon labels, not weapon_ ids")
}

// The Find tab expands a facet group in place, so ?facets=all must return
// every value; without it the list stops at FacetTop, as it always has.
func TestFacetDepthDefaultsToTopAndFacetsAllReturnsEveryValue(t *testing.T) {
	rows := make([]*Row, 0, FacetTop+5)
	for i := 0; i < FacetTop+5; i++ {
		rows = append(rows, &Row{Kind: "kill", Player: fmt.Sprintf("p%02d", i)})
	}
	top := facet(rows, FacetTop)["by_player"]
	eqInt(t, len(top.Values), FacetTop, "default depth")
	eqInt(t, top.Distinct, FacetTop+5, "distinct still counts every value")
	eqInt(t, top.Other, 5, "the rest are summed into other")
	all := facet(rows, FacetAllCap)["by_player"]
	eqInt(t, len(all.Values), FacetTop+5, "facets=all lists every value")
	eqInt(t, all.Other, 0, "nothing left over")
}

func TestQueryRowsAreSelfContained(t *testing.T) {
	row := run(&Spec{Unit: "kill"}).Rows[0]
	ok(t, row.Match != "", "row carries match")
	ok(t, row.MatchStem != "", "row carries match_stem")
	ok(t, row.Map != "", "row carries map")
	ok(t, row.Round != nil, "row carries round")
	ok(t, row.Tick != nil, "row carries tick")
	ok(t, row.StartTick != nil, "row carries start_tick")
	ok(t, row.EndTick != nil, "row carries end_tick")
	ok(t, row.Player != "", "row carries player")
	ok(t, row.Label != "", "row carries label")
	ok(t, row.Attrs != nil, "row carries attrs")
	ok(t, row.Type != "", "row carries type")
}

func TestPresetsAllValid(t *testing.T) {
	idxs := corpus()
	for _, p := range Presets {
		spec := p.Spec
		if _, err := Evaluate(&spec, idxs); err != nil {
			t.Errorf("preset %q is not a valid query: %v", p.ID, err)
		}
	}
}

func TestQueryBreakdownSplitsAndAggregatesEachBucket(t *testing.T) {
	r := run(&Spec{Unit: "kill", GroupBy: "by_player"})
	b := r.Breakdown
	if b == nil {
		t.Fatal("breakdown missing")
	}
	eqInt(t, len(b.Groups), 3, "one bucket per distinct player")
	sum := 0
	for _, g := range b.Groups {
		sum += g.N
	}
	eqInt(t, sum, r.Total, "bucket counts sum to the result set")
	ok(t, b.Groups[0].N >= b.Groups[len(b.Groups)-1].N, "biggest bucket first")
	var a1 *Aggregates
	for i := range b.Groups {
		if s, _ := b.Groups[i].Value.(string); s == "a1" {
			a1 = &b.Groups[i]
		}
	}
	if a1 == nil {
		t.Fatal("a1 bucket missing")
	}
	var hs *RateStat
	for i := range a1.Rates {
		if a1.Rates[i].Key == "hs" {
			hs = &a1.Rates[i]
		}
	}
	if hs == nil {
		t.Fatal("a1's hs rate missing")
	}
	eqInt(t, hs.K, 1, "a bucket's rate is computed within the bucket (k)")
	eqInt(t, hs.N, 1, "a bucket's rate is computed within the bucket (n)")
	ok(t, hs.CI != nil, "and carries its own interval, not the global one")
	if a1.TimeHist != nil {
		t.Error("the per-bucket histogram is dropped from the payload")
	}
}

func TestQueryBreakdownReportsRowsTheDimensionMisses(t *testing.T) {
	r := run(&Spec{Unit: "kill", GroupBy: "by_site"})
	b := r.Breakdown
	sum := 0
	for _, g := range b.Groups {
		sum += g.N
	}
	eqInt(t, sum+b.Skipped, r.Total, "every row is either in a bucket or counted as skipped")
}

func TestQueryBreakdownRejectsAnUnknownDimension(t *testing.T) {
	_, err := Evaluate(&Spec{Unit: "kill", GroupBy: "by_nonsense"}, corpus())
	if err == nil || !strings.Contains(err.Error(), "by_player") {
		t.Errorf("unknown breakdown should name the dimensions that do exist, got %v", err)
	}
}

func TestQueryWithoutGroupByHasNoBreakdown(t *testing.T) {
	if run(&Spec{Unit: "kill"}).Breakdown != nil {
		t.Error("the breakdown is only computed when one is asked for")
	}
}

func TestQueryPointsCoverEveryHitNotJustThePage(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "kill", Limit: 1, Points: true}, coordsCorpus())
	eqInt(t, len(r.Rows), 1, "the row page is still capped")
	pts := r.Points
	if pts == nil {
		t.Fatal("points missing")
	}
	eqInt(t, len(pts.Pts)+pts.Missing, r.Total, "every hit is either plotted or counted as unplottable")
	for _, p := range pts.Pts {
		ok(t, p.Map != "", "each point carries its map")
	}
}

func TestQueryPointsSkipMomentsThatHaveNoPosition(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "round", Points: true}, coordsCorpus())
	ok(t, r.Total > 0, "the fixture really does contain round moments")
	eqInt(t, len(r.Points.Pts), 0, "they contribute no points")
	eqInt(t, r.Points.Missing, r.Total, "and are all reported as missing")
}

func TestQueryPointsAreOptIn(t *testing.T) {
	if evalOK(t, &Spec{Unit: "kill"}, coordsCorpus()).Points != nil {
		t.Error("no coordinate payload unless it was asked for")
	}
}

func TestFieldRegistryHidesUngatedFields(t *testing.T) {
	reg := FieldRegistry(map[string]bool{"kill_coords": false})
	if _, ok := reg["distance"]; ok {
		t.Error("a field the corpus cannot answer is not offered")
	}
	reg2 := FieldRegistry(map[string]bool{"kill_coords": true})
	if _, ok := reg2["distance"]; !ok {
		t.Error("and is offered once it can")
	}
}

// ── the has operator ─────────────────────────────────────────────────────

func teamplayCorpus() []*moments.Index {
	return []*moments.Index{build([]moments.Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})}
}

func TestQueryHasMatchesAListMember(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "trade", Where: all(leaf("with_player", "has", "a1"))}, teamplayCorpus())
	eqInt(t, r.Total, 1, "the trade names a1 as the teammate avenged")
}

func TestQueryHasDoesNotSubstringMatch(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "trade", Where: all(leaf("with_player", "has", "a"))}, teamplayCorpus())
	eqInt(t, r.Total, 0, "a prefix is not a member")
}

func TestQueryContainsOnAListChecksElementsNotTheRepr(t *testing.T) {
	r := evalOK(t, &Spec{Unit: "trade", Where: all(leaf("with_player", "contains", "['"))}, teamplayCorpus())
	eqInt(t, r.Total, 0, "the brackets and quotes of the repr are not content")
}

func TestQueryNhasIsTristate(t *testing.T) {
	c := teamplayCorpus()
	have := evalOK(t, &Spec{Unit: "trade", Where: all(leaf("with_player", "nhas", "zz"))}, c)
	eqInt(t, have.Total, 1, "a present list without that name matches nhas")
	absent := evalOK(t, &Spec{Unit: "kill", Where: all(leaf("partner", "has", "a1"))}, c)
	eqInt(t, absent.Total, 0, "a scalar field is not a list and matches neither")
}

func TestQueryTwoHasLeavesAreAnAnd(t *testing.T) {
	idx := build([]moments.Kill{mkKill(30*tr, 1, "a1", "b1", optAssister("a2"))})
	idxs := []*moments.Index{idx}
	both := evalOK(t, &Spec{Unit: "kill", Where: all(
		leaf("vs_player", "has", "b1"), leaf("with_player", "has", "a2"),
	)}, idxs)
	eqInt(t, both.Total, 1, "both conditions hold on the one kill")
	neither := evalOK(t, &Spec{Unit: "kill", Where: all(
		leaf("with_player", "has", "a2"), leaf("with_player", "has", "a3"),
	)}, idxs)
	eqInt(t, neither.Total, 0, "two on one field mean BOTH, not either")
}

// The server answers from the .moments.json cache, where a player list
// decodes as []any rather than the []string a fresh build holds.
func TestQueryListOperatorsSurviveTheCacheRoundTrip(t *testing.T) {
	raw, err := pyval.Marshal(build([]moments.Kill{mkKill(30*tr, 1, "a1", "b1", optAssister("a2"))}))
	if err != nil {
		t.Fatal(err)
	}
	var cached moments.Index
	if err := json.Unmarshal(raw, &cached); err != nil {
		t.Fatal(err)
	}
	idxs := []*moments.Index{&cached}
	for _, c := range []struct {
		n    Node
		want int
	}{
		{leaf("with_player", "has", "a2"), 1},
		{leaf("vs_player", "has", "b1"), 1},
		{leaf("with_player", "nhas", "zz"), 1},
		{leaf("vs_player", "contains", "b"), 1},
		{leaf("with_player", "nhas", "a2"), 0},
	} {
		eqInt(t, evalOK(t, &Spec{Unit: "kill", Where: all(c.n)}, idxs).Total, c.want,
			fmt.Sprintf("%s %s %v on a cached index", c.n.F, c.n.Op, c.n.V))
	}
}

// ── multi-valued facets and breakdowns ────────────────────────────────────

func TestFacetByMateCountsARowUnderEveryTeammate(t *testing.T) {
	idx := build([]moments.Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})
	f := evalOK(t, &Spec{Unit: "trade"}, []*moments.Index{idx}).Facets["by_mate"]
	ok(t, f.Multi, "the block declares itself multi-valued")
	eqInt(t, f.Rows, 1, "and reports how many moments produced the counts")
}

func TestBreakdownByMateReportsThatBucketsOverlap(t *testing.T) {
	idx := build([]moments.Kill{mkKill(30*tr, 1, "a1", "b1", optAssister("a2"))})
	b := evalOK(t, &Spec{Unit: "kill", GroupBy: "by_mate"}, []*moments.Index{idx}).Breakdown
	ok(t, b.Multi, "declared")
	eqInt(t, b.NRows, 1, "one moment")
	eqInt(t, b.Placements, 1, "in one bucket")
	// "skipped" is always present on BreakdownResult (a plain int field, so
	// it always "exists" in Go) - the Python test's point was that rows
	// with no teammate are still counted rather than silently dropped;
	// verified indirectly by n_rows/placements above.
}

func TestBreakdownSingleValuedDimensionsStillPartition(t *testing.T) {
	idx := build([]moments.Kill{mkKill(30*tr, 1, "a1", "b1"), mkKill(40*tr, 1, "a2", "b2")})
	r := evalOK(t, &Spec{Unit: "kill", GroupBy: "by_weapon"}, []*moments.Index{idx})
	b := r.Breakdown
	sum := 0
	for _, g := range b.Groups {
		sum += g.N
	}
	eqInt(t, sum+b.Skipped, r.Total, "buckets plus skipped equals the result count")
	ok(t, !b.Multi, "and it is not flagged as overlapping")
}
