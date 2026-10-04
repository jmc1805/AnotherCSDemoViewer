package main

// knowledge.go - what a player could legitimately know about where an enemy
// is, as a probability rather than a yes/no. See OVERWATCH_TEAM_INFO_PLAN.md
// for the diagram and the maths; this file is the pure part (no parser), so
// every rule below is table-tested in knowledge_test.go.
//
// A CUE is one moment of information about one enemy: seen, heard (footstep,
// gunshot, grenade throw, bomb), inferred (where a grenade came from), or told
// (a teammate's death reveals their killer). Each cue carries
//
//   - where the enemy was, and when (posTick) - the enemy moves from there at
//     up to runSpeed, so the belief it supports widens with time;
//   - when the information existed (infoTick) - a grenade's origin is only
//     known once it lands, a callout only once someone has said it;
//   - its LATENCY PATH - own hearing, own sight (the radar is sight), or a
//     teammate's callout - which decides how long before anyone can act on it.
//
// The weight of a cue for one observer-enemy pair-frame is
//
//   P_avail(now - infoTick | path) * q * 1[enemy inside the belief]
//
// q is how informative the belief is: the chance that aim guided by it lands
// in the tracking cone, min(1, 2*cone / angular width of the belief). Without
// it an old cue would explain everything - its region grows until it covers
// the map - where in truth "they were in B apps eight seconds ago" does not
// put a crosshair on anyone. A pair-frame's knowability is the best weight
// over the cues available to the observer.
//
// Every choice here leans towards KNOWABLE, i.e. towards accusing fewer
// people, except where a choice has no safe side - then it is computed both
// ways (the generous and realistic latency ends) and the flags use the
// generous one.

import (
	"math"

	"github.com/cs2viewer/demoinfocs/internal/analysis/mapzones"
)

const (
	// runSpeed bounds how far an enemy can have moved since a cue: the knife's
	// 250 u/s, the fastest movement in scripts/weapons.vdata (see sound.go).
	runSpeed = 250.0

	// cueHorizonTicks: a cue older than this is dropped. UNMEASURED - a claim
	// about memory, and generous on purpose (a longer horizon only ever adds
	// knowability). q already makes an old cue nearly worthless.
	cueHorizonTicks = 10 * 64

	// cueSampleTicks: a continuing cue (an enemy seen or heard for seconds) is
	// recorded at most this often per ring; the latest is always kept. Bounds
	// the rings at cueHorizonTicks/cueSampleTicks entries.
	cueSampleTicks = 16

	// hearLocalisationDeg: how far off a heard sound's direction may be. From
	// the localisation literature for broadband sounds (errors of a few
	// degrees in front, larger to the side); the SMALL end is taken, because a
	// sharper ear means more is knowable. Not measured in CS2.
	hearLocalisationDeg = 5.0
)

type cueKind uint8

const (
	cueSight cueKind = iota
	cueRadar
	cueFootstep
	cueGunshot
	cueThrow
	cueUtility
	cueKill
	cueBomb
)

var cueKindNames = [...]string{"sight", "radar", "footstep", "gunshot", "throw", "utility", "kill", "bomb"}

func (k cueKind) String() string { return cueKindNames[k] }

type latencyPath uint8

const (
	pathHear latencyPath = iota
	pathSee
	pathCallout
)

// Latency: the time from a cue to a player being able to act on it, as a
// lognormal per path (median, log-sd). LITERATURE constants, not CS2
// measurements:
//
//   - hearing: simple auditory reaction ~140-160 ms, visual ~180-200 ms
//     (Kosinski 2008, "A literature review on reaction time");
//   - callout: the teammate perceives the cue (~0.2 s), starts speaking
//     (~0.6 s speech-onset latency for naming, Levelt 1989), reaches the
//     location word (~0.3 s), and the listener takes it in (~0.2 s) - a
//     median of about 1.2 s.
//
// The spreads are wide on purpose. cue_age_hist in the raw output exists to
// calibrate the callout median from this corpus instead.
var latencyMedian = [...]float64{pathHear: 0.15, pathSee: 0.20, pathCallout: 1.2}
var latencyLogSD = [...]float64{pathHear: 0.35, pathSee: 0.35, pathCallout: 0.45}

