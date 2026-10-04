package main

// placebo.go - the two controls the 2026-09-26 audit asked the wallhack
// features for. Both answer the same weakness of occluded tracking: a
// crosshair sitting within 4° of a hidden enemy is what a wallhack does, but
// it is also what holding a common angle does, and "unknowable" in the team-
// information model still contains everything a player knows about the MAP.
//
//   - follow: the crosshair stays on a hidden enemy while that enemy's own
//     movement carries them across the view. A parked crosshair cannot do that.
//   - placebo: the same crosshair scored against where the enemy side stood at
//     the same moment of OTHER rounds. Map knowledge serves a placebo as well
//     as the real enemy; a wallhack only serves the real one.

import "math"

const (
	// followWindow: frames (0.5 s at 64) the crosshair must stay on the
	// hidden enemy. The same length as occStreakMin, the existing notion of
	// "sustained" tracking.
	followWindow = 32

	// followMinDeg: how far the enemy's own movement must carry them across
	// the observer's view over followWindow. Above 2 x occMaxAngleDeg (8°) on
	// purpose: an enemy crossing a 4° cone from edge to edge moves 8° without
	// the crosshair moving at all, so only beyond that must the crosshair have
	// moved to keep them in it. 10° leaves it at least 2° of real motion.
	followMinDeg = 10.0

	// placeboEvery: placebo samples are taken every this many frames (8 Hz).
	// A rate needs no more, and the comparison is O(rounds² x samples).
	placeboEvery = 8

	// surprisePseudoN: how many placebo enemies' worth of the player's
	// whole-match placebo rate a sample's own rate is shrunk toward. A sample
	// usually holds a handful of placebos, and 0 hits out of 2 must not mean
	// "map knowledge never looks here" (infinite bits). Unmeasured - checked
	// against the corpus with tools/featurecorr, like CueMemoryTicks.
	surprisePseudoN = 5.0

	// surpriseMinP floors the map-knowledge hit chance, capping one hit at
	// log2(1/0.001) ≈ 10 bits so a single frame cannot dominate the sum.
	surpriseMinP = 1e-3
)

// surpriseP is the chance that map knowledge alone puts the crosshair on a
// hidden enemy at one sample: the sample's own placebo hit rate, shrunk
// toward the player's whole-match rate pBar by surprisePseudoN, floored.
func surpriseP(track, total, pBar float64) float64 {
	return math.Max(surpriseMinP, (track+surprisePseudoN*pBar)/(total+surprisePseudoN))
}

// surpriseBits is the information in a hit of probability p: log2(1/p).
func surpriseBits(p float64) float64 { return -math.Log2(p) }

// realSample is one real occluded pair-frame that fell on a placebo sample,
// kept until computePlacebo knows that sample's map-knowledge hit chance.
type realSample struct {
	obs      uint64
	round    int // the infoRounds key
	ri, k    int // placebo round index and sample index
	w        float64
	tracking bool
	streak   *occStreakState // the running streak this frame extended, if any
}

// sampleReal keeps this pair-frame for the surprise accounting when it falls
// on a placebo sample. Called from accountInfo, after the abstention check.
func (c *extractor) sampleReal(oid, eid uint64, tick, round int, w float64, tracking bool) {
	if !c.roundLive || c.curPlacebo == nil {
		return
	}
	rel := tick - c.liveStart
	if rel < 0 || rel%placeboEvery != 0 {
		return
	}
	var st *occStreakState
	if tracking {
		st = c.occStreak[[2]uint64{oid, eid}]
	}
	c.realSamples = append(c.realSamples, realSample{
		obs: oid, round: round, ri: len(c.placeboRounds) - 1, k: rel / placeboEvery,
		w: w, tracking: tracking, streak: st,
	})
}

