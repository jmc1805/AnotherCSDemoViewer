package moments

import (
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/weaponclass"
	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
)

// MomentsSchema: bump when the row shape changes - every cached index
// older than this is rebuilt. Matches analysis/moments.py's MOMENTS_SCHEMA.
// 6: utility rows carry a clip window (utilityAfterTicks), so they preview.
// 7: flash/HE rows are zoned by the region they burst over (ZoneUnder), and
// the doubled flashes of older parses are collapsed (DedupeFlashes).
// 8: `opps` never names a teammate (a teamkill), and `mates` never names the
// subject (a self-flash or self-damage).
const MomentsSchema = 8

// DedupeFlashes drops the second copy of each flash in a parse made before
// cmd/parser de-duplicated them: demoinfocs dispatched FlashExplode once from
// the demo's game event and once from the projectile's destroy, same frame,
// same thrower (every corpus match had exactly 2× its flashes). One thrower
// cannot detonate two flashes on one tick, so (tick, thrower) is the identity.
// Order is preserved and a clean parse passes through unchanged.
func DedupeFlashes(flashes []UtilEvent) []UtilEvent {
	type key struct {
		tick    int
		thrower string
	}
	seen := make(map[key]bool, len(flashes))
	out := make([]UtilEvent, 0, len(flashes))
	for _, f := range flashes {
		if f.Tick != nil {
			k := key{*f.Tick, f.ThrowerName}
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, f)
	}
	return out
}

const (
	Tickrate         = 64
	TradeWindowTicks = 5 * Tickrate // a death avenged within 5s is a trade
	DefaultTeamSize  = 5
	EarlyRoundSecs   = 15 // opening phase of a live round
	LateRoundSecs    = 95 // last stretch before the round times out

	// utilityAfterTicks: how long a utility clip runs past the event tick
	// (detonation for a flash/HE, bloom/ignition start for a smoke/molotov).
	// A kill's 0.5 s tail would end the clip before the effect shows: a
	// smoke's bloom and a fire's spread both take ~2 s (measured - see
	// CLAUDE.md's utility rendering section). The lead-in is a kill's, which
	// covers the throw.
	utilityAfterTicks = 2 * Tickrate
)

// ── teamplay thresholds ────────────────────────────────────────────────────
// Every number here was set by measuring what it produces over the whole
// corpus (18 matches, 363 rounds), not by picking a value that sounds
// right - see analysis/moments.py's own comment for the measured rates.
const (
	SupportWindowTicks   = 5 * Tickrate // flash -> teammate's kill    0.20/round
	CrossfireWindowTicks = 3 * Tickrate // two teammates, one enemy    1.43/round
	ExecuteWindowTicks   = 6 * Tickrate // span of one utility burst   0.60/round
	ExecuteMinUtil       = 3            // pieces of utility in the burst
	ExecuteMinPlayers    = 2            // distinct throwers
	ExecuteMaxSpread     = 700.0        // world units from the burst's centroid
)

// A flash's blind[] entries land on the same tick as the detonation, give
// or take the couple of frames the game takes to apply them.
const flashJoinTicks = 16

// HE damage is dealt on the detonation frame; a small window absorbs the
// multi-frame application without picking up unrelated gunfire.
const heJoinTicks = 12

// weaponClass matches analysis/moments.py's weapon_class() - delegated to
// internal/analysis/weaponclass, split out ahead of schedule in Phase 2
// because internal/analysis/features needed it first (see that package's
// doc comment).
func weaponClass(weapon string) string { return weaponclass.Class(weapon) }

