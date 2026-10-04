package clipwindow

// Ported literally from test/highlights_test.py's clipwindow section.

import "testing"

func ip(n int) *int { return &n }

func TestForKillUnclamped(t *testing.T) {
	start, end := ForKill(1000, nil)
	if start != 1000-BeforeTicks {
		t.Errorf("start = tick - before: got %d want %d", start, 1000-BeforeTicks)
	}
	if end != 1000+AfterTicks {
		t.Errorf("end = tick + after: got %d want %d", end, 1000+AfterTicks)
	}
}

func TestForKillClampsToRoundStart(t *testing.T) {
	start, end := ForKill(1000, ip(900))
	if start != 900 {
		t.Errorf("start clamped up to round_start when window would predate it: got %d want 900", start)
	}
	if end != 1032 {
		t.Errorf("end unaffected by round_start clamp: got %d want 1032", end)
	}
}

func TestForKillSpan(t *testing.T) {
	start, end := ForKillSpan(1000, 1500, ip(200), ip(2000))
	if start != 1000-BeforeTicks {
		t.Errorf("span start anchored to first kill: got %d want %d", start, 1000-BeforeTicks)
	}
	if end != 1500+AfterTicks {
		t.Errorf("span end anchored to last kill: got %d want %d", end, 1500+AfterTicks)
	}
}

func TestForKillSpanClampsRoundEnd(t *testing.T) {
	_, end := ForKillSpan(1000, 1500, nil, ip(2000))
	if end != 1500+AfterTicks {
		t.Errorf("a span ending well inside the round keeps its own after-buffer: got %d want %d", end, 1500+AfterTicks)
	}
	_, end = ForKillSpan(1000, 5000, nil, ip(2000))
	if end != 2000+AfterTicks {
		t.Errorf("a span running past the round is clamped to round_end plus the tail: got %d want %d", end, 2000+AfterTicks)
	}
}

func TestForKillSpanKeepsTailWhenRoundEndsOnTheKill(t *testing.T) {
	// A round very often ends ON its last kill. Clamping to round_end then
	// cuts the clip at the exact tick of the final frag - the one moment
	// it exists to show. Real case: de_inferno round 15, last kill and
	// round end both at tick 86506.
	_, end := ForKillSpan(85833, 86506, ip(82914), ip(86506))
	if end != 86506+AfterTicks {
		t.Errorf("the final frag should be followed through, not cut on its own tick: got %d want %d", end, 86506+AfterTicks)
	}
}
