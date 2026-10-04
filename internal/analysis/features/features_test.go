package features

// Ported from test/overwatch_stats_test.py's feature-related sections
// (test_feat_meta_proportion_matches_point_estimate,
// test_feat_meta_continuous_matches_stat_fn) - the fixture and expected
// values are copied verbatim from the Python oracle, per GO_MIGRATION.md
// §5's "the Python test is the oracle" rule. The math-helper unit tests
// below (pctile/corr/cv/wrapDeg/streakBlockCounts) have no direct Python
// test-file counterpart (they're module-private in features.py, not
// exercised in isolation by overwatch_stats_test.py either) - written
// directly against the algorithm, flagged per the same convention Phase 1
// used for mapzones.go.

import (
	"math"
	"testing"
)

const rowLen = 13

func row(rel, yaw, ang float64) []float64 {
	r := make([]float64, rowLen)
	r[ColRel] = rel
	r[ColYaw] = yaw
	r[ColAng] = ang
	return r
}

func makeWindow(killIdx int, flickDeg float64) RawWindow {
	var rows [][]float64
	for rel := -9; rel < 0; rel++ {
		rows = append(rows, row(float64(rel), 0.0, 10.0))
	}
	rows = append(rows, row(0, flickDeg, 10.0))
	return RawWindow{Kill: killIdx, Rows: rows}
}

func makeFixture() (*RawExtract, string, []float64) {
	p1, p2 := "P1", "P2"
	var kills []RawKill
	for i := 0; i < 5; i++ {
		kills = append(kills, RawKill{
			Tick: 100 + i*100, Round: i + 1, AttackerID: p1, VictimID: p2,
			Headshot: i < 3, Weapon: "Glock",
		})
	}
	flicks := []float64{10.0, 15.0, 20.0, 25.0, 30.0}
	var windows []RawWindow
	for i, f := range flicks {
		windows = append(windows, makeWindow(i, f))
	}
	raw := &RawExtract{
		Players:     []RawPlayer{{SteamID: p1, Name: "Player One"}, {SteamID: p2, Name: "Player Two"}},
		Kills:       kills,
		Windows:     windows,
		TotEpisodes: map[string][]int{},
		Occlusion:   map[string]RawOcclusion{},
		Tickrate:    64.0,
	}
	return raw, p1, flicks
}

func TestFeatMetaProportionMatchesPointEstimate(t *testing.T) {
	raw, p1, _ := makeFixture()
	feats, _, featMeta := ComputeFeatures(raw)
	if len(featMeta) != 2 {
		t.Fatalf("featMeta has %d entries, want one per player (2)", len(featMeta))
	}

	meta := featMeta[p1]["hs_rate"]
	if meta.Kind != KindProp {
		t.Fatalf("hs_rate kind = %q, want %q", meta.Kind, KindProp)
	}
	if meta.PropSucc != 3 || meta.PropTrials != 5 {
		t.Fatalf("hs_rate raw = (%d,%d), want (3,5)", meta.PropSucc, meta.PropTrials)
	}
	want := 100.0 * 3 / 5
	if got := feats[p1]["hs_rate"]; math.Abs(got-want) > 1e-9 {
		t.Errorf("hs_rate point estimate = %v, want %v", got, want)
	}
}

func TestFeatMetaContinuousMatchesStatFn(t *testing.T) {
	raw, p1, flicks := makeFixture()
	feats, _, featMeta := ComputeFeatures(raw)

	meta := featMeta[p1]["flick_speed"]
	if meta.Kind != KindCont {
		t.Fatalf("flick_speed kind = %q, want %q", meta.Kind, KindCont)
	}
	gotRaw := append([]float64(nil), meta.ContRaw...)
	sortedCopy := append([]float64(nil), gotRaw...)
	sortFloats(sortedCopy)
	wantSorted := append([]float64(nil), flicks...)
	sortFloats(wantSorted)
	for i := range wantSorted {
		if sortedCopy[i] != wantSorted[i] {
			t.Fatalf("flick_speed raw sorted = %v, want %v", sortedCopy, wantSorted)
		}
	}

	replicated, ok := ContStatFns["flick_speed"](meta.ContRaw)
	if !ok {
		t.Fatal("ContStatFns[flick_speed] returned ok=false")
	}
	if math.Abs(replicated-feats[p1]["flick_speed"]) > 1e-9 {
		t.Errorf("ContStatFns reproduces stored point estimate: got %v, want %v", replicated, feats[p1]["flick_speed"])
	}
	if math.Abs(feats[p1]["flick_speed"]-28.0) > 1e-9 {
		t.Errorf("flick_speed p90 of [10,15,20,25,30] = %v, want 28.0", feats[p1]["flick_speed"])
	}
}

