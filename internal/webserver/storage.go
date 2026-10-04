package webserver

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// ── Small mutable JSON files ─────────────────────────────────────────────
//
// Every one of these is read and written through pyval rather than
// encoding/json, for two reasons: the Python server reads the same files
// during the coexistence window (so key order, indentation and int-vs-float
// literals stay exactly what json.dump writes), and a template iterates
// some of them in file order.

// loadJSONFile is `try: json.load(f) except (OSError, ValueError): default`.
func loadJSONFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	v, err := pyval.Loads(raw)
	if err != nil {
		return nil, false
	}
	return v, true
}

func loadDictFile(path string) *pyval.Dict {
	v, ok := loadJSONFile(path)
	if d, isDict := v.(*pyval.Dict); ok && isDict {
		return d
	}
	return pyval.NewDict()
}

// saveJSONFile is the tmp + os.replace write every app.py save helper uses.
// indent 0 means json.dump's default (no newlines, ", " / ": ").
func saveJSONFile(path string, v any, indent int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	opts := pyval.DumpOptions{ItemSep: ", ", KeySep: ": ", EnsureASCII: true}
	if indent > 0 {
		opts.Indent = strings.Repeat(" ", indent)
	}
	text, err := pyval.Dumps(v, opts)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pyval.TextMode(text), 0o644); err != nil { // open(tmp, "w")
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Server) labelsPath() string { return filepath.Join(s.cfg.AnalysisDataDir, "labels.json") }
func (s *Server) proMatchesPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "pro_matches.json")
}
func (s *Server) matchIndexPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "match_index.json")
}
func (s *Server) matchMetaPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "match_meta.json")
}
func (s *Server) playersIndexPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "players_index.json")
}

// loadDemoMap is _load_demo_map(): {match file: .dem filename}.
func (s *Server) loadDemoMap() *pyval.Dict { return loadDictFile(s.cfg.DemoMapPath) }

// saveDemoMap is _save_demo_map(): atomic, indent=1 - a truncated
// demo_map.json unlinks every match from its original .dem.
func (s *Server) saveDemoMap(d *pyval.Dict) error { return saveJSONFile(s.cfg.DemoMapPath, d, 1) }

// loadLabels is _load_labels(): {steam_id: {label, name, updated}}.
func (s *Server) loadLabels() *pyval.Dict { return loadDictFile(s.labelsPath()) }

func (s *Server) saveLabels(d *pyval.Dict) error { return saveJSONFile(s.labelsPath(), d, 2) }

// loadProMatches is _load_pro_matches(): the set of match ids (no .json).
func (s *Server) loadProMatches() map[string]bool {
	out := map[string]bool{}
	v, ok := loadJSONFile(s.proMatchesPath())
	if !ok {
		return out
	}
	items, err := pyIterStrings(v)
	if err != nil {
		return out
	}
	for _, it := range items {
		out[it] = true
	}
	return out
}

// pyIterStrings is set(json value) for the shapes pro_matches.json can hold.
func pyIterStrings(v any) ([]string, error) {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out, nil
	case *pyval.Dict:
		return x.Keys(), nil
	case string:
		out := make([]string, 0, len(x))
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	}
	return nil, os.ErrInvalid
}

func (s *Server) saveProMatches(set map[string]bool) error {
	return saveJSONFile(s.proMatchesPath(), sortedKeys(set), 2)
}

func (s *Server) loadMatchMeta() *pyval.Dict { return loadDictFile(s.matchMetaPath()) }

func (s *Server) saveMatchMeta(d *pyval.Dict) error { return saveJSONFile(s.matchMetaPath(), d, 2) }

