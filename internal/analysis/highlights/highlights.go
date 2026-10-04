// Package highlights is the Go destination for analysis/highlights.py,
// per GO_MIGRATION.md's Phase 3: player highlight-reel detection
// (multi-kills/aces, clutch wins, high-impact single kills), computed
// straight from the base match JSON (kills[]/rounds[]) - no dependency on
// the Overwatch 2nd-pass extractor, so this works for every parsed match.
//
// Reuses internal/analysis/moments's Kill/Round/MatchData types and its
// RoundLookup/RosterSideMap/SideAtRound functions directly - the same
// cross-import analysis/highlights.py does
// (`from .moments import round_lookup, roster_side_map, side_at_round`).
// See moments.RosterSideMap's doc comment for why the roster comes from
// there rather than from this round's kill events alone: a player who
// neither killed nor died in a round is not the same as an absent
// teammate, and counting them as absent invents clutches.
package highlights

import (
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/clipwindow"
	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
)

// MultikillLabels matches analysis/highlights.py's MULTIKILL_LABELS.
var MultikillLabels = map[int]string{2: "2K", 3: "3K", 4: "4K", 5: "ACE"}

// MultikillMin: a 2K is a won duel plus its trade, not a highlight - see
// analysis/highlights.py's own comment for the corpus measurement behind
// this (446 of 619 multi-kill rows in a 17-match corpus were 2Ks).
const MultikillMin = 3

var highlightTypeRank = map[string]int{"clutch": 0, "multikill": 1, "impact_kill": 2}

// impactReasonRank: sub-ranking inside impact_kill, best first. Matches
// analysis/highlights.py's IMPACT_REASON_RANK.
var impactReasonRank = []string{"opening kill", "wallbang", "through smoke", "noscope", "while flashed"}

// Highlight is one reel entry. Kills/Opponents/Reasons are meaningful only
// on their own type (multikill/clutch/impact_kill respectively) - Python
// simply never sets the other keys on a dict of a different type, which
// omitempty reproduces here (unlike moments.Moment's Attrs, these fields
// are genuinely inapplicable rather than a suppressed zero value).
type Highlight struct {
	Type      string   `json:"type"`
	Round     int      `json:"round"`
	Tick      int      `json:"tick"`
	StartTick int      `json:"start_tick"`
	EndTick   int      `json:"end_tick"`
	Label     string   `json:"label"`
	Detail    string   `json:"detail"`
	Kills     int      `json:"kills,omitempty"`
	Opponents int      `json:"opponents,omitempty"`
	Reasons   []string `json:"reasons,omitempty"`
	Player    string   `json:"player,omitempty"`
}

// highlightSortKey returns (rank, secondary, tick) - lower sorts first.
// Matches analysis/highlights.py's highlight_sort_key().
func highlightSortKey(h Highlight) (rank, secondary, tick int) {
	tick = h.Tick
	rank, ok := highlightTypeRank[h.Type]
	if !ok {
		rank = len(highlightTypeRank)
	}
	switch h.Type {
	case "clutch":
		opp := h.Opponents
		if opp == 0 {
			opp = 1
		}
		return rank, -opp, tick
	case "multikill":
		k := h.Kills
		if k == 0 {
			k = 2
		}
		return rank, -k, tick
	default:
		best := len(impactReasonRank)
		for _, reason := range h.Reasons {
			for i, ir := range impactReasonRank {
				if ir == reason && i < best {
					best = i
				}
			}
		}
		return rank, best, tick
	}
}

func lessHighlight(a, b Highlight) bool {
	ra, sa, ta := highlightSortKey(a)
	rb, sb, tb := highlightSortKey(b)
	if ra != rb {
		return ra < rb
	}
	if sa != sb {
		return sa < sb
	}
	return ta < tb
}

// Less reports whether a sorts before b under highlight_sort_key. Exported
// in Phase 4 for the web layer's cross-match reel, which sorts by (match
// epoch, match, this key) as app.py's player_highlights() does.
func Less(a, b Highlight) bool { return lessHighlight(a, b) }

func sortHighlights(hl []Highlight) {
	sort.SliceStable(hl, func(i, j int) bool { return lessHighlight(hl[i], hl[j]) })
}

func sideNorm(side string) string {
	s := strings.ToLower(side)
	if s == "terrorist" {
		return "t"
	}
	return s
}

