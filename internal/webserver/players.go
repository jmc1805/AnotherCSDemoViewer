package webserver

import (
	"math"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
	"github.com/cs2viewer/demoinfocs/internal/analysis/utilityrating"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// PlayersIndexVersion matches PLAYERS_INDEX_VERSION.
const PlayersIndexVersion = 4

// profileRowDict converts a ProfileRow into its players_index.json form,
// key order and value shapes included (weapons as {weapon: [shots, hits,
// kills]} in first-use order).
func profileRowDict(r matchsummary.ProfileRow) *pyval.Dict {
	optInt := func(p *int) any {
		if p == nil {
			return nil
		}
		return *p
	}
	var steam any
	if r.SteamID != "" {
		steam = r.SteamID
	}
	var win any
	if r.Win != nil {
		win = *r.Win
	}
	weapons := pyval.NewDict()
	for _, w := range r.WeaponOrder {
		st := r.Weapons[w]
		weapons.Set(w, []any{st.Shots, st.Hits, st.Kills})
	}
	return pyval.NewDict(
		"name", r.Name, "steam_id", steam,
		"kills", r.Kills, "deaths", r.Deaths, "assists", r.Assists, "hs", r.HS, "dmg", r.Dmg,
		"kast_rounds", r.KastRounds,
		"team", r.Team, "win", win,
		"rank_type", optInt(r.RankType), "rank", optInt(r.Rank),
		"weapons", weapons,
	)
}

func (s *Server) utilityLabels() map[string]utilityrating.LabelInfo {
	out := map[string]utilityrating.LabelInfo{}
	labels := s.loadLabels()
	for _, sid := range labels.Keys() {
		v, _ := labels.Get(sid)
		if d, ok := v.(*pyval.Dict); ok {
			if l, ok := d.GetOr("label", nil).(string); ok {
				out[sid] = utilityrating.LabelInfo{Label: l}
			} else {
				out[sid] = utilityrating.LabelInfo{}
			}
		}
	}
	return out
}

// playersIndex is {match file: {v, processed_epoch, map,
// rounds, rows}}, rebuilding stale rosters and pruning deleted matches.
func (s *Server) playersIndex() *pyval.Dict {
	lookup := s.demoLookup()
	demoMap := s.loadDemoMap()
	labels := s.utilityLabels()
	proMatches := s.loadProMatches()

	s.matchIndexLock.Lock()
	defer s.matchIndexLock.Unlock()
	index := loadDictFile(s.playersIndexPath())
	dirty := false
	current := map[string]bool{}
	for _, fname := range s.listMatchFiles() {
		current[fname] = true
		m := s.matchMeta(fname, lookup, demoMap)
		entryV, _ := index.Get(fname)
		entry, _ := entryV.(*pyval.Dict)
		if pyval.Truthy(entryV) && entry != nil &&
			pyEqualInt(entry.GetOr("processed_epoch", nil), m.ProcessedEpoch) &&
			pyEqualInt(entry.GetOr("v", nil), PlayersIndexVersion) {
			continue
		}
		var data matchsummary.MatchData
		if err := jsonio.Load(filepath.Join(s.cfg.ProcessedDir, fname), &data); err != nil {
			continue
		}
		profiles := matchsummary.ComputePlayerProfileRows(data)
		matchID := strings.TrimSuffix(fname, ".json")
		utilByName := map[string]any{}
		if util, err := utilityrating.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.AnalysisDataDir,
			false, labels, proMatches[matchID]); err == nil {
			for _, p := range util.Players {
				if p.Combined != nil {
					utilByName[p.Name] = *p.Combined
				} else {
					utilByName[p.Name] = nil
				}
			}
		}
		rows := make([]any, len(profiles))
		for i, pr := range profiles {
			d := profileRowDict(pr)
			d.Set("utilCombined", utilByName[pr.Name])
			rows[i] = d
		}
		index.Set(fname, pyval.NewDict(
			"v", int64(PlayersIndexVersion),
			"processed_epoch", m.ProcessedEpoch,
			"map", m.Map,
			"rounds", len(data.Rounds),
			"rows", rows,
		))
		dirty = true
	}
	for _, k := range index.Keys() {
		if !current[k] {
			index.Delete(k)
			dirty = true
		}
	}
	if dirty {
		if err := saveJSONFile(s.playersIndexPath(), index, 0); err != nil {
			s.logger.Printf("saving players index: %v", err)
		}
	}
	return index
}

