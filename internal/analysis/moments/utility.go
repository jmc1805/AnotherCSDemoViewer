package moments

import (
	"math"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/pymath"
)

// utilTick returns the event's own tick field (flashes[]/he[] use "tick",
// smokes[]/infernos[] use "start_tick", selected by useStart).
func utilTick(ev UtilEvent, useStart bool) *int {
	if useStart {
		return ev.StartTick
	}
	return ev.Tick
}

// utilMoments: every thrown smoke/molotov/flash/HE, with its effect
// joined in from blind[] and damage[].
func utilMoments(data *MatchData, lookup RoundLookupFn, roundByNum map[int]*RoundRow, sideMap map[string]string) []*Moment {
	format := FormatOf(data)
	emit := func(kind string, ev UtilEvent, useStart bool) *Moment {
		tick := utilTick(ev, useStart)
		rn := roundNumOf(ev.RoundNum, tick, lookup)
		var rnVal int
		if rn != nil {
			rnVal = *rn
		}
		rd := roundByNum[rnVal]
		if rd == nil {
			rd = &RoundRow{}
		}
		thrower := ev.ThrowerName
		fh := sideMap[thrower]
		side := SideAtRound(format, fh, rn)
		team := teamOf(fh)
		freezeEnd := rd.FreezeEnd
		if freezeEnd == nil {
			freezeEnd = rd.Start
		}
		plant := rd.BombPlant
		var tInto any
		if tick != nil && freezeEnd != nil {
			tInto = roundTo(float64(*tick-*freezeEnd)/Tickrate, 2)
		}
		bombPlanted := plant != nil && tick != nil && *tick >= *plant
		var wonRound any
		if team != 0 && rd.WinnerTeam != 0 {
			wonRound = rd.WinnerTeam == team
		}
		buySelf := ""
		if side == "ct" {
			buySelf = rd.BuyCT
		} else {
			buySelf = rd.BuyT
		}
		attrs := map[string]any{
			"round": rnVal, "tick": optInt(tick), "util_kind": kind,
			"t_into_round": tInto,
			"bomb_planted": bombPlanted,
			"bomb_site":    optStr(rd.BombSite),
			"half":         rd.Half,
			"round_reason": optStr(rd.Reason),
			"won_round":    wonRound,
			"buy_self":     optStr(buySelf),
		}
		// A window makes the row previewable/recordable like any kill.
		// The tail is clamped to the round's end plus a kill's own overrun
		// (ForKillSpan's rule), so a nade at the buzzer can't run into the
		// next round's freeze time.
		var startTick, endTick *int
		if tick != nil {
			s, e := clipWindowForKillSpan(*tick, *tick+utilityAfterTicks-clipAfterTicks, rd.Start, rd.End)
			startTick, endTick = &s, &e
		}
		return &Moment{
			Kind: kind, Round: rn, Tick: tick, StartTick: startTick, EndTick: endTick,
			Player: thrower, Side: side, Team: team,
			Other: "", OtherSide: "", OtherTeam: 0,
			X: ev.X, Y: ev.Y, Z: ev.Z,
			Label: strings.ToUpper(kind[:1]) + kind[1:], Detail: "",
			Attrs: attrs,
		}
	}

	var out []*Moment
	for _, s := range data.Smokes {
		out = append(out, emit("smoke", s, true))
	}
	for _, s := range data.Infernos {
		m := emit("molotov", s, true)
		m.Attrs["weapon"] = optStr(s.Weapon)
		out = append(out, m)
	}
	for _, f := range data.Flashes {
		out = append(out, emit("flash", f, false))
	}
	for _, h := range data.HE {
		out = append(out, emit("he", h, false))
	}

	// Effect counters start at a real zero on every piece of utility.
	for _, m := range out {
		switch m.Kind {
		case "flash":
			setDefault(m.Attrs, "enemies_flashed", 0)
			setDefault(m.Attrs, "friends_flashed", 0)
			setDefault(m.Attrs, "blind_time", 0.0)
			setDefault(m.Attrs, "friendly_blind_time", 0.0)
		case "he", "molotov":
			setDefault(m.Attrs, "damage", 0)
			setDefault(m.Attrs, "team_damage", 0)
			setDefault(m.Attrs, "enemies_hit", 0)
		}
	}

	joinFlashEffect(out, data.Blind, sideMap)
	joinHeEffect(out, data.Damage)
	for _, m := range out {
		m.Detail = utilDetail(m)
	}
	return out
}

