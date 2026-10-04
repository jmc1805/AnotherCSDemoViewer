package main

// teaminfo.go - feeds knowledge.go from the demo and accounts every occluded
// pair-frame against it. The parser-facing half; knowledge.go is the pure
// half. See OVERWATCH_TEAM_INFO_PLAN.md.

import (
	"math"

	"github.com/markus-wa/demoinfocs-golang/v5/pkg/demoinfocs/common"

	"github.com/cs2viewer/demoinfocs/internal/analysis/sound"
)

const (
	// cueAgeBinTicks / cueAgeBins: cue_age_hist is 100 ms bins over 3 s, plus
	// a final bin for everything older.
	cueAgeBinTicks = 6.4
	cueAgeBins     = 30
)

// OWInfoSums is one (track, total) pair of WEIGHTED sums: each pair-frame
// enters with weight U = 1 - knowability (or K for the informed control).
type OWInfoSums struct {
	Track float64 `json:"track"`
	Total float64 `json:"total"`
}

func (s *OWInfoSums) add(w float64, tracking bool) {
	s.Total += w
	if tracking {
		s.Track += w
	}
}

// OWInfo is one player's team-information accounting, or one round of it.
//
//	solo_*   no one speaks: own senses + the radar (teammates' sightings)
//	team_*   plus every teammate cue called out as its callout zone
//	*_gen    generous latency (information usable instantly) - flags use this
//	*_real   literature reaction/callout latency
//	informed occluded frames weighted by team knowability (generous) - the
//	         control group for occl_info_lift
type OWInfo struct {
	Round    int        `json:"round,omitempty"`
	SoloGen  OWInfoSums `json:"solo_gen"`
	SoloReal OWInfoSums `json:"solo_real"`
	TeamGen  OWInfoSums `json:"team_gen"`
	TeamReal OWInfoSums `json:"team_real"`
	Informed OWInfoSums `json:"informed"`
	// Follow: eligible pair-frames (a hidden enemy's OWN movement carried them
	// followMinDeg across the view over the last followWindow frames),
	// weighted by team-uninformedness; Track = the crosshair stayed on them the
	// whole time. Placebo: the observer's crosshair against where the enemy
	// side stood at the same moment of other rounds - see placebo.go.
	Follow  OWInfoSums `json:"follow"`
	Placebo OWInfoSums `json:"placebo"`
	// Surprise: the real uninformed pair-frames on placebo samples, scored in
	// bits against map knowledge - see computeSurprise.
	Surprise OWSurpriseSums `json:"surprise"`
}

// OWSurpriseSums: Obs = Σ w·T·log2(1/p) (bits the player's hits carried),
// Exp = Σ w·p·log2(1/p) (bits hits at map-knowledge rate p would carry),
// W = Σ w. All weighted by team uninformedness w, generous latency.
type OWSurpriseSums struct {
	Obs float64 `json:"obs"`
	Exp float64 `json:"exp"`
	W   float64 `json:"w"`
}

func (s *OWSurpriseSums) add(w float64, tracking bool, p, bits float64) {
	s.W += w
	s.Exp += w * p * bits
	if tracking {
		s.Obs += w * bits
	}
}

func (o *OWInfo) add(v verdict, tracking bool) {
	o.SoloGen.add(1-v.soloGen, tracking)
	o.SoloReal.add(1-v.soloReal, tracking)
	o.TeamGen.add(1-v.teamGen, tracking)
	o.TeamReal.add(1-v.teamReal, tracking)
	o.Informed.add(v.teamGen, tracking)
}

// OWCueAgeBin: occluded frames bucketed by the age of the freshest teammate
// cue that still covers the enemy - tracking over total, per 100 ms.
type OWCueAgeBin struct {
	Track int `json:"track"`
	Total int `json:"total"`
}

// OWExplained names the strongest cue behind a streak: what kind, who
// perceived it (steam id; "" for the kill feed), how old it was.
type OWExplained struct {
	Kind   string  `json:"kind"`
	By     string  `json:"by"`
	AgeMs  int     `json:"age_ms"`
	Weight float64 `json:"weight"`
}

type pendingThrow struct {
	entity  int
	thrower uint64
}

type throwRec struct {
	tick    int
	x, y, z float64
	thrower uint64
}

type pendingDetonation struct {
	entity  int
	thrower uint64
	x, y, z float64
}

type pendingActor struct {
	actor  uint64
	radius float64
	kind   cueKind
}

type pendingKill struct {
	killer uint64
	team   common.Team // the victim's team, who learn where the killer is
}

func teamKey(t common.Team) int { return int(t) }