func weaponLabelH(weapon string) string {
	w := weapon
	if w == "" {
		w = "?"
	}
	w = strings.ReplaceAll(w, "weapon_", "")
	w = strings.ReplaceAll(w, "_", " ")
	return strings.ToUpper(w)
}

func roundWinnerSide(r moments.Round) string {
	if r.WinnerSide != "" {
		return r.WinnerSide
	}
	return r.Winner
}

func tickOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// roundRosters: (ct names, t names) alive at the start of round rnum,
// taken from the match roster translated into this round's sides, with
// this round's own kill participants unioned in as a degrade path.
// Matches analysis/highlights.py's _round_rosters().
func roundRosters(sideMap map[string]string, rnum int, rkills []moments.Kill) (ct, t map[string]bool) {
	ct, t = map[string]bool{}, map[string]bool{}
	rn := rnum
	for name, firstHalf := range sideMap {
		switch moments.SideAtRound(firstHalf, &rn) {
		case "ct":
			ct[name] = true
		case "t":
			t[name] = true
		}
	}
	for _, k := range rkills {
		a, aside := k.AttackerName, sideNorm(k.AttackerSide)
		if a != "" && !ct[a] && !t[a] {
			if aside == "ct" {
				ct[a] = true
			} else {
				t[a] = true
			}
		}
		v, vside := k.VictimName, sideNorm(k.VictimSide)
		if v != "" && !ct[v] && !t[v] {
			if vside == "ct" {
				ct[v] = true
			} else {
				t[v] = true
			}
		}
	}
	return ct, t
}

func setMinus(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		if !b[k] {
			out[k] = true
		}
	}
	return out
}

func soleMember(m map[string]bool) string {
	for k := range m {
		return k
	}
	return ""
}

