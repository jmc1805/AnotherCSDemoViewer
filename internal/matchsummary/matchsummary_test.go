package matchsummary

// Ported literally from test/match_summary_test.py, EXCEPT
// TestComputePlayerProfileRows (see its own comment) and the malformed-junk-
// entry case in premier_ranks_present's Python test, which doesn't apply to
// a typed Go decode - see PremierRanksPresent's doc comment for why.

import (
	"reflect"
	"testing"
)

func intp(n int) *int         { return &n }
func f64p(f float64) *float64 { return &f }

func newRound(n int, winner string, start, end *float64) Round {
	return Round{RoundNum: intp(n), WinnerSide: winner, Start: start, End: end}
}

func newKill(tick float64, atk, atkSide, vic, vicSide string, assist string) Kill {
	return Kill{
		Tick: f64p(tick), AttackerName: atk, AttackerSide: atkSide,
		VictimName: vic, VictimSide: vicSide, AssisterName: assist,
	}
}

func namesToKills(rows []PlayerKills) map[string]int {
	out := map[string]int{}
	for _, r := range rows {
		out[r.Name] = r.Kills
	}
	return out
}

func TestRegulationSwap(t *testing.T) {
	// Rounds 1-12: CT-starters win 8, T-starters win 4.
	// Rounds 13-16 (swapped): winner_side 'ct' now credits the T-starters.
	var rounds []Round
	for i := 1; i <= 8; i++ {
		rounds = append(rounds, newRound(i, "ct", nil, nil))
	}
	for i := 9; i <= 12; i++ {
		rounds = append(rounds, newRound(i, "t", nil, nil))
	}
	rounds = append(rounds,
		newRound(13, "ct", nil, nil), newRound(14, "ct", nil, nil),
		newRound(15, "t", nil, nil), newRound(16, "t", nil, nil))

	s := ComputeSummaryStats(MatchData{Rounds: rounds})
	if s.ScoreCT != 10 {
		t.Errorf("regulation swap scoreCT: got %d want 10", s.ScoreCT)
	}
	if s.ScoreT != 6 {
		t.Errorf("regulation swap scoreT: got %d want 6", s.ScoreT)
	}
	if s.Rounds != 16 {
		t.Errorf("round count: got %d want 16", s.Rounds)
	}
}

func TestOTHalfSwaps(t *testing.T) {
	var rounds []Round
	for i := 1; i <= 6; i++ {
		rounds = append(rounds, newRound(i, "ct", nil, nil))
	}
	for i := 7; i <= 12; i++ {
		rounds = append(rounds, newRound(i, "t", nil, nil))
	}
	for i := 13; i <= 18; i++ {
		rounds = append(rounds, newRound(i, "t", nil, nil))
	}
	for i := 19; i <= 24; i++ {
		rounds = append(rounds, newRound(i, "ct", nil, nil))
	}
	rounds = append(rounds, newRound(25, "ct", nil, nil), newRound(26, "ct", nil, nil), newRound(27, "ct", nil, nil))

	s := ComputeSummaryStats(MatchData{Rounds: rounds})
	if s.ScoreCT != 12 {
		t.Errorf("OT scoreCT (12:12 + swapped ct wins -> teamT): got %d want 12", s.ScoreCT)
	}
	if s.ScoreT != 15 {
		t.Errorf("OT scoreT: got %d want 15", s.ScoreT)
	}
	if !IsSwappedAtRound(25) {
		t.Error("round 25 should be swapped (per JS parity)")
	}
	if IsSwappedAtRound(28) {
		t.Error("round 28 should not be swapped")
	}
}

func TestTeamPinningAndSuicides(t *testing.T) {
	rounds := []Round{
		newRound(1, "ct", f64p(0), nil),
		newRound(13, "t", f64p(1000), nil),
	}
	kills := []Kill{
		newKill(10, "Ana", "ct", "Bob", "t", ""),    // first half: Ana=CT, Bob=T
		newKill(20, "Ana", "ct", "Cid", "t", ""),    // Ana 2 kills
		newKill(30, "Bob", "t", "Ana", "ct", ""),    // Bob 1 kill
		newKill(1100, "Bob", "ct", "Ana", "t", ""),  // 2nd half swap - side ignored for pinning
		newKill(1200, "Cid", "ct", "Cid", "ct", ""), // suicide - not a kill
	}
	s := ComputeSummaryStats(MatchData{Rounds: rounds, Kills: kills})
	t1 := namesToKills(s.Team1)
	t2 := namesToKills(s.Team2)

	if t1["Ana"] != 2 {
		t.Errorf("Ana pinned CT with 2 kills, got %d", t1["Ana"])
	}
	if _, ok := t2["Bob"]; !ok {
		t.Error("Bob should be pinned T (first-half side, despite 2nd-half CT kill)")
	}
	if t2["Bob"] != 2 {
		t.Errorf("Bob 2 real kills (k30 + k1100), suicide by Cid excluded: got %d", t2["Bob"])
	}
	if _, ok := t2["Cid"]; !ok {
		t.Error("Cid should be pinned T, 0 kills present")
	}
	if t2["Cid"] != 0 {
		t.Errorf("Cid 0 kills: got %d", t2["Cid"])
	}
}

