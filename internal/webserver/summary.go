package webserver

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// SummarySchema matches app.py's SUMMARY_SCHEMA: bump when a summary row's
// shape changes; older rows are rebuilt on the next read.
const SummarySchema = 4

// overwatchFlagCount is _overwatch_flag_count(): (players at level 'high',
// cache mtime), or (nil, 0) when no Overwatch analysis is cached.
func (s *Server) overwatchFlagCount(stem string) (any, int64) {
	cache := filepath.Join(s.cfg.ProcessedDir, stem+".overwatch.json")
	info, err := os.Stat(cache)
	if err != nil || info.IsDir() {
		return nil, 0
	}
	v, ok := loadJSONFile(cache)
	d, isDict := v.(*pyval.Dict)
	if !ok || !isDict {
		return nil, 0
	}
	flags := int64(0)
	if players, ok := d.GetOr("players", []any{}).([]any); ok {
		for _, p := range players {
			if pd, ok := p.(*pyval.Dict); ok && pd.GetOr("level", nil) == "high" {
				flags++
			}
		}
	}
	return flags, info.ModTime().Unix()
}

// buildSummaryEntry is _build_summary_entry(): nil when the match JSON
// cannot load.
func (s *Server) buildSummaryEntry(m *matchMeta) *pyval.Dict {
	real := s.matchPath(m.File)
	if real == "" {
		return nil
	}
	var data matchsummary.MatchData
	if err := jsonio.Load(filepath.Join(s.cfg.ProcessedDir, m.File), &data); err != nil {
		return nil
	}
	size := int64(0)
	if info, err := os.Stat(real); err == nil {
		size = info.Size()
	}
	st := matchsummary.ComputeSummaryStats(data)
	rank := matchsummary.AvgRank(data)
	flags, owMtime := s.overwatchFlagCount(m.Stem)
	top := func(team []matchsummary.PlayerKills) []any {
		out := make([]any, len(team))
		for i, p := range team {
			out[i] = pyval.NewDict("name", p.Name, "kills", p.Kills)
		}
		return out
	}
	// avg_rank() returns the int 0 for "no ranked players" and round()ed
	// floats otherwise; the literal stays what Python writes.
	var avg, sortVal any = int64(0), int64(0)
	if rank.N > 0 {
		avg, sortVal = rank.Avg, rank.Sort
	}
	return pyval.NewDict(
		"_schema", int64(SummarySchema),
		"file", m.File,
		"stem", m.Stem,
		"map", m.Map,
		"mode", m.Mode,
		"modeLabel", matchsummary.ModeLabel(data, m.Mode),
		"demo", m.Demo,
		"played_epoch", m.PlayedEpoch,
		"played_label", m.PlayedLabel,
		"processed_epoch", m.ProcessedEpoch,
		"processed_label", m.ProcessedLabel,
		"scoreCT", st.ScoreCT,
		"scoreT", st.ScoreT,
		"topCT", top(st.Team1),
		"topT", top(st.Team2),
		"durationTicks", st.DurationTicks,
		"killsTotal", st.KillsTotal,
		"roundsTotal", st.Rounds,
		"avgRank", avg,
		"rankType", rank.RankType,
		"rankLabel", rank.Label,
		"rankSort", sortVal,
		"rankedPlayers", rank.N,
		"overwatchFlags", flags,
		"overwatch_mtime", owMtime,
		"sizeBytes", size,
	)
}

func (s *Server) summaryEntryIsStale(entry any, m *matchMeta) bool {
	e, ok := entry.(*pyval.Dict)
	if !ok || e.Len() == 0 {
		return true
	}
	if !pyEqualInt(e.GetOr("_schema", nil), SummarySchema) {
		return true
	}
	if !pyEqualInt(e.GetOr("processed_epoch", nil), m.ProcessedEpoch) {
		return true
	}
	_, owMtime := s.overwatchFlagCount(m.Stem)
	return !pyEqualInt(e.GetOr("overwatch_mtime", int64(0)), owMtime)
}

// pyEqualInt is Python's `value == n` for a JSON-loaded value and an int.
func pyEqualInt[T int | int64](v any, n T) bool {
	switch x := v.(type) {
	case bool:
		if x {
			return n == 1
		}
		return n == 0
	case float64:
		return x == float64(n)
	}
	if i, ok := pyval.AsInt(v); ok {
		return i == int64(n)
	}
	return false
}

// matchSummaryIndex is _match_summary_index(files): rows for all (files ==
// nil) or the given matches, rebuilding stale rows and - on a full sweep -
// pruning deleted ones. Self-healing on every call.
func (s *Server) matchSummaryIndex(files []string) []any {
	lookup := s.demoLookup()
	demoMap := s.loadDemoMap()
	names := files
	if names == nil {
		names = s.listMatchFiles()
	}
	s.matchIndexLock.Lock()
	defer s.matchIndexLock.Unlock()
	index := loadDictFile(s.matchIndexPath())
	dirty := false
	current := map[string]bool{}
	rows := []any{}
	for _, fname := range names {
		m := s.matchMeta(fname, lookup, demoMap)
		current[fname] = true
		entry, _ := index.Get(fname)
		if s.summaryEntryIsStale(entry, m) {
			built := s.buildSummaryEntry(m)
			if built == nil {
				continue
			}
			index.Set(fname, built)
			entry = built
			dirty = true
		}
		rows = append(rows, entry)
	}
	if files == nil {
		for _, k := range index.Keys() {
			if !current[k] {
				index.Delete(k)
				dirty = true
			}
		}
	}
	if dirty {
		if err := saveJSONFile(s.matchIndexPath(), index, 0); err != nil {
			s.logger.Printf("saving match index: %v", err)
		}
	}
	return rows
}