// ── the aggregate ────────────────────────────────────────────────────────

type orderedCounts[V any] struct {
	keys []string
	m    map[string]V
}

func (o *orderedCounts[V]) get(k string, mk func() V) V {
	if o.m == nil {
		o.m = map[string]V{}
	}
	v, ok := o.m[k]
	if !ok {
		v = mk()
		o.m[k] = v
		o.keys = append(o.keys, k)
	}
	return v
}

type playerAgg struct {
	name                                string
	steamID                             any
	matches, kills, deaths, assists, hs int64
	dmg, rounds, kastRounds             int64
	utilNum                             float64
	utilRounds                          int64
	wins, losses                        int64
	maps                                orderedCounts[*[3]int64]
	mapRank                             map[string]*pyval.Dict
	weapons                             orderedCounts[*[3]int64]
	mates                               orderedCounts[*[2]int64]
	rank                                *pyval.Dict
	rankEpoch                           int64
	files                               []any
	history                             []matchLine
}

// matchLine is one player's line in one match, kept beside the lifetime
// totals so the player page can show form over time and a recent-matches
// table rather than only the sums.
type matchLine struct {
	file, mp                                      string
	rounds, kills, deaths, assists, hs, dmg, kast int64
	win, rankType, rank                           any
}

// hltvRating is the HLTV-2.0-style rating the players table and profile
// page show, over any span of rounds - one match or a whole career. One
// definition so a match's rating and the lifetime one can't drift apart.
// nil when there are no rounds to divide by.
func hltvRating(rounds, kills, deaths, assists, kastRounds, dmg int64) any {
	if rounds == 0 {
		return nil
	}
	r := float64(rounds)
	kpr := float64(kills) / r
	dpr := float64(deaths) / r
	apr := float64(assists) / r
	kast := 100 * float64(kastRounds) / r
	adr := float64(dmg) / r
	impact := 2.13*kpr + 0.42*apr - 0.41
	return pyval.Round(math.Max(0.01, 0.0073*kast+0.3591*kpr-0.5329*dpr+0.2372*impact+0.0032*adr+0.1587), 2)
}

// dict is the match line as the player page's history rows carry it.
func (m matchLine) dict() *pyval.Dict {
	var kd, adr, hsPct, kastPct any = float64(m.kills), int64(0), int64(0), nil
	if m.deaths != 0 {
		kd = pyval.Round(float64(m.kills)/float64(m.deaths), 2)
	}
	if m.rounds != 0 {
		adr = pyval.Round(float64(m.dmg)/float64(m.rounds), 1)
		kastPct = int64(pyval.RoundInt(100 * float64(m.kast) / float64(m.rounds)))
	}
	if m.kills != 0 {
		hsPct = int64(pyval.RoundInt(100 * float64(m.hs) / float64(m.kills)))
	}
	return pyval.NewDict(
		"file", m.file, "map", m.mp, "rounds", m.rounds,
		"kills", m.kills, "deaths", m.deaths, "assists", m.assists,
		"kd", kd, "adr", adr, "hsPct", hsPct, "kastPct", kastPct,
		"rating", hltvRating(m.rounds, m.kills, m.deaths, m.assists, m.kast, m.dmg),
		"win", m.win, "rank_type", m.rankType, "rank", m.rank,
	)
}

