package overwatch

// Go-native tests for the occluded-tracking moments, which deliberately no
// longer match analysis/overwatch.py (see the divergence note in
// overwatch_fixture_test.go). Each expected value is argued for here rather
// than captured from the retired Python, because Python's answer is the one
// being corrected.

import (
	"math"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
)

func streak(enemy string, start, end int, angle float64) features.RawOccStreak {
	return features.RawOccStreak{EnemyID: enemy, StartTick: start, EndTick: end, MeanAngle: angle}
}

// TestMergeOccStreaksUnionsOverlappingStretches uses the real shape that
// exposed this: de_mirage_20260917_2220_mm's "depre??ed melkiy" had six
// listed streaks that were four stretches of play, because a streak is kept
// per (observer, enemy) pair and two enemies stood behind the same wall.
// 84267-84491 sits wholly inside 84238-84573, and 84025-84190 overlaps
// 83907-84154 - each pair had been producing two rows and two CS2 launches
// for one piece of footage.
func TestMergeOccStreaksUnionsOverlappingStretches(t *testing.T) {
	got := mergeOccStreaks([]features.RawOccStreak{
		streak("jmc", 84238, 84573, 3.32),
		streak("vavi", 51234, 51562, 2.35),
		streak("chum", 83907, 84154, 3.12),
		streak("dois", 84267, 84491, 3.19),
		streak("jmc", 85857, 86061, 3.92),
		streak("dois", 84025, 84190, 2.89),
	})
	want := []struct {
		start, end int
		enemies    []string
	}{
		{51234, 51562, []string{"vavi"}},
		{83907, 84190, []string{"chum", "dois"}}, // 83907-84154 ∪ 84025-84190
		{84238, 84573, []string{"jmc", "dois"}},  // 84267-84491 ⊂ 84238-84573
		{85857, 86061, []string{"jmc"}},
	}
	if len(got) != len(want) {
		t.Fatalf("merged into %d spans, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].startTick != w.start || got[i].endTick != w.end {
			t.Errorf("span %d = %d..%d, want %d..%d", i, got[i].startTick, got[i].endTick, w.start, w.end)
		}
		if len(got[i].enemyIDs) != len(w.enemies) {
			t.Errorf("span %d enemies = %v, want %v", i, got[i].enemyIDs, w.enemies)
			continue
		}
		for j := range w.enemies {
			if got[i].enemyIDs[j] != w.enemies[j] {
				t.Errorf("span %d enemies = %v, want %v", i, got[i].enemyIDs, w.enemies)
				break
			}
		}
	}
}

// A gap of even one tick is two separate holds, not one - no tolerance,
// because "he was on them, looked away, came back" is a different thing to
// watch than one unbroken stretch.
func TestMergeOccStreaksKeepsSeparatedStretchesApart(t *testing.T) {
	got := mergeOccStreaks([]features.RawOccStreak{
		streak("a", 1000, 1100, 2),
		streak("b", 1101, 1200, 2),
	})
	if len(got) != 2 {
		t.Fatalf("merged %d spans, want 2: %+v", len(got), got)
	}
	// Touching exactly (next starts ON the current end) IS one stretch.
	if touching := mergeOccStreaks([]features.RawOccStreak{
		streak("a", 1000, 1100, 2),
		streak("b", 1100, 1200, 2),
	}); len(touching) != 1 || touching[0].endTick != 1200 {
		t.Errorf("touching spans = %+v, want one 1000..1200", touching)
	}
}

// The merged offset is weighted by each streak's own length: a long streak
// at 1° and a short one at 5° is not a 3° moment.
func TestMergeOccStreaksWeightsTheOffsetByLength(t *testing.T) {
	got := mergeOccStreaks([]features.RawOccStreak{
		streak("a", 0, 300, 1),  // 300 ticks
		streak("b", 10, 110, 5), // 100 ticks
	})
	if len(got) != 1 {
		t.Fatalf("want one span, got %+v", got)
	}
	want := (300*1.0 + 100*5.0) / 400 // = 2.0, not (1+5)/2
	if diff := got[0].meanAngle - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("meanAngle = %v, want %v", got[0].meanAngle, want)
	}
}

// Surprise merges the same way: length-weighted, and absent only when no
// streak in the span carried it (an older raw).
func TestMergeOccStreaksWeightsBitsByLength(t *testing.T) {
	a, b := streak("a", 0, 300, 1), streak("b", 10, 110, 5)
	a.Bits, b.Bits = fp(2), fp(10)
	got := mergeOccStreaks([]features.RawOccStreak{a, b})
	if len(got) != 1 || got[0].bits == nil {
		t.Fatalf("want one span with bits, got %+v", got)
	}
	if want := (300*2.0 + 100*10.0) / 400; math.Abs(*got[0].bits-want) > 1e-9 {
		t.Errorf("bits = %v, want %v", *got[0].bits, want)
	}
	if old := mergeOccStreaks([]features.RawOccStreak{streak("c", 0, 100, 1)}); old[0].bits != nil {
		t.Errorf("a raw without bits must merge to none, got %v", *old[0].bits)
	}
	if p := bitsPhrase(7.6); p != "7.6 bits, ~1 in 194 from map knowledge" {
		t.Errorf("bitsPhrase(7.6) = %q", p)
	}
}

