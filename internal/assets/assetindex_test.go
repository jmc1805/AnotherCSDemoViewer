package assets

// test/assetindex_test.py, ported literally (GO_MIGRATION.md §5: the Python
// test is the oracle). The expected values there are the ones the original
// Node scripts produced.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/paths"
)

func touch(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKeysPerKind(t *testing.T) {
	cases := []struct{ kind, file, want, msg string }{
		{"skillgroups", "skillgroup7.svg", "7", "skillgroup number"},
		{"skillgroups", "skillgroup07.svg", "7", "leading zero folds"},
		{"skillgroups", "dangerzone7.svg", "", "dangerzone art never collides with rank 7"},
		{"skillgroups", "wingman7.svg", "", "nor wingman art"},
		{"map_icons", "map_icon_de_dust2.svg", "de_dust2", "map icon"},
		{"map_icons", "screenshot.png", "", "other art in the map tree"},
		{"overheadmaps", "de_nuke_radar_psd.png", "de_nuke", "_radar_psd"},
		{"overheadmaps", "de_nuke_lower_radar_psd.png", "de_nuke_lower", "lower floor keeps _lower"},
		{"overheadmaps", "de_nuke_radar.png", "de_nuke", "_radar"},
		{"overheadmaps", "de_nuke_psd.png", "de_nuke", "bare _psd"},
		{"overheadmaps", "de_nuke.png", "de_nuke", "bare name"},
		{"equipment", "weapon_ak47.svg", "ak47", "weapon_ stripped"},
		{"equipment", "AK47.SVG", "ak47", "case folds"},
		{"deathnotice", "penetrate.svg", "wallbang", "deathnotice table"},
		{"deathnotice", "something_else.svg", "", "unknown deathnotice"},
		{"premier", "premier_tier6.svg", "6", "tinted tier"},
		{"premier", "premier_none.svg", "none", "unrated banner"},
		{"premier", "premier_tier7.svg", "", "no tier 7"},
		{"premier", "premier_rating_bg_large.svg", "", "grey source is never a key"},
	}
	for _, c := range cases {
		if got := DeriveKey(c.kind, c.file); got != c.want {
			t.Errorf("%s: DeriveKey(%s, %s) = %q, want %q", c.msg, c.kind, c.file, got, c.want)
		}
	}
}

func TestManifestShapeOrderAndSkips(t *testing.T) {
	d := t.TempDir()
	touch(t, filepath.Join(d, "equipment"), "weapon_ak47.svg", "ak47.svg", "notes.txt")
	touch(t, filepath.Join(d, "equipment", "nested"), "awp.svg")
	touch(t, filepath.Join(d, "skillgroups"), "skillgroup1.svg", "dangerzone1.svg")
	touch(t, filepath.Join(d, "premier"), "premier_tier0.svg", PremierSource)
	total, lines, err := WriteManifest(d, "T")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(d, "manifest.json"))
	var m struct {
		Version   int                          `json:"version"`
		Generated string                       `json:"generated"`
		Kinds     map[string]map[string]string `json:"kinds"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != 1 || m.Generated != "T" {
		t.Errorf("version/generated = %d %q", m.Version, m.Generated)
	}
	var kinds []string
	for k := range m.Kinds {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	want := append([]string(nil), paths.AssetKinds...)
	sort.Strings(want)
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Errorf("every kind present, even empty: %v", kinds)
	}
	if len(m.Kinds["equipment"]) != 1 || m.Kinds["equipment"]["ak47"] != "equipment/ak47.svg" {
		t.Errorf("sorted, first file wins; non-images and nested files not indexed: %v", m.Kinds["equipment"])
	}
	if len(m.Kinds["skillgroups"]) != 1 || m.Kinds["skillgroups"]["1"] != "skillgroups/skillgroup1.svg" {
		t.Errorf("dangerzone dropped: %v", m.Kinds["skillgroups"])
	}
	if len(m.Kinds["premier"]) != 1 || m.Kinds["premier"]["0"] != "premier/premier_tier0.svg" {
		t.Errorf("grey source not indexed: %v", m.Kinds["premier"])
	}
	if total != 3 {
		t.Errorf("total = %d, want 3", total)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "equipment: 1 file(s) skipped") {
		t.Error("the losing duplicate counts as skipped")
	}
	for _, l := range lines {
		if strings.Contains(l, "premier:") && strings.Contains(l, "skipped") {
			t.Error("the grey source is not reported as a skip")
		}
	}
	s := string(raw)
	if !strings.HasSuffix(s, "\n") || strings.Contains(s, ", ") || strings.Contains(s, ": ") {
		t.Error("compact JSON + newline")
	}
	if _, err := os.Stat(filepath.Join(d, "manifest.json.tmp")); err == nil {
		t.Error("written atomically")
	}
}

func TestNothingToIndexWritesNothing(t *testing.T) {
	d := t.TempDir()
	if _, _, err := WriteManifest(d, ""); err == nil {
		t.Error("an empty tree must fail")
	}
	if _, err := os.Stat(filepath.Join(d, "manifest.json")); err == nil {
		t.Error("and leave no manifest")
	}
	if ok, msg, _ := Finish(d); ok || !strings.Contains(msg, "no assets found") {
		t.Errorf("Finish reports it instead of failing: %v %q", ok, msg)
	}
}

func TestWashColorMatchesTheGameMultiply(t *testing.T) {
	cases := [][3]string{
		{"#ffffff", "#ffd700", "#ffd700"},
		{"#000000", "#ffd700", "#000000"},
		{"#E6E6E6", "#ffd700", "#e6c200"},
		{"#6B6A6A", "#ffd700", "#6b5900"},
		{"#fff", "#abc", "#aabbcc"},
	}
	for _, c := range cases {
		if got, err := WashColor(c[0], c[1]); err != nil || got != c[2] {
			t.Errorf("WashColor(%s, %s) = %q, %v; want %s", c[0], c[1], got, err, c[2])
		}
	}
	if len(TierColors) != 7 {
		t.Error("seven tier colours")
	}
	if _, err := WashColor("red", "#ffffff"); err == nil {
		t.Error("a non-hex colour must fail")
	}
}

// The §8 question: (2v+255)//510 in Python vs truncating division in Go.
// Every operand is non-negative, so they agree - checked for every input.
func TestWashColorFloorDivisionOverTheWholeDomain(t *testing.T) {
	for c := int64(0); c <= 255; c++ {
		for w := int64(0); w <= 255; w++ {
			v := c * w
			floor := (2*v + 255) / 510
			if floor*510 > 2*v+255 || (floor+1)*510 <= 2*v+255 {
				t.Fatalf("truncation != floor for c=%d w=%d", c, w)
			}
		}
	}
}

func TestTintSVGRewritesColoursAndIDs(t *testing.T) {
	svg := `<svg><linearGradient id="paint0_linear_632_1563"><stop stop-color="#E6E6E6"/>` +
		`</linearGradient><path fill="#6B6A6A" style="fill:url(#paint0_linear_632_1563)"/>` +
		`<rect fill="#11223344"/></svg>`
	out := TintSVG(svg, "#ffd700", "t6")
	if !strings.Contains(out, `stop-color="#e6c200"`) || !strings.Contains(out, `fill="#6b5900"`) {
		t.Error("hex literals washed")
	}
	if !strings.Contains(out, "paint0_linear_t6") || strings.Contains(out, "_632_") {
		t.Error("Valve ids re-suffixed")
	}
	if !strings.Contains(out, "#11223344") {
		t.Error("an 8-digit colour is not a 6-digit match")
	}
}

func TestTintPremierAndFinishEndToEnd(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "premier")
	grey := "<svg><path fill=\"#E6E6E6\" id=\"clip0_632_1\"/></svg>\r\n"
	for _, name := range []string{PremierSource, PremierSourceNone} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, name), []byte(grey), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ok, msg, lines := Finish(d)
	if !ok {
		t.Fatalf("Finish failed: %s", msg)
	}
	entries, _ := os.ReadDir(p)
	var got []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "premier_rating") {
			got = append(got, e.Name())
		}
	}
	sort.Strings(got)
	want := []string{"premier_none.svg", "premier_tier0.svg", "premier_tier1.svg", "premier_tier2.svg",
		"premier_tier3.svg", "premier_tier4.svg", "premier_tier5.svg", "premier_tier6.svg"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("seven tiers + the unrated banner: %v", got)
	}
	t6, _ := os.ReadFile(filepath.Join(p, "premier_tier6.svg"))
	if string(t6) != "<svg><path fill=\"#e6c200\" id=\"clip0_t6\"/></svg>\r\n" {
		t.Errorf("gold tier, id suffixed, CRLF kept: %q", t6)
	}
	raw, _ := os.ReadFile(filepath.Join(d, "manifest.json"))
	var m struct {
		Kinds map[string]map[string]string `json:"kinds"`
	}
	_ = json.Unmarshal(raw, &m)
	if len(m.Kinds["premier"]) != 8 {
		t.Errorf("all eight indexed: %v", m.Kinds["premier"])
	}
	if !strings.Contains(strings.Join(lines, "\n"), "8 tinted banner(s)") {
		t.Error("the log says what was tinted")
	}
}

func TestNoGreySourceLeavesImportedBannersAlone(t *testing.T) {
	d := t.TempDir()
	touch(t, filepath.Join(d, "premier"), "premier_tier3.svg")
	n, _, err := TintPremier(d)
	if err != nil || n != 0 {
		t.Errorf("nothing to tint without the grey source: %d %v", n, err)
	}
	raw, _ := os.ReadFile(filepath.Join(d, "premier", "premier_tier3.svg"))
	if string(raw) != "x" {
		t.Error("an imported tier file is not overwritten")
	}
}