// ComputeMatchHighlights returns player_name's highlight moments for one
// match, ordered by highlight_sort_key() - best moment first, not
// chronologically. Matches analysis/highlights.py's
// compute_match_highlights().
func ComputeMatchHighlights(matchData *moments.MatchData, playerName string) []Highlight {
	rounds := matchData.Rounds
	kills := matchData.Kills

	type bounds struct{ start, end *int }
	roundBounds := map[int]bounds{}
	roundWinner := map[int]string{}
	for _, r := range rounds {
		if r.RoundNum == nil {
			continue
		}
		rnum := *r.RoundNum
		roundBounds[rnum] = bounds{r.Start, r.End}
		roundWinner[rnum] = sideNorm(roundWinnerSide(r))
	}

	sideMap := moments.RosterSideMap(matchData, moments.RoundLookup(rounds))

	killsByRound := map[int][]moments.Kill{}
	var roundOrder []int
	seen := map[int]bool{}
	for _, k := range kills {
		rnum := 0
		if k.RoundNum != nil {
			rnum = *k.RoundNum
		}
		if !seen[rnum] {
			seen[rnum] = true
			roundOrder = append(roundOrder, rnum)
		}
		killsByRound[rnum] = append(killsByRound[rnum], k)
	}
	for rnum := range killsByRound {
		rk := killsByRound[rnum]
		sort.SliceStable(rk, func(i, j int) bool { return tickOr(rk[i].Tick, 0) < tickOr(rk[j].Tick, 0) })
		killsByRound[rnum] = rk
	}

	var out []Highlight

	// Multi-kills / aces.
	for _, rnum := range roundOrder {
		rkills := killsByRound[rnum]
		var playerKills []moments.Kill
		for _, k := range rkills {
			if k.AttackerName == playerName && k.AttackerName != k.VictimName {
				playerKills = append(playerKills, k)
			}
		}
		if len(playerKills) < MultikillMin {
			continue
		}
		b := roundBounds[rnum]
		startTick, endTick := clipwindow.ForKillSpan(
			tickOr(playerKills[0].Tick, 0), tickOr(playerKills[len(playerKills)-1].Tick, 0), b.start, b.end)
		n := len(playerKills)
		if n > 5 {
			n = 5
		}
		label, ok := MultikillLabels[n]
		if !ok {
			label = itoaH(n) + "K"
		}
		out = append(out, Highlight{
			Type: "multikill", Round: rnum, Tick: tickOr(playerKills[len(playerKills)-1].Tick, 0),
			StartTick: startTick, EndTick: endTick,
			Label: label, Detail: itoaH(len(playerKills)) + " kills in round " + itoaH(rnum),
			Kills: n,
		})
	}

	// 1vX clutch wins, against the real remaining count.
	for _, rnum := range roundOrder {
		rkills := killsByRound[rnum]
		aliveCT, aliveT := roundRosters(sideMap, rnum, rkills)
		deadCT, deadT := map[string]bool{}, map[string]bool{}
		winner := roundWinner[rnum]
		var clutchPivotTick *int
		clutchOpponents := 1

		for _, k := range rkills {
			v, vside := k.VictimName, sideNorm(k.VictimSide)
			if v == "" {
				continue
			}
			if vside == "ct" {
				deadCT[v] = true
			} else {
				deadT[v] = true
			}
			liveCT := setMinus(aliveCT, deadCT)
			liveT := setMinus(aliveT, deadT)
			if clutchPivotTick == nil {
				if len(liveCT) == 1 && len(liveT) >= 1 && winner == "ct" && soleMember(liveCT) == playerName {
					tk := tickOr(k.Tick, 0)
					clutchPivotTick = &tk
					clutchOpponents = len(liveT)
				} else if len(liveT) == 1 && len(liveCT) >= 1 && winner == "t" && soleMember(liveT) == playerName {
					tk := tickOr(k.Tick, 0)
					clutchPivotTick = &tk
					clutchOpponents = len(liveCT)
				}
			}
		}
		// Died after becoming the last one alive: the round may still have
		// been won (bomb), but the 1vX was not.
		if clutchPivotTick != nil {
			for _, k := range rkills {
				if k.VictimName == playerName && tickOr(k.Tick, 0) >= *clutchPivotTick {
					clutchPivotTick = nil
					break
				}
			}
		}
		if clutchPivotTick != nil {
			b := roundBounds[rnum]
			lastTick := *clutchPivotTick
			if len(rkills) > 0 {
				lastTick = tickOr(rkills[len(rkills)-1].Tick, *clutchPivotTick)
			}
			startTick, endTick := clipwindow.ForKillSpan(*clutchPivotTick, lastTick, b.start, b.end)
			opponents := clutchOpponents
			if opponents < 1 {
				opponents = 1
			}
			out = append(out, Highlight{
				Type: "clutch", Round: rnum, Tick: *clutchPivotTick,
				StartTick: startTick, EndTick: endTick,
				Label:     "1v" + itoaH(opponents) + " clutch",
				Detail:    "Won round " + itoaH(rnum) + " as the last player alive",
				Opponents: opponents,
			})
		}
	}

	// High-impact single kills.
	for _, rnum := range roundOrder {
		rkills := killsByRound[rnum]
		for i, k := range rkills {
			if k.AttackerName != playerName || k.AttackerName == k.VictimName {
				continue
			}
			var reasons []string
			if i == 0 {
				reasons = append(reasons, "opening kill")
			}
			if k.Wallbang {
				reasons = append(reasons, "wallbang")
			}
			if k.ThroughSmoke {
				reasons = append(reasons, "through smoke")
			}
			if k.NoScope {
				reasons = append(reasons, "noscope")
			}
			if k.AttackerBlind {
				reasons = append(reasons, "while flashed")
			}
			if len(reasons) == 0 {
				continue
			}
			b := roundBounds[rnum]
			startTick, endTick := clipwindow.ForKill(tickOr(k.Tick, 0), b.start)
			out = append(out, Highlight{
				Type: "impact_kill", Round: rnum, Tick: tickOr(k.Tick, 0),
				StartTick: startTick, EndTick: endTick,
				Label: "Kill (" + weaponLabelH(k.Weapon) + ")", Detail: strings.Join(reasons, ", "),
				Reasons: reasons,
			})
		}
	}

	sortHighlights(out)
	return out
}

// ComputeAllMatchHighlights merges every named player's highlights into
// one priority-ranked list (the match page's Highlights tab). Matches
// analysis/highlights.py's compute_all_match_highlights().
func ComputeAllMatchHighlights(matchData *moments.MatchData, playerNames []string) []Highlight {
	var out []Highlight
	for _, name := range playerNames {
		if name == "" {
			continue
		}
		for _, h := range ComputeMatchHighlights(matchData, name) {
			h.Player = name
			out = append(out, h)
		}
	}
	sortHighlights(out)
	return out
}

func itoaH(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	if n == 0 {
		if neg {
			return "-0"
		}
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}