func setDefault(m map[string]any, key string, val any) {
	if _, ok := m[key]; !ok {
		m[key] = val
	}
}

func momentTick(m *Moment) int {
	if m.Tick == nil {
		return 0
	}
	return *m.Tick
}

// joinFlashEffect stamps each flash row with the enemies and teammates it
// blinded, joined from blind[] by thrower and tick (flashJoinTicks).
func joinFlashEffect(momentsList []*Moment, blind []Blind, sideMap map[string]string) {
	var flashes []*Moment
	for _, m := range momentsList {
		if m.Kind == "flash" {
			flashes = append(flashes, m)
		}
	}
	if len(flashes) == 0 {
		return
	}
	sort.SliceStable(flashes, func(i, j int) bool { return momentTick(flashes[i]) < momentTick(flashes[j]) })
	ticks := make([]int, len(flashes))
	for i, m := range flashes {
		ticks[i] = momentTick(m)
	}
	for _, b := range blind {
		if b.Tick == nil {
			continue
		}
		t := *b.Tick
		i := sort.SearchInts(ticks, t-flashJoinTicks)
		var best *Moment
		for i < len(flashes) && ticks[i] <= t+flashJoinTicks {
			if flashes[i].Player == b.AttackerName {
				best = flashes[i]
				break
			}
			i++
		}
		if best == nil {
			continue
		}
		a := best.Attrs
		dur := b.BlindDuration
		victimFH := sideMap[b.VictimName]
		friendly := teamOf(victimFH) == best.Team && best.Team != 0
		if friendly {
			a["friends_flashed"] = asInt(a["friends_flashed"]) + 1
		} else {
			a["enemies_flashed"] = asInt(a["enemies_flashed"]) + 1
		}
		who := b.VictimName
		bucketKey := "opps"
		if friendly {
			bucketKey = "mates"
		}
		bucket, _ := a[bucketKey].([]string)
		// A self-flash or self-damage still counts as friendly above, but the
		// subject is not their own teammate.
		if who != "" && who != best.Player && !containsStr(bucket, who) {
			bucket = append(bucket, who)
		}
		a[bucketKey] = bucket
		if friendly {
			a["friendly_blind_time"] = roundTo(asFloat(a["friendly_blind_time"])+dur, 2)
		} else {
			a["blind_time"] = roundTo(asFloat(a["blind_time"])+dur, 2)
		}
	}
}

// joinHeEffect stamps each HE row with the damage it dealt, joined from
// damage[] by thrower and tick (heJoinTicks).
func joinHeEffect(momentsList []*Moment, damage []Damage) {
	var hes []*Moment
	for _, m := range momentsList {
		if m.Kind == "he" || m.Kind == "molotov" {
			hes = append(hes, m)
		}
	}
	if len(hes) == 0 {
		return
	}
	sort.SliceStable(hes, func(i, j int) bool { return momentTick(hes[i]) < momentTick(hes[j]) })
	ticks := make([]int, len(hes))
	for i, m := range hes {
		ticks[i] = momentTick(m)
	}
	for _, d := range damage {
		w := strings.ToLower(d.Weapon)
		if !strings.Contains(w, "grenade") && !strings.Contains(w, "molotov") && !strings.Contains(w, "inferno") {
			continue
		}
		if d.Tick == nil {
			continue
		}
		t := *d.Tick
		span := heJoinTicks
		if !strings.Contains(w, "grenade") {
			span = 8 * Tickrate
		}
		i := sort.SearchInts(ticks, t-span)
		var best *Moment
		for i < len(hes) && ticks[i] <= t+heJoinTicks {
			if hes[i].Player == d.AttackerName {
				best = hes[i]
			}
			i++
		}
		if best == nil {
			continue
		}
		a := best.Attrs
		dmg := 0
		if d.DmgHealth != nil {
			dmg = *d.DmgHealth
		}
		friendly := normSide(d.VictimSide) == best.Side
		who := d.VictimName
		bucketKey := "opps"
		if friendly {
			bucketKey = "mates"
		}
		bucket, _ := a[bucketKey].([]string)
		// A self-flash or self-damage still counts as friendly above, but the
		// subject is not their own teammate.
		if who != "" && who != best.Player && !containsStr(bucket, who) {
			bucket = append(bucket, who)
		}
		a[bucketKey] = bucket
		if friendly {
			a["team_damage"] = asInt(a["team_damage"]) + dmg
		} else {
			a["damage"] = asInt(a["damage"]) + dmg
			a["enemies_hit"] = asInt(a["enemies_hit"]) + 1
		}
	}
}

