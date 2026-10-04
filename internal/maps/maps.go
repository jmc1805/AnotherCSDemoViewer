// Package maps is the Go destination for maps.py, per GO_MIGRATION.md's
// Phase 1 - the single source of truth for map names.
//
// Three different names exist for one map and they must not be confused:
//
//	raw        what a match file/document actually carries, e.g. "de_dust"
//	           on a match parsed before the header scan was fixed,
//	           "de_dust2" after.
//	canonical  the one name the app groups, filters and looks assets up
//	           by. Canonical() folds every legacy spelling onto it.
//	label      what a human reads: "Dust 2", "Office", "Baggage".
//
// Mirrored in the browser by static/maps.logic.js - the alias and label
// tables are duplicated there on purpose (the client has no way to import
// this package), so a change here needs the same change there.
// test/maps.logic.test.mjs currently asserts that JS twin agrees with
// maps.py by reading maps.py AS TEXT; once maps.py is deleted, that test
// needs repointing at this file's text instead (a GO_MIGRATION.md §4
// Phase-1 task, tracked there, not fixed here since it's a JS-side test
// change).
package maps

import "strings"

// mapAliasPairs is MAP_ALIASES, ordered (a Go map has no iteration order,
// and AliasesOf's output order matters - most-canonical first). Only
// de_dust is aliased, and only because of a header-scan bug that shipped
// in earlier versions: the map name in a CS2 demo header is a
// length-prefixed protobuf string, and the framing byte that follows it is
// the character '2', so Dust II scanned as "de_dust22" and got its
// trailing digits trimmed down to "de_dust". Matches parsed by those
// versions are still on disk under that name, and de_dust is a real (if
// long-retired) map with its own radar and icon, so nothing downstream may
// guess: this table is the one place that says a stored de_dust means
// Dust II. cmd/parser's parseMapName no longer produces it.
var mapAliasPairs = []struct{ Raw, Canonical string }{
	{"de_dust", "de_dust2"},
}

// MapAliases matches maps.py's MAP_ALIASES.
var MapAliases = buildAliasMap()

func buildAliasMap() map[string]string {
	m := make(map[string]string, len(mapAliasPairs))
	for _, p := range mapAliasPairs {
		m[p.Raw] = p.Canonical
	}
	return m
}

// MapLabels matches maps.py's MAP_LABELS: canonical name -> display label,
// for the maps whose label is not simply the name with its prefix
// stripped and title-cased (see Label()).
var MapLabels = map[string]string{
	"de_dust2": "Dust 2",
}

// MapPrefixes matches maps.py's MAP_PREFIXES.
var MapPrefixes = []string{"de_", "cs_", "ar_"}

// RadarFileSuffixes matches maps.py's RADAR_FILE_SUFFIXES: radar overview
// PNGs live in the extracted overheadmaps assets under Valve's own export
// names - tools/extract_ui_assets.* writes "de_mirage_radar_psd.png",
// "de_nuke_lower_radar_psd.png", and a few maps also ship a "_radar_tga"
// twin. "_radar" and a bare "<map>.png" cover files copied in by hand.
// First match wins.
var RadarFileSuffixes = []string{"_radar_psd", "_radar", "_radar_tga", ""}

// Canonical folds a raw map name onto the one name the app groups and
// filters by. Total: an empty or unknown name comes back unchanged
// (lowercased), so an unrecognised community map still groups consistently
// with itself. Matches maps.py's canonical().
func Canonical(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if target, ok := MapAliases[key]; ok {
		return target
	}
	return key
}

// AliasesOf returns every raw spelling that canonicalises to name,
// most-canonical first. Used where something has to be found on disk
// under whichever spelling was current when it was written. Matches
// maps.py's aliases_of().
func AliasesOf(name string) []string {
	canon := Canonical(name)
	out := []string{canon}
	for _, p := range mapAliasPairs {
		if p.Canonical == canon && p.Raw != canon {
			out = append(out, p.Raw)
		}
	}
	return out
}

// RadarFilenames returns candidate filenames for a map's radar PNG, in
// lookup order. Only the CANONICAL name is tried, never its aliases: these
// files carry Valve's names, and "de_dust_radar_psd.png" is the retired
// de_dust's real radar, not Dust II's - serving it for a "de_dust2" match
// would be the dust bug again. name may carry a floor suffix
// ("de_nuke_lower"). Matches maps.py's radar_filenames().
func RadarFilenames(name string) []string {
	canon := Canonical(name)
	if canon == "" {
		return []string{}
	}
	out := make([]string, 0, len(RadarFileSuffixes))
	for _, suffix := range RadarFileSuffixes {
		out = append(out, canon+suffix+".png")
	}
	return out
}

// Label returns the human-readable map name: "de_dust" and "de_dust2"
// both become "Dust 2". Falls back to the name with its prefix stripped,
// underscores turned into spaces and each word capitalised, which is
// already right for every map except the ones in MapLabels. Matches
// maps.py's label().
func Label(name string) string {
	canon := Canonical(name)
	if canon == "" {
		return ""
	}
	if l, ok := MapLabels[canon]; ok {
		return l
	}
	bare := canon
	for _, prefix := range MapPrefixes {
		if strings.HasPrefix(bare, prefix) {
			bare = bare[len(prefix):]
			break
		}
	}
	var words []string
	for _, w := range strings.Split(bare, "_") {
		if w != "" {
			words = append(words, capitalize(w))
		}
	}
	if len(words) == 0 {
		return canon
	}
	return strings.Join(words, " ")
}

// capitalize matches Python's str.capitalize(): first rune upper, the rest
// lower (not strings.Title's "first letter of every word", which isn't
// what's needed here since this is called per already-split word).
func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + strings.ToLower(string(r[1:]))
}
