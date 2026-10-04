package webserver

import (
	"os"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"path/filepath"
)

// CacheKind is one derived artifact that lives beside a match document in
// processed_matches/. GO_MIGRATION.md §3.5: app.py kept these in a tuple
// (_CACHE_SUFFIXES) guarded only by a comment saying that forgetting to add
// one makes it show up as a phantom match on the dashboard, the players
// rollup, the analyser and the Overwatch dashboard at once. Here they are
// one table that the match listing reads, and that the server checks
// against the directory at startup (unregisteredCacheFiles) and the tests
// check against a synthetic one.
type CacheKind struct {
	// Suffix is the logical suffix after the match id, ".json" included
	// (a ".br" variant on disk is the same kind).
	Suffix string
	// Producer names what writes it, for the startup warning and for
	// anyone reading this table.
	Producer string
}

// CacheKinds is every derived cache kind. A new cache MUST be added here.
var CacheKinds = []CacheKind{
	{Suffix: ".overwatch.json", Producer: "internal/analysis/overwatch (Overwatch tab)"},
	{Suffix: ".utility.json", Producer: "internal/analysis/utilityrating (Utility Rating)"},
	{Suffix: ".moments.json", Producer: "webserver moment index (Match Analyser)"},
	{Suffix: ".slim.json", Producer: "webserver /data/slim (match JSON minus grenades)"},
}

func isCacheName(name string) bool {
	for _, k := range CacheKinds {
		if strings.HasSuffix(name, k.Suffix) {
			return true
		}
	}
	return false
}

// listMatchFiles is app.py's _list_match_files(): the logical "<id>.json"
// names of every processed match, .br-aware, excluding derived caches,
// sorted.
func listMatchFiles(processedDir string) []string {
	names := map[string]bool{}
	for _, f := range readDirNamesOrNil(processedDir) {
		if strings.HasSuffix(f, ".json.br") {
			f = strings.TrimSuffix(f, ".br")
		}
		if strings.HasSuffix(f, ".json") && !isCacheName(f) {
			names[f] = true
		}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// unregisteredCacheFiles lists files that look like "<id>.<kind>.json[.br]"
// for a kind not in CacheKinds. A match id never contains a dot
// (<map>_<date>_<time>_<mode>), so a second dot before ".json" is a cache
// kind - one the listing would currently mistake for a match.
func unregisteredCacheFiles(processedDir string) []string {
	var out []string
	for _, f := range readDirNamesOrNil(processedDir) {
		logical := strings.TrimSuffix(f, ".br")
		if !strings.HasSuffix(logical, ".json") || isCacheName(logical) {
			continue
		}
		if strings.Contains(strings.TrimSuffix(logical, ".json"), ".") {
			out = append(out, f)
		}
	}
	return out
}

// matchPath is _match_path(): the on-disk file for a logical "<id>.json"
// name, or "" when the match is unknown.
func (s *Server) matchPath(fname string) string {
	return jsonio.Resolve(filepath.Join(s.cfg.ProcessedDir, pyBasename(fname)))
}

func (s *Server) listMatchFiles() []string { return listMatchFiles(s.cfg.ProcessedDir) }

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, nil
}

func readDirNamesOrNil(dir string) []string {
	names, _ := readDirNames(dir)
	return names
}

// pyBasename is os.path.basename on this platform: on Windows both "/" and
// "\" separate, elsewhere only "/".
func pyBasename(p string) string {
	i := strings.LastIndexAny(p, pathSeparators)
	return p[i+1:]
}