func containsStr(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}

func asInt(v any) int {
	if v == nil {
		return 0
	}
	if i, ok := v.(int); ok {
		return i
	}
	return 0
}

func asFloat(v any) float64 {
	if v == nil {
		return 0
	}
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

// supportLink: a flash that directly enabled a teammate's kill.
type supportLink struct {
	kill          Kill
	flasher       string
	killer        string
	victim        string
	tick          int // the flash's own tick
	killTick      int
	blindDuration float64
	lead          float64
}

// supportLinks finds every blind of an enemy, by a teammate of the killer,
// in the SupportWindowTicks before that enemy's death.
func supportLinks(data *MatchData, kills []Kill, sideMap map[string]string) []supportLink {
	var blind []Blind
	for _, b := range data.Blind {
		if b.Tick != nil {
			blind = append(blind, b)
		}
	}
	sort.SliceStable(blind, func(i, j int) bool { return *blind[i].Tick < *blind[j].Tick })
	if len(blind) == 0 || len(kills) == 0 {
		return nil
	}
	ticks := make([]int, len(blind))
	for i, b := range blind {
		ticks[i] = *b.Tick
	}
	var out []supportLink
	for _, k := range kills {
		if k.Tick == nil || k.AttackerName == "" || k.VictimName == "" || k.AttackerName == k.VictimName || k.Suicide {
			continue
		}
		t := *k.Tick
		atkTeam := teamOf(sideMap[k.AttackerName])
		if atkTeam == 0 {
			continue
		}
		i := sort.SearchInts(ticks, t-SupportWindowTicks)
		for i < len(blind) && ticks[i] <= t {
			b := blind[i]
			i++
			flasher := b.AttackerName
			if b.VictimName != k.VictimName || flasher == "" || flasher == k.AttackerName {
				continue
			}
			if teamOf(sideMap[flasher]) != atkTeam {
				continue
			}
			if float64(t) > float64(*b.Tick)+b.BlindDuration*Tickrate {
				continue
			}
			out = append(out, supportLink{
				kill: k, flasher: flasher, killer: k.AttackerName, victim: k.VictimName,
				tick: *b.Tick, killTick: t,
				blindDuration: roundTo(b.BlindDuration, 2),
				lead:          roundTo(float64(t-*b.Tick)/Tickrate, 2),
			})
			break
		}
	}
	return out
}

// supportMoments: one row per flash that converted, from the flasher's
// point of view.
func supportMoments(links []supportLink, roundByNum map[int]*RoundRow, sideMap map[string]string, format matchsummary.Format) []*Moment {
	var out []*Moment
	for _, link := range links {
		k := link.kill
		rn := 0
		if k.RoundNum != nil {
			rn = *k.RoundNum
		}
		rd := roundByNum[rn]
		if rd == nil {
			rd = &RoundRow{}
		}
		flasher, killer, victim := link.flasher, link.killer, link.victim
		team := teamOf(sideMap[flasher])
		rnPtr := &rn
		side := SideAtRound(format, sideMap[flasher], rnPtr)
		tick := link.killTick
		s, e := clipWindowForKill(tick, rd.Start)

		attrs := roundCtx(rd, &tick, team, side)
		attrs["round"] = rn
		attrs["tick"] = tick
		attrs["partner"] = killer
		attrs["partner_team"] = team
		attrs["blind_duration"] = link.blindDuration
		attrs["support_lead"] = link.lead
		attrs["weapon"] = k.Weapon
		attrs["weapon_class"] = weaponClass(k.Weapon)
		attrs["weapon_label"] = weaponLabel(k.Weapon)
		attrs["mates"] = names(killer)
		attrs["opps"] = names(victim)

		out = append(out, &Moment{
			Kind: "support", Round: rnPtr, Tick: &tick, StartTick: &s, EndTick: &e,
			Player: flasher, Side: side, Team: team,
			Other: victim, OtherSide: SideAtRound(format, sideMap[victim], rnPtr), OtherTeam: teamOf(sideMap[victim]),
			X: k.VictimX, Y: k.VictimY, Z: k.VictimZ,
			Label:  "Flash support",
			Detail: "converted " + trimFloat1(link.lead) + "s after the flash",
			Attrs:  attrs,
		})
	}
	return out
}

// joinFlashSupport: stamp each flash row with how many kills it enabled
// and who converted.
func joinFlashSupport(utilMomentsList []*Moment, supports []supportLink) {
	var flashes []*Moment
	for _, m := range utilMomentsList {
		if m.Kind == "flash" {
			flashes = append(flashes, m)
		}
	}
	if len(flashes) == 0 {
		return
	}
	byThrower := map[string][]*Moment{}
	for _, m := range flashes {
		setDefault(m.Attrs, "enabled_kills", 0)
		byThrower[m.Player] = append(byThrower[m.Player], m)
	}
	for _, link := range supports {
		var best *Moment
		for _, m := range byThrower[link.flasher] {
			if m.Tick != nil && absInt(*m.Tick-link.tick) <= flashJoinTicks {
				best = m
				break
			}
		}
		if best == nil {
			continue
		}
		a := best.Attrs
		a["enabled_kills"] = asInt(a["enabled_kills"]) + 1
		mates, _ := a["mates"].([]string)
		if !containsStr(mates, link.killer) {
			mates = append(mates, link.killer)
		}
		a["mates"] = mates
	}
	for _, m := range flashes {
		n := asInt(m.Attrs["enabled_kills"])
		if n > 0 {
			suffix := "s"
			if n == 1 {
				suffix = ""
			}
			enabled := itoaSmall(n) + " kill" + suffix + " enabled"
			if m.Detail != "" {
				m.Detail = m.Detail + ", " + enabled
			} else {
				m.Detail = enabled
			}
		}
	}
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// crossfireMoments: two teammates putting damage into the same enemy
// within a few seconds.
func crossfireMoments(damage []Damage, roundByNum map[int]*RoundRow, sideMap map[string]string, format matchsummary.Format) []*Moment {
	type byVictimKey struct {
		round  int
		victim string
	}
	byVictim := map[byVictimKey][]Damage{}
	var order []byVictimKey
	for _, d := range damage {
		a, v := d.AttackerName, d.VictimName
		if a == "" || v == "" || a == v || d.Tick == nil {
			continue
		}
		rn := 0
		if d.RoundNum != nil {
			rn = *d.RoundNum
		}
		key := byVictimKey{rn, v}
		if _, ok := byVictim[key]; !ok {
			order = append(order, key)
		}
		byVictim[key] = append(byVictim[key], d)
	}

	var out []*Moment
	for _, key := range order {
		rows := byVictim[key]
		sort.SliceStable(rows, func(i, j int) bool { return *rows[i].Tick < *rows[j].Tick })
		rn, victim := key.round, key.victim
		vicTeam := teamOf(sideMap[victim])
		rd := roundByNum[rn]
		if rd == nil {
			rd = &RoundRow{}
		}
		seen := map[[2]string]bool{}
		for i, d1 := range rows {
			a1 := d1.AttackerName
			team := teamOf(sideMap[a1])
			if team == 0 || team == vicTeam {
				continue
			}
			for _, d2 := range rows[i+1:] {
				if *d2.Tick-*d1.Tick > CrossfireWindowTicks {
					break
				}
				a2 := d2.AttackerName
				if a2 == a1 || teamOf(sideMap[a2]) != team {
					continue
				}
				pair := sortedPair(a1, a2)
				if seen[pair] {
					break
				}
				seen[pair] = true
				gap := roundTo(float64(*d2.Tick-*d1.Tick)/Tickrate, 2)
				dmg := 0
				for _, x := range rows {
					if (x.AttackerName == a1 || x.AttackerName == a2) &&
						*d1.Tick <= *x.Tick && *x.Tick <= *d2.Tick+CrossfireWindowTicks {
						if x.DmgHealth != nil {
							dmg += *x.DmgHealth
						}
					}
				}
				rnPtr := rn
				side := SideAtRound(format, sideMap[a1], &rnPtr)
				s, e := clipWindowForKill(*d1.Tick, rd.Start)

				attrs := roundCtx(rd, d1.Tick, team, side)
				attrs["round"] = rn
				attrs["tick"] = *d1.Tick
				attrs["partner"] = a2
				attrs["partner_team"] = team
				attrs["crossfire_gap"] = gap
				attrs["damage"] = dmg
				attrs["mates"] = names(a2)
				attrs["opps"] = names(victim)

				out = append(out, &Moment{
					Kind: "crossfire", Round: &rnPtr, Tick: d1.Tick, StartTick: &s, EndTick: &e,
					Player: a1, Side: side, Team: team,
					Other: victim, OtherSide: SideAtRound(format, sideMap[victim], &rnPtr), OtherTeam: vicTeam,
					X: nil, Y: nil, Z: nil,
					Label:  "Crossfire",
					Detail: itoaSmall(dmg) + " damage together in " + trimFloat1(gap) + "s",
					Attrs:  attrs,
				})
				break
			}
		}
	}
	return out
}

func sortedPair(a, b string) [2]string {
	if a < b {
		return [2]string{a, b}
	}
	return [2]string{b, a}
}

// siteCentroid is one bomb site's measured position + catchment radius.
type siteCentroid struct {
	cx, cy, r float64
}

// siteCentroids: bomb-site positions, measured from this match's own
// observed plants.
func siteCentroids(data *MatchData) map[string]siteCentroid {
	plants := map[string][][2]float64{}
	for _, b := range data.Bomb {
		if b.Event != "plant" || b.X == nil || b.Y == nil {
			continue
		}
		site := siteLabel(b.Bombsite)
		if site == "" {
			continue
		}
		plants[site] = append(plants[site], [2]float64{*b.X, *b.Y})
	}
	out := map[string]siteCentroid{}
	for site, pts := range plants {
		cx := pymath.SumFunc(pts, func(p [2]float64) float64 { return p[0] }) / float64(len(pts))
		cy := pymath.SumFunc(pts, func(p [2]float64) float64 { return p[1] }) / float64(len(pts))
		r := ExecuteMaxSpread
		for _, p := range pts {
			if d := math.Hypot(p[0]-cx, p[1]-cy); d > r {
				r = d
			}
		}
		out[site] = siteCentroid{cx, cy, r}
	}
	return out
}

// nearestSite: the site a point falls inside, or "".
func nearestSite(cx, cy float64, sites map[string]siteCentroid) string {
	best := ""
	bestD := math.Inf(1)
	for site, c := range sites {
		d := math.Hypot(cx-c.cx, cy-c.cy)
		if d <= c.r && d < bestD {
			best, bestD = site, d
		}
	}
	return best
}

// executeMoments: a team's coordinated utility burst.
func executeMoments(utilMomentsList []*Moment, kills []Kill, roundByNum map[int]*RoundRow, sideMap map[string]string, sites map[string]siteCentroid) []*Moment {
	type key struct {
		round, team int
	}
	by := map[key][]*Moment{}
	for _, m := range utilMomentsList {
		if m.Team != 0 && m.X != nil && m.Tick != nil {
			rn := 0
			if m.Round != nil {
				rn = *m.Round
			}
			k := key{rn, m.Team}
			by[k] = append(by[k], m)
		}
	}

	killsByRound := map[int][]Kill{}
	for _, k := range kills {
		rn := 0
		if k.RoundNum != nil {
			rn = *k.RoundNum
		}
		killsByRound[rn] = append(killsByRound[rn], k)
	}

	var keys []key
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].round != keys[j].round {
			return keys[i].round < keys[j].round
		}
		return keys[i].team < keys[j].team
	})

	var out []*Moment
	for _, k := range keys {
		rows := by[k]
		sort.SliceStable(rows, func(i, j int) bool { return momentTick(rows[i]) < momentTick(rows[j]) })
		rd := roundByNum[k.round]
		if rd == nil {
			rd = &RoundRow{}
		}
		i := 0
		for i < len(rows) {
			j := i
			for j+1 < len(rows) && momentTick(rows[j+1])-momentTick(rows[i]) <= ExecuteWindowTicks {
				j++
			}
			win := rows[i : j+1]
			var throwerVals []string
			for _, m := range win {
				throwerVals = append(throwerVals, m.Player)
			}
			throwers := names(throwerVals...)
			cx := pymath.SumFunc(win, func(m *Moment) float64 { return *m.X }) / float64(len(win))
			cy := pymath.SumFunc(win, func(m *Moment) float64 { return *m.Y }) / float64(len(win))
			var zs []float64
			for _, m := range win {
				if m.Z != nil {
					zs = append(zs, *m.Z)
				}
			}
			var cz *float64
			if len(zs) > 0 {
				v := pymath.Sum(zs) / float64(len(zs))
				cz = &v
			}
			spread := 0.0
			for _, m := range win {
				if d := math.Hypot(*m.X-cx, *m.Y-cy); d > spread {
					spread = d
				}
			}
			hasSmoke := false
			for _, m := range win {
				if m.Kind == "smoke" {
					hasSmoke = true
					break
				}
			}
			if len(win) >= ExecuteMinUtil && len(throwers) >= ExecuteMinPlayers &&
				spread <= ExecuteMaxSpread && hasSmoke {
				out = append(out, executeRow(k.round, k.team, win, throwers, cx, cy, cz, spread, rd,
					killsByRound[k.round], sideMap, sites))
				i = j + 1
			} else {
				i++
			}
		}
	}
	return out
}

