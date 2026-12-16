package moments

// Zone visits - where players STOOD, as moments.
//
// Every other moment kind is an event (a kill, a smoke, a clutch). A
// zone_visit is a stretch of time one player spent inside one Valve callout
// region ("BombsiteB", "Apartments"): entered at a tick, left (or died) at a
// later one. That makes "every time a CT held B Apartments", "where did he
// play in the rounds we lost" or "who goes Connector early" ordinary Find
// queries - the Zone filter, the side/player/time filters and "+ Overlay
// all" all apply unchanged.
//
// Positions come from the v2 tick chunks (internal/tickchunk, ~32 Hz), put
// on MatchData.Positions by the server; a match without chunks simply has no
// visits.

import (
	"sort"
	"strconv"

	"github.com/cs2viewer/demoinfocs/internal/analysis/mapzones"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/tickchunk"
)

const (
	// zoneVisitHoldTicks: a new zone (or "outside every zone") only counts
	// once the player has stayed in it this long. Walking along a box edge
	// otherwise flickers between two regions every few samples and splits
	// one hold into a dozen visits.
	zoneVisitHoldTicks = Tickrate / 2
	// zoneVisitMinTicks: shorter stays are passing through, not a position.
	zoneVisitMinTicks = Tickrate
	// Clip window: a little run-up before the entry, a moment after the
	// exit, and never longer than zoneVisitClipMax - a 60 s site hold would
	// otherwise be a 60 s preview and recording.
	zoneVisitClipLead = 2 * Tickrate
	zoneVisitClipTail = Tickrate
	zoneVisitClipMax  = 30 * Tickrate
)

type zoneVisit struct {
	zone        string
	entry, exit int
	x, y, z     float64
	died        bool
	roundN      int
	side        string
	team        int
	player      string
	freezeEnd   *int
	start, end  *int
}

