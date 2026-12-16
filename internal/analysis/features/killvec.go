package features

// Per-kill feature vectors for the kill model (internal/analysis/killmodel,
// trained offline on the CS2CD dataset). One implementation serves both the
// training export and live scoring, so a feature cannot mean one thing in
// training and another in the app.
//
// Every input is a window column cmd/overwatch and the CS2CD importer fill
// with the same meaning. a_fired is deliberately NOT used: cmd/overwatch only
// sets it on post-kill rows (shotFrame compares against the CURRENT frame, so
// history rows never qualify), while the importer sets it on every row - the
// model would learn the difference between the two pipelines.
//
// Deliberately trajectory-only: no headshot, distance, wallbang, smoke, blind,
// noscope or weapon class. Those outcomes already have their own Overwatch
// families (hs, wallbang, smoke, blind), so feeding them to the model would
// count the same evidence twice, and weapon class taught the model "scoped
// weapon = cheater" on CS2CD, where cheaters favour the SSG 08 and AWP.
// Measured on CS2CD (27 held-out matches): player AUC 0.944 with them, 0.950
// without - they bought nothing at player level.

import (
	"math"
	"sort"
)

// KillVectorNames is the column order of KillVec.X. Changing it invalidates
// the trained model (killmodel checks the names it was trained on).
var KillVectorNames = []string{
	"flick",          // max combined angular step, last 10 pre-kill ticks (deg/tick)
	"settle_smooth",  // share of decreasing angle-to-victim steps, last 15 ticks
	"settle_flips",   // sign changes of the angle-to-victim derivative, last 15 ticks
	"ang_kill",       // angle crosshair <-> victim at the kill tick (deg)
	"ang_min30",      // minimum angle over the last 30 ticks
	"ang_8",          // angle 8 / 16 / 32 ticks before the kill
	"ang_16",         //
	"ang_32",         //
	"lock2_ticks",    // consecutive ticks ending at the kill with angle <= 2°
	"lock5_ticks",    // ... <= 5°
	"spot_ticks",     // length of the victim-spotted run still going at the kill (225 = not spotted)
	"spotted_frac",   // share of pre-kill rows with the victim spotted
	"peak_speed",     // peak angular step over the last 30 ticks (deg/tick)
	"peak_rel",       // its rel tick (-30..0)
	"mean_speed10",   // mean angular step over the last 10 ticks
	"mean_speed_pre", // mean angular step over ticks -64..-31 (before the engagement)
	"max_accel",      // max change in step size over the last 30 ticks
	"pitch_share",    // sum|dpitch| / (sum|dyaw| + sum|dpitch|) over the last 30 ticks
	"post_speed",     // mean angular step over ticks 1..16 after the kill
	"a_speed",        // attacker horizontal speed at the kill (units/s)
}

// KillVec is one kill's model input.
type KillVec struct {
	KillIdx    int
	AttackerID string
	X          []float64 // NaN = missing; LightGBM routes NaN by its learned default
}

// KillVectors returns one vector per gun-kill window that qualifies for the
// window metrics (>= 8 pre-kill frames), in window order.
func KillVectors(raw *RawExtract) []KillVec {
	var out []KillVec
	for _, w := range raw.Windows {
		if w.Kill < 0 || w.Kill >= len(raw.Kills) {
			continue
		}
		k := raw.Kills[w.Kill]
		if !isGunWeapon(k.Weapon) {
			continue
		}
		m := computeWindowMetrics(w.Rows)
		if m == nil {
			continue
		}
		out = append(out, KillVec{KillIdx: w.Kill, AttackerID: k.AttackerID, X: killVector(w.Rows, m)})
	}
	return out
}

