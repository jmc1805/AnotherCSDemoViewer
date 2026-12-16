package moments

// Smoke effect - did a smoke make the enemies watching that spot give the
// angle up?
//
// A smoke is thrown to take a line of sight away from someone. The event
// data only says where it landed, so this reads the enemies' own tracks
// (internal/tickchunk: position, yaw and alive flag at ~32 Hz):
//
//   - FACED: an enemy alive at the bloom and HOLDING (barely moved in the
//     second before), within SmokeParams.FaceDist of the smoke (2-D) but not
//     inside it, whose view points at it within FaceAngle.
//   - GAVE UP: within GiveUpTicks of the bloom (and before the round ends)
//     that enemy either LEFT - backed off RetreatDist further from the smoke
//     - or TURNED - their view stayed more than TurnAngle off the smoke for
//     TurnHoldTicks straight. Dying first is not giving up.
//
// Zones are still required (the counters only exist where zone visits do,
// one capability for the whole "position" family), and the zone rule for
// "left" remains as an option (RetreatDist 0) for calibration.
//
// No line-of-sight test exists (no map geometry server-side), so a smoke
// behind a wall can count as faced; the field help says so.
//
// The defaults are calibrated against a placebo: the same test run 6 s
// BEFORE the bloom, towards the spot the smoke is about to land on (see
// DefaultSmokeParams for the measured rates).

import (
	"math"
	"sort"

	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/tickchunk"
)

// SmokeParams are the detector's thresholds.
type SmokeParams struct {
	FaceDist      float64 // max 2-D distance from the enemy to the smoke centre (u)
	InsideDist    float64 // closer than this the enemy is IN the smoke - not facing it
	FaceAngle     float64 // max angle between their view and the smoke (deg)
	TurnAngle     float64 // "turned away": view at least this far off the smoke (deg)
	TurnHoldTicks int     // ... for this long without a break
	GiveUpTicks   int     // the window after the bloom
	// HoldTicks > 0 counts only enemies HOLDING at the bloom: moved less
	// than HoldMove (u) over the HoldTicks before it.
	HoldTicks int
	HoldMove  float64
	// RetreatDist > 0 replaces the zone rule for "left": backed off at
	// least this far from the smoke (2-D) within the window.
	RetreatDist float64
}

// DefaultSmokeParams - calibrated on 50 matches with chunks and zones (3,870
// smokes), each set against its placebo (the same test 6 s before the
// bloom):
//
//   - Any enemy + "left" = zone changed: gave up 64-68% after a smoke vs
//     67-73% in the placebo. NO signal - players change zones constantly.
//   - Holders only (moved < 64 u in the second before): the lift appears.
//   - "Left" = backed off >= 300 u: happens ~2% by chance, vs 35-60% for a
//     zone change, so it says something when it happens.
//
// Shipped: 2500 u / 45 deg / holders / turned 90 deg for 1 s / retreat 300 u.
// 39.7% of smokes face a holder; of the 2,010 holders faced, 18.3% gave up
// (2.6% backed off, 15.7% turned) vs 12.4% (1.3 / 11.0) of 1,602 in the
// placebo - z ~ 5. Real, but about a third of all give-ups would have
// happened anyway: compare players over many smokes, not one smoke.
var DefaultSmokeParams = SmokeParams{
	FaceDist: 2500, InsideDist: 144, FaceAngle: 45,
	TurnAngle: 90, TurnHoldTicks: Tickrate, GiveUpTicks: 5 * Tickrate,
	HoldTicks: Tickrate, HoldMove: 64, RetreatDist: 300,
}

// sampleNear is the sample closest to tick, if one lies within half a
// second (the chunks are ~32 Hz; a bigger gap is a player not in the data).
func sampleNear(ss []tickchunk.Sample, tick int) (int, bool) {
	i := sort.Search(len(ss), func(k int) bool { return ss[k].Tick >= tick })
	best, bestD := -1, Tickrate/2+1
	for _, j := range []int{i - 1, i} {
		if j >= 0 && j < len(ss) {
			if d := absInt(ss[j].Tick - tick); d < bestD {
				best, bestD = j, d
			}
		}
	}
	return best, best >= 0
}

