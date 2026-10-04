// Package clipwindow is the Go destination for analysis/clipwindow.py, per
// GO_MIGRATION.md's Phase 1 - shared clip tick-window sizing for Overwatch
// moments and player highlights.
//
// UNIFICATION, not just a port: analysis/clipwindow.py's own header says
// its constants mirror cmd/overwatch/main.go's separately-defined
// windowBefore/windowAfter "kept in sync by convention" - exactly the kind
// of cross-language duplication GO_MIGRATION.md calls out as worth ending
// once both sides are Go. cmd/overwatch/main.go now imports
// BeforeTicks/AfterTicks from this package instead of redeclaring them, so
// there is exactly one 224/32 in the whole binary, not two numbers that
// must be kept equal by hand.
package clipwindow

// BeforeTicks/AfterTicks: 224 ticks before to 32 ticks after a kill (3.5s
// pre-kill to 0.5s post-kill at 64Hz), which happens to double as a
// natural in/out point for "the play in question". Matches
// analysis/clipwindow.py's KILL_CLIP_BEFORE_TICKS/KILL_CLIP_AFTER_TICKS,
// which in turn matches cmd/overwatch's own windowBefore/windowAfter (see
// this file's unification note).
const (
	BeforeTicks = 224
	AfterTicks  = 32
)

// ForKill returns (startTick, endTick) for a single-kill clip, clamped to
// the round's start tick when known (roundStart == nil skips clamping).
// Matches analysis/clipwindow.py's clip_window_for_kill().
func ForKill(tick int, roundStart *int) (start, end int) {
	start = tick - BeforeTicks
	if roundStart != nil && *roundStart > start {
		start = *roundStart
	}
	end = tick + AfterTicks
	return start, end
}

// ForKillSpan returns (startTick, endTick) for a clip spanning multiple
// related kills (multi-kill rounds, clutch sequences) - same before/after
// buffer as a single kill, but anchored to the first and last kill in the
// span. Matches analysis/clipwindow.py's clip_window_for_kill_span(). Its
// round-end clamp allows AfterTicks of overrun past the round's own end,
// since a round usually ends ON its last kill and clamping to roundEnd
// exactly would cut the clip on the frag itself.
func ForKillSpan(firstTick, lastTick int, roundStart, roundEnd *int) (start, end int) {
	start = firstTick - BeforeTicks
	if roundStart != nil && *roundStart > start {
		start = *roundStart
	}
	end = lastTick + AfterTicks
	if roundEnd != nil {
		cap := *roundEnd + AfterTicks
		if cap < end {
			end = cap
		}
	}
	return start, end
}