func TestDurationAndKillsTotal(t *testing.T) {
	rounds := []Round{
		newRound(1, "ct", nil, f64p(5000)),
		newRound(2, "t", nil, f64p(9000)),
		newRound(3, "ct", nil, f64p(7000)),
	}
	kills := []Kill{
		newKill(1, "A", "ct", "B", "t", ""),
		newKill(2, "B", "t", "B", "t", ""), // suicide
	}
	s := ComputeSummaryStats(MatchData{Rounds: rounds, Kills: kills})
	if s.DurationTicks != 9000 {
		t.Errorf("duration = max end tick: got %d want 9000", s.DurationTicks)
	}
	if s.KillsTotal != 1 {
		t.Errorf("killsTotal excludes suicide: got %d want 1", s.KillsTotal)
	}
}

func TestPlayerRows(t *testing.T) {
	kills := []Kill{
		newKill(1, "A", "ct", "B", "t", "C"),
		newKill(2, "A", "ct", "B", "t", ""),
		newKill(3, "B", "t", "A", "ct", ""),
		newKill(4, "A", "ct", "A", "ct", ""), // suicide: death for A, no kill
	}
	rows := map[string]PlayerRow{}
	for _, r := range ComputePlayerRows(MatchData{Kills: kills}) {
		rows[r.Name] = r
	}
	if rows["A"].Kills != 2 {
		t.Errorf("A 2 kills: got %d", rows["A"].Kills)
	}
	if rows["A"].Deaths != 2 {
		t.Errorf("A 2 deaths (incl suicide): got %d", rows["A"].Deaths)
	}
	if rows["B"].Deaths != 2 {
		t.Errorf("B 2 deaths: got %d", rows["B"].Deaths)
	}
	if rows["B"].Kills != 1 {
		t.Errorf("B 1 kill: got %d", rows["B"].Kills)
	}
	if rows["C"].Assists != 1 {
		t.Errorf("C 1 assist: got %d", rows["C"].Assists)
	}
	if rows["C"].Kills != 0 {
		t.Errorf("C 0 kills: got %d", rows["C"].Kills)
	}
}

func TestAvgRank(t *testing.T) {
	comp := AvgRank(MatchData{Ranks: []RankRow{
		{RankType: intp(12), Rank: intp(16)},
		{RankType: intp(12), Rank: intp(17)},
		{RankType: intp(12), Rank: intp(0)}, // unranked ignored
	}})
	if comp.RankType != 12 {
		t.Errorf("competitive rank_type: got %d", comp.RankType)
	}
	if comp.Avg != 16.5 {
		t.Errorf("competitive avg: got %v want 16.5", comp.Avg)
	}
	if comp.N != 2 {
		t.Errorf("unranked excluded: got n=%d", comp.N)
	}
	if comp.Label != "Legendary Eagle Master" && comp.Label != "Legendary Eagle" {
		t.Errorf("competitive label: got %q", comp.Label)
	}
	if !(comp.Sort > 0 && comp.Sort <= 1) {
		t.Errorf("competitive sort normalized 0-1: got %v", comp.Sort)
	}

	prem := AvgRank(MatchData{Ranks: []RankRow{
		{RankType: intp(11), Rank: intp(15000)},
		{RankType: intp(11), Rank: intp(17400)},
	}})
	if prem.RankType != 11 {
		t.Errorf("premier rank_type: got %d", prem.RankType)
	}
	if prem.Label != "16,200" {
		t.Errorf("premier label comma-formatted: got %q", prem.Label)
	}
	if !(prem.Sort > 0 && prem.Sort < 1) {
		t.Errorf("premier sort normalized 0-1: got %v", prem.Sort)
	}

	if got := AvgRank(MatchData{}).Label; got != "" {
		t.Errorf("no ranks -> empty label, got %q", got)
	}
	if got := AvgRank(MatchData{Ranks: []RankRow{}}).N; got != 0 {
		t.Errorf("empty ranks -> n=0, got %d", got)
	}
}

