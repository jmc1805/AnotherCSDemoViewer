package main

import (
	"math"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/mapzones"
)

func TestPAvail(t *testing.T) {
	if pAvail(pathCallout, 0, false) != 1 || pAvail(pathHear, 1000, false) != 1 {
		t.Fatal("the generous end must always be 1")
	}
	if pAvail(pathHear, 0, true) != 0 {
		t.Fatal("realistic: nothing is actionable at the instant it happens")
	}
	prev := 0.0
	for dt := 1; dt < 64*5; dt++ {
		p := pAvail(pathCallout, dt, true)
		if p < prev {
			t.Fatalf("P_avail not monotonic at %d ticks", dt)
		}
		prev = p
	}
	// at each path's median, half the mass has arrived
	for _, path := range []latencyPath{pathHear, pathSee, pathCallout} {
		dt := int(math.Round(latencyMedian[path] * 64))
		if p := pAvail(path, dt, true); math.Abs(p-0.5) > 0.06 {
			t.Fatalf("path %d at its median: P = %.2f", path, p)
		}
	}
	// a callout is slower than your own ears
	if pAvail(pathCallout, 32, true) >= pAvail(pathHear, 32, true) {
		t.Fatal("0.5 s after a cue a callout must be less available than own hearing")
	}
	// the plan's worked case: 0.3 s after a teammate cue is mostly NOT
	// actionable on the realistic end
	if p := pAvail(pathCallout, 19, true); p > 0.2 {
		t.Fatalf("0.3 s after a callout-path cue: P = %.2f, want < 0.2", p)
	}
}

func TestBeliefGrowsWithTime(t *testing.T) {
	c := cue{posTick: 0, infoTick: 0, x: 0, y: 0}
	// 1 s later the enemy may be up to 250u away
	if _, _, rho, in := c.belief(64, 240, 0, 0); !in || math.Abs(rho-250) > 1e-9 {
		t.Fatalf("rho = %v, inside = %v", rho, in)
	}
	if _, _, _, in := c.belief(64, 260, 0, 0); in {
		t.Fatal("260u away after 1 s is further than anyone can run")
	}
	hear := cue{x: 0, y: 0, rho0: 50}
	if _, _, _, in := hear.belief(0, 45, 0, 0); !in {
		t.Fatal("localisation error widens a heard cue from the start")
	}
}

func TestZoneBelief(t *testing.T) {
	z := mapzones.Zone{Name: "BApps", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{400, 200, 128}}
	c := cue{zone: &z, posTick: 0, infoTick: 0}
	if _, _, _, in := c.belief(0, 399, 10, 50); !in {
		t.Fatal("anywhere inside the called zone is consistent with the callout")
	}
	if _, _, _, in := c.belief(0, 450, 10, 50); in {
		t.Fatal("outside the zone at the instant of the callout")
	}
	if _, _, _, in := c.belief(32, 450, 10, 50); !in {
		t.Fatal("half a second later they can have walked 50u out of it")
	}
	if _, _, _, in := c.belief(0, 200, 100, 600); in {
		t.Fatal("a callout names a floor: 600u above the zone is not in it")
	}
}

func TestInformativeness(t *testing.T) {
	if q := informativeness(0, 0, 1000, 0, 0); q != 1 {
		t.Fatalf("a point belief pins the enemy down: q = %v", q)
	}
	if q := informativeness(0, 0, 100, 0, 500); math.Abs(q-2*occMaxAngleDeg/360) > 1e-9 {
		t.Fatalf("a belief around the observer is no better than a full turn: q = %v", q)
	}
	near := informativeness(0, 0, 1000, 0, 100)
	far := informativeness(0, 0, 1000, 0, 400)
	if !(near > far && far > 0) {
		t.Fatalf("a wider belief is less informative: %v vs %v", near, far)
	}
}

