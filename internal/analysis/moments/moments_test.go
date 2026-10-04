package moments

// Ported literally from test/moments_test.py's moments-only sections (the
// query-engine tests in that same file belong to the future
// internal/analysis/query package and are not duplicated here). Every
// fixture, tick and expected value is copied from the Python source, per
// GO_MIGRATION.md §5's "the Python test is the oracle" rule.

import "testing"

// ── attrs accessors (test-only helpers over map[string]any) ────────────────

func ab(m *Moment, key string) bool {
	v, _ := m.Attrs[key].(bool)
	return v
}
func abPtr(m *Moment, key string) (bool, bool) {
	v := m.Attrs[key]
	if v == nil {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}
func as(m *Moment, key string) string {
	v, _ := m.Attrs[key].(string)
	return v
}
func aiv(m *Moment, key string) int {
	v := m.Attrs[key]
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	}
	return 0
}
func af(m *Moment, key string) float64 {
	v, _ := m.Attrs[key].(float64)
	return v
}
func aStrs(m *Moment, key string) []string {
	v, _ := m.Attrs[key].([]string)
	return v
}
func aNil(m *Moment, key string) bool {
	return m.Attrs[key] == nil
}

func eqStr(t *testing.T, got, want, msg string) {
	t.Helper()
	if got != want {
		t.Errorf("%s (got %q, want %q)", msg, got, want)
	}
}
func eqInt(t *testing.T, got, want int, msg string) {
	t.Helper()
	if got != want {
		t.Errorf("%s (got %d, want %d)", msg, got, want)
	}
}
func eqFloat(t *testing.T, got, want float64, msg string) {
	t.Helper()
	if got != want {
		t.Errorf("%s (got %v, want %v)", msg, got, want)
	}
}
func ok(t *testing.T, cond bool, msg string) {
	t.Helper()
	if !cond {
		t.Error(msg)
	}
}

// ── weapon classification ───────────────────────────────────────────────────

func TestWeaponClass(t *testing.T) {
	eqStr(t, weaponClass("weapon_ak47"), "rifle", "AK is a rifle")
	eqStr(t, weaponClass("weapon_awp"), "sniper", "AWP is a sniper")
	eqStr(t, weaponClass("weapon_m4a1_silencer"), "rifle", "M4A1-S is a rifle")
	eqStr(t, weaponClass("weapon_knife_karambit"), "knife", "any knife variant is a knife")
	eqStr(t, weaponClass("weapon_bayonet"), "knife", "bayonet is a knife")
	eqStr(t, weaponClass("weapon_brandnewgun"), "other", "an unknown weapon gets its own bucket")
	eqStr(t, weaponClass(""), "other", "missing weapon does not crash")
	eqStr(t, weaponLabel("weapon_m4a1_silencer"), "M4A1-S", "readable weapon label")
	eqStr(t, weaponLabel("weapon_ak47"), "AK-47", "readable AK label")
}

// ── buy classification ──────────────────────────────────────────────────────

func TestClassifyBuy(t *testing.T) {
	eqStr(t, classifyBuy(ip(0), 1), "pistol", "round 1 is a pistol round by definition")
	eqStr(t, classifyBuy(ip(25000), 13), "pistol", "round 13 is a pistol round even with money")
	eqStr(t, classifyBuy(ip(1200), 5), "eco", "cheap buy is an eco")
	eqStr(t, classifyBuy(ip(8000), 5), "force", "mid buy is a force")
	eqStr(t, classifyBuy(ip(25000), 5), "full", "expensive buy is a full buy")
	eqStr(t, classifyBuy(nil, 5), "", "missing economy stays unknown, not eco")
}

// ── round lookup ─────────────────────────────────────────────────────────────

func TestRoundLookup(t *testing.T) {
	rounds := []Round{{RoundNum: ip(1), Start: ip(0)}, {RoundNum: ip(2), Start: ip(1000)}, {RoundNum: ip(3), Start: ip(2000)}}
	lk := RoundLookup(rounds)
	req := func(tick *int) int {
		r := lk(tick)
		if r == nil {
			return -999
		}
		return *r
	}
	eqInt(t, req(ip(0)), 1, "exact round start")
	eqInt(t, req(ip(999)), 1, "just before the next round")
	eqInt(t, req(ip(1000)), 2, "next round start is the next round")
	eqInt(t, req(ip(5000)), 3, "after the last start stays in the last round")
	if r := lk(nil); r != nil {
		t.Error("no tick, no round")
	}
	if r := RoundLookup(nil)(ip(5)); r != nil {
		t.Error("no rounds at all is not a crash")
	}
}

// ── every kill becomes two rows ─────────────────────────────────────────────

func TestKillAndDeathRows(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1")})
	k, d := kinds(idx, "kill"), kinds(idx, "death")
	eqInt(t, len(k), 1, "one kill row")
	eqInt(t, len(d), 1, "one death row")
	eqStr(t, k[0].Player, "a1", "kill row subject is the attacker")
	eqStr(t, k[0].Other, "b1", "kill row other is the victim")
	eqStr(t, d[0].Player, "b1", "death row subject is the victim")
	eqStr(t, d[0].Other, "a1", "death row other is the killer")
	eqInt(t, k[0].Team, 1, "attacker is team 1")
	eqInt(t, d[0].Team, 2, "victim is team 2")
	ok(t, *k[0].StartTick < *k[0].Tick && *k[0].Tick < *k[0].EndTick, "clip window brackets the moment")
}