// weaponLabel: short display name, e.g. "weapon_m4a1_silencer" -> "M4A1-S".
// Matches analysis/moments.py's weapon_label(). Kept local rather than
// folded into internal/analysis/weaponclass, which that package's own doc
// comment scopes to weapon_class() only.
func weaponLabel(weapon string) string {
	w := strings.ToLower(weapon)
	w = strings.TrimPrefix(w, "weapon_")
	special := map[string]string{
		"m4a1_silencer": "M4A1-S", "usps": "USP-S", "ssg08": "SSG 08",
		"hegrenade": "HE", "incgrenade": "Incendiary", "ak47": "AK-47",
		"dual_berettas": "Dualies", "zeus_x27": "Zeus", "galilar": "Galil",
		"world": "World", "mp5sd": "MP5-SD",
	}
	if v, ok := special[w]; ok {
		return v
	}
	if w == "" {
		return ""
	}
	return strings.ToUpper(w)
}

func normSide(s string) string { return matchsummary.NormSide(s) }

// classifyBuy is the coarse buy type from a side's equipment value at
// freeze-time end. Matches analysis/moments.py's classify_buy(). equip
// nil means "unknown", never coerced to "eco".
func classifyBuy(equip *int, roundNum int) string {
	if roundNum == 1 || roundNum == matchsummary.RegulationHalf+1 {
		return "pistol"
	}
	if equip == nil {
		return ""
	}
	switch {
	case *equip < 5000:
		return "eco"
	case *equip < 10000:
		return "force"
	case *equip < 20000:
		return "semi"
	default:
		return "full"
	}
}

// RoundLookupFn resolves a tick to the round it fell in, matching
// analysis/moments.py's round_lookup(). Ticks before the first round or
// in a post-round gap resolve to the nearest preceding round.
type RoundLookupFn func(tick *int) *int

func RoundLookup(rounds []Round) RoundLookupFn {
	type span struct {
		start int
		num   int
	}
	var spans []span
	for _, r := range rounds {
		if r.RoundNum == nil {
			continue
		}
		start := 0
		if r.Start != nil {
			start = *r.Start
		}
		spans = append(spans, span{start, *r.RoundNum})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })

	return func(tick *int) *int {
		if tick == nil || len(spans) == 0 {
			return nil
		}
		// bisect_right(starts, tick) - 1
		i := sort.Search(len(spans), func(i int) bool { return spans[i].start > *tick }) - 1
		if i < 0 {
			i = 0
		}
		n := spans[i].num
		return &n
	}
}

// roundNumOf: a row's round - the parser's own round_num when present,
// else resolved from tick. Matches analysis/moments.py's _round_num_of().
func roundNumOf(rowRoundNum, tick *int, lookup RoundLookupFn) *int {
	if rowRoundNum != nil {
		return rowRoundNum
	}
	return lookup(tick)
}

// teamOf: fixed team identity (1 = first-half CT, 2 = first-half T).
// Matches analysis/moments.py's _team_of().
func teamOf(firstHalfSide string) int {
	switch firstHalfSide {
	case "ct":
		return 1
	case "t":
		return 2
	default:
		return 0
	}
}

// RosterSideMap: name -> first-half side, from EVERY side-carrying event,
// not just kills/damage (which is all internal/matchsummary.FirstHalfSideMap
// covers). Folding in blind[] and shots[] is what keeps team size correct
// for clutch detection - see analysis/moments.py's roster_side_map() doc
// comment for the bug this prevents.
func RosterSideMap(data *MatchData, lookup RoundLookupFn) map[string]string {
	msData := matchsummary.MatchData{}
	for _, k := range data.Kills {
		msData.Kills = append(msData.Kills, matchsummary.Kill{
			AttackerName: k.AttackerName, AttackerSide: k.AttackerSide,
			VictimName: k.VictimName, VictimSide: k.VictimSide, RoundNum: k.RoundNum,
		})
	}
	for _, d := range data.Damage {
		msData.Damage = append(msData.Damage, matchsummary.Damage{
			AttackerName: d.AttackerName, AttackerSide: d.AttackerSide,
			VictimName: d.VictimName, VictimSide: d.VictimSide, RoundNum: d.RoundNum,
		})
	}
	m := matchsummary.FirstHalfSideMap(msData)

	note := func(name, side string, rn *int) {
		s := normSide(side)
		if name == "" || s == "" || rn == nil {
			return
		}
		if _, exists := m[name]; exists {
			return
		}
		if matchsummary.IsSwappedAtRound(*rn) {
			if s == "ct" {
				m[name] = "t"
			} else {
				m[name] = "ct"
			}
		} else {
			m[name] = s
		}
	}

	for _, b := range data.Blind {
		rn := roundNumOf(b.RoundNum, b.Tick, lookup)
		note(b.AttackerName, b.AttackerSide, rn)
		note(b.VictimName, b.VictimSide, rn)
	}
	for _, s := range data.Shots {
		rn := roundNumOf(s.RoundNum, s.Tick, lookup)
		note(s.PlayerName, s.PlayerSide, rn)
	}
	return m
}

