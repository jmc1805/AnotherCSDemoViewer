package highlights

// Ported literally from test/highlights_test.py's highlights-only sections
// (its clipwindow tests already live in internal/analysis/clipwindow's own
// test file from Phase 1 and are not duplicated here). Every fixture, tick
// and expected value is copied from the Python source, per
// GO_MIGRATION.md §5's "the Python test is the oracle" rule.

import (
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
)

func ip(n int) *int { return &n }

func eq(t *testing.T, got, want any, msg string) {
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

func round_(num, start, end int) moments.Round {
	return moments.Round{RoundNum: ip(num), Start: ip(start), End: ip(end)}
}

func kill_(tick, rnum int, attacker, victim string, opts ...func(*moments.Kill)) moments.Kill {
	k := moments.Kill{
		Tick: ip(tick), RoundNum: ip(rnum), AttackerName: attacker, AttackerSide: "t",
		VictimName: victim, VictimSide: "ct",
	}
	for _, o := range opts {
		o(&k)
	}
	return k
}

func withAside(s string) func(*moments.Kill) { return func(k *moments.Kill) { k.AttackerSide = s } }
func withVside(s string) func(*moments.Kill) { return func(k *moments.Kill) { k.VictimSide = s } }
func withWeaponH(w string) func(*moments.Kill) {
	return func(k *moments.Kill) { k.Weapon = w }
}
func withWallbang(k *moments.Kill)      { k.Wallbang = true }
func withThroughSmokeH(k *moments.Kill) { k.ThroughSmoke = true }

func matchOf(rounds []moments.Round, kills []moments.Kill) *moments.MatchData {
	return &moments.MatchData{Rounds: rounds, Kills: kills}
}

func byType(hl []Highlight, typ string) []Highlight {
	var out []Highlight
	for _, h := range hl {
		if h.Type == typ {
			out = append(out, h)
		}
	}
	return out
}

// ── multi-kills ──────────────────────────────────────────────────────────

func TestMultikillDetectsAce(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob"), kill_(1200, 1, "Alice", "Carl"),
		kill_(1300, 1, "Alice", "Dan"), kill_(1400, 1, "Alice", "Eve"),
		kill_(1500, 1, "Alice", "Frank"),
	})
	hl := ComputeMatchHighlights(match, "Alice")
	mk := byType(hl, "multikill")
	if len(mk) != 1 {
		t.Fatalf("one multikill highlight for the round, got %d", len(mk))
	}
	eq(t, mk[0].Label, "ACE", "5 kills labelled ACE")
	eq(t, mk[0].StartTick, 1000, "window start clamped to the round's start tick")
	eq(t, mk[0].EndTick, 1500+clipwindow.AfterTicks, "window ends after last kill")
}

func TestMultikillIgnoresSingleKillRounds(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{kill_(1100, 1, "Alice", "Bob")})
	hl := ComputeMatchHighlights(match, "Alice")
	if len(byType(hl, "multikill")) != 0 {
		t.Error("no multikill highlight for a lone kill")
	}
}

// ── clutch ───────────────────────────────────────────────────────────────

func TestClutch1v1WinDetected(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Alice", "Carl", withAside("ct"), withVside("t")),
		kill_(1500, 1, "Alice", "Dan", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	clutches := byType(ComputeMatchHighlights(match, "Alice"), "clutch")
	if len(clutches) != 1 {
		t.Fatalf("Alice's 1v2->win round is a clutch highlight, got %d", len(clutches))
	}
	eq(t, clutches[0].Label, "1v2 clutch", "labelled with opponent count at the clutch pivot")
}

func TestClutchNotAwardedToLosingLoneSurvivor(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Dan", "Alice", withAside("t"), withVside("ct")),
	})
	match.Rounds[0].WinnerSide = "t"
	if len(byType(ComputeMatchHighlights(match, "Alice"), "clutch")) != 0 {
		t.Error("no clutch when the lone survivor's team loses")
	}
}