func TestModeLabel(t *testing.T) {
	prem := MatchData{Ranks: []RankRow{{RankType: intp(11), Rank: intp(21040)}}}
	if got := ModeLabel(prem, "mm"); got != "PREM" {
		t.Errorf("premier rating -> PREM despite an 'mm' token, got %q", got)
	}
	if got := ModeLabel(prem, ""); got != "PREM" {
		t.Errorf("premier wins even with no token, got %q", got)
	}

	comp := MatchData{Ranks: []RankRow{{RankType: intp(12), Rank: intp(17)}}}
	if got := ModeLabel(comp, "mm"); got != "MM" {
		t.Errorf("competitive keeps the token, got %q", got)
	}
	if got := ModeLabel(MatchData{}, "mm"); got != "MM" {
		t.Errorf("no ranks at all keeps the token, got %q", got)
	}
	if got := ModeLabel(MatchData{}, "wingman"); got != "WINGMAN" {
		t.Errorf("token is upper-cased as-is, got %q", got)
	}
	if got := ModeLabel(MatchData{}, ""); got != "" {
		t.Errorf("no token and no ranks -> empty, got %q", got)
	}

	oneOfFive := MatchData{Ranks: []RankRow{
		{RankType: intp(12), Rank: intp(15)},
		{RankType: intp(12), Rank: intp(16)},
		{RankType: intp(11), Rank: intp(10589)},
	}}
	if got := ModeLabel(oneOfFive, "mm"); got != "PREM" {
		t.Errorf("a single premier rating is enough, even against a competitive majority: got %q", got)
	}

	unranked := MatchData{Ranks: []RankRow{{RankType: intp(11), Rank: intp(0)}}}
	if got := ModeLabel(unranked, "mm"); got != "MM" {
		t.Errorf("rank_type 11 with rank 0 is unranked, not a Premier rating: got %q", got)
	}
	if PremierRanksPresent(MatchData{Ranks: []RankRow{{RankType: intp(11)}}}) {
		t.Error("a rank_type with no rank value is not a rating")
	}

	if got := ModeLabel(MatchData{}, "faceit"); got != "FACEIT" {
		t.Errorf("the faceit token labels FACEIT, got %q", got)
	}
	if got := ModeLabel(MatchData{Ranks: []RankRow{}}, "faceit"); got != "FACEIT" {
		t.Errorf("no ranks, still FACEIT, got %q", got)
	}
	if got := ModeLabel(prem, "faceit"); got != "FACEIT" {
		t.Errorf("where the match was played beats a Premier rating in it: got %q", got)
	}
	if got := ModeLabel(MatchData{}, "FaceIt"); got != "FACEIT" {
		t.Errorf("the token is matched case-insensitively: got %q", got)
	}
	if !DemoDecidedModes["faceit"] {
		t.Error("faceit should be listed as a demo-decided mode (mirrored by matchhero.logic.js)")
	}
}

func TestEmptyMatch(t *testing.T) {
	s := ComputeSummaryStats(MatchData{})
	if s.ScoreCT != 0 {
		t.Errorf("empty scoreCT: got %d", s.ScoreCT)
	}
	if s.ScoreT != 0 {
		t.Errorf("empty scoreT: got %d", s.ScoreT)
	}
	if len(s.Team1) != 0 {
		t.Errorf("empty team1: got %v", s.Team1)
	}
	if s.DurationTicks != 0 {
		t.Errorf("empty duration: got %d", s.DurationTicks)
	}
}