func sortFloats(vs []float64) {
	for i := 1; i < len(vs); i++ {
		for j := i; j > 0 && vs[j-1] > vs[j]; j-- {
			vs[j-1], vs[j] = vs[j], vs[j-1]
		}
	}
}

// ── math helpers, tested directly against the algorithm (no Python
// oracle isolates these) ──

func TestPctile(t *testing.T) {
	vals := []float64{10, 15, 20, 25, 30}
	if v, ok := pctile(vals, 0.9); !ok || math.Abs(v-28.0) > 1e-9 {
		t.Errorf("pctile(.9) = %v, want 28.0", v)
	}
	if v, ok := pctile(vals, 0.5); !ok || v != 20 {
		t.Errorf("pctile(.5) = %v, want 20", v)
	}
	if v, ok := pctile([]float64{7}, 0.5); !ok || v != 7 {
		t.Errorf("single-value pctile = %v, want 7", v)
	}
	if _, ok := pctile(nil, 0.5); ok {
		t.Errorf("empty pctile should be ok=false")
	}
}

func TestCorr(t *testing.T) {
	xs := []float64{1, 2, 3, 4, 5, 6, 7, 8}
	ys := []float64{2, 4, 6, 8, 10, 12, 14, 16}
	c, ok := corr(xs, ys)
	if !ok || math.Abs(c-1.0) > 1e-9 {
		t.Errorf("perfectly correlated corr = %v, want 1.0", c)
	}
	if _, ok := corr(xs[:7], ys[:7]); ok {
		t.Errorf("n<8 should be ok=false")
	}
	zero := make([]float64, 8)
	if _, ok := corr(zero, ys); ok {
		t.Errorf("zero-variance x should be ok=false")
	}
}

func TestCV(t *testing.T) {
	if _, ok := cv([]float64{1, 2, 3}); ok {
		t.Errorf("n<4 should be ok=false")
	}
	if _, ok := cv([]float64{0, 0, 0, 0}); ok {
		t.Errorf("near-zero mean should be ok=false")
	}
	v, ok := cv([]float64{10, 10, 10, 10})
	if !ok || v != 0 {
		t.Errorf("constant values -> cv 0, got %v", v)
	}
}

func TestWrapDeg(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{0, 0}, {350, -10}, {-350, 10}, {180, -180}, {-180, -180}, {370, 10},
	}
	for _, c := range cases {
		if got := wrapDeg(c.in); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("wrapDeg(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestStreakBlockCounts(t *testing.T) {
	streaks := []RawOccStreak{
		{StartTick: 0, EndTick: 10},
		{StartTick: 500, EndTick: 600},
		{StartTick: 1100, EndTick: 1200},
	}
	counts := streakBlockCounts(streaks, 1024)
	want := []int{2, 1}
	if len(counts) != len(want) {
		t.Fatalf("streakBlockCounts = %v, want %v", counts, want)
	}
	for i := range want {
		if counts[i] != want[i] {
			t.Errorf("streakBlockCounts[%d] = %d, want %d", i, counts[i], want[i])
		}
	}
	if got := streakBlockCounts(nil, 1024); got != nil {
		t.Errorf("empty streaks -> nil, got %v", got)
	}
}

func TestComputeTimingFeaturesGating(t *testing.T) {
	raw, p1, _ := makeFixture()
	// Only 5 windows/kills exist in the fixture, none carrying a spotted
	// flag (COL_SPOTTED left at zero-value), so first_spot_idx is always
	// -1 (nobody ever spotted) - time_to_* must all stay nil, not zero.
	out := ComputeTimingFeatures(raw, nil)
	if r, ok := out[p1]; ok {
		if r.TimeToKill != nil {
			t.Errorf("TimeToKill should be nil with no spotted rows, got %v", r.TimeToKill)
		}
	}
}
