// Package matchsummary computes the per-match summaries the pages show -
// score, team rosters, player rows, rank labels and averages, per-player
// profile rows - from the parsed match JSON. Pure: no dependencies, no I/O.
package matchsummary

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Score bookkeeping: regulation is MR12 (24 rounds, swap at 12); OT is MR3.
const (
	RegulationHalf   = 12
	RegulationRounds = 24
	OTHalfLen        = 3
)

// ── Match data shapes (the subset of match JSON this package reads) ──────

type Round struct {
	RoundNum   *int     `json:"round_num,omitempty"`
	WinnerSide string   `json:"winner_side,omitempty"`
	Winner     string   `json:"winner,omitempty"`
	Start      *float64 `json:"start,omitempty"`
	End        *float64 `json:"end,omitempty"`
}

type Kill struct {
	Tick         *float64 `json:"tick,omitempty"`
	RoundNum     *int     `json:"round_num,omitempty"`
	AttackerName string   `json:"attacker_name,omitempty"`
	AttackerSide string   `json:"attacker_side,omitempty"`
	VictimName   string   `json:"victim_name,omitempty"`
	VictimSide   string   `json:"victim_side,omitempty"`
	AssisterName string   `json:"assister_name,omitempty"`
	Headshot     bool     `json:"headshot,omitempty"`
	Weapon       string   `json:"weapon,omitempty"`
}

// Damage.Tick and Damage.DmgHealth are plain (non-pointer) fields, unlike
// Kill.Tick: ComputePlayerProfileRows treats a missing tick/dmg_health as
// 0, so there is no "absent vs. zero" distinction to preserve here the way
// there is for Kill.Tick in ComputeSummaryStats's first-half comparison.
type Damage struct {
	Tick         float64 `json:"tick,omitempty"`
	RoundNum     *int    `json:"round_num,omitempty"`
	AttackerName string  `json:"attacker_name,omitempty"`
	AttackerSide string  `json:"attacker_side,omitempty"`
	VictimName   string  `json:"victim_name,omitempty"`
	VictimSide   string  `json:"victim_side,omitempty"`
	Weapon       string  `json:"weapon,omitempty"`
	DmgHealth    int     `json:"dmg_health,omitempty"`
}

type Shot struct {
	PlayerName string `json:"player_name,omitempty"`
	Weapon     string `json:"weapon,omitempty"`
}

// RankRow.SteamID is a string: steam64 ids overflow a JSON number's safe
// integer precision in a browser, so they are kept as strings on the wire.
type RankRow struct {
	Name     string `json:"name,omitempty"`
	SteamID  string `json:"steam_id,omitempty"`
	RankType *int   `json:"rank_type,omitempty"`
	Rank     *int   `json:"rank,omitempty"`
}

type MatchData struct {
	Rounds []Round   `json:"rounds,omitempty"`
	Kills  []Kill    `json:"kills,omitempty"`
	Damage []Damage  `json:"damage,omitempty"`
	Shots  []Shot    `json:"shots,omitempty"`
	Ranks  []RankRow `json:"ranks,omitempty"`
}

// IsSwappedAtRound is true when the team that started CT is playing T in
// round rNum (the JS twin is IsSwappedAtRound).
func IsSwappedAtRound(rNum int) bool { return MR12.Swapped(rNum) }

// WingmanHalf is the regulation half of a Wingman match (MR8: 16 rounds,
// sides swap after round 8).
const WingmanHalf = 8

// WingmanRankType is the rank_type Valve reports for a Wingman skill group.
const WingmanRankType = 7

// Format is a match's round structure: how many rounds a regulation half
// lasts. The zero value means MR12.
type Format struct{ Half int }

// MR12 is the 5v5 format (Premier, Competitive, FACEIT).
var MR12 = Format{Half: RegulationHalf}

func (f Format) half() int {
	if f.Half <= 0 {
		return RegulationHalf
	}
	return f.Half
}

// Swapped is true when the team that started CT is playing T in round rNum.
func (f Format) Swapped(rNum int) bool {
	h := f.half()
	if rNum <= h {
		return false
	}
	if rNum <= 2*h {
		return true
	}
	return ((rNum-2*h-1)/OTHalfLen)%2 == 0
}

// SecondHalfStart is the first round after the halftime swap.
func (f Format) SecondHalfStart() int { return f.half() + 1 }