// executeRow: one execute.
func executeRow(rn, team int, win []*Moment, throwers []string, cx, cy float64, cz *float64, spread float64,
	rd *RoundRow, rkills []Kill, sideMap map[string]string, sites map[string]siteCentroid) *Moment {

	start, end := momentTick(win[0]), momentTick(win[len(win)-1])
	side := win[0].Side
	counts := map[string]int{}
	for _, m := range win {
		counts[m.Kind]++
	}

	var entry, entryLost string
	for _, k := range rkills {
		if k.Tick == nil || *k.Tick < start || k.Suicide {
			continue
		}
		if teamOf(sideMap[k.AttackerName]) == team {
			entry = k.AttackerName
		} else {
			entryLost = k.VictimName
		}
		break
	}

	site := nearestSite(cx, cy, sites)
	s, e := clipWindowForKillSpan(start, end, rd.Start, rd.End)
	bits := []string{itoaSmall(len(win)) + " utility from " + itoaSmall(len(throwers)) + " players in " +
		trimFloat1(roundTo(float64(end-start)/Tickrate, 1)) + "s"}
	if entry != "" {
		bits = append(bits, entry+" entried")
	} else if entryLost != "" {
		bits = append(bits, entryLost+" died first")
	}

	label := "Execute"
	if site != "" {
		label = site + " execute"
	}
	otherTeam := 0
	if team == 1 || team == 2 {
		otherTeam = 3 - team
	}

	startI := start
	attrs := roundCtx(rd, &startI, team, side)
	attrs["round"] = rn
	attrs["tick"] = start
	attrs["util_n"] = len(win)
	attrs["smokes"] = counts["smoke"]
	attrs["flashes"] = counts["flash"]
	attrs["mollies"] = counts["molotov"]
	attrs["hes"] = counts["he"]
	attrs["exec_site"] = optStr(site)
	attrs["exec_span"] = roundTo(float64(end-start)/Tickrate, 2)
	attrs["exec_spread"] = roundTo(spread, 1)
	attrs["entry_player"] = optStr(entry)
	attrs["entry_lost"] = optStr(entryLost)
	attrs["players"] = throwers
	attrs["mates"] = throwers
	attrs["opps"] = []string{}

	x, y := roundTo(cx, 1), roundTo(cy, 1)
	var zp *float64
	if cz != nil {
		v := roundTo(*cz, 1)
		zp = &v
	}
	rnPtr := rn
	return &Moment{
		Kind: "execute", Round: &rnPtr, Tick: &start, StartTick: &s, EndTick: &e,
		Player: "", Side: side, Team: team,
		Other: "", OtherSide: "", OtherTeam: otherTeam,
		X: &x, Y: &y, Z: zp,
		Label: label, Detail: joinDash(bits), Attrs: attrs,
	}
}