// SideAtRound: which side a player is on in roundNum, given their
// first-half side. Matches analysis/moments.py's side_at_round().
func SideAtRound(firstHalfSide string, roundNum *int) string {
	if firstHalfSide == "" || roundNum == nil {
		return ""
	}
	if matchsummary.IsSwappedAtRound(*roundNum) {
		if firstHalfSide == "ct" {
			return "t"
		}
		return "ct"
	}
	return firstHalfSide
}

// siteLabel: 'bombsite_a' / 'BombsiteA' / 'A' -> 'A'. Matches
// analysis/moments.py's _site_label(). "" (not a real site name) covers
// the parser's literal "not_planted" on rounds where the bomb never went
// down, plus "none"/"unknown"/empty.
func siteLabel(site string) string {
	s := strings.ToLower(strings.TrimSpace(site))
	switch s {
	case "", "not_planted", "none", "unknown":
		return ""
	}
	if strings.HasSuffix(s, "a") {
		return "A"
	}
	if strings.HasSuffix(s, "b") {
		return "B"
	}
	return strings.ToUpper(s)
}

// roundWinner mirrors internal/matchsummary's identically-named helper
// (WinnerSide wins over the older Winner field name) - not exported from
// that package since this is the only other caller and the shapes differ
// (this package's Round carries bomb_plant/bomb_site/economy too).
func roundWinner(r Round) string {
	if r.WinnerSide != "" {
		return r.WinnerSide
	}
	return r.Winner
}