// FormatFor picks a match's format from its rank rows: Wingman when any
// player carries a Wingman rank, or when the whole match has at most four
// players (2v2 - FACEIT and community demos report no rank type). The same
// rule as the dashboard's regulation().
func FormatFor(rankTypes []int, players int) Format {
	for _, rt := range rankTypes {
		if rt == WingmanRankType {
			return Format{Half: WingmanHalf}
		}
	}
	if players > 0 && players <= 4 {
		return Format{Half: WingmanHalf}
	}
	return MR12
}

// FormatOf is FormatFor over a match document. The player count is the
// larger of the rank rows (players still connected at the end, no bots) and
// the distinct names in kills and damage (which only over-count - a
// substitute or a bot adds a name), so a 5v5 that ended with few humans left
// is never mistaken for a 2v2.
func FormatOf(data MatchData) Format {
	types := make([]int, 0, len(data.Ranks))
	for _, r := range data.Ranks {
		if r.RankType != nil {
			types = append(types, *r.RankType)
		}
	}
	names := map[string]bool{}
	add := func(n string) {
		if n != "" {
			names[n] = true
		}
	}
	for _, k := range data.Kills {
		add(k.AttackerName)
		add(k.VictimName)
	}
	for _, d := range data.Damage {
		add(d.AttackerName)
		add(d.VictimName)
	}
	return FormatFor(types, max(len(data.Ranks), len(names)))
}

func roundWinner(r Round) string {
	if r.WinnerSide != "" {
		return r.WinnerSide
	}
	return r.Winner
}

// ── compute_summary_stats ─────────────────────────────────────────────────

type PlayerKills struct {
	Name  string `json:"name"`
	Kills int    `json:"kills"`
}

type SummaryStats struct {
	ScoreCT       int           `json:"scoreCT"`
	ScoreT        int           `json:"scoreT"`
	Team1         []PlayerKills `json:"team1"`
	Team2         []PlayerKills `json:"team2"`
	DurationTicks int           `json:"durationTicks"`
	KillsTotal    int           `json:"killsTotal"`
	Rounds        int           `json:"rounds"`
}

// ComputeSummaryStats returns {scoreCT, scoreT, team1, team2,
// durationTicks, killsTotal, rounds}. team1 = the side that started on CT,
// team2 = started on T - each sorted by kills desc, ties broken by
// first-appearance order (a stable sort).
func ComputeSummaryStats(data MatchData) SummaryStats {
	rounds := data.Rounds
	format := FormatOf(data)

	teamCT, teamT := 0, 0
	for _, r := range rounds {
		rNum := 0
		if r.RoundNum != nil {
			rNum = *r.RoundNum
		}
		w := strings.ToLower(roundWinner(r))
		if !format.Swapped(rNum) {
			switch w {
			case "ct":
				teamCT++
			case "t", "terrorist":
				teamT++
			}
		} else {
			switch w {
			case "t", "terrorist":
				teamCT++
			case "ct":
				teamT++
			}
		}
	}

	// First-half boundary: pin each player to the identity they had
	// before the regulation side swap so team rosters stay stable.
	halfTick := math.Inf(1)
	for _, r := range rounds {
		if r.RoundNum != nil && *r.RoundNum == format.SecondHalfStart() {
			if r.Start != nil {
				halfTick = *r.Start
			}
			break
		}
	}

	playerKills := map[string]int{}
	playerSide := map[string]string{}
	var order []string
	seen := map[string]bool{}
	touch := func(name string) {
		if !seen[name] {
			seen[name] = true
			order = append(order, name)
		}
	}

	for _, k := range data.Kills {
		tick := math.Inf(1)
		if k.Tick != nil {
			tick = *k.Tick
		}
		inFirstHalf := tick < halfTick
		an, vn := k.AttackerName, k.VictimName
		if an != "" && an != vn {
			touch(an)
			playerKills[an]++
			if inFirstHalf {
				if _, ok := playerSide[an]; !ok && k.AttackerSide != "" {
					playerSide[an] = strings.ToLower(k.AttackerSide)
				}
			}
		}
		if vn != "" {
			touch(vn)
			if _, ok := playerKills[vn]; !ok {
				playerKills[vn] = 0
			}
			if inFirstHalf {
				if _, ok := playerSide[vn]; !ok && k.VictimSide != "" {
					playerSide[vn] = strings.ToLower(k.VictimSide)
				}
			}
		}
	}

	team1 := []PlayerKills{}
	team2 := []PlayerKills{}
	for _, name := range order {
		pk := PlayerKills{Name: name, Kills: playerKills[name]}
		if playerSide[name] == "ct" {
			team1 = append(team1, pk)
		} else {
			team2 = append(team2, pk)
		}
	}
	sort.SliceStable(team1, func(i, j int) bool { return team1[i].Kills > team1[j].Kills })
	sort.SliceStable(team2, func(i, j int) bool { return team2[i].Kills > team2[j].Kills })

	durationTicks := 0
	for _, r := range rounds {
		if r.End != nil && *r.End > float64(durationTicks) {
			durationTicks = int(*r.End)
		}
	}

	killsTotal := 0
	for _, v := range playerKills {
		killsTotal += v
	}

	return SummaryStats{
		ScoreCT:       teamCT,
		ScoreT:        teamT,
		Team1:         team1,
		Team2:         team2,
		DurationTicks: durationTicks,
		KillsTotal:    killsTotal,
		Rounds:        len(rounds),
	}
}