func joinDash(bits []string) string {
	out := ""
	for i, b := range bits {
		if i > 0 {
			out += " - "
		}
		out += b
	}
	return out
}

// utilDetail is a utility row's prose summary (the Detail field).
func utilDetail(m *Moment) string {
	a := m.Attrs
	switch m.Kind {
	case "flash":
		e, f := asInt(a["enemies_flashed"]), asInt(a["friends_flashed"])
		var bits []string
		if e == 1 {
			bits = append(bits, "1 enemy blinded")
		} else {
			bits = append(bits, itoaSmall(e)+" enemies blinded")
		}
		if bt := asFloat(a["blind_time"]); bt != 0 {
			bits = append(bits, trimFloat1(bt)+"s total")
		}
		if f != 0 {
			suffix := "s"
			if f == 1 {
				suffix = ""
			}
			bits = append(bits, itoaSmall(f)+" teammate"+suffix+" flashed")
		}
		return joinComma(bits)
	case "he", "molotov":
		bits := []string{itoaSmall(asInt(a["damage"])) + " damage"}
		if td := asInt(a["team_damage"]); td != 0 {
			bits = append(bits, itoaSmall(td)+" team damage")
		}
		return joinComma(bits)
	case "smoke":
		// Only once measured (smokeeffect.go); an old parse keeps "".
		if _, ok := a["enemies_facing"]; !ok {
			return ""
		}
		f, g := asInt(a["enemies_facing"]), asInt(a["enemies_gave_up"])
		if f == 0 {
			return "no enemy holding toward it"
		}
		face := itoaSmall(f) + " enemies holding toward it"
		if f == 1 {
			face = "1 enemy holding toward it"
		}
		return face + ", " + itoaSmall(g) + " gave up"
	}
	return ""
}

