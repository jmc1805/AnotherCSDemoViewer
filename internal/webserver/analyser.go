package webserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
	"github.com/cs2viewer/demoinfocs/internal/analysis/query"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/tickchunk"
)

var errNotAnObject = errors.New("request JSON is not an object")

type momentsCorpusCache struct {
	key     string
	valid   bool
	indexes []*moments.Index
}

func (s *Server) momentsCachePath(fname string) string {
	return filepath.Join(s.cfg.ProcessedDir, strings.TrimSuffix(fname, ".json")+".moments.json")
}

// momentIndexFor builds or loads one match's moment
// index, guarded on source mtime + MomentsSchema like every per-match
// analysis cache.
func (s *Server) momentIndexFor(fname string, force bool) (*moments.Index, error) {
	src := s.matchPath(fname)
	if src == "" {
		return nil, nil
	}
	cache := s.momentsCachePath(fname)
	if !force {
		ci, err1 := os.Stat(cache)
		si, err2 := os.Stat(src)
		if err1 == nil && err2 == nil && !ci.ModTime().Before(si.ModTime()) &&
			!ci.ModTime().Before(s.zones.ModTime(s.matchMeta(fname, nil, nil).Map)) {
			if raw, err := os.ReadFile(cache); err == nil {
				var head struct {
					V any `json:"v"`
				}
				if json.Unmarshal(raw, &head) == nil && pyEqualInt(jsonNumberish(head.V), moments.MomentsSchema) {
					var idx moments.Index
					if json.Unmarshal(raw, &idx) == nil {
						return &idx, nil
					}
				}
			}
		}
	}
	var data moments.MatchData // has no grenades field: 95% of the document never decodes
	if err := jsonio.Load(src, &data); err != nil {
		return nil, err
	}
	// Player tracks from the v2 tick chunks, for the zone_visit moments. A
	// match without them (an old JSON-chunk parse) just has no visits; a
	// chunk that fails to decode is logged and the rest of the index builds.
	if pos, err := tickchunk.LoadDir(filepath.Join(s.cfg.ChunksDir, strings.TrimSuffix(fname, ".json"))); err != nil {
		s.logger.Printf("zone visits skipped for %s: %v", fname, err)
	} else {
		data.Positions = pos
	}
	m := s.matchMeta(fname, nil, nil)
	epoch := m.PlayedEpoch
	idx := moments.BuildMatchIndex(&data, moments.Meta{
		File: m.File, Stem: m.Stem, Map: m.Map, Mode: m.Mode,
		PlayedEpoch: &epoch, PlayedLabel: m.PlayedLabel, Demo: m.Demo,
	}, s.zones)
	encoded, err := pyval.Marshal(idx)
	if err != nil {
		return nil, err
	}
	tmp := jsonio.TempPath(cache)
	if err := os.WriteFile(tmp, encoded, 0o644); err != nil {
		return nil, err
	}
	if err := jsonio.Rename(tmp, cache); err != nil {
		return nil, err
	}
	return idx, nil
}

func jsonNumberish(v any) any {
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return int64(f)
	}
	return v
}

// momentsCorpus is every match's index, warm, rebuilt
// only when a match file's mtime changes.
func (s *Server) momentsCorpus(force bool) []*moments.Index {
	files := s.listMatchFiles()
	var key strings.Builder
	for _, f := range files {
		p := s.matchPath(f)
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil {
			key.WriteString(f + "\x00" + itoa64(info.ModTime().UnixNano()) + "\x01")
		}
	}
	k := key.String()
	s.momentsMu.Lock()
	if !force && s.momentsCache.valid && s.momentsCache.key == k {
		idx := s.momentsCache.indexes
		s.momentsMu.Unlock()
		return idx
	}
	s.momentsMu.Unlock()
	var indexes []*moments.Index
	complete := true
	for _, f := range files {
		idx, err := s.safeMomentIndex(f, force)
		if err != nil {
			s.logger.Printf("moment index failed for %s: %v", f, err)
			complete = false
			continue
		}
		if idx != nil {
			indexes = append(indexes, idx)
		}
	}
	// A corpus with a match missing is served but not cached: one transient
	// failure must not hide that match until some match file changes.
	if complete {
		s.momentsMu.Lock()
		s.momentsCache = momentsCorpusCache{key: k, valid: true, indexes: indexes}
		s.momentsMu.Unlock()
	}
	return indexes
}

// safeMomentIndex is the `except Exception` around one match: a bad match
// must not take the page down, a panic included.
func (s *Server) safeMomentIndex(f string, force bool) (idx *moments.Index, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			idx, err = nil, errors.New("panic building index")
		}
	}()
	return s.momentIndexFor(f, force)
}

// corpusCaps: a filter is offered only when every match
// can answer it.
func corpusCaps(indexes []*moments.Index) map[string]bool {
	if len(indexes) == 0 {
		return map[string]bool{}
	}
	caps := map[string]bool{"kill_coords": true, "blind_pairs": true, "util_coords": true, "has_zones": true}
	for _, i := range indexes {
		caps["kill_coords"] = caps["kill_coords"] && i.Caps.KillCoords
		caps["blind_pairs"] = caps["blind_pairs"] && i.Caps.BlindPairs
		caps["util_coords"] = caps["util_coords"] && i.Caps.UtilCoords
		caps["has_zones"] = caps["has_zones"] && i.Caps.HasZones
	}
	return caps
}