func intOf(v any) int64 {
	if i, ok := pyval.AsInt(v); ok {
		return i
	}
	if b, ok := v.(bool); ok && b {
		return 1
	}
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

// rankLabelOf is matchsummary.RankLabel over JSON values.
func rankLabelOf(rankType, rank any) any {
	if !pyval.Truthy(rank) {
		return nil
	}
	rt := int(intOf(rankType))
	if rankType == nil {
		rt = -1
	}
	label, ok := matchsummary.RankLabel(rt, int(intOf(rank)))
	if !ok {
		return nil
	}
	return label
}

// playersAggregate builds one full profile per player name from the match
// index.
func playersAggregate(index *pyval.Dict) []*pyval.Dict {
	var order []string
	agg := map[string]*playerAgg{}
	for _, fname := range index.Keys() {
		entryV, _ := index.Get(fname)
		entry, ok := entryV.(*pyval.Dict)
		if !ok {
			continue
		}
		mp := pyval.Str(entry.GetOr("map", "unknown"))
		rounds := intOf(entry.GetOr("rounds", int64(0)))
		epoch := intOf(entry.GetOr("processed_epoch", int64(0)))
		rowsV, _ := entry.GetOr("rows", []any{}).([]any)
		var rows []*pyval.Dict
		for _, rv := range rowsV {
			if rd, ok := rv.(*pyval.Dict); ok {
				rows = append(rows, rd)
			}
		}
		teams := map[string][]*pyval.Dict{}
		for _, r := range rows {
			if pyval.Truthy(r.GetOr("name", nil)) && pyval.Truthy(r.GetOr("team", nil)) {
				key := pyval.Repr(r.GetOr("team", nil))
				teams[key] = append(teams[key], r)
			}
		}
		for _, r := range rows {
			nameV := r.GetOr("name", nil)
			if !pyval.Truthy(nameV) {
				continue
			}
			name := pyval.Str(nameV)
			a := agg[name]
			if a == nil {
				a = &playerAgg{name: name, mapRank: map[string]*pyval.Dict{}, rankEpoch: -1, files: []any{}}
				agg[name] = a
				order = append(order, name)
			}
			a.matches++
			a.kills += intOf(r.GetOr("kills", int64(0)))
			a.deaths += intOf(r.GetOr("deaths", int64(0)))
			a.assists += intOf(r.GetOr("assists", int64(0)))
			a.hs += intOf(r.GetOr("hs", int64(0)))
			a.dmg += intOf(r.GetOr("dmg", int64(0)))
			a.rounds += rounds
			a.kastRounds += intOf(r.GetOr("kast_rounds", int64(0)))
			if uc, ok := pyval.AsFloat(r.GetOr("utilCombined", nil)); ok && r.GetOr("utilCombined", nil) != nil && rounds != 0 {
				a.utilNum += uc * float64(rounds)
				a.utilRounds += rounds
			}
			a.files = append(a.files, fname)
			a.history = append(a.history, matchLine{
				file: fname, mp: mp, rounds: rounds,
				kills: intOf(r.GetOr("kills", int64(0))), deaths: intOf(r.GetOr("deaths", int64(0))),
				assists: intOf(r.GetOr("assists", int64(0))), hs: intOf(r.GetOr("hs", int64(0))),
				dmg: intOf(r.GetOr("dmg", int64(0))), kast: intOf(r.GetOr("kast_rounds", int64(0))),
				win: r.GetOr("win", nil), rankType: r.GetOr("rank_type", nil), rank: r.GetOr("rank", nil),
			})
			if sid := r.GetOr("steam_id", nil); pyval.Truthy(sid) && !pyval.Truthy(a.steamID) {
				a.steamID = sid
			}
			won := r.GetOr("win", nil)
			if won == true {
				a.wins++
			} else if won == false {
				a.losses++
			}
			m := a.maps.get(mp, func() *[3]int64 { return &[3]int64{} })
			m[0]++
			if won == true {
				m[1]++
			} else if won == false {
				m[2]++
			}
			rankV := r.GetOr("rank", nil)
			prevEpoch := int64(-1)
			if pr, ok := a.mapRank[mp]; ok {
				prevEpoch = intOf(pr.GetOr("epoch", int64(-1)))
			}
			if pyval.Truthy(rankV) && epoch >= prevEpoch {
				a.mapRank[mp] = pyval.NewDict("rank_type", r.GetOr("rank_type", nil), "rank", rankV, "epoch", epoch)
			}
			if wd, ok := r.GetOr("weapons", nil).(*pyval.Dict); ok {
				for _, w := range wd.Keys() {
					tv, _ := wd.Get(w)
					triple, _ := tv.([]any)
					if len(triple) != 3 {
						continue
					}
					acc := a.weapons.get(w, func() *[3]int64 { return &[3]int64{} })
					acc[0] += intOf(triple[0])
					acc[1] += intOf(triple[1])
					acc[2] += intOf(triple[2])
				}
			}
			if pyval.Truthy(rankV) && epoch >= a.rankEpoch {
				a.rankEpoch = epoch
				a.rank = pyval.NewDict("rank_type", r.GetOr("rank_type", nil), "rank", rankV)
			}
			for _, mate := range teams[pyval.Repr(r.GetOr("team", nil))] {
				if mate == r || !pyval.Truthy(mate.GetOr("name", nil)) {
					continue
				}
				mt := a.mates.get(pyval.Str(mate.GetOr("name", nil)), func() *[2]int64 { return &[2]int64{} })
				mt[0]++
				if won == true {
					mt[1]++
				}
			}
		}
	}

	out := make([]*pyval.Dict, 0, len(order))
	for _, name := range order {
		a := agg[name]
		topMaps := append([]string(nil), a.maps.keys...)
		sort.SliceStable(topMaps, func(i, j int) bool { return a.maps.m[topMaps[i]][0] > a.maps.m[topMaps[j]][0] })
		decided := a.wins + a.losses

		type weaponRow struct {
			name               string
			shots, hits, kills int64
			acc                any
		}
		var weapons []weaponRow
		for _, w := range a.weapons.keys {
			v := a.weapons.m[w]
			var acc any = int64(0)
			if v[0] != 0 {
				acc = pyval.Round(100*float64(v[1])/float64(v[0]), 1)
			}
			weapons = append(weapons, weaponRow{w, v[0], v[1], v[2], acc})
		}
		sort.SliceStable(weapons, func(i, j int) bool {
			if weapons[i].kills != weapons[j].kills {
				return weapons[i].kills > weapons[j].kills
			}
			return weapons[i].shots > weapons[j].shots
		})
		type mateRow struct {
			name        string
			games, wins int64
			winPct      int64
		}
		var mates []mateRow
		for _, n := range a.mates.keys {
			v := a.mates.m[n]
			pct := int64(0)
			if v[0] != 0 {
				pct = int64(pyval.RoundInt(100 * float64(v[1]) / float64(v[0])))
			}
			mates = append(mates, mateRow{n, v[0], v[1], pct})
		}
		sort.SliceStable(mates, func(i, j int) bool {
			if mates[i].games != mates[j].games {
				return mates[i].games > mates[j].games
			}
			return mates[i].winPct > mates[j].winPct
		})

		rating := hltvRating(a.rounds, a.kills, a.deaths, a.assists, a.kastRounds, a.dmg)
		var kd, adr, hsPct, utilRating, winPct, kastPct any
		if a.deaths != 0 {
			kd = pyval.Round(float64(a.kills)/float64(a.deaths), 2)
		} else {
			kd = float64(a.kills)
		}
		adr, hsPct, winPct = int64(0), int64(0), int64(0)
		if a.rounds != 0 {
			adr = pyval.Round(float64(a.dmg)/float64(a.rounds), 1)
			kastPct = pyval.Round(100*float64(a.kastRounds)/float64(a.rounds), 1)
		}
		if a.kills != 0 {
			hsPct = pyval.Round(100*float64(a.hs)/float64(a.kills), 1)
		}
		if a.utilRounds != 0 {
			utilRating = pyval.Round(a.utilNum/float64(a.utilRounds), 1)
		}
		if decided != 0 {
			winPct = int64(pyval.RoundInt(100 * float64(a.wins) / float64(decided)))
		}
		var rank, rankLabel any
		if a.rank != nil {
			rank = a.rank
			rankLabel = rankLabelOf(a.rank.GetOr("rank_type", nil), a.rank.GetOr("rank", nil))
		}
		topMapsOut := []any{}
		for _, m := range topMaps[:min(3, len(topMaps))] {
			topMapsOut = append(topMapsOut, pyval.NewDict("map", m, "n", a.maps.m[m][0]))
		}
		mapsOut := []any{}
		for _, m := range topMaps {
			v := a.maps.m[m]
			pct := int64(0)
			if v[1]+v[2] != 0 {
				pct = int64(pyval.RoundInt(100 * float64(v[1]) / float64(v[1]+v[2])))
			}
			var mr, mrl any
			if d, ok := a.mapRank[m]; ok {
				mr = d
				mrl = rankLabelOf(d.GetOr("rank_type", nil), d.GetOr("rank", nil))
			}
			mapsOut = append(mapsOut, pyval.NewDict("map", m, "n", v[0], "wins", v[1], "losses", v[2],
				"winPct", pct, "rank", mr, "rankLabel", mrl))
		}
		weaponsOut := []any{}
		for _, w := range weapons[:min(10, len(weapons))] {
			weaponsOut = append(weaponsOut, pyval.NewDict("weapon", w.name, "shots", w.shots, "hits", w.hits,
				"kills", w.kills, "acc", w.acc))
		}
		matesOut := []any{}
		for _, mt := range mates[:min(8, len(mates))] {
			matesOut = append(matesOut, pyval.NewDict("name", mt.name, "games", mt.games, "wins", mt.wins, "winPct", mt.winPct))
		}
		history := make([]any, len(a.history))
		for i, m := range a.history {
			history[i] = m.dict()
		}
		out = append(out, pyval.NewDict(
			"name", a.name,
			"steam_id", a.steamID,
			"matches", a.matches,
			"kills", a.kills,
			"deaths", a.deaths,
			"assists", a.assists,
			"kd", kd,
			"adr", adr,
			"hsPct", hsPct,
			"utilRating", utilRating,
			"rating", rating,
			"wins", a.wins,
			"losses", a.losses,
			"winPct", winPct,
			"rank", rank,
			"rankLabel", rankLabel,
			"topMaps", topMapsOut,
			"maps", mapsOut,
			"weapons", weaponsOut,
			"teammates", matesOut,
			"files", a.files,
			"rounds", a.rounds,
			"kastPct", kastPct,
			"history", history,
		))
	}
	sort.SliceStable(out, func(i, j int) bool {
		mi, mj := intOf(out[i].GetOr("matches", nil)), intOf(out[j].GetOr("matches", nil))
		if mi != mj {
			return mi > mj
		}
		return intOf(out[i].GetOr("kills", nil)) > intOf(out[j].GetOr("kills", nil))
	})
	return out
}

type playersAggCache struct {
	key    int64
	valid  bool
	list   []*pyval.Dict
	byName map[string]*pyval.Dict
	corpus any // corpusMedians(list), built with it
	gen    int64
}

// playersAggregateCached is the players rollup, keyed on the
// players index file's mtime so the table and every profile page share one
// warm rollup.
func (s *Server) playersAggregateCached() ([]*pyval.Dict, map[string]*pyval.Dict) {
	idx := s.playersIndex()
	s.playersAggMu.Lock()
	defer s.playersAggMu.Unlock()
	key := int64(0)
	if info, err := os.Stat(s.playersIndexPath()); err == nil {
		key = info.ModTime().UnixNano()
	} else {
		// A fresh index object every call, so never a hit.
		s.playersAgg.gen++
		key = -s.playersAgg.gen
	}
	if !s.playersAgg.valid || s.playersAgg.key != key {
		list := playersAggregate(idx)
		byName := map[string]*pyval.Dict{}
		for _, p := range list {
			byName[pyval.Str(p.GetOr("name", nil))] = p
		}
		s.playersAgg = playersAggCache{key: key, valid: true, list: list, byName: byName,
			corpus: corpusMedians(list), gen: s.playersAgg.gen}
	}
	return s.playersAgg.list, s.playersAgg.byName
}

// playersCorpusMedians is the corpus reference the player page compares a
// profile against, from the same warm rollup as the profile itself.
func (s *Server) playersCorpusMedians() any {
	s.playersAggregateCached()
	s.playersAggMu.Lock()
	defer s.playersAggMu.Unlock()
	return s.playersAgg.corpus
}

// Corpus medians are taken over players with at least corpusMinMatches
// matches (one-off opponents are noise), and only when at least
// corpusMinPlayers qualify - below that a "median" is one or two people and
// the comparison would mislead, so it is nil and the page hides it.
const (
	corpusMinMatches = 3
	corpusMinPlayers = 5
)

var corpusStatKeys = []string{"rating", "kd", "adr", "hsPct", "kastPct", "utilRating", "winPct"}

// corpusMedians is {stat: median} over the regular players in list, each
// stat's median taken over the players that have it (utilRating and rating
// can be null). nil when too few players qualify.
func corpusMedians(list []*pyval.Dict) any {
	var regulars []*pyval.Dict
	for _, p := range list {
		if intOf(p.GetOr("matches", nil)) >= corpusMinMatches {
			regulars = append(regulars, p)
		}
	}
	if len(regulars) < corpusMinPlayers {
		return nil
	}
	out := pyval.NewDict("players", int64(len(regulars)))
	for _, k := range corpusStatKeys {
		var vals []float64
		for _, p := range regulars {
			v := p.GetOr(k, nil)
			if v == nil {
				continue
			}
			if f, ok := pyval.AsFloat(v); ok {
				vals = append(vals, f)
			}
		}
		if len(vals) == 0 {
			out.Set(k, nil)
			continue
		}
		sort.Float64s(vals)
		mid := len(vals) / 2
		med := vals[mid]
		if len(vals)%2 == 0 {
			med = (vals[mid-1] + vals[mid]) / 2
		}
		out.Set(k, pyval.Round(med, 2))
	}
	return out
}

// GET /players
func (s *Server) handlePlayers(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	list, _ := s.playersAggregateCached()
	players := make([]any, len(list))
	for i, p := range list {
		players[i] = p
	}
	s.render(w, r, "players.html", map[string]any{"players": players, "nav_active": "players"})
}

// GET /players/<path:name>
func (s *Server) handlePlayerPage(w http.ResponseWriter, r *http.Request, p map[string]string) {
	_, byName := s.playersAggregateCached()
	prof, ok := byName[p["name"]]
	if !ok || !pyval.Truthy(prof) {
		writeNotFound(w)
		return
	}
	page := prof.Copy() // the cached dict is shared across requests
	page.Set("history", s.playerHistory(prof))
	page.Set("corpus", s.playersCorpusMedians())
	page.Set("timing", s.playerTimingFeatures(prof.GetOr("steam_id", nil)))
	page.Set("rankedTiming", s.rankedAvgTimingFeatures())
	s.render(w, r, "player.html", map[string]any{"p": page, "nav_active": "players"})
}

// playerHistory is the profile's per-match lines, newest first, each with
// the match's played date, mode token and raw map name added. Each row is a
// copy: the cached rows are shared across requests.
func (s *Server) playerHistory(prof *pyval.Dict) []any {
	src, _ := prof.GetOr("history", []any{}).([]any)
	type row struct {
		d     *pyval.Dict
		epoch int64
		file  string
	}
	rows := make([]row, 0, len(src))
	for _, v := range src {
		d, ok := v.(*pyval.Dict)
		if !ok {
			continue
		}
		d = d.Copy()
		f := pyval.Str(d.GetOr("file", ""))
		m := s.matchMeta(f, nil, nil)
		d.Set("played_epoch", m.PlayedEpoch)
		d.Set("played_label", m.PlayedLabel)
		d.Set("mode", m.Mode)
		d.Set("map_raw", m.MapRaw)
		rows = append(rows, row{d, m.PlayedEpoch, f})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].epoch != rows[j].epoch {
			return rows[i].epoch > rows[j].epoch
		}
		return rows[i].file > rows[j].file
	})
	out := make([]any, len(rows))
	for i, r := range rows {
		out[i] = r.d
	}
	return out
}

