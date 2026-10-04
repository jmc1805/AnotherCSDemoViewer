package moments

import "math"

// roundPhase matches analysis/moments.py's _round_phase().
func roundPhase(tIntoRound *float64, bombPlanted bool) string {
	if tIntoRound == nil {
		return ""
	}
	switch {
	case *tIntoRound < 0:
		return "freeze"
	case bombPlanted:
		return "postplant"
	case *tIntoRound < EarlyRoundSecs:
		return "early"
	case *tIntoRound < LateRoundSecs:
		return "mid"
	default:
		return "late"
	}
}

// distance: 3D world distance between attacker and victim, nil when
// coordinates are absent (never 0 - 0 is a legal distance). Matches
// analysis/moments.py's _distance().
func distance(k Kill) *float64 {
	if k.AttackerX == nil || k.AttackerY == nil || k.VictimX == nil || k.VictimY == nil {
		return nil
	}
	dz := 0.0
	if k.AttackerZ != nil && k.VictimZ != nil {
		dz = *k.AttackerZ - *k.VictimZ
	}
	dx := *k.AttackerX - *k.VictimX
	dy := *k.AttackerY - *k.VictimY
	d := roundTo(math.Sqrt(dx*dx+dy*dy+dz*dz), 1)
	return &d
}

// killCtx is the per-kill context computed once and shared by both
// perspectives, matching analysis/moments.py's `ctx` dict built inside
// _kill_moments(). Kept as a struct (not map[string]any) since it never
// itself becomes a moment - only feeds killAttrs()/killDetail(), which do
// build the map.
type killCtx struct {
	round         int
	tick          *int
	weapon        string
	weaponClass   string
	weaponLabel   string
	hs            bool
	wallbang      bool
	throughSmoke  bool
	noscope       bool
	attackerBlind bool
	attackerAir   bool
	assist        string
	flashAssist   bool
	suicide       bool
	opening       bool
	trade         bool
	bombPlanted   bool
	bombSite      string
	tIntoRound    *float64
	tSincePlant   *float64
	distance      *float64
	roundPhase    string
}

// avengeInfo is one entry of avengedMap's result.
type avengeInfo struct {
	by      string
	tick    int
	latency float64
}

// avengedMap: for each kill index, whether the VICTIM was avenged by a
// teammate inside the trade window. Matches analysis/moments.py's
// _avenged_map().
func avengedMap(rkills []Kill, sideMap map[string]string) map[int]avengeInfo {
	out := map[int]avengeInfo{}
	for i, k := range rkills {
		vic, killer := k.VictimName, k.AttackerName
		if vic == "" || killer == "" || killer == vic || k.Tick == nil || k.Suicide {
			continue
		}
		t := *k.Tick
		vicTeam := teamOf(sideMap[vic])
		if vicTeam == 0 {
			continue
		}
		for _, k2 := range rkills[i+1:] {
			if k2.Tick == nil {
				continue
			}
			t2 := *k2.Tick
			if t2-t > TradeWindowTicks {
				break
			}
			if k2.VictimName == killer && !k2.Suicide && teamOf(sideMap[k2.AttackerName]) == vicTeam {
				out[i] = avengeInfo{by: k2.AttackerName, tick: t2, latency: roundTo(float64(t2-t)/Tickrate, 2)}
				break
			}
		}
	}
	return out
}

// roundCtx: the round-level attributes every moment carries, from the
// subject's point of view. Matches analysis/moments.py's _round_ctx().
func roundCtx(rd *RoundRow, tick *int, team int, side string) map[string]any {
	if rd == nil {
		rd = &RoundRow{}
	}
	freezeEnd := rd.FreezeEnd
	if freezeEnd == nil {
		freezeEnd = rd.Start
	}
	planted := rd.BombPlant != nil && tick != nil && *tick >= *rd.BombPlant
	var tInto *float64
	if tick != nil && freezeEnd != nil {
		v := roundTo(float64(*tick-*freezeEnd)/Tickrate, 2)
		tInto = &v
	}
	var tSince *float64
	if planted {
		v := roundTo(float64(*tick-*rd.BombPlant)/Tickrate, 2)
		tSince = &v
	}
	var wonRound any
	if team != 0 && rd.WinnerTeam != 0 {
		wonRound = rd.WinnerTeam == team
	}
	buySelf, buyEnemy := "", ""
	if side == "ct" {
		buySelf, buyEnemy = rd.BuyCT, rd.BuyT
	} else {
		buySelf, buyEnemy = rd.BuyT, rd.BuyCT
	}
	return map[string]any{
		"t_into_round":  optFloat(tInto),
		"t_since_plant": optFloat(tSince),
		"round_phase":   optStr(roundPhase(tInto, planted)),
		"bomb_planted":  planted,
		"bomb_site":     optStr(rd.BombSite),
		"half":          rd.Half,
		"round_reason":  optStr(rd.Reason),
		"won_round":     wonRound,
		"buy_self":      optStr(buySelf),
		"buy_enemy":     optStr(buyEnemy),
	}
}