func TestOldCueDoesNotExplainEverything(t *testing.T) {
	// The reason q exists: without it, a 9 s old cue's region covers the map
	// and would call every frame knowable.
	c := cue{posTick: 0, infoTick: 0, x: 0, y: 0}
	w := c.weight(9*64, 0, 0, 1000, 0, 0, false) // observer at the origin, enemy 1000u away
	if w > 0.1 {
		t.Fatalf("a 9 s old cue explains too much: weight %v", w)
	}
	fresh := c.weight(4, 0, -1000, 10, 0, 0, false)
	if fresh < 0.9 {
		t.Fatalf("a fresh point cue should explain the frame: weight %v", fresh)
	}
}

func TestRingSamplesAContinuingCue(t *testing.T) {
	var r cueRing
	for tick := 0; tick < 200; tick++ {
		r.add(cue{kind: cueSight, receiver: 7, infoTick: tick, posTick: tick})
	}
	if n := len(r.cs); n < 10 || n > 16 {
		t.Fatalf("200 frames of one sighting kept %d entries, want ~one per %d ticks", n, cueSampleTicks)
	}
	if r.cs[len(r.cs)-1].infoTick != 199 {
		t.Fatal("the latest instance must always be kept")
	}
	r.prune(199 + cueHorizonTicks - 50)
	for _, c := range r.cs {
		if 199+cueHorizonTicks-50-c.infoTick > cueHorizonTicks {
			t.Fatalf("pruned ring kept a cue from tick %d", c.infoTick)
		}
	}
}

func TestJudgeSoloVersusTeam(t *testing.T) {
	k := newKnowledge()
	const obs, mate, enemy = 1, 2, 9
	z := mapzones.Zone{Mins: [3]float64{900, -100, -50}, Maxs: [3]float64{1100, 100, 200}}
	// only the teammate heard the enemy, and called it out as a zone
	ringOf(k.callout, teamEnemy{3, enemy}).add(cue{kind: cueFootstep, path: pathCallout,
		posTick: 0, infoTick: 0, zone: &z, receiver: mate})
	v := k.judge(obs, 3, enemy, 128, 0, 0, 1000, 0, 0)
	if v.soloGen != 0 {
		t.Fatalf("solo must not know what only a teammate heard: %v", v.soloGen)
	}
	if v.teamGen <= 0 {
		t.Fatal("team view should credit the callout")
	}
	if v.teamReal >= v.teamGen {
		t.Fatal("the realistic end discounts the callout by its latency")
	}
	if v.best == nil || v.best.receiver != mate {
		t.Fatal("explained_by should name the teammate")
	}
	// the observer's own cue is not double-counted through the callout ring
	ringOf(k.callout, teamEnemy{3, 10}).add(cue{kind: cueSight, path: pathCallout, zone: &z, receiver: obs})
	if v := k.judge(obs, 3, 10, 5, 0, 0, 1000, 0, 0); v.teamGen != 0 {
		t.Fatal("the observer's own callout must be skipped in the team ring")
	}
	// radar: a teammate's sighting reaches the observer without anyone speaking
	ringOf(k.radar, teamEnemy{3, 11}).add(cue{kind: cueRadar, path: pathSee, receiver: mate, x: 1000, y: 0, solo: true})
	if v := k.judge(obs, 3, 11, 2, 0, 0, 1000, 0, 0); v.soloGen < 0.9 {
		t.Fatalf("radar is solo information: %v", v.soloGen)
	}
}

func TestFreshestCallout(t *testing.T) {
	k := newKnowledge()
	r := ringOf(k.callout, teamEnemy{3, 9})
	r.add(cue{kind: cueGunshot, receiver: 2, infoTick: 10, posTick: 10, x: 0})
	r.add(cue{kind: cueFootstep, receiver: 1, infoTick: 50, posTick: 50, x: 0}) // the observer's own
	age, ok := k.freshestCallout(1, 3, 9, 60, 5, 0, 0)
	if !ok || age != 50 {
		t.Fatalf("freshest teammate cue age = %d (%v), want 50 (own cue skipped)", age, ok)
	}
}