// TestComputePlayerProfileRows: test/match_summary_test.py has NO coverage
// for compute_player_profile_rows(), so this fixture's expected output was
// captured by running the real match_summary.py against the input below
// (via .venv/Scripts/python.exe) and taking its actual output as the
// oracle - see this package's doc comment. Generating script (not
// committed, was run once from the repo root):
//
//	import match_summary as ms
//	data = { ...the exact structure built below... }
//	print(json.dumps(ms.compute_player_profile_rows(data)))
//
// Captured output (2026-09-16), reformatted here as Go literals:
//
//	Ana: kills=3 deaths=1 assists=0 hs=1 dmg=200 kast_rounds=2 team=1 win=true
//	     weapons={ak47: shots=3 hits=3 kills=3}
//	Bob: kills=0 deaths=2 assists=1 hs=0 dmg=0 kast_rounds=1 team=2 win=false
//	     weapons={}
//	Cid: kills=1 deaths=1 assists=0 hs=0 dmg=100 kast_rounds=2 team=2 win=false
//	     weapons={awp: shots=1 hits=1 kills=1}
func TestComputePlayerProfileRows(t *testing.T) {
	data := MatchData{
		Rounds: []Round{
			newRound(1, "ct", f64p(0), f64p(500)),
			newRound(2, "t", f64p(600), f64p(1000)),
			newRound(3, "ct", f64p(1100), f64p(1500)),
		},
		Kills: []Kill{
			{Tick: f64p(10), RoundNum: intp(1), AttackerName: "Ana", AttackerSide: "ct",
				VictimName: "Bob", VictimSide: "t", Headshot: true, Weapon: "ak47"},
			{Tick: f64p(20), RoundNum: intp(1), AttackerName: "Ana", AttackerSide: "ct",
				VictimName: "Cid", VictimSide: "t", Weapon: "ak47"},
			{Tick: f64p(610), RoundNum: intp(2), AttackerName: "Cid", AttackerSide: "t",
				VictimName: "Ana", VictimSide: "ct", AssisterName: "Bob", Weapon: "awp"},
			{Tick: f64p(1110), RoundNum: intp(3), AttackerName: "Ana", AttackerSide: "ct",
				VictimName: "Bob", VictimSide: "t", Weapon: "ak47"},
		},
		Damage: []Damage{
			{Tick: 9, RoundNum: intp(1), AttackerName: "Ana", VictimName: "Bob", Weapon: "ak47", DmgHealth: 100},
			{Tick: 605, RoundNum: intp(2), AttackerName: "Cid", VictimName: "Ana", Weapon: "awp", DmgHealth: 100},
			{Tick: 1105, RoundNum: intp(3), AttackerName: "Ana", VictimName: "Bob", Weapon: "ak47", DmgHealth: 90},
			{Tick: 1109, RoundNum: intp(3), AttackerName: "Ana", VictimName: "Bob", Weapon: "ak47", DmgHealth: 30},
		},
		Shots: []Shot{
			{PlayerName: "Ana", Weapon: "ak47"},
			{PlayerName: "Ana", Weapon: "ak47"},
			{PlayerName: "Ana", Weapon: "ak47"},
			{PlayerName: "Cid", Weapon: "awp"},
		},
		Ranks: []RankRow{
			{Name: "Ana", SteamID: "111", RankType: intp(12), Rank: intp(15)},
			{Name: "Bob", SteamID: "222", RankType: intp(12), Rank: intp(10)},
			{Name: "Cid", SteamID: "333", RankType: intp(12), Rank: intp(12)},
		},
	}

	rows := map[string]ProfileRow{}
	for _, r := range ComputePlayerProfileRows(data) {
		rows[r.Name] = r
	}

	boolp := func(b bool) *bool { return &b }

	want := map[string]struct {
		Kills, Deaths, Assists, HS, Dmg, KastRounds, Team int
		Win                                               *bool
		Weapons                                           map[string]*WeaponStats
	}{
		"Ana": {3, 1, 0, 1, 200, 2, 1, boolp(true), map[string]*WeaponStats{"ak47": {Shots: 3, Hits: 3, Kills: 3}}},
		"Bob": {0, 2, 1, 0, 0, 1, 2, boolp(false), map[string]*WeaponStats{}},
		"Cid": {1, 1, 0, 0, 100, 2, 2, boolp(false), map[string]*WeaponStats{"awp": {Shots: 1, Hits: 1, Kills: 1}}},
	}

	for name, w := range want {
		r, ok := rows[name]
		if !ok {
			t.Fatalf("missing row for %s", name)
		}
		if r.Kills != w.Kills || r.Deaths != w.Deaths || r.Assists != w.Assists ||
			r.HS != w.HS || r.Dmg != w.Dmg || r.KastRounds != w.KastRounds || r.Team != w.Team {
			t.Errorf("%s: got %+v, want counters %+v", name, r, w)
		}
		if r.Win == nil || w.Win == nil || *r.Win != *w.Win {
			t.Errorf("%s: win got %v want %v", name, r.Win, w.Win)
		}
		if !reflect.DeepEqual(r.Weapons, w.Weapons) {
			t.Errorf("%s: weapons got %+v want %+v", name, weaponsDump(r.Weapons), weaponsDump(w.Weapons))
		}
	}
}

func weaponsDump(m map[string]*WeaponStats) map[string]WeaponStats {
	out := map[string]WeaponStats{}
	for k, v := range m {
		out[k] = *v
	}
	return out
}