// angleOff is the angle (deg, 0..180) between a view yaw and the direction
// from (x, y) to (tx, ty).
func angleOff(yaw, x, y, tx, ty float64) float64 {
	to := math.Atan2(ty-y, tx-x) * 180 / math.Pi
	d := math.Mod(math.Abs(yaw-to), 360)
	if d > 180 {
		d = 360 - d
	}
	return d
}

// smokeOutcome is one smoke's counts.
type smokeOutcome struct {
	facing, gaveUp, left, turned int
}

// smokeTarget is what the detector needs of one smoke.
type smokeTarget struct {
	tick       int // the bloom (or the placebo's shifted start)
	x, y       float64
	side       string // the thrower's side
	thrower    string
	round      *int
	roundStart *int // no window reaches before it (placebo)
	roundEnd   *int
}

// measureSmoke runs the detector for one smoke over every player's track.
func measureSmoke(t smokeTarget, positions map[string][]tickchunk.Sample, sideMap map[string]string, format matchsummary.Format,
	mapCanon string, zones ZoneStore, p SmokeParams) smokeOutcome {
	var out smokeOutcome
	end := t.tick + p.GiveUpTicks
	if t.roundEnd != nil && *t.roundEnd < end {
		end = *t.roundEnd
	}
	for name, ss := range positions {
		if name == t.thrower {
			continue
		}
		i, ok := sampleNear(ss, t.tick)
		if !ok || !ss[i].Alive {
			continue
		}
		s0 := ss[i]
		side := SideAtRound(format, sideMap[name], t.round)
		if side == "" {
			side = "ct"
			if s0.SideT {
				side = "t"
			}
		}
		if side == t.side {
			continue
		}
		dist := math.Hypot(t.x-s0.X, t.y-s0.Y)
		if dist > p.FaceDist || dist < p.InsideDist || angleOff(s0.Yaw, s0.X, s0.Y, t.x, t.y) > p.FaceAngle {
			continue
		}
		if p.HoldTicks > 0 {
			j, ok := sampleNear(ss, t.tick-p.HoldTicks)
			if !ok || !ss[j].Alive || math.Hypot(s0.X-ss[j].X, s0.Y-ss[j].Y) > p.HoldMove {
				continue
			}
		}
		out.facing++

		z0 := s0.Z
		zone0 := zones.ZoneOf(mapCanon, s0.X, s0.Y, &z0)
		cand, candSince := "", -1
		turnSince := -1
		left, turned := false, false
		for _, s := range ss[i+1:] {
			if s.Tick > end || left || turned {
				break
			}
			if !s.Alive {
				break // dying is not giving up
			}
			z := s.Z
			if p.RetreatDist > 0 {
				if math.Hypot(t.x-s.X, t.y-s.Y) >= dist+p.RetreatDist {
					left = true
				}
			} else if zn := zones.ZoneOf(mapCanon, s.X, s.Y, &z); zn != zone0 {
				if candSince < 0 || zn != cand {
					cand, candSince = zn, s.Tick
				}
				if s.Tick-candSince >= zoneVisitHoldTicks {
					left = true
				}
			} else {
				candSince = -1
			}
			if angleOff(s.Yaw, s.X, s.Y, t.x, t.y) > p.TurnAngle {
				if turnSince < 0 {
					turnSince = s.Tick
				}
				if s.Tick-turnSince >= p.TurnHoldTicks {
					turned = true
				}
			} else {
				turnSince = -1
			}
		}
		if left || turned {
			out.gaveUp++
		}
		if left {
			out.left++
		}
		if turned {
			out.turned++
		}
	}
	return out
}