// names: a moment's player list - the names given, blanks dropped,
// de-duplicated, order preserved. Matches analysis/moments.py's _names().
func names(values ...string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// opponents is names() for an `opps` list: it drops anyone on `team`, so a
// teamkill's victim (or killer) never reads as an opponent. A name whose
// team is unknown is kept, and so is everyone when `team` itself is unknown.
func opponents(team int, sideMap map[string]string, values ...string) []string {
	out := names(values...)
	if team == 0 {
		return out
	}
	kept := out[:0]
	for _, v := range out {
		if teamOf(sideMap[v]) != team {
			kept = append(kept, v)
		}
	}
	return kept
}

// BuildMatchIndex builds the full moment index for one match. zones may be
// nil (no zone data available at all, e.g. in tests) - see ZoneStore's doc
// comment. Matches analysis/moments.py's build_match_index().
func BuildMatchIndex(data *MatchData, meta Meta, zones ZoneStore) *Index {
	// Parses before 2026-09-27 carry every flash twice (see DedupeFlashes);
	// a shallow copy keeps the caller's data untouched.
	dd := *data
	dd.Flashes = DedupeFlashes(data.Flashes)
	data = &dd

	kills := append([]Kill(nil), data.Kills...)
	sort.SliceStable(kills, func(i, j int) bool {
		ti, tj := 0, 0
		if kills[i].Tick != nil {
			ti = *kills[i].Tick
		}
		if kills[j].Tick != nil {
			tj = *kills[j].Tick
		}
		return ti < tj
	})

	lookup := RoundLookup(data.Rounds)
	sideMap := RosterSideMap(data, lookup)

	// Roster size per side per round, from fixed team identity, not from
	// who happens to appear in a round's kill events.
	teamSizes := map[int]int{1: 0, 2: 0}
	for _, fh := range sideMap {
		if t := teamOf(fh); t != 0 {
			teamSizes[t]++
		}
	}
	for _, t := range [2]int{1, 2} {
		if teamSizes[t] == 0 {
			teamSizes[t] = DefaultTeamSize
		}
	}

	rounds, roundByNum := buildRounds(data.Rounds, kills, data.Damage, teamSizes)

	// Detected once, consumed twice: the kill rows name the teammate who
	// set them up, and supportMoments turns the same links into moments
	// of their own from the flasher's side.
	supports := supportLinks(data, kills, sideMap)
	util := utilMoments(data, lookup, roundByNum, sideMap)
	joinFlashSupport(util, supports)

	var momentsOut []*Moment
	momentsOut = append(momentsOut, killMoments(kills, roundByNum, sideMap, teamSizes, supports)...)
	momentsOut = append(momentsOut, supportMoments(supports, roundByNum, sideMap)...)
	momentsOut = append(momentsOut, crossfireMoments(data.Damage, roundByNum, sideMap)...)
	momentsOut = append(momentsOut, util...)
	momentsOut = append(momentsOut, executeMoments(util, kills, roundByNum, sideMap, siteCentroids(data))...)
	momentsOut = append(momentsOut, roundMoments(rounds)...)

	// Every row carries both player lists, [] when nobody else was
	// involved - enforced in one place, same reasoning as the utility
	// effect counters.
	for _, m := range momentsOut {
		if _, ok := m.Attrs["mates"]; !ok {
			m.Attrs["mates"] = []string{}
		}
		if _, ok := m.Attrs["opps"]; !ok {
			m.Attrs["opps"] = []string{}
		}
	}

	sort.SliceStable(momentsOut, func(i, j int) bool {
		ri, rj := 0, 0
		if momentsOut[i].Round != nil {
			ri = *momentsOut[i].Round
		}
		if momentsOut[j].Round != nil {
			rj = *momentsOut[j].Round
		}
		if ri != rj {
			return ri < rj
		}
		ti, tj := 0, 0
		if momentsOut[i].Tick != nil {
			ti = *momentsOut[i].Tick
		}
		if momentsOut[j].Tick != nil {
			tj = *momentsOut[j].Tick
		}
		return ti < tj
	})

	ranksByName := map[string]RankRow{}
	for _, r := range data.Ranks {
		ranksByName[r.Name] = r
	}
	sortedNames := make([]string, 0, len(sideMap))
	for n := range sideMap {
		sortedNames = append(sortedNames, n)
	}
	sort.Strings(sortedNames)
	players := make([]IndexPlayer, 0, len(sortedNames))
	for _, name := range sortedNames {
		rk := ranksByName[name]
		players = append(players, IndexPlayer{
			Name: name, SteamID: rk.SteamID, Team: teamOf(sideMap[name]),
			RankType: rk.RankType, Rank: rk.Rank,
		})
	}

	hasCoords := false
	for _, k := range kills {
		if k.VictimX != nil {
			hasCoords = true
			break
		}
	}
	hasBlind := len(data.Blind) > 0
	hasUtilCoords := false
	for _, group := range [][]UtilEvent{data.Smokes, data.Infernos, data.Flashes, data.HE} {
		for _, u := range group {
			if u.X != nil {
				hasUtilCoords = true
				break
			}
		}
		if hasUtilCoords {
			break
		}
	}

	mapSource := data.MapName
	if mapSource == "" {
		mapSource = meta.Map
	}
	mapCanon := maps.Canonical(mapSource)
	zonesAvailable := zones != nil && zones.HasZones(mapCanon)
	if zonesAvailable {
		for _, m := range momentsOut {
			if m.X != nil && m.Y != nil {
				// "" is Python's None here (no region contains the point) and
				// must reach the wire as null, like the rest of the index.
				zone := ""
				if (m.Kind == "flash" || m.Kind == "he") && m.Z != nil {
					// A detonation in the air: the region it went off over.
					zone = zones.ZoneUnder(mapCanon, *m.X, *m.Y, *m.Z)
				} else {
					zone = zones.ZoneOf(mapCanon, *m.X, *m.Y, m.Z)
				}
				if zone != "" {
					m.Attrs["zone"] = zone
				} else {
					m.Attrs["zone"] = nil
				}
			}
		}
	}

	return &Index{
		V: MomentsSchema, Match: meta.File, Stem: meta.Stem,
		Map: mapCanon, MapKey: maps.Canonical(meta.Map),
		Mode: meta.Mode, PlayedEpoch: meta.PlayedEpoch, PlayedLabel: meta.PlayedLabel,
		Demo: meta.Demo, Tickrate: Tickrate, TeamSizes: teamSizes,
		Caps: Caps{
			KillCoords: hasCoords, BlindPairs: hasBlind,
			UtilCoords: hasUtilCoords, HasZones: zonesAvailable,
		},
		Players: players, Rounds: rounds, Moments: momentsOut,
	}
}

// buildRounds: round context rows - the join table every moment attaches
// to. Matches analysis/moments.py's _build_rounds().
func buildRounds(roundsRaw []Round, kills []Kill, damage []Damage, teamSizes map[int]int) ([]*RoundRow, map[int]*RoundRow) {
	firstDmg := map[int]int{}
	for _, d := range damage {
		if d.RoundNum == nil || d.Tick == nil {
			continue
		}
		if cur, ok := firstDmg[*d.RoundNum]; !ok || *d.Tick < cur {
			firstDmg[*d.RoundNum] = *d.Tick
		}
	}
	firstKill := map[int]int{}
	for _, k := range kills {
		if k.RoundNum == nil || k.Tick == nil {
			continue
		}
		if cur, ok := firstKill[*k.RoundNum]; !ok || *k.Tick < cur {
			firstKill[*k.RoundNum] = *k.Tick
		}
	}

	var rounds []*RoundRow
	byNum := map[int]*RoundRow{}
	for _, r := range roundsRaw {
		if r.RoundNum == nil {
			continue
		}
		rn := *r.RoundNum
		var eco Economy
		if r.Economy != nil {
			eco = *r.Economy
		}
		winner := normSide(roundWinner(r))
		swapped := matchsummary.IsSwappedAtRound(rn)
		winnerTeam := 0
		switch winner {
		case "ct":
			if swapped {
				winnerTeam = 2
			} else {
				winnerTeam = 1
			}
		case "t":
			if swapped {
				winnerTeam = 1
			} else {
				winnerTeam = 2
			}
		}
		half := 1
		if swapped {
			half = 2
		}
		var fc *int
		if v, ok := firstDmg[rn]; ok {
			fc = &v
		} else if v, ok := firstKill[rn]; ok {
			fc = &v
		}
		row := &RoundRow{
			N: rn, Start: r.Start, FreezeEnd: r.FreezeEnd, End: r.End,
			Winner: winner, WinnerTeam: winnerTeam, Reason: r.Reason,
			BombPlant: r.BombPlant, BombSite: siteLabel(r.BombSite), Half: half,
			CTEquip: eco.CTEquip, TEquip: eco.TEquip,
			BuyCT: classifyBuy(eco.CTEquip, rn), BuyT: classifyBuy(eco.TEquip, rn),
			FirstContact: fc,
			TeamSizes:    map[int]int{1: teamSizes[1], 2: teamSizes[2]},
		}
		rounds = append(rounds, row)
		byNum[rn] = row
	}
	return rounds, byNum
}