// loadTextSetting is _load_text_setting(): the stripped file content, "" for
// missing/empty.
func loadTextSetting(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// saveTextSetting is _save_text_setting().
func (s *Server) saveTextSetting(path, value string) error {
	if err := os.MkdirAll(s.cfg.AnalysisDataDir, 0o755); err != nil {
		return err
	}
	if value == "" {
		_ = os.Remove(path)
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pyval.TextMode(value+"\n"), 0o644); err != nil { // open(tmp, 'w')
		return err
	}
	return os.Rename(tmp, path)
}

func sortedKeys(set map[string]bool) []any {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sortStrings(keys)
	out := make([]any, len(keys))
	for i, k := range keys {
		out[i] = k
	}
	return out
}

// ── Match metadata (_match_meta / _demo_lookup) ──────────────────────────

// matchRe is app.py's _MATCH_RE: <map>_<YYYYMMDD>_<HHMM>_<mode>.
var matchRe = regexp.MustCompile(`^(.+?)_(\d{8})_(\d{4})_([^_]+)$`)

// matchMeta is _match_meta()'s dict.
type matchMeta struct {
	File, Stem, Demo      string
	Map, MapRaw, MapLabel string
	Mode                  string
	PlayedEpoch           int64
	PlayedLabel           string
	ProcessedEpoch        int64
	ProcessedLabel        string
}

func (m *matchMeta) dict() *pyval.Dict {
	return pyval.NewDict(
		"file", m.File, "stem", m.Stem, "demo", m.Demo,
		"map", m.Map, "map_raw", m.MapRaw, "map_label", m.MapLabel,
		"mode", m.Mode,
		"played_epoch", m.PlayedEpoch, "played_label", m.PlayedLabel,
		"processed_epoch", m.ProcessedEpoch, "processed_label", m.ProcessedLabel,
	)
}

// demoLookup is _demo_lookup(): demo mtime (UTC minute) -> .dem filenames,
// the fallback link from a match back to its demo.
func (s *Server) demoLookup() map[string][]string {
	lookup := map[string][]string{}
	for _, f := range readDirNamesOrNil(s.cfg.DemosDir) {
		if !strings.HasSuffix(strings.ToLower(f), ".dem") {
			continue
		}
		info, err := os.Stat(filepath.Join(s.cfg.DemosDir, f))
		if err != nil {
			continue
		}
		key := info.ModTime().UTC().Format("20060102_1504")
		lookup[key] = append(lookup[key], f)
	}
	return lookup
}

// matchMeta is _match_meta(fname, demo_lookup, demo_map). Either lookup may
// be nil, as the Python defaults are.
func (s *Server) matchMeta(fname string, lookup map[string][]string, demoMap *pyval.Dict) *matchMeta {
	stem := strings.TrimSuffix(fname, ".json")
	m := &matchMeta{File: fname, Stem: stem}
	if real := s.matchPath(fname); real != "" {
		if info, err := os.Stat(real); err == nil {
			m.ProcessedEpoch = info.ModTime().Unix()
		}
	}
	if demoMap != nil {
		if d, ok := demoMap.Get(fname); ok {
			if ds, ok := d.(string); ok {
				m.Demo = ds
			} else if pyval.Truthy(d) {
				m.Demo = pyval.Str(d)
			}
		}
	}
	mapName := ""
	if sub := matchRe.FindStringSubmatch(stem); sub != nil {
		mapName, m.Mode = sub[1], sub[4]
		if m.Demo == "" && lookup != nil {
			if cands := lookup[sub[2]+"_"+sub[3]]; len(cands) == 1 {
				m.Demo = cands[0]
			}
		}
		if t, err := time.Parse("200601021504", sub[2]+sub[3]); err == nil {
			m.PlayedEpoch = t.Unix()
			m.PlayedLabel = t.Format("2006-01-02 15:04")
		} else {
			m.PlayedLabel = "unknown"
		}
	} else {
		if stem != "" {
			mapName = strings.SplitN(stem, "_", 2)[0]
		} else {
			mapName = "unknown"
		}
		m.PlayedLabel = "unknown"
	}
	m.Map = maps.Canonical(mapName)
	m.MapRaw = mapName
	m.MapLabel = maps.Label(mapName)
	if m.ProcessedEpoch != 0 {
		m.ProcessedLabel = time.Unix(m.ProcessedEpoch, 0).UTC().Format("2006-01-02 15:04")
	} else {
		m.ProcessedLabel = "unknown"
	}
	return m
}