// roundMoments: one row per round.
func roundMoments(rounds []*RoundRow) []*Moment {
	var out []*Moment
	for _, r := range rounds {
		tick := r.FreezeEnd
		if tick == nil {
			tick = r.Start
		}
		reason := r.Reason
		if reason == "" {
			reason = "unknown"
		}
		winnerUpper := "?"
		if r.Winner != "" {
			winnerUpper = strings.ToUpper(r.Winner)
		}
		rn := r.N
		out = append(out, &Moment{
			Kind: "round", Round: &rn, Tick: tick, StartTick: r.Start, EndTick: r.End,
			Player: "", Side: r.Winner, Team: r.WinnerTeam,
			Other: "", OtherSide: "", OtherTeam: 0,
			Label:  "Round " + itoaSmall(r.N),
			Detail: winnerUpper + " win - " + strings.ReplaceAll(reason, "_", " "),
			Attrs: map[string]any{
				"round": r.N, "tick": optInt(r.FreezeEnd),
				"won_round":    true,
				"round_reason": optStr(r.Reason),
				"bomb_planted": r.BombPlant != nil,
				"bomb_site":    optStr(r.BombSite),
				"half":         r.Half,
				"buy_ct":       optStr(r.BuyCT), "buy_t": optStr(r.BuyT),
				"ct_equip": optInt(r.CTEquip), "t_equip": optInt(r.TEquip),
			},
		})
	}
	return out
}