func TestClutchOpponentCountIsMeasuredAtThePivot(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 9000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Zed", withAside("ct"), withVside("t")),
		kill_(1200, 1, "Yan", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Yan", "Carl", withAside("t"), withVside("ct")),
		kill_(1400, 1, "Xu", "Dan", withAside("t"), withVside("ct")),
		kill_(1500, 1, "Alice", "Yan", withAside("ct"), withVside("t")),
		kill_(1600, 1, "Alice", "Xu", withAside("ct"), withVside("t")),
		kill_(1700, 1, "Alice", "Wim", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	clutch := byType(ComputeMatchHighlights(match, "Alice"), "clutch")[0]
	eq(t, clutch.Opponents, 3, "three Ts were alive when Alice was left alone")
	eq(t, clutch.Label, "1v3 clutch", "label reflects the count at the pivot")
	eq(t, clutch.Tick, 1400, "pivot is the kill that left her alone, not a later one")
}

func TestClutchClipWindowSpansTheWholeClutch(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 9000)}, []moments.Kill{
		kill_(1100, 1, "Yan", "Bob", withAside("t"), withVside("ct")),
		kill_(1500, 1, "Alice", "Yan", withAside("ct"), withVside("t")),
		kill_(2500, 1, "Alice", "Xu", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	clutch := byType(ComputeMatchHighlights(match, "Alice"), "clutch")[0]
	eq(t, clutch.StartTick, 1000, "window opens at the kill that started the clutch")
	eq(t, clutch.EndTick, 2500+clipwindow.AfterTicks, "window runs to the last kill of the round")
}

// ── high-impact single kills ─────────────────────────────────────────────

func TestImpactKillFlagsOpeningAndWallbang(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob", withWeaponH("ak47")),
		kill_(1400, 1, "Carl", "Alice", withAside("ct"), withVside("t"), withWeaponH("m4a1")),
		kill_(1700, 1, "Alice", "Dan", withWeaponH("awp"), withWallbang),
	})
	impact := byType(ComputeMatchHighlights(match, "Alice"), "impact_kill")
	if len(impact) != 2 {
		t.Fatalf("opening kill + wallbang kill both flagged for Alice, got %d", len(impact))
	}
	eq(t, impact[0].Detail, "opening kill", "first kill of the round is the opener")
	ok(t, strings.Contains(impact[1].Detail, "wallbang"), "wallbang kill carries the wallbang reason")
}

// ── priority ordering ────────────────────────────────────────────────────

func TestPriorityOrdersClutchThenMultikillThenImpact(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1200, 1, "Alice", "Carl", withAside("ct"), withVside("t"), withWeaponH("ak47")),
		kill_(1300, 1, "Alice", "Dan", withAside("ct"), withVside("t"), withWeaponH("awp"), withWallbang),
		kill_(1400, 1, "Alice", "Eve", withAside("ct"), withVside("t"), withWeaponH("awp")),
	})
	match.Rounds[0].WinnerSide = "ct"
	hl := ComputeMatchHighlights(match, "Alice")
	if len(hl) < 2 || hl[0].Type != "clutch" || hl[1].Type != "multikill" {
		t.Fatalf("clutch outranks the multi-kill, both ahead of single kills; got %v, %v", hl[0].Type, hl[1].Type)
	}
	for _, h := range hl[2:] {
		if h.Type != "impact_kill" {
			t.Errorf("impact kills sort last, found %s", h.Type)
		}
	}
}

func TestPriorityRanksBiggerMomentFirstWithinAType(t *testing.T) {
	ok(t, lessHighlight(
		Highlight{Type: "clutch", Opponents: 3, Tick: 900},
		Highlight{Type: "clutch", Opponents: 1, Tick: 100},
	), "1v3 clutch outranks an earlier 1v1")
	ok(t, lessHighlight(
		Highlight{Type: "multikill", Kills: 5, Tick: 900},
		Highlight{Type: "multikill", Kills: 2, Tick: 100},
	), "ACE outranks an earlier 2K")
	ok(t, lessHighlight(
		Highlight{Type: "clutch", Opponents: 1, Tick: 900},
		Highlight{Type: "multikill", Kills: 5, Tick: 100},
	), "any clutch outranks any multi-kill")
}