// GET /analyser/fields
func (s *Server) handleAnalyserFields(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	indexes := s.momentsCorpus(false)
	caps := corpusCaps(indexes)
	mapSet, modeSet, playerSet := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var lo, hi *int64
	type matchRow struct {
		epoch int64
		d     *pyval.Dict
	}
	var metas []matchRow
	nMoments := 0
	for _, i := range indexes {
		mapSet[i.Map] = true
		modeSet[i.Mode] = true
		team1, team2 := []string{}, []string{}
		for _, p := range i.Players {
			playerSet[p.Name] = true
			switch p.Team {
			case 1:
				team1 = append(team1, p.Name)
			case 2:
				team2 = append(team2, p.Name)
			}
		}
		sort.Strings(team1)
		sort.Strings(team2)
		ep := int64(0)
		var epAny any
		if i.PlayedEpoch != nil {
			ep = *i.PlayedEpoch
			epAny = ep
		}
		if lo == nil || ep < *lo {
			lo = &ep
		}
		if hi == nil || ep > *hi {
			v := ep
			hi = &v
		}
		nMoments += len(i.Moments)
		metas = append(metas, matchRow{epoch: ep, d: pyval.NewDict(
			"file", i.Match, "stem", i.Stem, "map", i.Map, "mode", i.Mode,
			"played_label", i.PlayedLabel, "played_epoch", epAny,
			"moments", len(i.Moments),
			"roster", pyval.NewDict("1", stringsToAny(team1), "2", stringsToAny(team2)),
		)})
	}
	sort.SliceStable(metas, func(a, b int) bool { return metas[a].epoch > metas[b].epoch })
	matches := make([]any, len(metas))
	for i, m := range metas {
		matches[i] = m.d
	}
	units := make([]string, 0, len(query.Units))
	for u := range query.Units {
		units = append(units, u)
	}
	sort.Strings(units)
	breakdowns := []any{}
	for _, b := range query.Breakdowns() {
		breakdowns = append(breakdowns, pyval.NewDict("key", b.Key, "label", b.Label, "multi", b.Multi))
	}
	delete(mapSet, "")
	delete(modeSet, "")
	var loAny, hiAny any
	if lo != nil {
		loAny, hiAny = *lo, *hi
	}
	capsOut := pyval.NewDict()
	for _, k := range sortedStringSet(caps) {
		capsOut.Set(k, caps[k])
	}
	if len(indexes) == 0 {
		capsOut = pyval.NewDict()
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict(
		"ok", true,
		"fields", query.FieldRegistry(caps),
		"units", stringsToAny(units),
		"presets", query.Presets,
		"breakdowns", breakdowns,
		"caps", capsOut,
		"corpus", pyval.NewDict(
			"maps", sortedKeys(mapSet),
			"modes", sortedKeys(modeSet),
			"players", sortedKeys(playerSet),
			"matches", matches,
			"played_from", loAny, "played_to", hiAny,
			"n_moments", nMoments,
		),
	))
}

func stringsToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// GET|POST /analyser/query - GET takes ?q=<json> so a result is a
// shareable URL; POST takes the spec as the body.
func (s *Server) handleAnalyserQuery(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	var specRaw []byte
	if r.Method == http.MethodPost {
		body, ok := jsonBody(r)
		if !ok {
			s.fail(w, r, errNotAnObject)
			return
		}
		text, _ := pyval.Dumps(body, pyval.FlaskCompact)
		specRaw = []byte(text)
	} else {
		q, _ := arg(r, "q")
		specRaw = []byte("{}")
		if q != "" {
			v, err := pyval.Loads([]byte(q))
			if err != nil {
				s.jsonError(w, http.StatusBadRequest, "q= is not valid JSON")
				return
			}
			if !pyval.Truthy(v) {
				v = pyval.NewDict()
			}
			text, _ := pyval.Dumps(v, pyval.FlaskCompact)
			specRaw = []byte(text)
		}
	}
	var spec query.Spec
	if err := json.Unmarshal(specRaw, &spec); err != nil {
		// A spec of the wrong shape is reported by the decoder, before
		// evaluation rather than mid-way.
		s.writeJSON(w, http.StatusBadRequest, pyval.NewDict("ok", false,
			"error", "invalid query spec: "+err.Error(), "fields", sortedFieldNames()))
		return
	}
	if p, _ := arg(r, "points"); p == "1" || p == "true" || p == "yes" {
		spec.Points = true
	}
	if f, _ := arg(r, "facets"); f == "all" {
		spec.FacetsAll = true
	}
	result, err := query.Evaluate(&spec, s.momentsCorpus(false))
	if err != nil {
		var qe *query.QueryError
		if errors.As(err, &qe) {
			s.writeJSON(w, http.StatusBadRequest, pyval.NewDict("ok", false,
				"error", qe.Msg, "fields", sortedFieldNames()))
			return
		}
		s.fail(w, r, err)
		return
	}
	generic, ok := toGeneric(result).(*pyval.Dict)
	if !ok {
		s.fail(w, r, errors.New("query result did not encode as an object"))
		return
	}
	var rows []*pyval.Dict
	if list, ok := generic.GetOr("rows", []any{}).([]any); ok {
		for _, row := range list {
			if d, ok := row.(*pyval.Dict); ok {
				rows = append(rows, d)
			}
		}
	}
	generic.Set("rows", s.withClipURLs(rows, ""))
	generic.Set("ok", true)
	s.writeJSON(w, http.StatusOK, generic)
}