// updateMatchIndex is _update_match_index(): eagerly rebuild one row at
// parse time.
func (s *Server) updateMatchIndex(fname string) {
	m := s.matchMeta(fname, s.demoLookup(), s.loadDemoMap())
	entry := s.buildSummaryEntry(m)
	if entry == nil {
		return
	}
	s.matchIndexLock.Lock()
	defer s.matchIndexLock.Unlock()
	index := loadDictFile(s.matchIndexPath())
	index.Set(fname, entry)
	if err := saveJSONFile(s.matchIndexPath(), index, 0); err != nil {
		s.logger.Printf("saving match index: %v", err)
	}
}

// GET / - the Matches page.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	lookup := s.demoLookup()
	demoMap := s.loadDemoMap()
	var metas []*matchMeta
	for _, f := range s.listMatchFiles() {
		metas = append(metas, s.matchMeta(f, lookup, demoMap))
	}
	// Most recently processed first; Python's sort is stable, as SliceStable.
	sort.SliceStable(metas, func(i, j int) bool { return metas[i].ProcessedEpoch > metas[j].ProcessedEpoch })
	mapSet := map[string]bool{}
	for _, m := range metas {
		mapSet[m.Map] = true
	}
	labels := map[string]any{}
	for _, e := range s.matchSummaryIndex(nil) {
		if d, ok := e.(*pyval.Dict); ok {
			labels[pyval.Str(d.GetOr("file", nil))] = d.GetOr("modeLabel", nil)
		}
	}
	meta := s.loadMatchMeta()
	matches := make([]any, 0, len(metas))
	modeSet := map[string]bool{}
	tagSet := map[string]bool{}
	for _, m := range metas {
		d := m.dict()
		label := labels[m.File]
		if !pyval.Truthy(label) {
			label = pyval.Upper(m.Mode)
		}
		d.Set("mode_label", label)
		if pyval.Truthy(label) {
			modeSet[pyval.Str(label)] = true
		}
		entry, _ := meta.Get(m.File)
		ed, _ := entry.(*pyval.Dict)
		if !pyval.Truthy(entry) {
			ed = pyval.NewDict()
		}
		tags := ed.GetOr("tags", []any{})
		d.Set("tags", tags)
		d.Set("comment", ed.GetOr("comment", ""))
		if tl, ok := tags.([]any); ok {
			for _, t := range tl {
				tagSet[pyval.Str(t)] = true
			}
		}
		matches = append(matches, d)
	}
	s.render(w, r, "preprocessor.html", map[string]any{
		"matches":    matches,
		"maps":       sortedKeys(mapSet),
		"modes":      sortedKeys(modeSet),
		"all_tags":   sortedKeys(tagSet),
		"nav_active": "matches",
	})
}

// GET /matches/summary[?files=a,b]
func (s *Server) handleMatchesSummary(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	var files []string
	if q, _ := arg(r, "files"); q != "" {
		wanted := map[string]bool{}
		for _, f := range strings.Split(q, ",") {
			wanted[f] = true
		}
		files = []string{}
		for _, f := range s.listMatchFiles() {
			if wanted[f] {
				files = append(files, f)
			}
		}
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "matches", s.matchSummaryIndex(files)))
}

// POST /matches/<match_id>/meta - per-match tags + comment.
func (s *Server) handleMatchesMeta(w http.ResponseWriter, r *http.Request, p map[string]string) {
	fname := pyBasename(p["match_id"])
	if !strings.HasSuffix(fname, ".json") {
		s.jsonError(w, http.StatusBadRequest, "invalid match id")
		return
	}
	if s.matchPath(fname) == "" {
		s.jsonError(w, http.StatusNotFound, "unknown match")
		return
	}
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	tags, hasTags := body.Get("tags")
	comment, hasComment := body.Get("comment")

	s.matchMetaLock.Lock()
	defer s.matchMetaLock.Unlock()
	meta := s.loadMatchMeta()
	existing, _ := meta.Get(fname)
	entry, _ := existing.(*pyval.Dict)
	if !pyval.Truthy(existing) || entry == nil {
		entry = pyval.NewDict()
	}
	if hasTags && tags != nil {
		list, isList := tags.([]any)
		if !isList {
			s.jsonError(w, http.StatusBadRequest, "tags must be a list")
			return
		}
		clean := []any{}
		for _, t := range list {
			if st := strings.TrimSpace(pyval.Str(t)); st != "" {
				clean = append(clean, st)
			}
		}
		if len(clean) > 12 {
			clean = clean[:12]
		}
		entry.Set("tags", clean)
	}
	if hasComment && comment != nil {
		c := []rune(pyval.Str(comment))
		if len(c) > 2000 {
			c = c[:2000]
		}
		entry.Set("comment", string(c))
	}
	if pyval.Truthy(entry.GetOr("tags", nil)) || pyval.Truthy(entry.GetOr("comment", nil)) {
		meta.Set(fname, entry)
	} else {
		meta.Delete(fname)
	}
	if err := s.saveMatchMeta(meta); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true,
		"tags", entry.GetOr("tags", []any{}), "comment", entry.GetOr("comment", "")))
}