func TestPriorityRanksImpactReasonsOpeningThenWallbang(t *testing.T) {
	ok(t, lessHighlight(
		Highlight{Type: "impact_kill", Reasons: []string{"opening kill"}, Tick: 900},
		Highlight{Type: "impact_kill", Reasons: []string{"wallbang"}, Tick: 100},
	), "opening kill outranks an earlier wallbang")
	ok(t, lessHighlight(
		Highlight{Type: "impact_kill", Reasons: []string{"through smoke"}, Tick: 100},
		Highlight{Type: "impact_kill", Reasons: []string{"while flashed"}, Tick: 100},
	), "through smoke outranks a flashed kill")

	a := Highlight{Type: "impact_kill", Reasons: []string{"while flashed", "opening kill"}, Tick: 100}
	b := Highlight{Type: "impact_kill", Reasons: []string{"opening kill"}, Tick: 100}
	ra, sa, ta := highlightSortKey(a)
	rb, sb, tb := highlightSortKey(b)
	if ra != rb || sa != sb || ta != tb {
		t.Error("a multi-reason kill ranks by its best reason")
	}

	ok(t, lessHighlight(
		Highlight{Type: "impact_kill", Reasons: []string{"while flashed"}, Tick: 100},
		Highlight{Type: "impact_kill", Reasons: []string{}, Tick: 100},
	), "an unknown/absent reason sorts behind every known one")
}

func TestTiesBreakChronologically(t *testing.T) {
	ok(t, lessHighlight(
		Highlight{Type: "impact_kill", Reasons: []string{"wallbang"}, Tick: 100},
		Highlight{Type: "impact_kill", Reasons: []string{"wallbang"}, Tick: 900},
	), "equal-priority rows keep round order")
}

// ── match-wide aggregation ───────────────────────────────────────────────

func TestAllMatchHighlightsMergesPlayersIntoOneRankedList(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000), round_(2, 4000, 6000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob"), kill_(1200, 1, "Alice", "Carl"),
		kill_(1300, 1, "Alice", "Dan"), kill_(1400, 1, "Alice", "Eve"),
		kill_(1500, 1, "Alice", "Frank"),
		kill_(4100, 2, "Alice", "Carl"), kill_(4200, 2, "Alice", "Dan"),
		kill_(4300, 2, "Alice", "Eve"), kill_(4350, 2, "Alice", "Frank"),
		kill_(4400, 2, "Bob", "Alice", withAside("ct"), withVside("t")),
		kill_(4500, 2, "Bob", "Yan", withAside("ct"), withVside("t")),
	})
	match.Rounds[1].WinnerSide = "ct"
	hl := ComputeAllMatchHighlights(match, []string{"Alice", "Bob"})
	if len(hl) < 2 || hl[0].Type != "clutch" || hl[1].Type != "multikill" {
		t.Fatalf("Bob's clutch outranks Alice's ace across players; got %v, %v", hl[0].Type, hl[1].Type)
	}
	eq(t, hl[0].Player, "Bob", "every row names the player it belongs to")
	for _, h := range hl {
		if h.Player == "" {
			t.Error("no row is missing its player")
		}
	}
	foundAce := false
	for _, h := range hl {
		if h.Player == "Alice" && h.Label == "ACE" {
			foundAce = true
		}
	}
	ok(t, foundAce, "Alice's ace is in the merged list")
}

func TestClutchNotInventedForAQuietTeammate(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Alice", "Carl", withAside("ct"), withVside("t")),
		kill_(1500, 1, "Alice", "Dan", withAside("ct"), withVside("t")),
	})
	match.Damage = []moments.Damage{
		{RoundNum: ip(1), Tick: ip(1050), AttackerName: "Frank", AttackerSide: "ct", VictimName: "Carl", VictimSide: "t"},
	}
	match.Rounds[0].WinnerSide = "ct"
	if len(byType(ComputeMatchHighlights(match, "Alice"), "clutch")) != 0 {
		t.Error("a living teammate who never appears in a kill still blocks the clutch")
	}
}

func TestClutchStillFoundWhenTheQuietTeammateIsDead(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1050, 1, "Carl", "Frank", withAside("t"), withVside("ct")),
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Alice", "Carl", withAside("ct"), withVside("t")),
		kill_(1500, 1, "Alice", "Dan", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	clutches := byType(ComputeMatchHighlights(match, "Alice"), "clutch")
	if len(clutches) != 1 {
		t.Fatalf("Alice is genuinely last alive once Frank is dead, got %d", len(clutches))
	}
	eq(t, clutches[0].Label, "1v2 clutch", "counted against the living Ts")
}

