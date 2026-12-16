package moments

import (
	"math"
	"strconv"

	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
)

// roundTo is internal/stats.RoundTo (the correctly rounded decimal of x's
// binary value, ties to even; see its doc), duplicated locally (like
// internal/analysis/features does) rather than importing internal/stats.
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

// trimFloat1 formats a float with exactly one decimal ("%.1f"), for detail
// strings.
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