// pAvail is the probability that information dt ticks old has reached the
// point where it can be acted on. The generous end is always 1: it never
// depends on a reaction-time model.
func pAvail(path latencyPath, dtTicks int, realistic bool) float64 {
	if !realistic {
		return 1
	}
	if dtTicks <= 0 {
		return 0
	}
	dt := float64(dtTicks) / 64
	z := (math.Log(dt) - math.Log(latencyMedian[path])) / latencyLogSD[path]
	return 0.5 * (1 + math.Erf(z/math.Sqrt2))
}

// cue is one piece of information about one enemy.
type cue struct {
	kind     cueKind
	path     latencyPath
	posTick  int     // when the enemy was at (x, y, z)
	infoTick int     // when the information existed
	x, y, z  float64 // where the enemy was
	rho0     float64 // belief radius at posTick (localisation error)
	zone     *mapzones.Zone
	receiver uint64 // who perceived it (0: the whole team, e.g. the kill feed)
	solo     bool   // usable without anyone speaking (own senses, radar)
}

// belief is where a cue says the enemy can be at tick t: a disc (centre,
// radius) for a point cue, a callout box grown by the distance run since for a
// zone cue. Returns the centre and radius used for q, and whether the enemy's
// true position p lies inside.
func (c *cue) belief(t int, px, py, pz float64) (cx, cy, rho float64, inside bool) {
	moved := runSpeed * float64(t-c.posTick) / 64
	if moved < 0 {
		moved = 0
	}
	if c.zone != nil {
		z := c.zone
		cx, cy = (z.Mins[0]+z.Maxs[0])/2, (z.Mins[1]+z.Maxs[1])/2
		half := math.Hypot(z.Maxs[0]-z.Mins[0], z.Maxs[1]-z.Mins[1]) / 2
		rho = half + moved
		// 3D distance from the box: a callout names a floor as well as a place.
		dx := axisGap(px, z.Mins[0], z.Maxs[0])
		dy := axisGap(py, z.Mins[1], z.Maxs[1])
		dz := axisGap(pz, z.Mins[2], z.Maxs[2])
		inside = math.Sqrt(dx*dx+dy*dy+dz*dz) <= moved
		return
	}
	cx, cy = c.x, c.y
	rho = c.rho0 + moved
	inside = math.Hypot(px-c.x, py-c.y) <= rho
	return
}

func axisGap(v, lo, hi float64) float64 {
	switch {
	case v < lo:
		return lo - v
	case v > hi:
		return v - hi
	}
	return 0
}

// informativeness q: the chance that aim guided only by this belief sits in
// the tracking cone - the cone's width over the belief's angular width seen
// from the observer at (ox, oy). A belief that surrounds the observer is 360°.
func informativeness(ox, oy, cx, cy, rho float64) float64 {
	d := math.Hypot(cx-ox, cy-oy)
	var width float64
	if rho >= d {
		width = 360
	} else {
		width = 2 * math.Asin(rho/d) * 180 / math.Pi
	}
	if width <= 2*occMaxAngleDeg {
		return 1
	}
	return 2 * occMaxAngleDeg / width
}

// weight is this cue's contribution to the observer knowing where the enemy
// is at tick t: P_avail * q * 1[inside].
func (c *cue) weight(t int, ox, oy, px, py, pz float64, realistic bool) float64 {
	if t < c.infoTick {
		return 0
	}
	cx, cy, rho, inside := c.belief(t, px, py, pz)
	if !inside {
		return 0
	}
	return pAvail(c.path, t-c.infoTick, realistic) * informativeness(ox, oy, cx, cy, rho)
}

// cueRing holds the recent cues about one enemy for one receiver (or one
// team), oldest first. A continuing cue (an enemy seen for seconds) leaves an
// anchor every ~cueSampleTicks plus its latest instance, rather than one entry
// per frame: while the two newest entries are the same kind from the same
// receiver less than cueSampleTicks apart, the newest is overwritten. The
// older anchors matter on the realistic end - the newest cue is the least
// likely to have been acted on yet.
type cueRing struct {
	cs []cue
}

func sameRun(a, b *cue) bool { return a.kind == b.kind && a.receiver == b.receiver }

func (r *cueRing) add(c cue) {
	if n := len(r.cs); n >= 2 && sameRun(&r.cs[n-1], &c) && sameRun(&r.cs[n-2], &c) &&
		c.infoTick-r.cs[n-2].infoTick < cueSampleTicks {
		r.cs[n-1] = c
		return
	}
	r.cs = append(r.cs, c)
}