// ── compute_player_rows ────────────────────────────────────────────────────

type PlayerRow struct {
	Name    string `json:"name"`
	Kills   int    `json:"kills"`
	Deaths  int    `json:"deaths"`
	Assists int    `json:"assists"`
}

// ComputePlayerRows returns the full per-player roster for one match.
func ComputePlayerRows(data MatchData) []PlayerRow {
	rows := map[string]*PlayerRow{}
	var order []string
	get := func(name string) *PlayerRow {
		r, ok := rows[name]
		if !ok {
			r = &PlayerRow{Name: name}
			rows[name] = r
			order = append(order, name)
		}
		return r
	}
	for _, k := range data.Kills {
		an, vn, asr := k.AttackerName, k.VictimName, k.AssisterName
		if an != "" && an != vn {
			get(an).Kills++
		}
		if vn != "" {
			get(vn).Deaths++
		}
		if asr != "" && asr != an {
			get(asr).Assists++
		}
	}
	out := make([]PlayerRow, len(order))
	for i, name := range order {
		out[i] = *rows[name]
	}
	return out
}

// ── ranks / labels ─────────────────────────────────────────────────────────

// CompRankNames are the Competitive / Wingman skill-group names
// (rank_type 12 / 7, ranks 1-18). Mirrored in
// the browser by static/matchhero.logic.js's CS_SKILL_GROUPS.
var CompRankNames = map[int]string{
	1: "Silver I", 2: "Silver II", 3: "Silver III", 4: "Silver IV",
	5: "Silver Elite", 6: "Silver Elite Master", 7: "Gold Nova I",
	8: "Gold Nova II", 9: "Gold Nova III", 10: "Gold Nova Master",
	11: "Master Guardian I", 12: "Master Guardian II", 13: "Master Guardian Elite",
	14: "Distinguished Master Guardian", 15: "Legendary Eagle",
	16: "Legendary Eagle Master", 17: "Supreme Master First Class",
	18: "The Global Elite",
}

// PremierRankType is the rank_type of a Premier CS Rating (12 =
// Competitive skill group, 7 = Wingman).
const PremierRankType = 11

// DemoDecidedModes are the mode tokens the DEMO decided rather than the
// uploader - cmd/parser reads the
// server name out of the header, so "faceit" is already the match's own
// account of where it was played and nothing in Ranks can outrank it.
var DemoDecidedModes = map[string]bool{"faceit": true}

// RankLabel returns the display label for a single rank - a Premier
// rating ("17,246"), a Competitive/Wingman skill-group name, or ("", false)
// when unranked (rank == 0).
func RankLabel(rankType, rank int) (string, bool) {
	if rank == 0 {
		return "", false
	}
	switch rankType {
	case PremierRankType:
		return withCommas(rank), true
	case 12, 7:
		name, ok := CompRankNames[rank]
		if !ok {
			name = fmt.Sprintf("Rank %d", rank)
		}
		if rankType == 7 {
			name += " (WM)"
		}
		return name, true
	default:
		return strconv.Itoa(rank), true
	}
}