func TestSuicideMakesNoKillRow(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "a1", optSuicide)})
	eqInt(t, len(kinds(idx, "kill")), 0, "a suicide is nobody's kill")
	eqInt(t, len(kinds(idx, "death")), 1, "a suicide is still a death")
}

// ── alive counts / man advantage ─────────────────────────────────────────────

func TestAliveCountsAreBeforeTheKill(t *testing.T) {
	idx := build([]Kill{
		mkKill(30*tr, 1, "a1", "b1"), mkKill(31*tr, 1, "a1", "b2"), mkKill(32*tr, 1, "b3", "a1"),
	})
	k := kinds(idx, "kill")
	eqStr(t, as(k[0], "situation"), "5v5", "first kill happens at 5v5")
	eqStr(t, as(k[1], "situation"), "5v4", "second kill happens after one T died")
	eqInt(t, aiv(k[1], "man_adv"), 1, "attacker was a man up")
	eqStr(t, as(k[2], "situation"), "3v5", "the T killer sees it from their own side")
	eqInt(t, aiv(k[2], "man_adv"), -2, "man advantage is signed for the subject")
	d := kinds(idx, "death")
	eqStr(t, as(d[0], "situation"), "5v5", "the victim sees the same moment from their side, also before the kill")
}

func TestManAdvantageIsPerSubject(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1"), mkKill(31*tr, 1, "a2", "b2"), mkKill(32*tr, 1, "a3", "b3")})
	k := kinds(idx, "kill")[2]
	var d *Moment
	for _, m := range kinds(idx, "death") {
		if *m.Tick == 32*tr {
			d = m
			break
		}
	}
	eqInt(t, aiv(k, "man_adv"), 2, "CT killer was two men up")
	eqInt(t, aiv(d, "man_adv"), -2, "the T victim was two men down at the same instant")
}

// ── opening duel ─────────────────────────────────────────────────────────────

func TestOpeningDuel(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1"), mkKill(40*tr, 1, "a2", "b2")})
	k := kinds(idx, "kill")
	ok(t, ab(k[0], "opening"), "first kill of the round is the opening duel")
	ok(t, !ab(k[1], "opening"), "the second kill is not")
	d := kinds(idx, "death")
	ok(t, ab(d[0], "opening"), "the opening duel is also the victim's row")
}

// ── trades ───────────────────────────────────────────────────────────────────

func TestTradeWithinWindow(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})
	k := kinds(idx, "kill")
	ok(t, !ab(k[0], "trade"), "the first kill of an exchange is not a trade")
	ok(t, ab(k[1], "trade"), "killing your teammate's killer within 5s is a trade")
}

func TestTradeOutsideWindowIsNotATrade(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(40*tr, 1, "a2", "b1")})
	ok(t, !ab(kinds(idx, "kill")[1], "trade"), "10s later is revenge, not a trade")
}

func TestTradeRequiresTheSameKiller(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(31*tr, 1, "a2", "b2")})
	ok(t, !ab(kinds(idx, "kill")[1], "trade"), "killing someone else in the window does not trade the death")
}

// ── clutches ─────────────────────────────────────────────────────────────────

func TestClutchAttemptRecordedForTheLoserToo(t *testing.T) {
	var kills []Kill
	for i := 0; i < 4; i++ {
		kills = append(kills, mkKill((30+i)*tr, 1, tRoster[i], ctRoster[i]))
	}
	rounds := []Round{{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(100 * tr), Winner: "t", Reason: "t_killed"}}
	idx := build(kills, rounds...)
	cl := kinds(idx, "clutch")
	eqInt(t, len(cl), 1, "one clutch attempt")
	eqStr(t, cl[0].Player, "a5", "the last man alive is the clutcher")
	eqInt(t, aiv(cl[0], "clutch_n"), 5, "faced all five opponents")
	won, _ := abPtr(cl[0], "won")
	ok(t, !won, "a lost clutch is still recorded")
}

func TestClutchNeedsAFullRosterNotJustWhoAppears(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(31*tr, 1, "b1", "a2")})
	eqInt(t, len(kinds(idx, "clutch")), 0, "three CTs are still alive - nobody is clutching")
}

func TestOneVOneRecordsBothPlayers(t *testing.T) {
	var kills []Kill
	tt := 30
	for i := 0; i < 4; i++ {
		kills = append(kills, mkKill(tt*tr, 1, tRoster[i], ctRoster[i]))
		tt++
	}
	for i := 0; i < 4; i++ {
		kills = append(kills, mkKill(tt*tr, 1, "a5", tRoster[i]))
		tt++
	}
	rounds := []Round{{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(100 * tr), Winner: "ct", Reason: "ct_killed"}}
	idx := build(kills, rounds...)
	cl := kinds(idx, "clutch")
	if len(cl) != 2 {
		t.Fatalf("expected 2 clutch attempts, got %d", len(cl))
	}
	won := map[string]bool{}
	wonOk := map[string]bool{}
	for _, c := range cl {
		w, has := abPtr(c, "won")
		won[c.Player] = w
		wonOk[c.Player] = has
	}
	ok(t, wonOk["a5"] && won["a5"], "the CT clutcher won")
	ok(t, wonOk["b5"] && !won["b5"], "the T clutcher lost")
}