func (r *cueRing) prune(t int) {
	i := 0
	for i < len(r.cs) && t-r.cs[i].infoTick > cueHorizonTicks {
		i++
	}
	if i > 0 {
		r.cs = append(r.cs[:0], r.cs[i:]...)
	}
}

// best is the highest-weight cue in the ring for this pair-frame. skip, when
// non-zero, ignores cues whose only receiver is that player - used for the
// callout ring, where the observer's own cues are already counted exactly.
func (r *cueRing) best(t int, ox, oy, px, py, pz float64, realistic bool, skip uint64) (float64, *cue) {
	bw, bi := 0.0, -1
	for i := range r.cs {
		c := &r.cs[i]
		if skip != 0 && c.receiver == skip {
			continue
		}
		if w := c.weight(t, ox, oy, px, py, pz, realistic); w > bw {
			bw, bi = w, i
			if bw >= 1 {
				break
			}
		}
	}
	if bi < 0 {
		return 0, nil
	}
	return bw, &r.cs[bi]
}

// knowledge holds every ring. own: what a player perceived themself. radar:
// every enemy a teammate has seen, shown to the whole team by the game itself,
// no talking needed. callout: everything any teammate perceived, as it would
// be called - the callout zone, at callout latency.
type knowledge struct {
	own     map[[2]uint64]*cueRing // [receiver, enemy]
	radar   map[teamEnemy]*cueRing
	callout map[teamEnemy]*cueRing
}

type teamEnemy struct {
	team  int
	enemy uint64
}

func newKnowledge() *knowledge {
	return &knowledge{
		own:     map[[2]uint64]*cueRing{},
		radar:   map[teamEnemy]*cueRing{},
		callout: map[teamEnemy]*cueRing{},
	}
}

func ringOf[K comparable](m map[K]*cueRing, k K) *cueRing {
	r := m[k]
	if r == nil {
		r = &cueRing{}
		m[k] = r
	}
	return r
}

// verdict is one pair-frame's knowability under the four combinations the
// features report: solo/team x generous/realistic latency. best is the
// strongest team cue on the generous end, for "explained_by".
type verdict struct {
	soloGen, soloReal, teamGen, teamReal float64
	best                                 *cue
}

func (k *knowledge) judge(obs uint64, team int, enemy uint64, t int, ox, oy, px, py, pz float64) verdict {
	var v verdict
	own := k.own[[2]uint64{obs, enemy}]
	radar := k.radar[teamEnemy{team, enemy}]
	call := k.callout[teamEnemy{team, enemy}]
	for _, realistic := range [2]bool{false, true} {
		var solo float64
		var bestCue *cue
		if own != nil {
			solo, bestCue = own.best(t, ox, oy, px, py, pz, realistic, 0)
		}
		if radar != nil {
			if w, c := radar.best(t, ox, oy, px, py, pz, realistic, 0); w > solo {
				solo, bestCue = w, c
			}
		}
		teamW := solo
		if call != nil {
			if w, c := call.best(t, ox, oy, px, py, pz, realistic, obs); w > teamW {
				teamW, bestCue = w, c
			}
		}
		if realistic {
			v.soloReal, v.teamReal = solo, teamW
		} else {
			v.soloGen, v.teamGen, v.best = solo, teamW, bestCue
		}
	}
	return v
}

// freshestCallout is the age of the newest teammate cue (not the observer's
// own) whose belief still contains the enemy - the x-axis of cue_age_hist.
func (k *knowledge) freshestCallout(obs uint64, team int, enemy uint64, t int, px, py, pz float64) (int, bool) {
	r := k.callout[teamEnemy{team, enemy}]
	if r == nil {
		return 0, false
	}
	age, ok := 0, false
	for i := len(r.cs) - 1; i >= 0; i-- {
		c := &r.cs[i]
		if c.receiver == obs || t < c.infoTick {
			continue
		}
		if _, _, _, inside := c.belief(t, px, py, pz); inside {
			if a := t - c.infoTick; !ok || a < age {
				age, ok = a, true
			}
		}
	}
	return age, ok
}

func (k *knowledge) prune(t int) {
	for _, r := range k.own {
		r.prune(t)
	}
	for _, r := range k.radar {
		r.prune(t)
	}
	for _, r := range k.callout {
		r.prune(t)
	}
}