// PremierRanksPresent reports whether this match carries at least one
// Premier CS Rating. A malformed ranks[] entry is rejected when the JSON is
// decoded, not skipped here; ranks[] is written by our own parser.
func PremierRanksPresent(data MatchData) bool {
	for _, r := range data.Ranks {
		if r.RankType != nil && *r.RankType == PremierRankType && r.Rank != nil && *r.Rank != 0 {
			return true
		}
	}
	return false
}

// ModeLabel is the mode a match should be LABELLED with, uppercased
// ("FACEIT" / "PREM" / "MM").
func ModeLabel(data MatchData, filenameMode string) string {
	token := strings.TrimSpace(filenameMode)
	if DemoDecidedModes[strings.ToLower(token)] {
		return strings.ToUpper(token)
	}
	if PremierRanksPresent(data) {
		return "PREM"
	}
	return strings.ToUpper(token)
}

type RankAverage struct {
	RankType int     `json:"rankType"`
	Avg      float64 `json:"avg"`
	Label    string  `json:"label"`
	Sort     float64 `json:"sort"`
	N        int     `json:"n"`
}

// AvgRank is the average match rank across ranked players (dashboard
// column). ranks mixes rank types (11=Premier rating, 12=Competitive,
// 7=Wingman); a single match is normally one mode, so this averages within
// the DOMINANT rank type - ties broken by first-seen order in Ranks.
func AvgRank(data MatchData) RankAverage {
	byType := map[int][]int{}
	var order []int
	for _, r := range data.Ranks {
		rk := 0
		if r.Rank != nil {
			rk = *r.Rank
		}
		if rk <= 0 {
			continue
		}
		rt := 0
		if r.RankType != nil {
			rt = *r.RankType
		}
		if _, ok := byType[rt]; !ok {
			order = append(order, rt)
		}
		byType[rt] = append(byType[rt], rk)
	}
	if len(order) == 0 {
		return RankAverage{RankType: 0, Avg: 0, Label: "", Sort: 0, N: 0}
	}

	rt := order[0]
	best := len(byType[rt])
	for _, t := range order[1:] {
		if len(byType[t]) > best {
			rt, best = t, len(byType[t])
		}
	}
	vals := byType[rt]
	sum := 0
	for _, v := range vals {
		sum += v
	}
	avg := float64(sum) / float64(len(vals))

	var label string
	var sortVal float64
	switch {
	case rt == PremierRankType:
		label = withCommas(pyRound(avg))
		sortVal = math.Min(avg, 30000) / 30000
	case rt == 12 || rt == 7:
		rounded := pyRound(avg)
		name, ok := CompRankNames[rounded]
		if !ok {
			name = fmt.Sprintf("Rank %d", rounded)
		}
		if rt == 7 {
			name += " (WM)"
		}
		label = name
		sortVal = avg / 18
	default:
		label = fmt.Sprintf("%.0f", avg)
		sortVal = 0
	}

	return RankAverage{
		RankType: rt,
		Avg:      roundTo(avg, 1),
		Label:    label,
		Sort:     roundTo(sortVal, 4),
		N:        len(vals),
	}
}

