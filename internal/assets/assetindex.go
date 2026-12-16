// Package assets handles the app's extracted CS2 assets: the last steps of
// getting CS2 UI icons into the app (tint the Premier banner, write the
// manifest), the manual icon import (assetimport.go), and Valve's named
// callout regions extracted from each map's VPK (mapzone.go).
//
// Filenames are matched with Unicode-aware digit and whitespace classes
// (util.go), and every writer produces stable bytes, so re-running an
// extraction over an existing install changes nothing it does not have to.
package assets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// ImageExts matches assetindex.IMAGE_EXTS: what the manifest indexes, and
// what the import routes.
var ImageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".svg": true}

// DeathnoticeKeys maps a VPK filename stem -> the
// condition key static/killfeed.js looks up.
var DeathnoticeKeys = map[string]string{
	"icon_headshot":       "headshot",
	"penetrate":           "wallbang",
	"noscope":             "noscope",
	"smoke_kill":          "smoke",
	"blind_kill":          "blind",
	"inairkill":           "air",
	"icon_suicide":        "suicide",
	"smokegrenade_impact": "smokegrenade_impact",
}

// TierColors are the Premier tier colors - @define color-csrating-tier-0..6 in
// panorama/styles/rating_emblem.vcss_c. Transcribed, never picked.
var TierColors = []string{"#b0c3d9", "#8cc6ff", "#6a7dff", "#c166ff", "#f03cff", "#eb4b4b", "#ffd700"}

// The game's grey banner art, as the extractor copies it into <assets>/premier/.
const (
	PremierSource     = "premier_rating_bg_large.svg"
	PremierSourceNone = "premier_rating_bg_large_none.svg"
)

var (
	skillgroupRe  = regexp.MustCompile(`^skillgroup(` + pyDigit + `+)$`)
	premierTierRe = regexp.MustCompile(`^premier_tier([0-6])$`)
	radarRe       = regexp.MustCompile(`_radar(_psd)?$`)
	psdRe         = regexp.MustCompile(`_psd$`)
	weaponRe      = regexp.MustCompile(`^weapon_`)
	hex6Re        = regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	valveIDRe     = regexp.MustCompile(`_632_` + pyDigit + `+`)
	hex3FullRe    = regexp.MustCompile(`^#[0-9a-f]{3}$`)
	hex6FullRe    = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// ErrNothingToIndex matches IndexError_: nothing indexable was found and the
// manifest was not written.
var ErrNothingToIndex = errors.New("nothing to index")

// splitext is os.path.splitext: the extension starts at the last dot of the
// basename, unless every dot is leading (".hidden" has no extension).
func splitext(name string) (string, string) {
	base := name
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		base = name[i+1:]
	}
	dot := strings.LastIndex(base, ".")
	if dot <= 0 || strings.Trim(base[:dot], ".") == "" {
		return name, ""
	}
	cut := len(name) - len(base) + dot
	return name[:cut], name[cut:]
}