// zoneVisitMoments turns every player's position track into visit rows.
func zoneVisitMoments(positions map[string][]tickchunk.Sample, rounds []*RoundRow, roundByNum map[int]*RoundRow,
	sideMap map[string]string, format matchsummary.Format, kills []Kill, mapCanon string, zones ZoneStore) []*Moment {
	if len(positions) == 0 || zones == nil || !zones.HasZones(mapCanon) {
		return nil
	}
	killTicks := map[string][]int{} // attacker -> kill ticks, for kills_here
	for _, k := range kills {
		if k.Tick != nil && k.AttackerName != "" && !k.Suicide && k.AttackerName != k.VictimName {
			killTicks[k.AttackerName] = append(killTicks[k.AttackerName], *k.Tick)
		}
	}
	// Players in name order: visits that tie on (round, tick) then keep a
	// stable order, so the cached index is the same on every build.
	names := make([]string, 0, len(positions))
	for name := range positions {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []*Moment
	for _, name := range names {
		samples := positions[name]
		for i, rd := range rounds {
			live := rd.FreezeEnd
			if live == nil {
				live = rd.Start
			}
			if live == nil {
				continue
			}
			end := rd.End
			if end == nil && i+1 < len(rounds) {
				end = rounds[i+1].Start
			}
			for _, v := range visitsInRound(samples, *live, end, mapCanon, zones) {
				v.player, v.roundN, v.freezeEnd, v.start, v.end = name, rd.N, live, rd.Start, end
				fh := sideMap[name]
				rn := rd.N
				v.side, v.team = SideAtRound(format, fh, &rn), teamOf(fh)
				if v.side == "" {
					v.side = v.sampleSide(samples)
				}
				out = append(out, v.moment(roundByNum[rd.N], killTicks[name]))
			}
		}
	}
	return out
}

// sampleSide is the side the chunk itself recorded at the entry - for a
// player the roster never placed (a late joiner).
func (v *zoneVisit) sampleSide(samples []tickchunk.Sample) string {
	for _, s := range samples {
		if s.Tick >= v.entry {
			if s.SideT {
				return "t"
			}
			return "ct"
		}
	}
	return ""
}

// visitsInRound runs one player's samples between live (freeze end) and end
// through the hold rule. A visit ends when another zone - or "no zone" - has
// held for zoneVisitHoldTicks (the exit is when that state began), when the
// player dies (the exit is the first dead sample), or at the round's end.
func visitsInRound(samples []tickchunk.Sample, live int, end *int, mapCanon string, zones ZoneStore) []zoneVisit {
	var out []zoneVisit
	var cur *zoneVisit        // the open visit, nil while outside every zone
	curZone := ""             // committed state ("" = outside every zone)
	cand, candSince := "", -1 // a different state waiting out the hold
	var candPos [3]float64
	started := false
	last := live

	closeAt := func(t int, died bool) {
		if cur != nil {
			cur.exit, cur.died = t, died
			if cur.exit-cur.entry >= zoneVisitMinTicks {
				out = append(out, *cur)
			}
			cur = nil
		}
	}
	open := func(zone string, t int, p [3]float64) {
		curZone = zone
		if zone != "" {
			cur = &zoneVisit{zone: zone, entry: t, x: p[0], y: p[1], z: p[2]}
		}
	}

	for _, s := range samples {
		if s.Tick < live {
			continue
		}
		if end != nil && s.Tick > *end {
			break
		}
		if !s.Alive {
			if started {
				closeAt(s.Tick, true)
				return out
			}
			continue // dead from the start (joined late, or a sample before the respawn)
		}
		last = s.Tick
		z := s.Z
		zone := zones.ZoneOf(mapCanon, s.X, s.Y, &z)
		pos := [3]float64{s.X, s.Y, s.Z}
		if !started {
			// Where they stand at freeze end needs no hold.
			started = true
			open(zone, s.Tick, pos)
			continue
		}
		switch {
		case zone == curZone:
			cand, candSince = "", -1
		case zone == cand && candSince >= 0:
			if s.Tick-candSince >= zoneVisitHoldTicks {
				closeAt(candSince, false)
				open(cand, candSince, candPos)
				cand, candSince = "", -1
			}
		default:
			cand, candSince, candPos = zone, s.Tick, pos
		}
	}
	closeAt(last, false)
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func clockLabel(ticks int) string {
	if ticks < 0 {
		ticks = 0
	}
	secs := ticks / Tickrate
	return strconv.Itoa(secs/60) + ":" + twoDigits(secs%60)
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func (v *zoneVisit) moment(rd *RoundRow, kills []int) *Moment {
	entry, exit := v.entry, v.exit
	kHere := 0
	for _, t := range kills {
		if t >= entry && t <= exit {
			kHere++
		}
	}
	clipStart := entry - zoneVisitClipLead
	if v.start != nil && clipStart < *v.start {
		clipStart = *v.start
	}
	clipEnd := min(exit+zoneVisitClipTail, entry+zoneVisitClipMax)
	if v.end != nil && clipEnd > *v.end {
		clipEnd = *v.end
	}
	attrs := roundCtx(rd, &entry, v.team, v.side)
	attrs["zone"] = v.zone
	attrs["duration"] = roundTo(float64(exit-entry)/Tickrate, 2)
	attrs["t_left"] = nil
	if v.freezeEnd != nil {
		attrs["t_left"] = roundTo(float64(exit-*v.freezeEnd)/Tickrate, 2)
	}
	attrs["died_here"] = v.died
	attrs["kills_here"] = kHere

	detail := ""
	if v.freezeEnd != nil {
		detail = clockLabel(entry-*v.freezeEnd) + "–" + clockLabel(exit-*v.freezeEnd) + " · "
	}
	detail += formatSecs1(roundTo(float64(exit-entry)/Tickrate, 2)) + " s"
	if kHere == 1 {
		detail += " · 1 kill"
	} else if kHere > 1 {
		detail += " · " + strconv.Itoa(kHere) + " kills"
	}
	if v.died {
		detail += " · died"
	}

	rn := v.roundN
	x, y, z := v.x, v.y, v.z
	tick, s, e := entry, clipStart, clipEnd
	return &Moment{
		Kind: "zone_visit", Round: &rn, Tick: &tick, StartTick: &s, EndTick: &e,
		Player: v.player, Side: v.side, Team: v.team,
		X: &x, Y: &y, Z: &z,
		Label: mapzones.Label(v.zone), Detail: detail, Attrs: attrs,
	}
}