func killVector(rows [][]float64, m *windowMetrics) []float64 {
	nan := math.NaN()
	x := make([]float64, len(KillVectorNames))
	for i := range x {
		x[i] = nan
	}
	set := func(name string, v float64) { x[killVecIndex[name]] = v }

	byRel := make(map[int][]float64, len(rows))
	sorted := append([][]float64(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i][ColRel] < sorted[j][ColRel] })
	for _, r := range sorted {
		byRel[int(r[ColRel])] = r
	}
	ang := func(rel int) (float64, bool) {
		if r, ok := byRel[rel]; ok && r[ColAng] >= 0 {
			return r[ColAng], true
		}
		return 0, false
	}

	set("flick", m.Flick)
	if m.Smooth != nil {
		set("settle_smooth", *m.Smooth)
	}
	if m.Flips != nil {
		set("settle_flips", float64(*m.Flips))
	}
	if a, ok := ang(0); ok {
		set("ang_kill", a)
	}
	minA := math.Inf(1)
	for rel := -30; rel <= 0; rel++ {
		if a, ok := ang(rel); ok && a < minA {
			minA = a
		}
	}
	if !math.IsInf(minA, 1) {
		set("ang_min30", minA)
	}
	for _, d := range []int{8, 16, 32} {
		if a, ok := ang(-d); ok {
			set("ang_"+itoa(d), a)
		}
	}
	for _, lim := range []float64{2, 5} {
		n := 0
		for rel := 0; rel >= -224; rel-- {
			a, ok := ang(rel)
			if !ok || a > lim {
				break
			}
			n++
		}
		if lim == 2 {
			set("lock2_ticks", float64(n))
		} else {
			set("lock5_ticks", float64(n))
		}
	}

	// Spotted history over the pre-kill rows. spot_ticks is the length of the
	// spotted run still going at the kill; 225 = not spotted at the kill.
	spotted, pre := 0, 0
	runStart, inRun := 0, false
	for _, r := range sorted {
		rel := int(r[ColRel])
		if rel > 0 {
			break
		}
		pre++
		if r[ColSpotted] > 0 {
			spotted++
			if !inRun {
				runStart, inRun = rel, true
			}
		} else {
			inRun = false
		}
	}
	if pre > 0 {
		set("spotted_frac", float64(spotted)/float64(pre))
		if inRun {
			set("spot_ticks", float64(-runStart))
		} else {
			set("spot_ticks", 225)
		}
	}

	// Angular steps between consecutive rel ticks.
	step := func(rel int) (float64, float64, bool) {
		a, ok1 := byRel[rel-1]
		b, ok2 := byRel[rel]
		if !ok1 || !ok2 {
			return 0, 0, false
		}
		return wrapDeg(b[ColYaw] - a[ColYaw]), b[ColPitch] - a[ColPitch], true
	}
	var peak, peakRel, sumYaw, sumPitch, maxAcc float64
	peakRel = nan
	prevMag, havePrev := 0.0, false
	for rel := -29; rel <= 0; rel++ {
		dy, dp, ok := step(rel)
		if !ok {
			havePrev = false
			continue
		}
		mag := math.Hypot(dy, dp)
		if mag > peak || math.IsNaN(peakRel) {
			peak, peakRel = mag, float64(rel)
		}
		sumYaw += math.Abs(dy)
		sumPitch += math.Abs(dp)
		if havePrev {
			maxAcc = math.Max(maxAcc, math.Abs(mag-prevMag))
		}
		prevMag, havePrev = mag, true
	}
	if !math.IsNaN(peakRel) {
		set("peak_speed", peak)
		set("peak_rel", peakRel)
		set("max_accel", maxAcc)
		if sumYaw+sumPitch > 0 {
			set("pitch_share", sumPitch/(sumYaw+sumPitch))
		}
	}
	mean := func(lo, hi int) (float64, bool) {
		var s float64
		n := 0
		for rel := lo; rel <= hi; rel++ {
			if dy, dp, ok := step(rel); ok {
				s += math.Hypot(dy, dp)
				n++
			}
		}
		if n == 0 {
			return 0, false
		}
		return s / float64(n), true
	}
	if v, ok := mean(-9, 0); ok {
		set("mean_speed10", v)
	}
	if v, ok := mean(-63, -31); ok {
		set("mean_speed_pre", v)
	}
	if v, ok := mean(1, 16); ok {
		set("post_speed", v)
	}
	if r, ok := byRel[0]; ok {
		set("a_speed", r[ColASpeed])
	}

	return x
}

var killVecIndex = func() map[string]int {
	m := make(map[string]int, len(KillVectorNames))
	for i, n := range KillVectorNames {
		m[n] = i
	}
	return m
}()

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