// follow judges one occluded pair-frame: eligible when the enemy has been
// hidden from the observer's team for the whole window and their own
// displacement over it, seen from the observer's eye NOW, is >= followMinDeg;
// followed when the crosshair was within the tracking cone at every frame.
//
// Measuring the displacement from the CURRENT eye isolates the enemy's
// movement: an observer who runs while keeping their crosshair on a fixed
// corner changes the bearing to a stationary enemy, and that must not count
// as following (the enemy did not move, so the displacement is 0).
func (c *extractor) follow(oid, eid uint64, os_, es *pstate, tick int, trackingNow bool) (eligible, followed bool) {
	n := len(c.history)
	if n < followWindow-1 {
		return false, false
	}
	then := &c.history[n-(followWindow-1)]
	if then.tick != tick-(followWindow-1) {
		return false, false // a gap in the frames - not a continuous window
	}
	ts, ok := then.states[eid]
	if !ok || !ts.alive {
		return false, false
	}
	if angleBetween(os_.ex, os_.ey, os_.ez, es.ex, es.ey, es.ez, ts.ex, ts.ey, ts.ez) < followMinDeg {
		return false, false
	}
	key := [2]uint64{oid, eid}
	followed = trackingNow
	for j := n - (followWindow - 1); j < n; j++ {
		f := &c.history[j]
		ang, alive := f.pairAng[key]
		if !alive || f.spotted[key] {
			return false, false // seen by the team at some point: not hidden throughout
		}
		if ang > occMaxAngleDeg {
			followed = false
		}
	}
	return true, followed
}

// angleBetween is the angle in degrees at eye (e) between the directions to a
// and to b.
func angleBetween(ex, ey, ez, ax, ay, az, bx, by, bz float64) float64 {
	ux, uy, uz := ax-ex, ay-ey, az-ez
	vx, vy, vz := bx-ex, by-ey, bz-ez
	nu := math.Sqrt(ux*ux + uy*uy + uz*uz)
	nv := math.Sqrt(vx*vx + vy*vy + vz*vz)
	if nu == 0 || nv == 0 {
		return 0
	}
	d := (ux*vx + uy*vy + uz*vz) / (nu * nv)
	d = math.Max(-1, math.Min(1, d))
	return math.Acos(d) * 180 / math.Pi
}

// placeboRec is one living player at one placebo sample.
type placeboRec struct {
	id         uint64
	team       int
	x, y       float64
	ex, ey, ez float64
	vx, vy, vz float64
	// hidden: no opponent had spotted this player at this sample - the same
	// "occluded" test the real pairs pass, taken in the player's own round.
	hidden bool
}

// placeboRound holds one round's samples, indexed by sample number since
// the freeze time ended - the same index in another round is the same moment
// of the round.
type placeboRound struct {
	round   int
	samples [][]placeboRec
}

// recordPlacebo stores this frame's players when it falls on a sample.
func (c *extractor) recordPlacebo(snap *frameSnap, spottedBy map[[2]uint64]bool) {
	if !c.roundLive || c.curPlacebo == nil {
		return
	}
	rel := snap.tick - c.liveStart
	if rel < 0 || rel%placeboEvery != 0 {
		return
	}
	k := rel / placeboEvery
	for len(c.curPlacebo.samples) <= k {
		c.curPlacebo.samples = append(c.curPlacebo.samples, nil)
	}
	var recs []placeboRec
	for id, st := range snap.states {
		if !st.alive {
			continue
		}
		hidden := true
		for obs, os_ := range snap.states {
			if os_.alive && os_.team != st.team && spottedBy[[2]uint64{obs, id}] {
				hidden = false
				break
			}
		}
		recs = append(recs, placeboRec{
			id: id, team: teamKey(st.team), x: st.x, y: st.y,
			ex: st.ex, ey: st.ey, ez: st.ez, vx: st.vx, vy: st.vy, vz: st.vz, hidden: hidden,
		})
	}
	c.curPlacebo.samples[k] = recs
}