// ── timing metrics (player page) ─────────────────────────────────────────

type timingCorpusCache struct {
	key      string
	valid    bool
	byPlayer map[string][]features.TimingResult
}

type rankedTimingCache struct {
	key   string
	valid bool
	data  any
}

func (s *Server) timingCorpusFingerprint() string {
	var parts []string
	for _, name := range readDirNamesOrNil(s.cfg.OverwatchRawDir) {
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".json.br") {
			continue
		}
		info, err := os.Stat(filepath.Join(s.cfg.OverwatchRawDir, name))
		if err != nil {
			continue
		}
		parts = append(parts, name+"\x00"+itoa64(info.ModTime().UnixNano()))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\x01")
}

// timingCorpusBuild computes the timing metrics of every Overwatch-extracted
// match, per player.
func (s *Server) timingCorpusBuild() map[string][]features.TimingResult {
	byPlayer := map[string][]features.TimingResult{}
	names, _ := readDirNames(s.cfg.OverwatchRawDir)
	sort.Strings(names)
	for _, fname := range names {
		var stem string
		switch {
		case strings.HasSuffix(fname, ".json.br"):
			stem = strings.TrimSuffix(fname, ".json.br")
		case strings.HasSuffix(fname, ".json"):
			stem = strings.TrimSuffix(fname, ".json")
		default:
			continue
		}
		var raw features.RawExtract
		if err := jsonio.Load(filepath.Join(s.cfg.OverwatchRawDir, fname), &raw); err != nil {
			continue
		}
		var shots []features.ShotInput
		if slim, err := s.slimMatchPath(stem + ".json"); err == nil && slim != "" {
			var doc struct {
				Shots []features.ShotInput `json:"shots"`
			}
			if jsonio.Load(slim, &doc) == nil {
				shots = doc.Shots
			}
		}
		res, ok := safeTiming(&raw, shots)
		if !ok {
			continue
		}
		pids := make([]string, 0, len(res))
		for pid := range res {
			pids = append(pids, pid)
		}
		sort.Strings(pids)
		for _, pid := range pids {
			byPlayer[pid] = append(byPlayer[pid], res[pid])
		}
	}
	return byPlayer
}

