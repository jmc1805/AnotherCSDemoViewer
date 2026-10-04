package moments

import (
	"math"
	"strconv"

	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
)

// roundTo mimics Python's round(x, places) - round-half-to-even, per
// GO_MIGRATION.md's Risk #1. Duplicated locally (like internal/analysis/
// features does) rather than importing internal/stats, keeping this
// package dependency-free the way analysis/moments.py depends on nothing
// but maps.py/match_summary.py/analysis.mapzones/analysis.clipwindow.
//
// Exact since Phase 4: the correctly rounded decimal of x's binary value,
// ties to even - see internal/stats.RoundTo for why the old scale/round/
// unscale version was replaced.
func roundTo(x float64, places int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', places, 64), 64)
	if err != nil {
		return x
	}
	return v
}

// trimFloat1 formats a float with exactly one decimal, e.g. Python's
// "%.1f" formatting (used in detail strings).
func trimFloat1(v float64) string {
	return strconv.FormatFloat(v, 'f', 1, 64)
}

// clipWindowForKill/clipWindowForKillSpan wrap internal/analysis/
// clipwindow's nil-int-pointer API with this package's plain-int
// round-start/end convention (a RoundRow's Start/End are already *int).
func clipWindowForKill(tick int, roundStart *int) (start, end int) {
	return clipwindow.ForKill(tick, roundStart)
}

// clipAfterTicks is the tail ForKillSpan adds past its last tick, so a
// caller wanting a different tail can pass lastTick = tick + want - it.
const clipAfterTicks = clipwindow.AfterTicks

func clipWindowForKillSpan(firstTick, lastTick int, roundStart, roundEnd *int) (start, end int) {
	return clipwindow.ForKillSpan(firstTick, lastTick, roundStart, roundEnd)
}