// computePlacebo books, for every observer sample, every hidden opponent-side
// player standing at the same moment of every OTHER round, within the range
// the real occluded pairs use: total += 1, track += 1 when the observer's
// crosshair was within occMaxAngleDeg of that placebo's eye. Unweighted - a
// placebo enemy made no sound and was never seen, so it is unknowable by
// construction, the counterpart of the real pairs' uninformed weighting.
//
// Approximation, stated: "hidden" is judged in the placebo's own round
// (nobody on the other side had spotted them there), not from this
// observer's position, because a demo has no geometry to ray-cast against.
func (c *extractor) computePlacebo() {
	rounds := c.placeboRounds
	perSample := map[[3]uint64]OWInfoSums{} // (observer, round index, sample) -> placebo sums
	for ri, r := range rounds {
		for k, obsRecs := range r.samples {
			for _, o := range obsRecs {
				var sums OWInfoSums
				for rj, other := range rounds {
					if rj == ri || k >= len(other.samples) {
						continue
					}
					for _, e := range other.samples[k] {
						if e.team == o.team || !e.hidden {
							continue
						}
						if math.Hypot(e.x-o.x, e.y-o.y) > occMaxDistUnits {
							continue
						}
						dx, dy, dz := e.ex-o.ex, e.ey-o.ey, e.ez-o.ez
						nd := math.Sqrt(dx*dx + dy*dy + dz*dz)
						tracking := false
						if nd > 0 {
							dot := math.Max(-1, math.Min(1, (o.vx*dx+o.vy*dy+o.vz*dz)/nd))
							tracking = math.Acos(dot)*180/math.Pi <= occMaxAngleDeg
						}
						sums.add(1, tracking)
					}
				}
				if sums.Total == 0 {
					continue
				}
				perSample[[3]uint64{o.id, uint64(ri), uint64(k)}] = sums
				tot := c.info[o.id]
				if tot == nil {
					tot = &OWInfo{}
					c.info[o.id] = tot
				}
				tot.Placebo.Track += sums.Track
				tot.Placebo.Total += sums.Total
				rk := [2]uint64{o.id, uint64(r.round)}
				rb := c.infoRounds[rk]
				if rb == nil {
					rb = &OWInfo{Round: r.round}
					c.infoRounds[rk] = rb
					c.infoRoundOrder[o.id] = append(c.infoRoundOrder[o.id], r.round)
				}
				rb.Placebo.Track += sums.Track
				rb.Placebo.Total += sums.Total
			}
		}
	}
	c.computeSurprise(perSample)
}

// computeSurprise books the information-theoretic version of the placebo
// control. Every real uninformed hit is worth log2(1/p) bits, where p is the
// chance map knowledge alone puts the crosshair on a hidden enemy at that
// moment (surpriseP). A good player holding the angles enemies always use
// collects cheap bits; a wallhack's hits land where nobody would look and
// collect expensive ones. Exp is what a player whose hits came at exactly
// rate p would collect, so Obs/Exp ≈ 1 is "as surprising as map knowledge".
//
// A streak's bits are the MEAN per sampled frame, not the sum: frames of one
// hold are autocorrelated, and summing them would turn a long, ordinary hold
// into a "1 in 2^40" claim it never earned.
func (c *extractor) computeSurprise(perSample map[[3]uint64]OWInfoSums) {
	type acc struct{ sum, n float64 }
	streakBits := map[*occStreakState]*acc{}
	for _, s := range c.realSamples {
		tot := c.info[s.obs]
		if tot == nil || tot.Placebo.Total <= 0 {
			continue // no placebo enemies at all: no prior to be surprised against
		}
		pBar := tot.Placebo.Track / tot.Placebo.Total
		ps := perSample[[3]uint64{s.obs, uint64(s.ri), uint64(s.k)}]
		p := surpriseP(ps.Track, ps.Total, pBar)
		b := surpriseBits(p)
		rb := c.infoRounds[[2]uint64{s.obs, uint64(s.round)}]
		for _, o := range []*OWInfo{tot, rb} {
			if o == nil {
				continue
			}
			o.Surprise.add(s.w, s.tracking, p, b)
		}
		if s.streak != nil {
			a := streakBits[s.streak]
			if a == nil {
				a = &acc{}
				streakBits[s.streak] = a
			}
			a.sum += s.w * b
			a.n++
		}
	}
	for st, a := range streakBits {
		if st.momentIdx < 0 || a.n == 0 {
			continue
		}
		bits := r2(a.sum / a.n)
		c.occMoments[st.observer][st.momentIdx].Bits = &bits
	}
}