// safeTiming is the `except Exception: continue` around
// compute_timing_features.
func safeTiming(raw *features.RawExtract, shots []features.ShotInput) (res map[string]features.TimingResult, ok bool) {
	defer func() {
		if recover() != nil {
			res, ok = nil, false
		}
	}()
	return features.ComputeTimingFeatures(raw, shots), true
}

func (s *Server) timingCorpusCached() (map[string][]features.TimingResult, string) {
	key := s.timingCorpusFingerprint()
	s.timingMu.Lock()
	defer s.timingMu.Unlock()
	if !s.timingCorpus.valid || s.timingCorpus.key != key {
		s.timingMu.Unlock()
		built := s.timingCorpusBuild()
		s.timingMu.Lock()
		s.timingCorpus = timingCorpusCache{key: key, valid: true, byPlayer: built}
	}
	return s.timingCorpus.byPlayer, key
}

// exactMean is the exact rational mean, correctly rounded - not a running
// float sum, which can land an ulp away and then round to 3 places
// differently.
func exactMean(vals []float64) float64 {
	sum := new(big.Rat)
	for _, v := range vals {
		r := new(big.Rat)
		r.SetFloat64(v)
		sum.Add(sum, r)
	}
	sum.Quo(sum, new(big.Rat).SetInt64(int64(len(vals))))
	f, _ := sum.Float64()
	return f
}