func TestAllMatchHighlightsHandlesEmptyAndUnknownPlayers(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{kill_(1100, 1, "Alice", "Bob")})
	if len(ComputeAllMatchHighlights(match, nil)) != 0 {
		t.Error("no players -> empty list")
	}
	if len(ComputeAllMatchHighlights(match, []string{"Nobody"})) != 0 {
		t.Error("a player with no moments contributes nothing")
	}
	if len(ComputeAllMatchHighlights(match, []string{"", ""})) != 0 {
		t.Error("blank names are skipped rather than crashing")
	}
}

func TestAllMatchHighlightsMatchesPerPlayerOutput(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob", withWeaponH("ak47")),
		kill_(1700, 1, "Alice", "Dan", withWeaponH("awp"), withWallbang),
	})
	solo := ComputeMatchHighlights(match, "Alice")
	both := ComputeAllMatchHighlights(match, []string{"Alice"})
	if len(solo) != len(both) {
		t.Fatalf("solo/both length mismatch: %d vs %d", len(solo), len(both))
	}
	for i := range solo {
		if solo[i].Label != both[i].Label {
			t.Errorf("one-player aggregation should match the per-player list at [%d]: %q vs %q", i, solo[i].Label, both[i].Label)
		}
	}
}

func TestMultikillThresholdExcludesA2k(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob"), kill_(1200, 1, "Alice", "Carl"),
	})
	if len(byType(ComputeMatchHighlights(match, "Alice"), "multikill")) != 0 {
		t.Error("a 2K is below MULTIKILL_MIN and is not a multi-kill highlight")
	}
}

func TestMultikillThresholdAdmitsA3k(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob"), kill_(1200, 1, "Alice", "Carl"), kill_(1300, 1, "Alice", "Dan"),
	})
	mk := byType(ComputeMatchHighlights(match, "Alice"), "multikill")
	if len(mk) != 1 {
		t.Fatalf("a 3K is a multi-kill highlight, got %d", len(mk))
	}
	eq(t, mk[0].Label, "3K", "labelled 3K")
}

func TestMultikillIsOneRowPerRoundNotOnePerKill(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 3000)}, []moments.Kill{
		kill_(1100, 1, "Alice", "Bob"), kill_(1200, 1, "Alice", "Carl"),
		kill_(1300, 1, "Alice", "Dan"), kill_(1400, 1, "Alice", "Eve"),
	})
	mk := byType(ComputeMatchHighlights(match, "Alice"), "multikill")
	if len(mk) != 1 {
		t.Fatalf("four kills in one round are ONE 4K row, not four rows, got %d", len(mk))
	}
	eq(t, mk[0].Label, "4K", "labelled by the round's total")
}

func TestClutchRequiresSurvivingTheRound(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Dan", "Alice", withAside("t"), withVside("ct")),
	})
	match.Rounds[0].WinnerSide = "ct"
	if len(byType(ComputeMatchHighlights(match, "Alice"), "clutch")) != 0 {
		t.Error("the last player alive dying before the round ends is not a clutch win")
	}
}

func TestClutchStillAwardedWhenThePlayerSurvives(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 5000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Alice", "Carl", withAside("ct"), withVside("t")),
		kill_(1500, 1, "Alice", "Dan", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	cl := byType(ComputeMatchHighlights(match, "Alice"), "clutch")
	if len(cl) != 1 {
		t.Fatalf("surviving the 1v2 is still a clutch, got %d", len(cl))
	}
	eq(t, cl[0].Label, "1v2 clutch", "opponent count unchanged")
}

func TestClutchIsOneRowPerRound(t *testing.T) {
	match := matchOf([]moments.Round{round_(1, 1000, 6000)}, []moments.Kill{
		kill_(1100, 1, "Carl", "Bob", withAside("t"), withVside("ct")),
		kill_(1200, 1, "Dan", "Eve", withAside("t"), withVside("ct")),
		kill_(1300, 1, "Alice", "Carl", withAside("ct"), withVside("t")),
		kill_(1400, 1, "Alice", "Dan", withAside("ct"), withVside("t")),
		kill_(1500, 1, "Alice", "Frank", withAside("ct"), withVside("t")),
	})
	match.Rounds[0].WinnerSide = "ct"
	cl := byType(ComputeMatchHighlights(match, "Alice"), "clutch")
	if len(cl) != 1 {
		t.Errorf("one clutch row for the round, whatever it took to win it, got %d", len(cl))
	}
}
