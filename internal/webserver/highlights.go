package webserver

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/highlights"
	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

type playerHighlightsEntry struct {
	fingerprint string
	rows        []*pyval.Dict
}

type matchHighlightsEntry struct {
	mtime int64
	rows  []*pyval.Dict
}

// readMatchBytes reads and (for .br) decompresses one match document once,
// so callers needing it in two typed shapes decode the bytes twice rather
// than decompressing 28 MB twice.
func (s *Server) readMatchBytes(fname string) ([]byte, error) {
	var raw json.RawMessage
	if err := jsonio.Load(filepath.Join(s.cfg.ProcessedDir, fname), &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// withClipURLs is _with_clip_urls(): attach clip_url (and clip_short) to
// every row whose clip is already on disk. Computed per request, never
// cached - a clip recorded after a cache filled must still show up.
func (s *Server) withClipURLs(rows []*pyval.Dict, playerName string) []any {
	out := make([]any, len(rows))
	for i, h := range rows {
		h = h.Copy()
		match := ""
		if m := h.GetOr("match", nil); pyval.Truthy(m) {
			match = pyval.Str(m)
		}
		focus := playerName
		if p := h.GetOr("player", nil); pyval.Truthy(p) {
			focus = pyval.Str(p)
		}
		start, hasStart := h.Get("start_tick")
		end, hasEnd := h.Get("end_tick")
		if strings.HasSuffix(match, ".json") && focus != "" && hasStart && start != nil && hasEnd && end != nil {
			matchID := strings.TrimSuffix(match, ".json")
			st, et := int(intOf(start)), int(intOf(end))
			clipFile := cliprecord.ExistingClipFile(s.cfg, matchID, st, et, focus)
			h.Set("clip_url", nil)
			h.Set("clip_short", nil)
			if clipFile != "" {
				h.Set("clip_url", "/clips/"+matchID+"/"+clipFile)
				path := cliprecord.ClipFilePath(s.cfg, matchID, strings.TrimSuffix(clipFile, ".mp4"))
				if actual, expected, short := cliprecord.ClipLengthMismatch(path, st, et); short {
					h.Set("clip_short", pyval.NewDict("actual", pyval.Round(actual, 2), "expected", pyval.Round(expected, 2)))
				}
			}
		} else {
			h.Set("clip_url", nil)
			h.Set("clip_short", nil)
		}
		out[i] = h
	}
	return out
}

func highlightDict(h highlights.Highlight) *pyval.Dict {
	d, _ := toGeneric(h).(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	return d
}

func toGeneric(v any) any {
	g, err := pyval.ToGeneric(v)
	if err != nil {
		return nil
	}
	return g
}

// GET /player/<path:name>/highlights
func (s *Server) handlePlayerHighlights(w http.ResponseWriter, r *http.Request, p map[string]string) {
	name := p["name"]
	_, byName := s.playersAggregateCached()
	prof, ok := byName[name]
	if !ok || !pyval.Truthy(prof) {
		s.jsonError(w, http.StatusNotFound, "unknown player "+name)
		return
	}
	fileSet := map[string]bool{}
	if fl, ok := prof.GetOr("files", []any{}).([]any); ok {
		for _, f := range fl {
			fileSet[pyval.Str(f)] = true
		}
	}
	files := sortedStringSet(fileSet)
	var fp strings.Builder
	for _, f := range files {
		path := s.matchPath(f)
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			s.fail(w, r, err) // os.path.getmtime raising inside the fingerprint
			return
		}
		fp.WriteString(f + "\x00" + itoa64(info.ModTime().Unix()) + "\x01")
	}
	fingerprint := fp.String()

	s.highlightsMu.Lock()
	cached, hit := s.playerHighlights[name]
	s.highlightsMu.Unlock()
	if hit && cached.fingerprint == fingerprint {
		s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "player", name,
			"highlights", s.withClipURLs(cached.rows, name)))
		return
	}

	demoMap := s.loadDemoMap()
	type rowWithKey struct {
		h     highlights.Highlight
		epoch int64
		match string
		d     *pyval.Dict
	}
	var all []rowWithKey
	for _, f := range files {
		if s.matchPath(f) == "" {
			continue
		}
		raw, err := s.readMatchBytes(f)
		if err != nil {
			continue
		}
		var data moments.MatchData
		if json.Unmarshal(raw, &data) != nil {
			continue
		}
		meta := s.matchMeta(f, nil, demoMap)
		for _, h := range highlights.ComputeMatchHighlights(&data, name) {
			d := highlightDict(h)
			d.Set("match", f)
			d.Set("match_stem", meta.Stem)
			d.Set("match_map", meta.Map)
			d.Set("match_played_label", meta.PlayedLabel)
			d.Set("match_played_epoch", meta.PlayedEpoch)
			all = append(all, rowWithKey{h: h, epoch: meta.PlayedEpoch, match: f, d: d})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].epoch != all[j].epoch {
			return all[i].epoch > all[j].epoch
		}
		if all[i].match != all[j].match {
			return all[i].match < all[j].match
		}
		return highlights.Less(all[i].h, all[j].h)
	})
	rows := make([]*pyval.Dict, len(all))
	for i, a := range all {
		rows[i] = a.d
	}
	s.highlightsMu.Lock()
	s.playerHighlights[name] = playerHighlightsEntry{fingerprint: fingerprint, rows: rows}
	s.highlightsMu.Unlock()
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "player", name,
		"highlights", s.withClipURLs(rows, name)))
}

// GET /match/highlights?match=<file>
func (s *Server) handleMatchHighlights(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	q, _ := arg(r, "match")
	match := pyBasename(q)
	if !strings.HasSuffix(match, ".json") {
		s.jsonError(w, http.StatusBadRequest, "missing or invalid ?match=")
		return
	}
	path := s.matchPath(match)
	if path == "" {
		s.jsonError(w, http.StatusNotFound, "unknown match "+match)
		return
	}
	mtime, hasMtime := int64(0), false
	if info, err := os.Stat(path); err == nil {
		mtime, hasMtime = info.ModTime().Unix(), true
	}
	s.highlightsMu.Lock()
	cached, hit := s.matchHighlightsCache[match]
	s.highlightsMu.Unlock()
	if hit && hasMtime && cached.mtime == mtime {
		s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "match", match,
			"highlights", s.withClipURLs(cached.rows, "")))
		return
	}
	raw, err := s.readMatchBytes(match)
	var summaryData matchsummary.MatchData
	var momentData moments.MatchData
	if err == nil {
		if err = json.Unmarshal(raw, &summaryData); err == nil {
			err = json.Unmarshal(raw, &momentData)
		}
	}
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not read match: "+err.Error())
		return
	}
	roster := matchsummary.ComputePlayerProfileRows(summaryData)
	teamByName := map[string]int{}
	var names []string
	for _, row := range roster {
		if _, seen := teamByName[row.Name]; !seen {
			names = append(names, row.Name)
		}
		teamByName[row.Name] = row.Team
	}
	hl := highlights.ComputeAllMatchHighlights(&momentData, names)
	rows := make([]*pyval.Dict, len(hl))
	for i, h := range hl {
		d := highlightDict(h)
		d.Set("team", teamByName[h.Player])
		d.Set("match", match)
		rows[i] = d
	}
	if hasMtime {
		s.highlightsMu.Lock()
		s.matchHighlightsCache[match] = matchHighlightsEntry{mtime: mtime, rows: rows}
		s.highlightsMu.Unlock()
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "match", match,
		"highlights", s.withClipURLs(rows, "")))
}