// avgTimingEntries averages each timing metric over one player's matches
// (nil where no match has it).
func avgTimingEntries(entries []features.TimingResult) *pyval.Dict {
	out := pyval.NewDict()
	pick := func(get func(features.TimingResult) *features.TimingValue) any {
		var vals []float64
		for _, e := range entries {
			if v := get(e); v != nil {
				vals = append(vals, v.Value)
			}
		}
		if len(vals) == 0 {
			return nil
		}
		return pyval.Round(exactMean(vals), 3)
	}
	out.Set("time_to_kill", pick(func(e features.TimingResult) *features.TimingValue { return e.TimeToKill }))
	out.Set("time_to_shoot", pick(func(e features.TimingResult) *features.TimingValue { return e.TimeToShoot }))
	out.Set("time_to_damage", pick(func(e features.TimingResult) *features.TimingValue { return e.TimeToDamage }))
	accVals := orderedCounts[*[]float64]{}
	for _, e := range entries {
		for _, cls := range e.SpottedAccOrder {
			vs := accVals.get(cls, func() *[]float64 { return &[]float64{} })
			*vs = append(*vs, e.SpottedAcc[cls].Value)
		}
	}
	acc := pyval.NewDict()
	for _, cls := range accVals.keys {
		acc.Set(cls, pyval.Round(exactMean(*accVals.m[cls]), 1))
	}
	out.Set("spotted_acc", acc)
	return out
}