// ── multikills ───────────────────────────────────────────────────────────────

func TestMultikill(t *testing.T) {
	var kills []Kill
	for i := 0; i < 3; i++ {
		kills = append(kills, mkKill((30+i)*tr, 1, "a1", tRoster[i]))
	}
	idx := build(kills)
	mk := kinds(idx, "multikill")
	eqInt(t, len(mk), 1, "one multikill")
	eqStr(t, mk[0].Label, "3K", "three kills is a 3K")
	eqStr(t, mk[0].Player, "a1", "credited to the player")
	ok(t, *mk[0].StartTick <= *kills[0].Tick, "the clip spans the whole sequence, not just the last kill")
	ok(t, *mk[0].EndTick >= *kills[len(kills)-1].Tick, "and runs past the final kill")
	ks := kinds(idx, "kill")
	want := []int{1, 2, 3}
	for i, k := range ks {
		eqInt(t, aiv(k, "multikill_n"), want[i], "each kill knows which number in the round it was")
	}
}

func TestSingleKillIsNotAMultikill(t *testing.T) {
	eqInt(t, len(kinds(build([]Kill{mkKill(30*tr, 1, "a1", "b1")}), "multikill")), 0, "one kill is not a multikill")
}

func TestAce(t *testing.T) {
	var kills []Kill
	for i := 0; i < 5; i++ {
		kills = append(kills, mkKill((30+i)*tr, 1, "a1", tRoster[i]))
	}
	eqStr(t, kinds(build(kills), "multikill")[0].Label, "ACE", "five kills is an ace")
}

// ── round context ────────────────────────────────────────────────────────────

func TestRoundPhaseAndTiming(t *testing.T) {
	rounds := []Round{{
		RoundNum: ip(5), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(200 * tr),
		Winner: "ct", Reason: "bomb_defused", BombPlant: ip(60 * tr), BombSite: "bombsite_a",
		Economy: &Economy{CTEquip: ip(25000), TEquip: ip(3000)},
	}}
	idx := build([]Kill{
		mkKill(25*tr, 5, "a1", "b1"),
		mkKill(40*tr, 5, "a1", "b2"),
		mkKill(70*tr, 5, "a1", "b3"),
	}, rounds...)
	k := kinds(idx, "kill")
	eqFloat(t, af(k[0], "t_into_round"), 5.0, "seconds measured from freeze-time end")
	eqStr(t, as(k[0], "round_phase"), "early", "first 15s is early")
	eqStr(t, as(k[1], "round_phase"), "mid", "after that is mid")
	eqStr(t, as(k[2], "round_phase"), "postplant", "after the plant is post-plant")
	ok(t, !ab(k[0], "bomb_planted"), "bomb not down yet")
	ok(t, ab(k[2], "bomb_planted"), "bomb down")
	eqFloat(t, af(k[2], "t_since_plant"), 10.0, "seconds since the plant")
	eqStr(t, as(k[0], "bomb_site"), "A", "bombsite_a normalises to A")
	eqStr(t, siteLabel("not_planted"), "", "'not_planted' is not a site")
	eqStr(t, siteLabel("bombsite_b"), "B", "bombsite_b normalises to B")
	eqStr(t, siteLabel(""), "", "no site is no site")
	eqStr(t, as(k[0], "buy_self"), "full", "CT full buy from their own economy")
	eqStr(t, as(k[0], "buy_enemy"), "eco", "and the enemy eco from theirs")
	ok(t, ab(k[0], "won_round"), "CT won, so the CT subject won the round")
	d := kinds(idx, "death")[0]
	ok(t, !ab(d, "won_round"), "the T victim did not")
}