// zoneCue turns a teammate's cue into the callout it becomes: the zone box,
// callout latency. Without zone data for the map it stays a point.
func (c *extractor) zoneCue(base cue) cue {
	base.path = pathCallout
	base.solo = false
	if c.zones != nil && c.mapName != "" {
		z := base.z
		if zone, ok := c.zones.ZoneAt(c.mapName, base.x, base.y, &z); ok {
			zz := zone
			base.zone = &zz
			base.rho0 = 0
		}
	}
	return base
}

// perceive records a cue a receiver got personally: into their own ring and,
// as the callout it becomes, into their team's callout ring.
func (c *extractor) perceive(receiver *pstate, rid, enemy uint64, base cue) {
	base.receiver = rid
	base.solo = true
	ringOf(c.know.own, [2]uint64{rid, enemy}).add(base)
	ringOf(c.know.callout, teamEnemy{teamKey(receiver.team), enemy}).add(c.zoneCue(base))
}

func hearRho(src, rcv *pstate) float64 {
	d := math.Sqrt((src.x-rcv.ex)*(src.x-rcv.ex) + (src.y-rcv.ey)*(src.y-rcv.ey))
	return d * math.Tan(hearLocalisationDeg*math.Pi/180)
}

// frameCues turns this frame's evidence into cues. Runs before any pair is
// judged, so information that exists now counts now on the generous end.
func (c *extractor) frameCues(snap *frameSnap, players []*common.Player, spottedBy map[[2]uint64]bool) {
	tick := snap.tick
	st := snap.states

	// Throws: the thrower's position now, heard within GrenadeThrow; kept per
	// projectile so its detonation can point back at it.
	for _, pt := range c.pendingThrows {
		ts, ok := st[pt.thrower]
		if !ok {
			continue
		}
		rec := throwRec{tick: tick, x: ts.x, y: ts.y, z: ts.z, thrower: pt.thrower}
		c.throwByEntity[pt.entity] = rec
		c.lastThrowBy[pt.thrower] = rec
		for rid, rs := range st {
			if !rs.alive || rs.team == ts.team {
				continue
			}
			if sound.Reaches(ts.x, ts.y, ts.z, rs.ex, rs.ey, rs.ez, sound.GrenadeThrow) {
				c.perceive(rs, rid, pt.thrower, cue{kind: cueThrow, path: pathHear,
					posTick: tick, infoTick: tick, x: ts.x, y: ts.y, z: ts.z, rho0: hearRho(ts, rs)})
			}
		}
	}
	c.pendingThrows = c.pendingThrows[:0]

	// Detonations: everyone within earshot of the blast learns roughly where
	// it came from - the thrower's zone at throw time. Zone precision even for
	// the receiver themself: a trajectory points back at an area, not a spot.
	// Generous by design.
	for _, d := range c.pendingDets {
		rec, ok := c.throwByEntity[d.entity]
		if !ok {
			rec, ok = c.lastThrowBy[d.thrower]
		}
		if !ok || rec.thrower == 0 {
			continue
		}
		ts, ok := st[rec.thrower]
		if !ok {
			continue
		}
		for rid, rs := range st {
			if !rs.alive || rs.team == ts.team {
				continue
			}
			if !sound.Reaches(d.x, d.y, d.z, rs.ex, rs.ey, rs.ez, sound.Explosion) {
				continue
			}
			base := c.zoneCue(cue{kind: cueUtility, posTick: rec.tick, infoTick: tick,
				x: rec.x, y: rec.y, z: rec.z, receiver: rid})
			own := base
			own.path, own.solo = pathSee, true // they saw/heard it land themself
			ringOf(c.know.own, [2]uint64{rid, rec.thrower}).add(own)
			ringOf(c.know.callout, teamEnemy{teamKey(rs.team), rec.thrower}).add(base)
		}
	}
	c.pendingDets = c.pendingDets[:0]

	// Bomb plant / defuse sounds localise the actor.
	for _, a := range c.pendingActors {
		as, ok := st[a.actor]
		if !ok {
			continue
		}
		for rid, rs := range st {
			if !rs.alive || rs.team == as.team {
				continue
			}
			if sound.Reaches(as.x, as.y, as.z, rs.ex, rs.ey, rs.ez, a.radius) {
				c.perceive(rs, rid, a.actor, cue{kind: a.kind, path: pathHear,
					posTick: tick, infoTick: tick, x: as.x, y: as.y, z: as.z, rho0: hearRho(as, rs)})
			}
		}
	}
	c.pendingActors = c.pendingActors[:0]

	// Kill feed: the victim saw their killer, and the team hears where.
	for _, k := range c.pendingKills {
		ks, ok := st[k.killer]
		if !ok {
			continue
		}
		base := c.zoneCue(cue{kind: cueKill, posTick: tick, infoTick: tick,
			x: ks.x, y: ks.y, z: ks.z})
		ringOf(c.know.callout, teamEnemy{teamKey(k.team), k.killer}).add(base)
	}
	c.pendingKills = c.pendingKills[:0]

	// Sight, footsteps, gunshots - per receiver, per enemy.
	for _, rp := range players {
		rid := sid(rp)
		rs, ok := st[rid]
		if !ok || !rs.alive {
			continue
		}
		for _, ep := range players {
			eid := sid(ep)
			es, ok := st[eid]
			if !ok || eid == rid || es.team == rs.team || !es.alive {
				continue
			}
			if spottedBy[[2]uint64{rid, eid}] {
				sight := cue{kind: cueSight, path: pathSee, posTick: tick, infoTick: tick,
					x: es.x, y: es.y, z: es.z}
				c.perceive(rs, rid, eid, sight)
				radar := sight
				radar.kind, radar.receiver, radar.solo = cueRadar, rid, true
				ringOf(c.know.radar, teamEnemy{teamKey(rs.team), eid}).add(radar)
				continue
			}
			if c.shotThisFrame[eid] {
				r := c.shotRadius[eid]
				if r == 0 {
					r = sound.Gunshot
				}
				if sound.Reaches(es.ex, es.ey, es.ez, rs.ex, rs.ey, rs.ez, r) {
					c.perceive(rs, rid, eid, cue{kind: cueGunshot, path: pathHear,
						posTick: tick, infoTick: tick, x: es.x, y: es.y, z: es.z, rho0: hearRho(es, rs)})
					continue
				}
			}
			if es.speed >= sound.MoveCutoffLoud &&
				sound.Reaches(es.x, es.y, es.z, rs.ex, rs.ey, rs.ez, sound.Footstep) {
				c.perceive(rs, rid, eid, cue{kind: cueFootstep, path: pathHear,
					posTick: tick, infoTick: tick, x: es.x, y: es.y, z: es.z, rho0: hearRho(es, rs)})
			}
		}
	}
	c.know.prune(tick)
}