func TestRoundIndexPlacesATick(t *testing.T) {
	ri := newRoundIndex([]ProcRound{
		{RoundNum: ip(1), Start: ip(1000), End: ip(1999)},
		{RoundNum: ip(2), Start: ip(2000), End: ip(2999)},
		{RoundNum: ip(3), Start: ip(3000)}, // no end - an old parse, or the last round
	})
	cases := []struct {
		tick      int
		wantRound int // -1 = no round
		wantEnd   int // -1 = no clamp available
	}{
		{999, -1, -1}, // before the first round: absent stays absent
		{1000, 1, 1999},
		{1999, 1, 1999},
		{2500, 2, 2999},
		{3500, 3, -1}, // in round 3, but with no end to clamp a clip to
	}
	for _, c := range cases {
		num, start, end := ri.at(c.tick)
		if c.wantRound < 0 {
			if num != nil || start != nil || end != nil {
				t.Errorf("tick %d: got round %v, want none", c.tick, num)
			}
			continue
		}
		if num == nil || *num != c.wantRound {
			t.Errorf("tick %d: round = %v, want %d", c.tick, num, c.wantRound)
			continue
		}
		if c.wantEnd < 0 {
			if end != nil {
				t.Errorf("tick %d: end = %d, want none (round end unknown)", c.tick, *end)
			}
		} else if end == nil || *end != c.wantEnd {
			t.Errorf("tick %d: end = %v, want %d", c.tick, end, c.wantEnd)
		}
	}
}

// TestOccStreakMomentWindow is the replacement for what the Python fixture
// used to assert: a tracking moment now names its round and its clip carries
// the same lead-in a kill clip does, instead of opening on the first tracked
// frame - which is 8 ticks before the POV re-assert even lands.
func TestOccStreakMomentWindow(t *testing.T) {
	rounds := newRoundIndex([]ProcRound{{RoundNum: ip(13), Start: ip(81525), End: ip(86500)}})
	names := map[string]string{"jmc": "JMC1805", "dois": "dois"}
	occ := map[string]features.RawOcclusion{"p": {Streaks: []features.RawOccStreak{
		streak("jmc", 84238, 84573, 3.32),
		streak("dois", 84267, 84491, 3.19),
	}}}

	got := buildMoments("p", nil, nil, nil, map[int]int{}, rounds, occ, names)
	if len(got) != 1 {
		t.Fatalf("want one merged moment, got %d: %+v", len(got), got)
	}
	m := got[0]
	if m.Round == nil || *m.Round != 13 {
		t.Errorf("round = %v, want 13 - a tracking moment must name its round", m.Round)
	}
	if m.Tick != 84238 {
		t.Errorf("tick = %d, want the stretch's start 84238", m.Tick)
	}
	wantStart, wantEnd := clipwindow.ForKillSpan(84238, 84573, ip(81525), ip(86500))
	if m.StartTick != wantStart || m.EndTick != wantEnd {
		t.Errorf("window = %d..%d, want %d..%d", m.StartTick, m.EndTick, wantStart, wantEnd)
	}
	if m.StartTick != 84238-clipwindow.BeforeTicks {
		t.Errorf("start = %d, want %d ticks of lead-in", m.StartTick, clipwindow.BeforeTicks)
	}
	if m.Detail != "JMC1805, dois · 335 ticks at 3.3° mean offset" {
		t.Errorf("detail = %q - a merged moment names every enemy in it", m.Detail)
	}
}

// A streak outside every known round keeps the old behaviour rather than
// being clamped to a round it is not in.
func TestOccStreakMomentWithNoRound(t *testing.T) {
	occ := map[string]features.RawOcclusion{"p": {Streaks: []features.RawOccStreak{
		streak("jmc", 500, 600, 2),
	}}}
	got := buildMoments("p", nil, nil, nil, map[int]int{}, nil, occ, map[string]string{"jmc": "JMC1805"})
	if len(got) != 1 {
		t.Fatalf("want one moment, got %+v", got)
	}
	if got[0].Round != nil {
		t.Errorf("round = %v, want nil when the tick is in no known round", got[0].Round)
	}
	if got[0].StartTick != 500-clipwindow.BeforeTicks || got[0].EndTick != 600+clipwindow.AfterTicks {
		t.Errorf("window = %d..%d, want an unclamped buffer", got[0].StartTick, got[0].EndTick)
	}
}

func ip(v int) *int { return &v }

func fp(v float64) *float64 { return &v }