// optStr/optFloat: this package's "" == None / nil-pointer == None
// convention (see types.go's design note) applied at the one seam where
// values cross into the Attrs map, so an absent bomb site or reason reads
// back from JSON as null, exactly like Python's None, rather than "".
func optStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func optFloat(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func optInt(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

// killMoments: every kill, as an attacker-perspective row and a
// victim-perspective row, plus a `trade` row for each kill that avenged a
// teammate. Matches analysis/moments.py's _kill_moments().
func killMoments(kills []Kill, roundByNum map[int]*RoundRow, sideMap map[string]string, teamSizes map[int]int, supports []supportLink) []*Moment {
	type killKey struct {
		tick        int
		killer, vic string
	}
	byKill := map[killKey][]string{}
	for _, link := range supports {
		k := killKey{link.killTick, link.killer, link.victim}
		byKill[k] = append(byKill[k], link.flasher)
	}

	byRound := map[int][]Kill{}
	var roundOrder []int
	seenRound := map[int]bool{}
	for _, k := range kills {
		rn := 0
		if k.RoundNum != nil {
			rn = *k.RoundNum
		}
		if !seenRound[rn] {
			seenRound[rn] = true
			roundOrder = append(roundOrder, rn)
		}
		byRound[rn] = append(byRound[rn], k)
	}

	var out []*Moment
	for _, rn := range roundOrder {
		rkills := byRound[rn]
		rd := roundByNum[rn]
		if rd == nil {
			rd = &RoundRow{}
		}
		rStart, rEnd := rd.Start, rd.End
		freezeEnd := rd.FreezeEnd
		if freezeEnd == nil {
			freezeEnd = rStart
		}
		plant := rd.BombPlant
		sizes := teamSizes
		if rd.TeamSizes != nil {
			sizes = rd.TeamSizes
		}

		avenged := avengedMap(rkills, sideMap)

		alive := map[int]int{1: sizes[1], 2: sizes[2]}
		mkCount := map[string]int{}
		type recentDeath struct {
			tick   *int
			team   int
			killer string
			name   string
		}
		var recentDeaths []recentDeath
		var opener *Kill
		if len(rkills) > 0 {
			opener = &rkills[0]
		}

		for i := range rkills {
			k := rkills[i]
			tick := k.Tick
			atk, vic := k.AttackerName, k.VictimName
			atkSide := normSide(k.AttackerSide)
			vicSide := normSide(k.VictimSide)
			atkTeam := 0
			if atk != "" {
				atkTeam = teamOf(sideMap[atk])
			}
			vicTeam := 0
			if vic != "" {
				vicTeam = teamOf(sideMap[vic])
			}
			suicide := k.Suicide || (atk != "" && atk == vic) || atk == ""

			aliveBefore := map[int]int{1: alive[1], 2: alive[2]}

			var tradeOf *int
			var tradePartner string
			for j := len(recentDeaths) - 1; j >= 0; j-- {
				d := recentDeaths[j]
				if tick != nil && d.tick != nil && *tick-*d.tick > TradeWindowTicks {
					break
				}
				if d.team == atkTeam && d.killer == vic {
					tradeOf = d.tick
					tradePartner = d.name
					break
				}
			}

			if !suicide && atk != "" {
				mkCount[atk]++
			}

			if vicTeam == 1 || vicTeam == 2 {
				alive[vicTeam]--
				if alive[vicTeam] < 0 {
					alive[vicTeam] = 0
				}
			}

			var tIntoRound *float64
			if tick != nil && freezeEnd != nil {
				v := roundTo(float64(*tick-*freezeEnd)/Tickrate, 2)
				tIntoRound = &v
			}
			bombPlanted := plant != nil && tick != nil && *tick >= *plant
			var tSincePlant *float64
			if bombPlanted {
				v := roundTo(float64(*tick-*plant)/Tickrate, 2)
				tSincePlant = &v
			}

			ctx := killCtx{
				round: rn, tick: tick, weapon: k.Weapon,
				weaponClass: weaponClass(k.Weapon), weaponLabel: weaponLabel(k.Weapon),
				hs: k.Headshot, wallbang: k.Wallbang, throughSmoke: k.ThroughSmoke,
				noscope: k.NoScope, attackerBlind: k.AttackerBlind, attackerAir: k.AttackerAir,
				assist: k.AssisterName, flashAssist: k.AssistFlash, suicide: suicide,
				opening:     opener != nil && i == 0 && !suicide,
				trade:       tradeOf != nil,
				bombPlanted: bombPlanted, bombSite: rd.BombSite,
				tIntoRound: tIntoRound, tSincePlant: tSincePlant,
				distance: distance(k),
			}
			ctx.roundPhase = roundPhase(tIntoRound, bombPlanted)

			var startTick, endTick *int
			if tick != nil {
				s, e := clipWindowForKill(*tick, rStart)
				startTick, endTick = &s, &e
			}

			setters := byKill[killKey{valOr(tick, 0), atk, vic}]
			av, hasAv := avenged[i]
			assist := ctx.assist

			if atk != "" && !suicide {
				var setUpBy string
				if len(setters) > 0 {
					setUpBy = setters[0]
				}
				var tradeLatency any
				if tradeOf != nil && tick != nil {
					tradeLatency = roundTo(float64(*tick-*tradeOf)/Tickrate, 2)
				}
				out = append(out, killRow("kill", ctx, rd, atk, atkSide, atkTeam, vic, vicSide, vicTeam,
					aliveBefore, valOrDefault(mkCount[atk], 1),
					k.AttackerX, k.AttackerY, k.AttackerZ, startTick, endTick,
					map[string]any{
						"traded_for":    optStr(tradePartner),
						"trade_latency": tradeLatency,
						"set_up_by":     optStr(setUpBy),
						"mates":         names(append([]string{assist, tradePartner}, setters...)...),
						"opps":          opponents(atkTeam, sideMap, vic),
					}))
			}
			if vic != "" {
				var otherAtk string
				if !suicide {
					otherAtk = atk
				}
				tradedBy := ""
				var tradedLatency any
				if hasAv {
					tradedBy = av.by
					tradedLatency = av.latency
				}
				out = append(out, killRow("death", ctx, rd, vic, vicSide, vicTeam, otherAtk, atkSide, atkTeam,
					aliveBefore, 0, k.VictimX, k.VictimY, k.VictimZ, startTick, endTick,
					map[string]any{
						"traded":         hasAv,
						"traded_by":      optStr(tradedBy),
						"traded_latency": tradedLatency,
						"mates":          names(tradedBy),
						"opps":           opponents(vicTeam, sideMap, otherAtk, assist),
					}))
			}

			if tradePartner != "" && atk != "" && !suicide {
				out = append(out, tradeRow(ctx, rd, atk, atkSide, atkTeam, vic, vicSide, vicTeam,
					tradePartner, tradeOf, tick, k.AttackerX, k.AttackerY, k.AttackerZ,
					startTick, endTick, aliveBefore))
			}

			recentDeaths = append(recentDeaths, recentDeath{tick, vicTeam, atk, vic})
			if tick != nil {
				kept := recentDeaths[:0]
				for _, d := range recentDeaths {
					if d.tick == nil || *tick-*d.tick <= TradeWindowTicks {
						kept = append(kept, d)
					}
				}
				recentDeaths = kept
			}
		}

		out = append(out, clutchMoments(rn, rkills, rd, sideMap, sizes, rStart, rEnd)...)
		out = append(out, multikillMoments(rn, rkills, rd, sideMap, rStart, rEnd)...)
	}
	return out
}

func valOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func valOrDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// killRow: one perspective on a kill. Matches analysis/moments.py's
// _kill_row().
func killRow(kind string, ctx killCtx, rd *RoundRow, subject, subjectSide string, subjectTeam int,
	other, otherSide string, otherTeam int, alive map[int]int, mk int,
	x, y, z *float64, startTick, endTick *int, extra map[string]any) *Moment {

	own, opp := 0, 0
	if subjectTeam != 0 {
		own = alive[subjectTeam]
		opp = alive[3-subjectTeam]
	}
	var won any
	if subjectTeam != 0 && rd.WinnerTeam != 0 {
		won = rd.WinnerTeam == subjectTeam
	}
	label := "Kill (" + ctx.weaponLabel + ")"
	if kind == "death" {
		label = "Death (" + ctx.weaponLabel + ")"
	}
	attrs := killAttrs(ctx, rd, subjectSide, own, opp, mk, won, extra)
	rn := ctx.round
	return &Moment{
		Kind: kind, Round: &rn, Tick: ctx.tick, StartTick: startTick, EndTick: endTick,
		Player: subject, Side: subjectSide, Team: subjectTeam,
		Other: other, OtherSide: otherSide, OtherTeam: otherTeam,
		X: x, Y: y, Z: z, Label: label, Detail: killDetail(kind, attrs, other), Attrs: attrs,
	}
}

func killAttrs(ctx killCtx, rd *RoundRow, subjectSide string, own, opp, mk int, won any, extra map[string]any) map[string]any {
	buySelf, buyEnemy := "", ""
	if subjectSide == "ct" {
		buySelf, buyEnemy = rd.BuyCT, rd.BuyT
	} else {
		buySelf, buyEnemy = rd.BuyT, rd.BuyCT
	}
	m := map[string]any{
		"round": ctx.round, "tick": optInt(ctx.tick),
		"weapon": ctx.weapon, "weapon_class": ctx.weaponClass, "weapon_label": ctx.weaponLabel,
		"hs": ctx.hs, "wallbang": ctx.wallbang, "through_smoke": ctx.throughSmoke,
		"noscope": ctx.noscope, "attacker_blind": ctx.attackerBlind, "attacker_air": ctx.attackerAir,
		"assist": optStr(ctx.assist), "flash_assist": ctx.flashAssist, "suicide": ctx.suicide,
		"opening": ctx.opening, "trade": ctx.trade,
		"bomb_planted": ctx.bombPlanted, "bomb_site": optStr(ctx.bombSite),
		"t_into_round": optFloat(ctx.tIntoRound), "t_since_plant": optFloat(ctx.tSincePlant),
		"distance": optFloat(ctx.distance), "round_phase": optStr(ctx.roundPhase),
		"alive_own": own, "alive_opp": opp,
		"situation": situationStr(own, opp), "man_adv": own - opp,
		"multikill_n": mk, "won_round": won,
		"buy_self": optStr(buySelf), "buy_enemy": optStr(buyEnemy),
		"half": rd.Half, "round_reason": optStr(rd.Reason),
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func situationStr(own, opp int) string {
	return itoaSmall(own) + "v" + itoaSmall(opp)
}

func itoaSmall(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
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

// killDetail: the prose half of a row. Matches analysis/moments.py's
// _kill_detail(). The opponent's name is deliberately absent.
func killDetail(kind string, a map[string]any, other string) string {
	var bits []string
	if b, _ := a["opening"].(bool); b {
		bits = append(bits, "opening duel")
	}
	if kind == "kill" {
		if b, _ := a["trade"].(bool); b {
			if tf, ok := a["traded_for"]; ok && tf != nil {
				bits = append(bits, "trade for "+tf.(string))
			} else {
				bits = append(bits, "trade")
			}
		}
	}
	if kind == "death" {
		if b, _ := a["traded"].(bool); b {
			if tb, ok := a["traded_by"]; ok && tb != nil {
				bits = append(bits, "traded by "+tb.(string))
			} else {
				bits = append(bits, "traded")
			}
		}
	}
	if su, ok := a["set_up_by"]; ok && su != nil {
		bits = append(bits, "flashed by "+su.(string))
	}
	if b, _ := a["hs"].(bool); b {
		bits = append(bits, "headshot")
	}
	for _, kv := range []struct{ key, text string }{
		{"wallbang", "wallbang"}, {"through_smoke", "through smoke"},
		{"noscope", "noscope"}, {"attacker_blind", "attacker blind"},
	} {
		if b, _ := a[kv.key].(bool); b {
			bits = append(bits, kv.text)
		}
	}
	return joinComma(bits)
}

func joinComma(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// tradeRow: a trade, as a teamplay moment in its own right. Matches
// analysis/moments.py's _trade_row().
func tradeRow(ctx killCtx, rd *RoundRow, atk, atkSide string, atkTeam int, vic, vicSide string, vicTeam int,
	partner string, tradeOf, tick *int, x, y, z *float64, startTick, endTick *int, alive map[int]int) *Moment {

	var latency *float64
	var detail string
	if tradeOf != nil && tick != nil {
		v := roundTo(float64(*tick-*tradeOf)/Tickrate, 2)
		latency = &v
		detail = "traded after " + formatSecs1(v) + "s"
	} else {
		detail = "traded"
	}
	own, opp := 0, 0
	if atkTeam != 0 {
		own = alive[atkTeam]
		opp = alive[3-atkTeam]
	}
	rn := ctx.round
	attrs := roundCtx(rd, tick, atkTeam, atkSide)
	attrs["round"] = rn
	attrs["tick"] = optInt(tick)
	attrs["weapon"] = ctx.weapon
	attrs["weapon_class"] = ctx.weaponClass
	attrs["weapon_label"] = ctx.weaponLabel
	attrs["hs"] = ctx.hs
	attrs["partner"] = partner
	attrs["partner_team"] = atkTeam
	attrs["trade_latency"] = optFloat(latency)
	attrs["alive_own"] = own
	attrs["alive_opp"] = opp
	attrs["situation"] = situationStr(own, opp)
	attrs["man_adv"] = own - opp
	attrs["mates"] = names(partner)
	attrs["opps"] = names(vic)

	return &Moment{
		Kind: "trade", Round: &rn, Tick: tick, StartTick: startTick, EndTick: endTick,
		Player: atk, Side: atkSide, Team: atkTeam,
		Other: vic, OtherSide: vicSide, OtherTeam: vicTeam,
		X: x, Y: y, Z: z, Label: "Trade", Detail: detail, Attrs: attrs,
	}
}

func formatSecs1(v float64) string {
	// Python's "%.1f" - one decimal, round-half-to-even (already rounded
	// to 2dp upstream by roundTo, so a plain 1dp re-round here is exact).
	r := roundTo(v, 1)
	return trimFloat1(r)
}

// liveSet is one kill's aftermath: which players are still alive per
// fixed team, restricted to the match roster (not just who appears in
// this round's events) - see analysis/moments.py's _live_sets() doc
// comment for the clutch-inventing bug this prevents.
type liveSet struct {
	kill  Kill
	alive map[int]map[string]bool
}

func liveSets(rkills []Kill, sideMap map[string]string) []liveSet {
	dead := map[string]bool{}
	rosters := map[int]map[string]bool{1: {}, 2: {}}
	for name, fh := range sideMap {
		if t := teamOf(fh); t != 0 {
			rosters[t][name] = true
		}
	}
	out := make([]liveSet, 0, len(rkills))
	for _, k := range rkills {
		if k.VictimName != "" {
			dead[k.VictimName] = true
		}
		alive := map[int]map[string]bool{}
		for _, t := range [2]int{1, 2} {
			alive[t] = map[string]bool{}
			for name := range rosters[t] {
				if !dead[name] {
					alive[t][name] = true
				}
			}
		}
		out = append(out, liveSet{k, alive})
	}
	return out
}

// clutchMoments: a 1vX, the tick one player became the last alive on
// their team while the other team still had someone - emitted as an
// attempt, `won` recording how it ended. Matches analysis/moments.py's
// _clutch_moments().
func clutchMoments(rn int, rkills []Kill, rd *RoundRow, sideMap map[string]string, sizes map[int]int, rStart, rEnd *int) []*Moment {
	var out []*Moment
	seen := map[int]bool{}
	for _, ls := range liveSets(rkills, sideMap) {
		for _, t := range [2]int{1, 2} {
			other := 3 - t
			if seen[t] {
				continue
			}
			if len(ls.alive[t]) == 1 && len(ls.alive[other]) >= 1 {
				seen[t] = true
				var who string
				for name := range ls.alive[t] {
					who = name
					break
				}
				pivot := ls.kill.Tick
				lastTick := pivot
				if len(rkills) > 0 && rkills[len(rkills)-1].Tick != nil {
					lastTick = rkills[len(rkills)-1].Tick
				}
				var startTick, endTick *int
				if pivot != nil {
					lt := 0
					if lastTick != nil {
						lt = *lastTick
					}
					s, e := clipWindowForKillSpan(*pivot, lt, rStart, rEnd)
					startTick, endTick = &s, &e
				}
				var won any
				if rd.WinnerTeam != 0 {
					won = rd.WinnerTeam == t
				}
				result := ""
				if wb, ok := won.(bool); ok {
					if wb {
						result = "won"
					} else {
						result = "lost"
					}
				}
				oppNames := make([]string, 0, len(ls.alive[other]))
				for name := range ls.alive[other] {
					oppNames = append(oppNames, name)
				}
				sortStrings(oppNames)
				attrs := map[string]any{
					"round": rn, "tick": optInt(pivot),
					"clutch_n":  len(ls.alive[other]),
					"won_round": won, "won": won,
					"opening": false, "trade": false,
					"bomb_planted": rd.BombPlant != nil && pivot != nil && *pivot >= *rd.BombPlant,
					"bomb_site":    optStr(rd.BombSite),
					"half":         rd.Half, "round_reason": optStr(rd.Reason),
					"situation": "1v" + itoaSmall(len(ls.alive[other])),
					"man_adv":   1 - len(ls.alive[other]),
					"opps":      oppNames,
					"mates":     []string{},
				}
				rnCopy := rn
				out = append(out, &Moment{
					Kind: "clutch", Round: &rnCopy, Tick: pivot, StartTick: startTick, EndTick: endTick,
					Player: who, Side: SideAtRound(sideMap[who], &rnCopy), Team: t,
					Other: "", OtherSide: "", OtherTeam: other,
					Label:  "1v" + itoaSmall(len(ls.alive[other])) + " clutch",
					Detail: result + " - last player alive in round " + itoaSmall(rn),
					Attrs:  attrs,
				})
			}
		}
	}
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// multikillMoments: 2K/3K/4K/ACE per player per round. Matches
// analysis/moments.py's _multikill_moments().
func multikillMoments(rn int, rkills []Kill, rd *RoundRow, sideMap map[string]string, rStart, rEnd *int) []*Moment {
	byPlayer := map[string][]Kill{}
	var order []string
	for _, k := range rkills {
		a, v := k.AttackerName, k.VictimName
		if a == "" || a == v || k.Suicide {
			continue
		}
		if _, ok := byPlayer[a]; !ok {
			order = append(order, a)
		}
		byPlayer[a] = append(byPlayer[a], k)
	}
	labels := map[int]string{2: "2K", 3: "3K", 4: "4K", 5: "ACE"}
	var out []*Moment
	for _, name := range order {
		ks := byPlayer[name]
		if len(ks) < 2 {
			continue
		}
		n := len(ks)
		if n > 5 {
			n = 5
		}
		first, last := 0, 0
		if ks[0].Tick != nil {
			first = *ks[0].Tick
		}
		if ks[len(ks)-1].Tick != nil {
			last = *ks[len(ks)-1].Tick
		}
		s, e := clipWindowForKillSpan(first, last, rStart, rEnd)
		team := teamOf(sideMap[name])
		var lastTick *int
		if ks[len(ks)-1].Tick != nil {
			lastTick = ks[len(ks)-1].Tick
		}
		label, ok := labels[n]
		if !ok {
			label = itoaSmall(n) + "K"
		}
		victims := make([]string, len(ks))
		assisters := make([]string, 0, len(ks))
		for i, k := range ks {
			victims[i] = k.VictimName
			if k.AssisterName != "" {
				assisters = append(assisters, k.AssisterName)
			}
		}
		var wonRound any
		if team != 0 && rd.WinnerTeam != 0 {
			wonRound = rd.WinnerTeam == team
		}
		rnCopy := rn
		out = append(out, &Moment{
			Kind: "multikill", Round: &rnCopy, Tick: lastTick, StartTick: &s, EndTick: &e,
			Player: name, Side: SideAtRound(sideMap[name], &rnCopy), Team: team,
			Other: "", OtherSide: "", OtherTeam: 0,
			Label:  label,
			Detail: itoaSmall(len(ks)) + " kills in round " + itoaSmall(rn),
			Attrs: map[string]any{
				"round": rn, "tick": optInt(lastTick),
				"multikill_n": len(ks),
				"opps":        opponents(team, sideMap, victims...),
				"mates":       names(assisters...),
				"won_round":   wonRound,
				"half":        rd.Half, "bomb_site": optStr(rd.BombSite),
				"round_reason": optStr(rd.Reason),
			},
		})
	}
	return out
}