func TestHalftimeSwapKeepsTeamIdentity(t *testing.T) {
	rounds := []Round{
		{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(10), End: ip(1000), Winner: "ct", Reason: "ct_killed"},
		{RoundNum: ip(13), Start: ip(2000), FreezeEnd: ip(2010), End: ip(3000), Winner: "ct", Reason: "ct_killed"},
	}
	k1 := Kill{Tick: ip(500), RoundNum: ip(1), AttackerName: "a1", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", Weapon: "weapon_ak47"}
	k2 := Kill{Tick: ip(2500), RoundNum: ip(13), AttackerName: "a1", AttackerSide: "t", VictimName: "b1", VictimSide: "ct", Weapon: "weapon_ak47"}
	idx := BuildMatchIndex(newMatch([]Kill{k1, k2}, rounds), testMeta(), nil)
	k := kinds(idx, "kill")
	eqInt(t, k[0].Team, 1, "a1 stays team 1 across the swap (round 1)")
	eqInt(t, k[1].Team, 1, "a1 stays team 1 across the swap (round 13)")
	eqStr(t, k[0].Side, "ct", "but their literal side flips (round 1)")
	eqStr(t, k[1].Side, "t", "but their literal side flips (round 13)")
	eqInt(t, aiv(k[0], "half"), 1, "half 1")
	eqInt(t, aiv(k[1], "half"), 2, "half 2")
	won, _ := abPtr(k[1], "won_round")
	ok(t, !won, "a1 (team 1) lost round 13")
}

func TestRoundMoments(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1")})
	r := kinds(idx, "round")
	eqInt(t, len(r), 1, "one round moment per round")
	eqStr(t, as(r[0], "buy_ct"), "pistol", "round 1 is a pistol round whatever the economy says")

	rounds := []Round{{
		RoundNum: ip(5), Start: ip(0), FreezeEnd: ip(20 * tr), End: ip(100 * tr),
		Winner: "ct", Reason: "ct_killed", Economy: &Economy{CTEquip: ip(25000), TEquip: ip(1000)},
	}}
	live := build([]Kill{mkKill(30*tr, 5, "a1", "b1")}, rounds...)
	rr := kinds(live, "round")[0]
	eqStr(t, as(rr, "buy_ct"), "full", "round row carries both buys (ct)")
	eqStr(t, as(rr, "buy_t"), "eco", "round row carries both buys (t)")
}

// ── utility ──────────────────────────────────────────────────────────────────

func TestFlashEffectJoin(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Flashes = []UtilEvent{{Tick: ip(25 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a1"}}
	data.Blind = []Blind{
		{Tick: ip(25*tr + 2), AttackerName: "a1", VictimName: "b1", VictimSide: "t", BlindDuration: 3.5},
		{Tick: ip(25*tr + 3), AttackerName: "a1", VictimName: "b2", VictimSide: "t", BlindDuration: 1.5},
		{Tick: ip(25*tr + 4), AttackerName: "a1", VictimName: "a2", VictimSide: "ct", BlindDuration: 2.0},
	}
	f := kinds(BuildMatchIndex(data, testMeta(), nil), "flash")[0]
	eqInt(t, aiv(f, "enemies_flashed"), 2, "two enemies blinded")
	eqInt(t, aiv(f, "friends_flashed"), 1, "one teammate blinded")
	eqFloat(t, af(f, "blind_time"), 5.0, "enemy blind time is summed")
	eqFloat(t, af(f, "friendly_blind_time"), 2.0, "teammate blind time is kept apart")
	ok(t, contains(f.Detail, "2 enemies blinded"), "detail reads naturally")
}

func TestUtilityEffectCountersAlwaysExist(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Flashes = []UtilEvent{{Tick: ip(25 * tr), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	data.HE = []UtilEvent{{Tick: ip(26 * tr), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	f := kinds(idx, "flash")[0]
	eqInt(t, aiv(f, "enemies_flashed"), 0, "no enemies blinded reads as 0")
	eqInt(t, aiv(f, "friends_flashed"), 0, "no teammates blinded reads as 0")
	h := kinds(idx, "he")[0]
	eqInt(t, aiv(h, "damage"), 0, "an HE that hit nothing reads as 0 damage")
	eqInt(t, aiv(h, "team_damage"), 0, "and 0 team damage")
}

func TestHeDamageJoin(t *testing.T) {
	data := newMatch([]Kill{mkKill(90*tr, 1, "a1", "b1")}, nil)
	data.HE = []UtilEvent{{Tick: ip(30 * tr), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	data.Damage = []Damage{
		{Tick: ip(30*tr + 1), RoundNum: ip(1), AttackerName: "a1", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", DmgHealth: ip(40), Weapon: "hegrenade"},
		{Tick: ip(30*tr + 2), RoundNum: ip(1), AttackerName: "a1", AttackerSide: "ct", VictimName: "a2", VictimSide: "ct", DmgHealth: ip(15), Weapon: "hegrenade"},
		{Tick: ip(30*tr + 3), RoundNum: ip(1), AttackerName: "a1", AttackerSide: "ct", VictimName: "b2", VictimSide: "t", DmgHealth: ip(20), Weapon: "weapon_ak47"},
	}
	h := kinds(BuildMatchIndex(data, testMeta(), nil), "he")[0]
	eqInt(t, aiv(h, "damage"), 40, "enemy grenade damage counted")
	eqInt(t, aiv(h, "team_damage"), 15, "team damage kept separate")
	eqInt(t, aiv(h, "enemies_hit"), 1, "one enemy hit")
}

func TestUtilityWithoutRoundNumIsBucketedByTick(t *testing.T) {
	rounds := []Round{
		{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(10), End: ip(1000), Winner: "ct", Reason: "x"},
		{RoundNum: ip(2), Start: ip(2000), FreezeEnd: ip(2010), End: ip(3000), Winner: "t", Reason: "x"},
	}
	data := newMatch(nil, rounds)
	data.Smokes = []UtilEvent{{StartTick: ip(2500), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	s := kinds(BuildMatchIndex(data, testMeta(), nil), "smoke")[0]
	eqInt(t, *s.Round, 2, "a smoke with no round_num lands in the round its tick is in")
}

// Without a window a row has no preview and no record button - which every
// utility row lacked, so a whole Find unit showed neither.
func TestUtilityRowsCarryAClipWindow(t *testing.T) {
	rounds := []Round{
		{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(10), End: ip(1000), Winner: "ct", Reason: "x"},
	}
	data := newMatch(nil, rounds)
	data.Smokes = []UtilEvent{{StartTick: ip(500), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	data.Flashes = []UtilEvent{{Tick: ip(990), X: fp(0), Y: fp(0), ThrowerName: "a1"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	s := kinds(idx, "smoke")[0]
	ok(t, s.StartTick != nil && s.EndTick != nil, "a smoke row has a clip window")
	eqInt(t, *s.StartTick, 500-224, "the lead-in is a kill's, covering the throw")
	eqInt(t, *s.EndTick, 500+utilityAfterTicks, "the tail runs long enough to show the bloom")
	f := kinds(idx, "flash")[0]
	eqInt(t, *f.EndTick, 1000+clipAfterTicks, "a flash at the buzzer stops at the round end's overrun")
}

func TestParserRoundNumWinsOverTheTickLookup(t *testing.T) {
	rounds := []Round{
		{RoundNum: ip(1), Start: ip(0), FreezeEnd: ip(10), End: ip(1000), Winner: "ct", Reason: "x"},
		{RoundNum: ip(2), Start: ip(2000), FreezeEnd: ip(2010), End: ip(3000), Winner: "t", Reason: "x"},
	}
	data := newMatch(nil, rounds)
	data.Smokes = []UtilEvent{{StartTick: ip(2500), X: fp(0), Y: fp(0), ThrowerName: "a1", RoundNum: ip(1)}}
	s := kinds(BuildMatchIndex(data, testMeta(), nil), "smoke")[0]
	eqInt(t, *s.Round, 1, "the parser's own round_num is trusted when present")
}

// ── index header ─────────────────────────────────────────────────────────────

func TestHeaderTakesModeAndDateFromMetaNotTheJson(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqStr(t, idx.Mode, "mm", "mode comes from the filename metadata")
	if idx.PlayedEpoch == nil || *idx.PlayedEpoch != *testMeta().PlayedEpoch {
		t.Error("played_epoch should come from meta")
	}
	eqStr(t, idx.Map, "de_dust2", "map comes from the match document, canonicalised")
	eqStr(t, idx.MapKey, "de_dust2", "map_key comes from the filename, canonicalised")
	eqInt(t, idx.V, MomentsSchema, "schema version stamped for cache invalidation")
}

func TestCapsReportMissingKillCoordinates(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1")})
	ok(t, !idx.Caps.KillCoords, "old data cannot answer positional queries")
	idx2 := build([]Kill{mkKill(30*tr, 1, "a1", "b1", optVictimXY(100.0, 200.0))})
	ok(t, idx2.Caps.KillCoords, "re-parsed data can")
}

func TestEmptyMatchDoesNotCrash(t *testing.T) {
	idx := BuildMatchIndex(&MatchData{MapName: "de_dust2"}, testMeta(), nil)
	eqInt(t, len(idx.Moments), 0, "a match with nothing in it indexes to nothing")
}

// ── kill distance ────────────────────────────────────────────────────────────

func TestDistanceIsComputedFromTheCoordinates(t *testing.T) {
	k := mkKill(30*tr, 1, "a1", "b1", optAttackerXYZ(0, 0, 0), optVictimXYZ(3, 4, 0))
	idx := build([]Kill{k})
	eqFloat(t, af(kinds(idx, "kill")[0], "distance"), 5.0, "3-4-5 triangle")
}

func TestDistanceIsThreeDimensional(t *testing.T) {
	k := mkKill(30*tr, 1, "a1", "b1", optAttackerXYZ(0, 0, 0), optVictimXYZ(0, 3, 4))
	eqFloat(t, af(kinds(build([]Kill{k}), "kill")[0], "distance"), 5.0, "a height difference counts")
}

func TestDistanceIsAbsentNotZeroOnAnOldParse(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1")})
	ok(t, aNil(kinds(idx, "kill")[0], "distance"), "no coordinates means not measured")
	ok(t, !idx.Caps.KillCoords, "and the cap says so")
}

// ── the forward-looking trade ────────────────────────────────────────────────

func TestDeathRowKnowsItWasTraded(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})
	deaths := map[string]*Moment{}
	for _, d := range kinds(idx, "death") {
		deaths[d.Player] = d
	}
	ok(t, ab(deaths["a1"], "traded"), "a1 was avenged")
	eqStr(t, as(deaths["a1"], "traded_by"), "a2", "by a2")
	eqFloat(t, af(deaths["a1"], "traded_latency"), 2.0, "two seconds later")
	ok(t, !ab(deaths["b1"], "traded"), "b1 was not avenged by anyone")
}

func TestTradeStaysAPropertyOfTheKillOnBothRows(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})
	var avengingKill, victimRow *Moment
	for _, k := range kinds(idx, "kill") {
		if *k.Tick == 32*tr {
			avengingKill = k
		}
	}
	for _, d := range kinds(idx, "death") {
		if *d.Tick == 32*tr {
			victimRow = d
		}
	}
	ok(t, ab(avengingKill, "trade"), "the kill was a trade")
	ok(t, ab(victimRow, "trade"), "and it still was, seen from the victim")
	ok(t, !ab(victimRow, "traded"), "but b1 was not themselves avenged")
}

func TestADeathOutsideTheWindowIsNotTraded(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(40*tr, 1, "a2", "b1")})
	deaths := map[string]*Moment{}
	for _, d := range kinds(idx, "death") {
		deaths[d.Player] = d
	}
	ok(t, !ab(deaths["a1"], "traded"), "10s later is not a trade")
}

func TestATeammateKillingSomeoneElseIsNotATrade(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(31*tr, 1, "a2", "b2")})
	deaths := map[string]*Moment{}
	for _, d := range kinds(idx, "death") {
		deaths[d.Player] = d
	}
	ok(t, !ab(deaths["a1"], "traded"), "the killer has to be the one who dies")
}

// ── trade moments ────────────────────────────────────────────────────────────

func TestTradeRowNamesTheFallenTeammate(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "b1", "a1"), mkKill(32*tr, 1, "a2", "b1")})
	rows := kinds(idx, "trade")
	eqInt(t, len(rows), 1, "one trade")
	tRow := rows[0]
	eqStr(t, tRow.Player, "a2", "the subject is the trader")
	eqStr(t, tRow.Other, "b1", "against the enemy they killed")
	eqStr(t, as(tRow, "partner"), "a1", "the partner is who they avenged")
	eqFloat(t, af(tRow, "trade_latency"), 2.0, "and how long it took")
	if got := aStrs(tRow, "mates"); len(got) != 1 || got[0] != "a1" {
		t.Errorf("mates = %v, want [a1]", got)
	}
}

func TestAPlainKillMakesNoTradeRow(t *testing.T) {
	eqInt(t, len(kinds(build([]Kill{mkKill(30*tr, 1, "a1", "b1")}), "trade")), 0, "nothing to avenge, nothing to record")
}

// ── mates and opps ───────────────────────────────────────────────────────────

func TestMatesAndOppsOnAnAssistedKill(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1", optAssister("a2"))})
	k := kinds(idx, "kill")[0]
	d := kinds(idx, "death")[0]
	if got := aStrs(k, "mates"); len(got) != 1 || got[0] != "a2" {
		t.Errorf("kill mates = %v, want [a2]", got)
	}
	if got := aStrs(k, "opps"); len(got) != 1 || got[0] != "b1" {
		t.Errorf("kill opps = %v, want [b1]", got)
	}
	got := aStrs(d, "opps")
	if len(got) != 2 || got[0] != "a1" || got[1] != "a2" {
		t.Errorf("death opps = %v, want [a1 a2]", got)
	}
}

func TestEveryRowCarriesBothLists(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Smokes = []UtilEvent{{StartTick: ip(25 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a3"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	for _, m := range idx.Moments {
		if _, ok := m.Attrs["mates"]; !ok {
			t.Errorf("kind %s missing mates", m.Kind)
		}
		if _, ok := m.Attrs["opps"]; !ok {
			t.Errorf("kind %s missing opps", m.Kind)
		}
	}
	smoke := kinds(idx, "smoke")[0]
	if got := aStrs(smoke, "mates"); len(got) != 0 {
		t.Errorf("a lone smoke involved nobody else, got %v", got)
	}
}

func TestClutchCarriesTheSurvivingOpponents(t *testing.T) {
	var ks []Kill
	victims := []string{"a1", "a2", "a3", "a4"}
	for i, a := range victims {
		ks = append(ks, mkKill((30+i)*tr, 1, "b1", a))
	}
	idx := build(ks)
	var c *Moment
	for _, m := range kinds(idx, "clutch") {
		if m.Team == 1 {
			c = m
		}
	}
	eqStr(t, c.Player, "a5", "a5 is alone")
	want := append([]string{}, tRoster...)
	sortStrings(want)
	got := aStrs(c, "opps")
	if len(got) != len(want) {
		t.Fatalf("opps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("opps[%d] = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestMultikillCarriesItsVictims(t *testing.T) {
	var ks []Kill
	victims := []string{"b1", "b2", "b3"}
	for i, v := range victims {
		ks = append(ks, mkKill((30+i)*tr, 1, "a1", v))
	}
	mk := kinds(build(ks), "multikill")[0]
	got := aStrs(mk, "opps")
	if len(got) != 3 || got[0] != "b1" || got[1] != "b2" || got[2] != "b3" {
		t.Errorf("opps = %v, want the sequence [b1 b2 b3]", got)
	}
}

// ── flash support ────────────────────────────────────────────────────────────

func flashMatch(blindRows []Blind, killRows []Kill) *Index {
	data := newMatch(killRows, nil)
	data.Blind = blindRows
	return BuildMatchIndex(data, testMeta(), nil)
}

func TestFlashSupportNamesTheTeammate(t *testing.T) {
	idx := flashMatch(
		[]Blind{{Tick: ip(30 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", BlindDuration: 2.0}},
		[]Kill{mkKill(31*tr, 1, "a1", "b1")})
	rows := kinds(idx, "support")
	eqInt(t, len(rows), 1, "one support")
	eqStr(t, rows[0].Player, "a2", "the subject is the flasher")
	eqStr(t, as(rows[0], "partner"), "a1", "the partner is who converted it")
	eqStr(t, rows[0].Other, "b1", "against the blinded enemy")
	k := kinds(idx, "kill")[0]
	eqStr(t, as(k, "set_up_by"), "a2", "and the kill row names its setter")
	ok(t, containsStr(aStrs(k, "mates"), "a2"), "who is also a teammate on that row")
}

func TestASelfFlashIsNotSupport(t *testing.T) {
	idx := flashMatch(
		[]Blind{{Tick: ip(30 * tr), AttackerName: "a1", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", BlindDuration: 2.0}},
		[]Kill{mkKill(31*tr, 1, "a1", "b1")})
	eqInt(t, len(kinds(idx, "support")), 0, "the flasher cannot be the killer")
}

func TestAnEnemyFlashIsNotSupport(t *testing.T) {
	idx := flashMatch(
		[]Blind{{Tick: ip(30 * tr), AttackerName: "b2", AttackerSide: "t", VictimName: "b1", VictimSide: "t", BlindDuration: 2.0}},
		[]Kill{mkKill(31*tr, 1, "a1", "b1")})
	eqInt(t, len(kinds(idx, "support")), 0, "the flasher has to be on the killer's team")
}

func TestAFlashThatHadWornOffIsNotSupport(t *testing.T) {
	idx := flashMatch(
		[]Blind{{Tick: ip(30 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", BlindDuration: 0.5}},
		[]Kill{mkKill(33*tr, 1, "a1", "b1")})
	eqInt(t, len(kinds(idx, "support")), 0, "a flash that merely happened first enabled nothing")
}

func TestFlashRowsCountTheKillsTheyEnabled(t *testing.T) {
	data := newMatch([]Kill{mkKill(31*tr, 1, "a1", "b1")}, nil)
	data.Blind = []Blind{{Tick: ip(30 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", BlindDuration: 2.0}}
	data.Flashes = []UtilEvent{{Tick: ip(30 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a2"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	f := kinds(idx, "flash")[0]
	eqInt(t, aiv(f, "enabled_kills"), 1, "the flash converted once")
	ok(t, containsStr(aStrs(f, "mates"), "a1"), "and knows who converted it")
}

func TestAFlashThatEnabledNothingSaysZeroNotNothing(t *testing.T) {
	data := newMatch(nil, nil)
	data.Flashes = []UtilEvent{{Tick: ip(30 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a2"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, aiv(kinds(idx, "flash")[0], "enabled_kills"), 0, "0 and absent must not both mean led to nothing")
}

func TestASelfFlashIsFriendlyButNotATeammate(t *testing.T) {
	data := newMatch(nil, nil)
	data.Blind = []Blind{
		{Tick: ip(30 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "a2", VictimSide: "ct", BlindDuration: 1.0},
		{Tick: ip(30 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "a1", VictimSide: "ct", BlindDuration: 1.0},
	}
	data.Flashes = []UtilEvent{{Tick: ip(30 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a2"}}
	f := kinds(BuildMatchIndex(data, testMeta(), nil), "flash")[0]
	eqInt(t, aiv(f, "friends_flashed"), 2, "the self-flash still counts as a friendly flash")
	ok(t, !containsStr(aStrs(f, "mates"), "a2"), "but the thrower is not their own teammate")
	ok(t, containsStr(aStrs(f, "mates"), "a1"), "while the blinded teammate is")
}

func TestATeamkillNamesNoOpponent(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "a2", optAssister("a3"))})
	eqInt(t, len(aStrs(kinds(idx, "kill")[0], "opps")), 0, "the teamkilled victim is not an opponent")
	eqInt(t, len(aStrs(kinds(idx, "death")[0], "opps")), 0, "nor are the killer and assister on the victim's side")
}

// ── crossfire ────────────────────────────────────────────────────────────────

func dmg(tick int, atk, vic string, hp int) Damage {
	atkSide, vicSide := "t", "t"
	if isCTName(atk) {
		atkSide = "ct"
	}
	if isCTName(vic) {
		vicSide = "ct"
	}
	return Damage{Tick: ip(tick), RoundNum: ip(1), AttackerName: atk, AttackerSide: atkSide,
		VictimName: vic, VictimSide: vicSide, DmgHealth: ip(hp), Weapon: "weapon_ak47"}
}

func TestCrossfirePairsTwoTeammatesOnOneEnemy(t *testing.T) {
	data := newMatch(nil, nil)
	data.Damage = []Damage{dmg(30*tr, "a1", "b1", 30), dmg(31*tr, "a2", "b1", 30)}
	idx := BuildMatchIndex(data, testMeta(), nil)
	rows := kinds(idx, "crossfire")
	eqInt(t, len(rows), 1, "one crossfire")
	eqStr(t, rows[0].Player, "a1", "subject is whoever shot first")
	eqStr(t, as(rows[0], "partner"), "a2", "partner is who joined them")
	eqStr(t, rows[0].Other, "b1", "on the shared enemy")
	eqInt(t, aiv(rows[0], "damage"), 60, "their damage together")
}

func TestOnePlayerShootingTwiceIsNotACrossfire(t *testing.T) {
	data := newMatch(nil, nil)
	data.Damage = []Damage{dmg(30*tr, "a1", "b1", 30), dmg(31*tr, "a1", "b1", 30)}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "crossfire")), 0, "it takes two")
}

func TestCrossfireNeedsTheTwoToBeCloseInTime(t *testing.T) {
	data := newMatch(nil, nil)
	data.Damage = []Damage{dmg(30*tr, "a1", "b1", 30), dmg(40*tr, "a2", "b1", 30)}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "crossfire")), 0, "ten seconds apart is two separate fights")
}

func TestADuoOnOneEnemyIsRecordedOnce(t *testing.T) {
	data := newMatch(nil, nil)
	data.Damage = []Damage{
		dmg(30*tr, "a1", "b1", 30), dmg(31*tr, "a2", "b1", 30),
		dmg(32*tr, "a1", "b1", 30), dmg(33*tr, "a2", "b1", 30),
	}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "crossfire")), 1, "a long firefight is one piece of teamplay, not four")
}

// ── executes ─────────────────────────────────────────────────────────────────

func utilAt(tick int, thrower string, xy ...float64) UtilEvent {
	x, y := 0.0, 0.0
	if len(xy) == 2 {
		x, y = xy[0], xy[1]
	}
	return UtilEvent{StartTick: ip(tick), X: fp(x), Y: fp(y), ThrowerName: thrower}
}

func nadeAt(tick int, thrower string, xy ...float64) UtilEvent {
	x, y := 0.0, 0.0
	if len(xy) == 2 {
		x, y = xy[0], xy[1]
	}
	return UtilEvent{Tick: ip(tick), X: fp(x), Y: fp(y), ThrowerName: thrower}
}

func TestExecuteNeedsThreePiecesFromTwoPlayers(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1")}
	data.Flashes = []UtilEvent{nadeAt(31*tr, "b2"), nadeAt(32*tr, "b2")}
	idx := BuildMatchIndex(data, testMeta(), nil)
	rows := kinds(idx, "execute")
	eqInt(t, len(rows), 1, "three pieces, two throwers, one smoke")
	eqStr(t, rows[0].Player, "", "an execute is a thing a team did")
	eqInt(t, rows[0].Team, 2, "and the team is named")
	mates := aStrs(rows[0], "mates")
	sortStrings(mates)
	if len(mates) != 2 || mates[0] != "b1" || mates[1] != "b2" {
		t.Errorf("mates = %v, want [b1 b2]", mates)
	}
	eqInt(t, aiv(rows[0], "util_n"), 3, "counted")
}

func TestOnePlayerThrowingThreeNadesIsNotAnExecute(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1")}
	data.Flashes = []UtilEvent{nadeAt(31*tr, "b1"), nadeAt(32*tr, "b1")}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "execute")), 0, "that is a setup, not an execute")
}

func TestAnExecuteNeedsASmoke(t *testing.T) {
	data := newMatch(nil, nil)
	data.Flashes = []UtilEvent{nadeAt(30*tr, "b1"), nadeAt(31*tr, "b2")}
	data.HE = []UtilEvent{nadeAt(32*tr, "b1")}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "execute")), 0, "without the smoke requirement the rate triples")
}

func TestAnExecuteRejectsScatteredUtility(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1", 0.0, 0.0)}
	data.Flashes = []UtilEvent{nadeAt(31*tr, "b2", 5000.0, 0.0), nadeAt(32*tr, "b2", 0.0, 5000.0)}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "execute")), 0, "three nades across the map inside six seconds is unrelated")
}

func TestAnExecuteIsNotDoubleCounted(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1")}
	data.Flashes = []UtilEvent{nadeAt(30*tr, "b2"), nadeAt(31*tr, "b2"), nadeAt(31*tr, "b1"), nadeAt(32*tr, "b2")}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "execute")), 1, "one burst, one row")
}

func TestExecuteSiteComesFromAnObservedPlant(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1", 10.0, 10.0)}
	data.Flashes = []UtilEvent{nadeAt(31*tr, "b2", 10.0, 10.0)}
	data.HE = []UtilEvent{nadeAt(32*tr, "b1", 10.0, 10.0)}
	data.Bomb = []BombEvent{{Tick: ip(60 * tr), Event: "plant", X: fp(0.0), Y: fp(0.0), Name: "b1", Bombsite: "A"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqStr(t, as(kinds(idx, "execute")[0], "exec_site"), "A", "measured, not guessed")
}

func TestAnExecuteFarFromEveryPlantIsUnlabelled(t *testing.T) {
	data := newMatch(nil, nil)
	data.Smokes = []UtilEvent{utilAt(30*tr, "b1", 9000.0, 9000.0)}
	data.Flashes = []UtilEvent{nadeAt(31*tr, "b2", 9000.0, 9000.0)}
	data.HE = []UtilEvent{nadeAt(32*tr, "b1", 9000.0, 9000.0)}
	data.Bomb = []BombEvent{{Tick: ip(60 * tr), Event: "plant", X: fp(0.0), Y: fp(0.0), Name: "b1", Bombsite: "A"}}
	idx := BuildMatchIndex(data, testMeta(), nil)
	ok(t, aNil(kinds(idx, "execute")[0], "exec_site"), "unlabelled is honest")
}

// ── caps ─────────────────────────────────────────────────────────────────────

func TestCapsReportAParseWithoutBlindEvents(t *testing.T) {
	idx := build([]Kill{mkKill(30*tr, 1, "a1", "b1")})
	ok(t, !idx.Caps.BlindPairs, "no blind[] means flash support is unanswerable")
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Blind = []Blind{{Tick: ip(29 * tr), AttackerName: "a2", AttackerSide: "ct", VictimName: "b1", VictimSide: "t", BlindDuration: 1.0}}
	idx2 := BuildMatchIndex(data, testMeta(), nil)
	ok(t, idx2.Caps.BlindPairs, "and answerable once they exist")
}

// ── helper ───────────────────────────────────────────────────────────────────

func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
