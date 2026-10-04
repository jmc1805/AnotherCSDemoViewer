package moments

// Shared fixture helpers, ported from test/moments_test.py's module-level
// fixture builders (kill(), make_match(), build(), kinds(), META) - kept
// in their own file since both moments_test.go (this phase) and a future
// query package's tests will want the identical corpus-building shape.

var ctRoster = []string{"a1", "a2", "a3", "a4", "a5"}
var tRoster = []string{"b1", "b2", "b3", "b4", "b5"}

const tr = 64 // TR in the Python fixture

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

// mkKill mirrors test/moments_test.py's kill(tick, rnd, atk, vic, **kw).
func mkKill(tick, rnd int, atk, vic string, opts ...func(*Kill)) Kill {
	atkSide, vicSide := "t", "t"
	if isCTName(atk) {
		atkSide = "ct"
	}
	if isCTName(vic) {
		vicSide = "ct"
	}
	k := Kill{
		Tick: ip(tick), RoundNum: ip(rnd), AttackerName: atk, AttackerSide: atkSide,
		VictimName: vic, VictimSide: vicSide, Weapon: "weapon_ak47", Headshot: false,
	}
	for _, opt := range opts {
		opt(&k)
	}
	return k
}

func optHeadshot(k *Kill)     { k.Headshot = true }
func optSuicide(k *Kill)      { k.Suicide = true }
func optThroughSmoke(k *Kill) { k.ThroughSmoke = true }
func optWeapon(w string) func(*Kill) {
	return func(k *Kill) { k.Weapon = w }
}
func optAssister(name string) func(*Kill) {
	return func(k *Kill) { k.AssisterName = name }
}
func optAttackerXYZ(x, y, z float64) func(*Kill) {
	return func(k *Kill) { k.AttackerX, k.AttackerY, k.AttackerZ = fp(x), fp(y), fp(z) }
}
func optVictimXYZ(x, y, z float64) func(*Kill) {
	return func(k *Kill) { k.VictimX, k.VictimY, k.VictimZ = fp(x), fp(y), fp(z) }
}
func optVictimXY(x, y float64) func(*Kill) {
	return func(k *Kill) { k.VictimX, k.VictimY = fp(x), fp(y) }
}

// defaultRound mirrors make_match()'s default single-round fixture.
func defaultRound() Round {
	return Round{
		RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(100 * tr),
		Winner: "ct", Reason: "ct_killed",
		Economy: &Economy{CTEquip: ip(25000), TEquip: ip(22000)},
	}
}

// newMatch mirrors test/moments_test.py's make_match(): builds a complete
// 5v5 match with every player present in shots[] whether or not they ever
// traded a kill - see roster_side_map's doc comment for why that matters.
func newMatch(kills []Kill, rounds []Round) *MatchData {
	if rounds == nil {
		rounds = []Round{defaultRound()}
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
	var shots []Shot
	for _, n := range append(append([]string{}, ctRoster...), tRoster...) {
		side := "t"
		if isCTName(n) {
			side = "ct"
		}
		shots = append(shots, Shot{Tick: ip(shotTick), RoundNum: ip(r0), PlayerName: n, PlayerSide: side})
	}
	return &MatchData{MapName: "de_dust2", Rounds: rounds, Kills: kills, Shots: shots}
}

func testMeta() Meta {
	epoch := int64(1767268800)
	return Meta{
		File: "de_dust_20260101_1200_mm.json", Stem: "de_dust_20260101_1200_mm",
		Map: "de_dust", Mode: "mm", PlayedEpoch: &epoch,
		PlayedLabel: "2026-01-01 12:00", Demo: "x.dem",
	}
}

// build mirrors test/moments_test.py's build(kills, rounds, **extra) for
// the common case (no extra fields) - callers needing blind/smokes/etc.
// call newMatch() + BuildMatchIndex() directly instead.
func build(kills []Kill, rounds ...Round) *Index {
	var r []Round
	if len(rounds) > 0 {
		r = rounds
	}
	return BuildMatchIndex(newMatch(kills, r), testMeta(), nil)
}

func kinds(idx *Index, kind string) []*Moment {
	var out []*Moment
	for _, m := range idx.Moments {
		if m.Kind == kind {
			out = append(out, m)
		}
	}
	return out
}