// DeriveKey returns the logical key a file is reachable under
// for a kind, or "" when it is not an asset of that kind.
func DeriveKey(kind, filename string) string {
	stem, _ := splitext(filename)
	stem = pyval.Lower(stem)
	switch kind {
	case "skillgroups":
		// ONLY skillgroup1..18 - dangerzone*/wingman* art shares the digits.
		m := skillgroupRe.FindStringSubmatch(stem)
		if m == nil {
			return ""
		}
		n, ok := pyIntDigits(m[1])
		if !ok {
			return m[1] // beyond 2^53: keep the digits as written
		}
		return strconv.FormatInt(n, 10)
	case "map_icons":
		if strings.HasPrefix(stem, "map_icon_") {
			return stem[len("map_icon_"):]
		}
		return ""
	case "overheadmaps":
		return psdRe.ReplaceAllString(radarRe.ReplaceAllString(stem, ""), "")
	case "equipment":
		return weaponRe.ReplaceAllString(stem, "")
	case "deathnotice":
		return DeathnoticeKeys[stem]
	case "premier":
		if stem == "premier_none" {
			return "none"
		}
		if m := premierTierRe.FindStringSubmatch(stem); m != nil {
			return m[1]
		}
		return ""
	}
	return stem
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// ScanKind returns (key -> "kind/file" in insertion order,
// dropped) for one kind directory, scanned NON-recursively, sorted, first file
// wins a key. A missing directory is an empty kind.
func ScanKind(assetsDir, kind string) (*pyval.Dict, int) {
	table := pyval.NewDict()
	entries, err := os.ReadDir(filepath.Join(assetsDir, kind))
	if err != nil {
		return table, 0
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	sort.Strings(names) // UTF-8 byte order == code-point order
	dropped := 0
	for _, f := range names {
		_, ext := splitext(f)
		if !ImageExts[pyval.Lower(ext)] {
			continue
		}
		if !isFile(filepath.Join(assetsDir, kind, f)) {
			continue
		}
		if kind == "premier" && (f == PremierSource || f == PremierSourceNone) {
			continue // tint input, deliberately unindexed - not a skip
		}
		key := DeriveKey(kind, f)
		if _, taken := table.Get(key); key == "" || taken {
			dropped++
			continue
		}
		table.Set(key, kind+"/"+f)
	}
	return table, dropped
}

// isoNowZ is datetime.now(timezone.utc).isoformat(timespec='milliseconds')
// with "+00:00" spelled "Z".
func isoNowZ() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000") + "Z"
}

// WriteManifest scans every kind and writes <assetsDir>/manifest.json
// atomically - compact JSON, raw UTF-8, trailing newline, keys in a fixed
// order. generated "" means now. Returns
// ErrNothingToIndex (writing nothing) when there is nothing to index: an
// empty manifest would switch the icon features on with no icons behind them.
func WriteManifest(assetsDir, generated string) (int, []string, error) {
	kinds := pyval.NewDict()
	var lines []string
	total := 0
	for _, kind := range paths.AssetKinds {
		table, dropped := ScanKind(assetsDir, kind)
		kinds.Set(kind, table)
		total += table.Len()
		lines = append(lines, fmt.Sprintf("  %s: %d asset(s)", kind, table.Len()))
		if dropped > 0 {
			lines = append(lines, fmt.Sprintf("  %s: %d file(s) skipped (unrecognized name or duplicate key)", kind, dropped))
		}
	}
	if total == 0 {
		return 0, lines, fmt.Errorf("%w: no assets found under %s - extract or import the icons first", ErrNothingToIndex, assetsDir)
	}
	if generated == "" {
		generated = isoNowZ()
	}
	text, err := pyval.Dumps(pyval.NewDict("version", 1, "generated", generated, "kinds", kinds),
		pyval.DumpOptions{ItemSep: ",", KeySep: ":"})
	if err != nil {
		return 0, lines, err
	}
	out := filepath.Join(assetsDir, "manifest.json")
	if err := atomicWrite(out, []byte(text+"\n")); err != nil {
		return 0, lines, err
	}
	lines = append(lines, fmt.Sprintf("wrote %s (%d assets across %d kinds)", out, total, len(paths.AssetKinds)))
	return total, lines, nil
}

func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// expandHex normalises a "#rgb" or "#rrggbb" color to lowercase "#rrggbb".
func expandHex(hex string) (string, error) {
	h := pyval.Lower(strings.TrimSpace(hex))
	switch {
	case hex3FullRe.MatchString(h):
		return "#" + strings.Repeat(h[1:2], 2) + strings.Repeat(h[2:3], 2) + strings.Repeat(h[3:4], 2), nil
	case hex6FullRe.MatchString(h):
		return h, nil
	}
	return "", fmt.Errorf("not a hex colour: %s", hex)
}

// WashColor is Panorama's wash-color: a per-channel 8-bit multiply rounded
// half up exactly - (2v+255)/510. Every operand is non-negative, so Go's
// truncating division is floor division here.
func WashColor(hex, wash string) (string, error) {
	c, err := expandHex(hex)
	if err != nil {
		return "", err
	}
	w, err := expandHex(wash)
	if err != nil {
		return "", err
	}
	out := "#"
	for _, i := range []int{1, 3, 5} {
		cv, _ := strconv.ParseInt(c[i:i+2], 16, 64)
		wv, _ := strconv.ParseInt(w[i:i+2], 16, 64)
		out += fmt.Sprintf("%02x", (2*cv*wv+255)/510)
	}
	return out, nil
}

// TintSVG washes every 6-digit hex literal and re-suffixes
// Valve's shared gradient/clip ids.
func TintSVG(svg, wash, idSuffix string) string {
	svg = hex6Re.ReplaceAllStringFunc(svg, func(m string) string {
		out, err := WashColor(m, wash)
		if err != nil {
			return m
		}
		return out
	})
	return valveIDRe.ReplaceAllLiteralString(svg, "_"+idSuffix)
}

// TintPremier writes premier_tier0..6.svg (+ premier_none.svg) from the grey
// sources. No source is not an error - an import may bring the tinted files
// themselves. Bytes are read and written untouched otherwise, so a CRLF
// source stays CRLF.
func TintPremier(assetsDir string) (int, []string, error) {
	d := filepath.Join(assetsDir, "premier")
	src := filepath.Join(d, PremierSource)
	if !isFile(src) {
		return 0, nil, nil
	}
	rated, err := os.ReadFile(src)
	if err != nil {
		return 0, nil, err
	}
	n := 0
	for tier, wash := range TierColors {
		out := TintSVG(string(rated), wash, fmt.Sprintf("t%d", tier))
		if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("premier_tier%d.svg", tier)), []byte(out), 0o644); err != nil {
			return n, nil, err
		}
		n++
	}
	var lines []string
	none := filepath.Join(d, PremierSourceNone)
	if isFile(none) {
		raw, err := os.ReadFile(none)
		if err != nil {
			return n, nil, err
		}
		if err := os.WriteFile(filepath.Join(d, "premier_none.svg"), []byte(TintSVG(string(raw), TierColors[0], "tn")), 0o644); err != nil {
			return n, nil, err
		}
		n++
	} else {
		lines = append(lines, "  premier: no _none variant found, skipping the unrated banner")
	}
	lines = append(lines, fmt.Sprintf("  premier: %d tinted banner(s)", n))
	return n, lines, nil
}

// Finish tints, then indexes -> (ok, one-line message, log
// lines). Never fails for an expected reason with an error of its own, so a
// route reports it instead of answering 500.
func Finish(assetsDir string) (bool, string, []string) {
	_, lines, err := TintPremier(assetsDir)
	if err != nil {
		msg := "could not write the asset index: " + err.Error()
		return false, msg, []string{msg}
	}
	_, more, err := WriteManifest(assetsDir, "")
	if err != nil {
		if errors.Is(err, ErrNothingToIndex) {
			msg := strings.TrimPrefix(err.Error(), ErrNothingToIndex.Error()+": ")
			return false, msg, []string{msg}
		}
		msg := "could not write the asset index: " + err.Error()
		return false, msg, []string{msg}
	}
	lines = append(lines, more...)
	return true, lines[len(lines)-1], lines
}