// accountInfo books one occluded, in-range pair-frame against the knowledge
// model: the player totals, the round block, cue_age_hist and the running
// streak. Frames whose audibility the game files leave open (the (130, 150]
// u/s band) are skipped - the model abstains there rather than guess.
func (c *extractor) accountInfo(oid, eid uint64, os_, es *pstate, tracking bool, round int) {
	if _, sure := sound.MovementAudible(es.speed); !sure {
		return
	}
	tick := c.p.CurrentFrame()
	v := c.know.judge(oid, teamKey(os_.team), eid, tick, os_.ex, os_.ey, es.x, es.y, es.z)

	tot := c.info[oid]
	if tot == nil {
		tot = &OWInfo{}
		c.info[oid] = tot
	}
	tot.add(v, tracking)

	rk := [2]uint64{oid, uint64(round)}
	rb := c.infoRounds[rk]
	if rb == nil {
		rb = &OWInfo{Round: round}
		c.infoRounds[rk] = rb
		c.infoRoundOrder[oid] = append(c.infoRoundOrder[oid], round)
	}
	rb.add(v, tracking)
	c.sampleReal(oid, eid, tick, round, 1-v.teamGen, tracking)

	if eligible, followed := c.follow(oid, eid, os_, es, tick, tracking); eligible {
		w := 1 - v.teamGen
		tot.Follow.add(w, followed)
		rb.Follow.add(w, followed)
	}

	if age, ok := c.know.freshestCallout(oid, teamKey(os_.team), eid, tick, es.x, es.y, es.z); ok {
		bin := int(float64(age) / cueAgeBinTicks)
		if bin > cueAgeBins {
			bin = cueAgeBins
		}
		h := c.cueAge[oid]
		if h == nil {
			h = make([]OWCueAgeBin, cueAgeBins+1)
			c.cueAge[oid] = h
		}
		h[bin].Total++
		if tracking {
			h[bin].Track++
		}
	}

	if tracking {
		if s := c.occStreak[[2]uint64{oid, eid}]; s != nil {
			s.unknown += 1 - v.teamGen
			if v.best != nil && v.teamGen > s.bestWeight {
				s.bestWeight = v.teamGen
				by := ""
				if v.best.receiver != 0 {
					by = sidStr(v.best.receiver)
				}
				s.best = &OWExplained{
					Kind: v.best.kind.String(), By: by,
					AgeMs:  int(float64(tick-v.best.infoTick) * 1000 / 64),
					Weight: r2(v.teamGen),
				}
			}
		}
	}
}

// resetKnowledge starts a round with a clean slate: enemies respawn, and
// nothing learned last round says where anyone is now.
func (c *extractor) resetKnowledge() {
	c.know = newKnowledge()
	c.throwByEntity = map[int]throwRec{}
	c.lastThrowBy = map[uint64]throwRec{}
	c.pendingThrows = c.pendingThrows[:0]
	c.pendingDets = c.pendingDets[:0]
	c.pendingActors = c.pendingActors[:0]
	c.pendingKills = c.pendingKills[:0]
}