// playerTimingFeatures averages a player's timing features over every match
// in the timing corpus, with the match count; nil for an empty steam id or a
// player with no entries.
func (s *Server) playerTimingFeatures(steamID any) any {
	if !pyval.Truthy(steamID) {
		return nil
	}
	byPlayer, _ := s.timingCorpusCached()
	entries := byPlayer[pyval.Str(steamID)]
	if len(entries) == 0 {
		return nil
	}
	avg := avgTimingEntries(entries)
	avg.Set("matches", len(entries))
	return avg
}

// rankedAvgTimingFeatures ranks the per-player timing averages, cached on
// the timing corpus fingerprint alone.
func (s *Server) rankedAvgTimingFeatures() any {
	key := s.timingCorpusFingerprint()
	s.timingMu.Lock()
	if s.rankedTiming.valid && s.rankedTiming.key == key {
		d := s.rankedTiming.data
		s.timingMu.Unlock()
		return d
	}
	s.timingMu.Unlock()
	byPlayer, _ := s.timingCorpusCached()
	list, _ := s.playersAggregateCached()
	ranked := map[string]bool{}
	for _, p := range list {
		sid := p.GetOr("steam_id", nil)
		rank, _ := p.GetOr("rank", nil).(*pyval.Dict)
		if pyval.Truthy(sid) && rank != nil && pyval.Truthy(rank) {
			rv := rank.GetOr("rank", nil)
			if !pyval.Truthy(rv) {
				rv = int64(0)
			}
			if f, ok := pyval.AsFloat(rv); ok && f > 0 {
				ranked[pyval.Str(sid)] = true
			}
		}
	}
	var pooled []features.TimingResult
	for _, pid := range sortedStringSet(ranked) {
		pooled = append(pooled, byPlayer[pid]...)
	}
	var data any
	if len(pooled) > 0 {
		data = avgTimingEntries(pooled)
	}
	s.timingMu.Lock()
	s.rankedTiming = rankedTimingCache{key: key, valid: true, data: data}
	s.timingMu.Unlock()
	return data
}

func sortedStringSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortStrings(ss []string) { sort.Strings(ss) }

func itoa64(n int64) string { return pyval.Str(n) }
