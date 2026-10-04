package query

// Fixture helpers ported from test/moments_test.py's module-level
// fixtures (kill(), make_match(), META, corpus()) - duplicated here rather
// than shared with internal/analysis/moments's own test-only helpers,
// since Go test helpers aren't importable across packages. Every tick and
// field is copied from the Python source.

import "github.com/cs2viewer/demoinfocs/internal/analysis/moments"

var ctRoster = []string{"a1", "a2", "a3", "a4", "a5"}
var tRoster = []string{"b1", "b2", "b3", "b4", "b5"}

const tr = 64

func isCTName(name string) bool {
	for _, n := range ctRoster {
		if n == name {
			return true
		}
	}
	return false
}

func ip(n int) *int         { return &n }
func fp(f float64) *float64 { return &f }

func mkKill(tick, rnd int, atk, vic string, opts ...func(*moments.Kill)) moments.Kill {
	atkSide, vicSide := "t", "t"
	if isCTName(atk) {
		atkSide = "ct"
	}
	if isCTName(vic) {
		vicSide = "ct"
	}
	k := moments.Kill{
		Tick: ip(tick), RoundNum: ip(rnd), AttackerName: atk, AttackerSide: atkSide,
		VictimName: vic, VictimSide: vicSide, Weapon: "weapon_ak47", Headshot: false,
	}
	for _, opt := range opts {
		opt(&k)
	}
	return k
}

func optHeadshot(k *moments.Kill)     { k.Headshot = true }
func optThroughSmoke(k *moments.Kill) { k.ThroughSmoke = true }
func optAssister(name string) func(*moments.Kill) {
	return func(k *moments.Kill) { k.AssisterName = name }
}
func optWeapon(w string) func(*moments.Kill) {
	return func(k *moments.Kill) { k.Weapon = w }
}

func defaultRound() moments.Round {
	return moments.Round{
		RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(100 * tr),
		Winner: "ct", Reason: "ct_killed",
		Economy: &moments.Economy{CTEquip: ip(25000), TEquip: ip(22000)},
	}
}

func newMatch(kills []moments.Kill, rounds []moments.Round) *moments.MatchData {
	if rounds == nil {
		rounds = []moments.Round{defaultRound()}
	}
	r0 := 0
	if rounds[0].RoundNum != nil {
		r0 = *rounds[0].RoundNum
	}
	freezeEnd := 0
	if rounds[0].FreezeEnd != nil {
		freezeEnd = *rounds[0].FreezeEnd
	}
	shotTick := freezeEnd + 1
	var shots []moments.Shot
	for _, n := range append(append([]string{}, ctRoster...), tRoster...) {
		side := "t"
		if isCTName(n) {
			side = "ct"
		}
		shots = append(shots, moments.Shot{Tick: ip(shotTick), RoundNum: ip(r0), PlayerName: n, PlayerSide: side})
	}
	return &moments.MatchData{MapName: "de_dust2", Rounds: rounds, Kills: kills, Shots: shots}
}

func testMeta() moments.Meta {
	epoch := int64(1767268800)
	return moments.Meta{
		File: "de_dust_20260101_1200_mm.json", Stem: "de_dust_20260101_1200_mm",
		Map: "de_dust", Mode: "mm", PlayedEpoch: &epoch,
		PlayedLabel: "2026-01-01 12:00", Demo: "x.dem",
	}
}

func build(kills []moments.Kill, rounds ...moments.Round) *moments.Index {
	var r []moments.Round
	if len(rounds) > 0 {
		r = rounds
	}
	return moments.BuildMatchIndex(newMatch(kills, r), testMeta(), nil)
}

// corpus mirrors test/moments_test.py's corpus().
func corpus() []*moments.Index {
	rounds := []moments.Round{{
		RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(200 * tr),
		Winner: "ct", Reason: "ct_killed", BombPlant: ip(60 * tr), BombSite: "bombsite_a",
		Economy: &moments.Economy{CTEquip: ip(25000), TEquip: ip(1000)},
	}}
	kills := []moments.Kill{
		mkKill(25*tr, 1, "a1", "b1", optHeadshot, optWeapon("weapon_awp")),
		mkKill(30*tr, 1, "a2", "b2", optWeapon("weapon_ak47"), optThroughSmoke),
		mkKill(70*tr, 1, "b3", "a1", optWeapon("weapon_deagle")),
	}
	return []*moments.Index{build(kills, rounds...)}
}

// coordsCorpus mirrors test/moments_test.py's coords_corpus() - the same
// fixture with kill coordinates, as a post-2026-08-19 parse emits them.
func coordsCorpus() []*moments.Index {
	rounds := []moments.Round{{
		RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(200 * tr),
		Winner: "ct", Reason: "ct_killed",
		Economy: &moments.Economy{CTEquip: ip(25000), TEquip: ip(1000)},
	}}
	xyz := func(k *moments.Kill, ax, ay, vx, vy float64) {
		k.AttackerX, k.AttackerY = fp(ax), fp(ay)
		k.VictimX, k.VictimY = fp(vx), fp(vy)
	}
	k1 := mkKill(25*tr, 1, "a1", "b1")
	xyz(&k1, 100.0, -200.0, 150.0, -250.0)
	k2 := mkKill(30*tr, 1, "a2", "b2")
	xyz(&k2, -300.0, 400.0, -320.0, 420.0)
	k3 := mkKill(70*tr, 1, "b3", "a1")
	xyz(&k3, 0.0, 0.0, 10.0, 10.0)
	return []*moments.Index{build([]moments.Kill{k1, k2, k3}, rounds...)}
}

func run(spec *Spec) *Result {
	r, err := Evaluate(spec, corpus())
	if err != nil {
		panic(err)
	}
	return r
}