// withCommas formats a non-negative int with thousands separators
// ("17,246").
func withCommas(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	var out []byte
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// roundHalfEven rounds ties to even, which Go's math.Round
// (round-half-away-from-zero) does NOT do.
//
// It matters: averaging ranks 16 and 17 gives exactly 16.5, which must
// round to 16 ("Legendary Eagle Master"), not math.Round's 17 ("Supreme
// Master First Class"). Every place this package rounds a value that is
// then used as a lookup key or formatted for display must go through this,
// not math.Round.
func roundHalfEven(x float64) float64 {
	floor := math.Floor(x)
	diff := x - floor
	switch {
	case diff < 0.5:
		return floor
	case diff > 0.5:
		return floor + 1
	default:
		if math.Mod(floor, 2) == 0 {
			return floor
		}
		return floor + 1
	}
}

// pyRound rounds to the nearest int, ties to even.
func pyRound(x float64) int {
	return int(roundHalfEven(x))
}

// roundTo is internal/stats.RoundTo: exact decimal rounding, ties to even
// (see its doc for why scale/round/unscale is wrong).
func roundTo(x float64, places int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', places, 64), 64)
	if err != nil {
		return x
	}
	return v
}

// ── Player profile rows ──────────────────────────────────────────────────

func NormSide(s string) string {
	switch strings.ToLower(s) {
	case "ct":
		return "ct"
	case "t", "terrorist":
		return "t"
	default:
		return ""
	}
}

// FirstHalfSideMap returns name -> "ct"|"t" in the FIRST-HALF frame (fixed
// team identity), derived
// from the side-carrying kill/damage events and translated back through
// the halftime swap.
func FirstHalfSideMap(data MatchData) map[string]string {
	return FirstHalfSideMapFor(data, FormatOf(data))
}

// FirstHalfSideMapFor is FirstHalfSideMap with the match format given.
func FirstHalfSideMapFor(data MatchData, format Format) map[string]string {
	m := map[string]string{}
	note := func(name, side string, roundNum *int) {
		s := NormSide(side)
		if name == "" || s == "" || roundNum == nil {
			return
		}
		if _, exists := m[name]; exists {
			return
		}
		if format.Swapped(*roundNum) {
			if s == "ct" {
				m[name] = "t"
			} else {
				m[name] = "ct"
			}
		} else {
			m[name] = s
		}
	}
	for _, k := range data.Kills {
		note(k.AttackerName, k.AttackerSide, k.RoundNum)
		note(k.VictimName, k.VictimSide, k.RoundNum)
	}
	for _, d := range data.Damage {
		note(d.AttackerName, d.AttackerSide, d.RoundNum)
		note(d.VictimName, d.VictimSide, d.RoundNum)
	}
	return m
}

// winnerTeam: 1 = the first-half-CT team won, 2 = first-half-T team won,
// 0 = draw.
func winnerTeam(data MatchData) int {
	format := FormatOf(data)
	teamCT, teamT := 0, 0
	for _, r := range data.Rounds {
		rNum := 0
		if r.RoundNum != nil {
			rNum = *r.RoundNum
		}
		w := strings.ToLower(roundWinner(r))
		if !format.Swapped(rNum) {
			switch w {
			case "ct":
				teamCT++
			case "t", "terrorist":
				teamT++
			}
		} else {
			switch w {
			case "t", "terrorist":
				teamCT++
			case "ct":
				teamT++
			}
		}
	}
	switch {
	case teamCT > teamT:
		return 1
	case teamT > teamCT:
		return 2
	default:
		return 0
	}
}

// WeaponStats is one weapon's shots, hits and kills.
type WeaponStats struct {
	Shots int `json:"shots"`
	Hits  int `json:"hits"`
	Kills int `json:"kills"`
}

type ProfileRow struct {
	Name       string                  `json:"name"`
	SteamID    string                  `json:"steam_id,omitempty"`
	Kills      int                     `json:"kills"`
	Deaths     int                     `json:"deaths"`
	Assists    int                     `json:"assists"`
	HS         int                     `json:"hs"`
	Dmg        int                     `json:"dmg"`
	KastRounds int                     `json:"kast_rounds"`
	Team       int                     `json:"team"`
	Win        *bool                   `json:"win"`
	RankType   *int                    `json:"rank_type,omitempty"`
	Rank       *int                    `json:"rank,omitempty"`
	Weapons    map[string]*WeaponStats `json:"weapons"`
	// WeaponOrder is Weapons' keys in first-use order. The players rollup
	// sorts weapons with a stable sort, so ties - and which weapons survive
	// the top-10 cut on the player page - depend on it.
	WeaponOrder []string `json:"-"`
}

// ComputePlayerProfileRows returns one profile row per player of the match
// (team, win, K/D/A, headshots, damage, KAST rounds, rank and per-weapon
// stats) - the per-match input of the players pages.
func ComputePlayerProfileRows(data MatchData) []ProfileRow {
	fh := FirstHalfSideMap(data)
	winner := winnerTeam(data)

	steamByName := map[string]string{}
	type rankPair struct {
		RankType *int
		Rank     *int
	}
	rankByName := map[string]rankPair{}
	for _, r := range data.Ranks {
		if r.Name == "" {
			continue
		}
		if r.SteamID != "" {
			steamByName[r.Name] = r.SteamID
		}
		rankByName[r.Name] = rankPair{RankType: r.RankType, Rank: r.Rank}
	}

	rows := map[string]*ProfileRow{}
	var order []string
	get := func(name string) *ProfileRow {
		r, ok := rows[name]
		if !ok {
			team := 0
			switch fh[name] {
			case "ct":
				team = 1
			case "t":
				team = 2
			}
			var win *bool
			if !(winner == 0 || team == 0) {
				w := winner == team
				win = &w
			}
			rp := rankByName[name]
			r = &ProfileRow{
				Name:     name,
				SteamID:  steamByName[name],
				Team:     team,
				Win:      win,
				RankType: rp.RankType,
				Rank:     rp.Rank,
				Weapons:  map[string]*WeaponStats{},
			}
			rows[name] = r
			order = append(order, name)
		}
		return r
	}

	wpn := func(r *ProfileRow, weapon string) *WeaponStats {
		key := strings.ToLower(weapon)
		if key == "" {
			key = "unknown"
		}
		w, ok := r.Weapons[key]
		if !ok {
			w = &WeaponStats{}
			r.Weapons[key] = w
			r.WeaponOrder = append(r.WeaponOrder, key)
		}
		return w
	}

	for _, k := range data.Kills {
		an, vn, asr := k.AttackerName, k.VictimName, k.AssisterName
		if an != "" && an != vn {
			r := get(an)
			r.Kills++
			if k.Headshot {
				r.HS++
			}
			wpn(r, k.Weapon).Kills++
		}
		if vn != "" {
			get(vn).Deaths++
		}
		if asr != "" && asr != an {
			get(asr).Assists++
		}
	}

	// Clamp each hit to the victim's remaining health at that instant (a
	// killing blow's raw dmg_health can exceed the HP actually left) so
	// ADR matches the HLTV/csstats-style "normalized" convention instead
	// of summing the game's raw, sometimes-overkill damage values.
	type livesKey struct {
		round int
		name  string
	}
	lives := map[livesKey][]Damage{}
	var livesOrder []livesKey
	for _, d := range data.Damage {
		an, vn := d.AttackerName, d.VictimName
		if an != "" && vn != "" && an != vn {
			rn := 0
			if d.RoundNum != nil {
				rn = *d.RoundNum
			}
			lk := livesKey{round: rn, name: vn}
			if _, ok := lives[lk]; !ok {
				livesOrder = append(livesOrder, lk)
			}
			lives[lk] = append(lives[lk], d)
		}
	}
	for _, lk := range livesOrder {
		evs := lives[lk]
		sort.SliceStable(evs, func(i, j int) bool { return evs[i].Tick < evs[j].Tick })
		health := 100
		for _, d := range evs {
			raw := d.DmgHealth
			actual := raw
			if actual > health {
				actual = health
			}
			if actual < 0 {
				actual = 0
			}
			health -= raw
			if health < 0 {
				health = 0
			}
			r := get(d.AttackerName)
			r.Dmg += actual
			wpn(r, d.Weapon).Hits++
		}
	}

	for _, s := range data.Shots {
		if s.PlayerName != "" {
			wpn(get(s.PlayerName), s.Weapon).Shots++
		}
	}

	// KAST rounds - mirrors match.html's kastRounds Set: a round counts if
	// the player got a Kill or Assist that round, or wasn't a kill victim
	// (i.e. Survived) that round. Only players already known from the
	// loops above are credited (no new rows created here).
	kastRounds := map[string]map[int]bool{}
	for _, name := range order {
		kastRounds[name] = map[int]bool{}
	}
	deadByRound := map[int]map[string]bool{}
	for _, k := range data.Kills {
		if k.RoundNum == nil {
			continue
		}
		rnum := *k.RoundNum
		an, vn, asr := k.AttackerName, k.VictimName, k.AssisterName
		if an != "" && an != vn {
			if set, ok := kastRounds[an]; ok {
				set[rnum] = true
			}
		}
		if asr != "" && asr != an {
			if set, ok := kastRounds[asr]; ok {
				set[rnum] = true
			}
		}
		if vn != "" {
			if deadByRound[rnum] == nil {
				deadByRound[rnum] = map[string]bool{}
			}
			deadByRound[rnum][vn] = true
		}
	}
	for _, r := range data.Rounds {
		if r.RoundNum == nil {
			continue
		}
		rnum := *r.RoundNum
		dead := deadByRound[rnum]
		for _, name := range order {
			if !dead[name] {
				kastRounds[name][rnum] = true
			}
		}
	}
	for _, name := range order {
		rows[name].KastRounds = len(kastRounds[name])
	}

	out := make([]ProfileRow, len(order))
	for i, name := range order {
		out[i] = *rows[name]
	}
	return out
}