func sortedFieldNames() []any {
	names := make([]string, 0, len(query.Fields))
	for k := range query.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	return stringsToAny(names)
}

// GET /multi - the Match Analyser. Four ways in: ?match= (one match),
// ?files= (a chosen set), ?map= (every match on a map), ?scope=all.
func (s *Server) handleMulti(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	match, _ := arg(r, "match")
	mapQ, _ := arg(r, "map")
	filesQ, _ := arg(r, "files")
	scopeQ, _ := arg(r, "scope")
	scopeQ = pyval.Lower(scopeQ)

	var metas []*matchMeta
	byFile := map[string]*matchMeta{}
	for _, f := range s.listMatchFiles() {
		m := s.matchMeta(f, nil, nil)
		metas = append(metas, m)
		byFile[f] = m
	}
	scopeKind, scopeFiles := "map", []string{}
	general := scopeQ == "all"
	if !general {
		if match == "" && filesQ == "" && mapQ == "" {
			redirect(w, "/multi?scope=all")
			return
		}
		if match != "" && byFile[match] == nil {
			redirect(w, "/multi?scope=all")
			return
		}
	}

	var group []*matchMeta
	byEpochDesc := func() {
		sort.SliceStable(group, func(i, j int) bool { return group[i].PlayedEpoch > group[j].PlayedEpoch })
	}
	switch {
	case general:
		var radar *matchMeta
		if mapQ != "" {
			for _, m := range metas {
				if m.Map == mapQ {
					radar = m
					break
				}
			}
		}
		if radar == nil {
			for _, m := range metas {
				if radar == nil || m.PlayedEpoch > radar.PlayedEpoch {
					radar = m
				}
			}
		}
		for _, m := range metas {
			if radar != nil && m.Map == radar.Map {
				group = append(group, m)
			}
		}
		byEpochDesc()
		scopeKind, scopeFiles = "all", []string{}
	case match != "":
		entry := byFile[match]
		for _, m := range metas {
			if entry != nil && m.Map == entry.Map {
				group = append(group, m)
			}
		}
		sort.SliceStable(group, func(i, j int) bool {
			ai, aj := group[i].File != match, group[j].File != match
			if ai != aj {
				return !ai
			}
			return group[i].PlayedEpoch > group[j].PlayedEpoch
		})
		if entry != nil {
			scopeKind, scopeFiles = "match", []string{match}
		}
	case filesQ != "":
		var picked []*matchMeta
		for _, f := range strings.Split(filesQ, ",") {
			if m := byFile[f]; m != nil {
				picked = append(picked, m)
			}
		}
		if len(picked) > 0 {
			first := picked[0].Map
			kept := picked[:0:0]
			for _, m := range picked {
				if m.Map == first {
					kept = append(kept, m)
				}
			}
			picked = kept
		}
		pickedFiles := map[string]bool{}
		for _, m := range picked {
			pickedFiles[m.File] = true
		}
		for _, m := range metas {
			if len(picked) > 0 && m.Map == picked[0].Map {
				group = append(group, m)
			}
		}
		sort.SliceStable(group, func(i, j int) bool {
			ai, aj := !pickedFiles[group[i].File], !pickedFiles[group[j].File]
			if ai != aj {
				return !ai
			}
			return group[i].PlayedEpoch > group[j].PlayedEpoch
		})
		if len(picked) > 0 {
			scopeKind = "set"
			for _, m := range picked {
				scopeFiles = append(scopeFiles, m.File)
			}
		}
	default:
		for _, m := range metas {
			if mapQ != "" && m.Map == mapQ {
				group = append(group, m)
			}
		}
		byEpochDesc()
	}

	matches := make([]any, len(group))
	for i, m := range group {
		matches[i] = pyval.NewDict("file", m.File, "label", m.PlayedLabel, "mode", m.Mode, "map", m.Map)
	}
	if match == "" && scopeKind == "set" && len(scopeFiles) > 0 {
		match = scopeFiles[0]
	}
	scopeMap := ""
	if len(group) > 0 {
		scopeMap = group[0].Map
	}
	nav := "analyser"
	if match != "" {
		nav = "multi"
	}
	s.render(w, r, "multi.html", map[string]any{
		"match_file": match,
		"matches":    matches,
		"scope": pyval.NewDict("kind", scopeKind, "files", stringsToAny(scopeFiles),
			"map", scopeMap, "entry", match),
		"match_ctx_dynamic": true,
		"nav_active":        nav,
	})
}