// smokeTargetOf is the detector input for a smoke row; ok is false for a
// row it cannot measure (no tick, position or side).
func smokeTargetOf(m *Moment, roundByNum map[int]*RoundRow) (smokeTarget, bool) {
	if m.Kind != "smoke" || m.Tick == nil || m.X == nil || m.Y == nil || m.Side == "" {
		return smokeTarget{}, false
	}
	t := smokeTarget{tick: *m.Tick, x: *m.X, y: *m.Y, side: m.Side, thrower: m.Player, round: m.Round}
	if m.Round != nil {
		if rd := roundByNum[*m.Round]; rd != nil {
			t.roundStart, t.roundEnd = rd.FreezeEnd, rd.End
			if t.roundStart == nil {
				t.roundStart = rd.Start
			}
		}
	}
	return t, true
}

// joinSmokeEffect writes the effect counters onto the smoke rows. Without
// positions or zones for this map they stay ABSENT, never 0: "nobody faced
// it" and "not measured" must not share an encoding.
func joinSmokeEffect(util []*Moment, positions map[string][]tickchunk.Sample, sideMap map[string]string, format matchsummary.Format,
	roundByNum map[int]*RoundRow, mapCanon string, zones ZoneStore) {
	if len(positions) == 0 || zones == nil || !zones.HasZones(mapCanon) {
		return
	}
	for _, m := range util {
		t, ok := smokeTargetOf(m, roundByNum)
		if !ok {
			continue
		}
		o := measureSmoke(t, positions, sideMap, format, mapCanon, zones, DefaultSmokeParams)
		m.Attrs["enemies_facing"] = o.facing
		m.Attrs["enemies_gave_up"] = o.gaveUp
		m.Attrs["enemies_left"] = o.left
		m.Attrs["enemies_turned"] = o.turned
	}
}

// SmokeCalibration is one smoke measured twice: at its bloom, and as a
// placebo shifted earlier by the given ticks (Valid false when the shifted
// window would reach before the round went live).
type SmokeCalibration struct {
	Facing, GaveUp, Left, Turned     int
	PlaceboValid                     bool
	PFacing, PGaveUp, PLeft, PTurned int
}

// CalibrateSmokes measures every smoke in a match with params p, plus the
// placebo - for offline calibration only; the index uses DefaultSmokeParams.
func CalibrateSmokes(data *MatchData, mapCanon string, zones ZoneStore, p SmokeParams, placeboShift int) []SmokeCalibration {
	if len(data.Positions) == 0 || zones == nil || !zones.HasZones(mapCanon) {
		return nil
	}
	lookup := RoundLookup(data.Rounds)
	sideMap := RosterSideMap(data, lookup)
	sizesAt := func(int) map[int]int { return map[int]int{1: DefaultTeamSize, 2: DefaultTeamSize} }
	_, roundByNum := buildRounds(data.Rounds, data.Kills, data.Damage, sizesAt, FormatOf(data))
	var out []SmokeCalibration
	for _, m := range utilMoments(data, lookup, roundByNum, sideMap) {
		t, ok := smokeTargetOf(m, roundByNum)
		if !ok {
			continue
		}
		o := measureSmoke(t, data.Positions, sideMap, FormatOf(data), mapCanon, zones, p)
		c := SmokeCalibration{Facing: o.facing, GaveUp: o.gaveUp, Left: o.left, Turned: o.turned}
		pt := t
		pt.tick = t.tick - placeboShift
		pt.roundEnd = &t.tick // the placebo window ends before the smoke exists
		if t.roundStart != nil && pt.tick >= *t.roundStart {
			po := measureSmoke(pt, data.Positions, sideMap, FormatOf(data), mapCanon, zones, p)
			c.PlaceboValid = true
			c.PFacing, c.PGaveUp, c.PLeft, c.PTurned = po.facing, po.gaveUp, po.left, po.turned
		}
		out = append(out, c)
	}
	return out
}
