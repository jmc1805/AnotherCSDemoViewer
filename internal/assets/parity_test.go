package assets

// Cross-language checks against the Python modules this package replaced,
// replayed from recordings (internal/testutil/oracle). The zone extraction
// check uses the CS2 install and Source2Viewer-CLI configured in
// data/analysis_data/ and skips when those are absent.

import (
	"bytes"
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
	"github.com/cs2viewer/demoinfocs/internal/testutil/repo"
)

func runPy(t *testing.T, dataDir, script string, input any) []byte {
	t.Helper()
	payload, _ := json.Marshal(input)
	return oracle.Output(t, script+"\x00"+string(payload))
}

// Routing and key tables over every real filename plus the awkward ones.
//
// The real filenames come from testdata/asset_filenames.txt, a snapshot of an
// extracted tree taken when the Python modules were removed. This used to walk
// the checkout's own static/assets/, which made the input - and so the
// recorded answer - differ per machine. The manifest-and-tint comparison over
// the real files was dropped outright: its answer is Valve-derived art that
// cannot be committed, and assetindex_test.go's literal port covers the logic.
func TestKeysAndRoutingMatchPython(t *testing.T) {
	names := []string{"", ".png", "..png", "a.b.PNG", "skillgroup007.svg", "skillgroup٣.svg", "map_icon_.png",
		"_radar.png", "x_radar_psd_psd.png", "weapon_.svg", "WEAPON_AK47.svg", "premier_tier06.svg",
		"assets/Equipment/x.svg", `a\premier\b.svg`, "C:x.png", "dir/", "İcon_headshot.svg", "Premier_None.SVG"}
	snapshot, err := os.ReadFile(filepath.Join("testdata", "asset_filenames.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(snapshot), "\r\n", "\n"), "\n") {
		if rel := strings.TrimSpace(line); rel != "" && !strings.HasPrefix(rel, "#") {
			names = append(names, path.Base(rel), rel)
		}
	}
	out := runPy(t, t.TempDir(), `
import assetindex, assetimport, paths
names = json.loads(sys.stdin.buffer.read().decode('utf-8'))
res = []
for n in names:
    res.append({'keys': [assetindex.derive_key(k, n) or '' for k in paths.ASSET_KINDS + ('other',)],
                'kind': assetimport.detect_kind(n) or '',
                'base': assetimport.basename_of(n), 'image': assetimport.is_image(n)})
sys.stdout.buffer.write(json.dumps(res).encode())
`, names)
	var want []struct {
		Keys  []string `json:"keys"`
		Kind  string   `json:"kind"`
		Base  string   `json:"base"`
		Image bool     `json:"image"`
	}
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	kinds := append(append([]string(nil), paths.AssetKinds...), "other")
	for i, n := range names {
		for j, k := range kinds {
			if got := DeriveKey(k, n); got != want[i].Keys[j] {
				t.Errorf("DeriveKey(%s, %q) = %q, python %q", k, n, got, want[i].Keys[j])
			}
		}
		if got := DetectKind(n, ""); got != want[i].Kind {
			t.Errorf("DetectKind(%q) = %q, python %q", n, got, want[i].Kind)
		}
		if got := BasenameOf(n); got != want[i].Base {
			t.Errorf("BasenameOf(%q) = %q, python %q", n, got, want[i].Base)
		}
		if got := IsImage(n); got != want[i].Image {
			t.Errorf("IsImage(%q) = %v, python %v", n, got, want[i].Image)
		}
	}
}

// world_aabb bit for bit, identity and rotated. Every real env_cs_place has
// identity angles, so the rotated path is only ever checked here.
func TestWorldAABBMatchesPython(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	type tc struct {
		Min, Max, Origin, Angles, Scales []float64
	}
	var cases []tc
	for i := 0; i < 300; i++ {
		v := func(scale float64) []float64 {
			return []float64{(r.Float64() - 0.5) * scale, (r.Float64() - 0.5) * scale, (r.Float64() - 0.5) * scale}
		}
		c := tc{Min: v(512), Origin: v(8192), Angles: []float64{0, 0, 0}, Scales: []float64{1, 1, 1}}
		c.Max = []float64{c.Min[0] + r.Float64()*512, c.Min[1] + r.Float64()*512, c.Min[2] + r.Float64()*512}
		if i%2 == 1 {
			c.Angles = v(360)
			c.Scales = []float64{0.5 + r.Float64(), 1, 0.25 + r.Float64()}
		}
		if i%7 == 0 {
			c.Angles = []float64{0, 90, 0}
		}
		cases = append(cases, c)
	}
	hexes := func(vs []float64) []string {
		out := make([]string, len(vs))
		for i, v := range vs {
			out[i] = strconv.FormatFloat(v, 'x', -1, 64)
		}
		return out
	}
	var input [][][]string
	for _, c := range cases {
		input = append(input, [][]string{hexes(c.Min), hexes(c.Max), hexes(c.Origin), hexes(c.Angles), hexes(c.Scales)})
	}
	out := runPy(t, t.TempDir(), `
import mapzone_extract as mz
res = []
for args in json.load(sys.stdin):
    lo, hi, origin, angles, scales = [[float.fromhex(h) for h in a] for a in args]
    mins, maxs, rot = mz.world_aabb(lo, hi, origin, angles, scales)
    res.append([[v.hex() for v in mins], [v.hex() for v in maxs], rot])
sys.stdout.write(json.dumps(res))
`, input)
	var want [][3]json.RawMessage
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	mismatchRotated := 0
	for i, c := range cases {
		mins, maxs, rot := WorldAABB(c.Min, c.Max, c.Origin, c.Angles, c.Scales)
		var wmin, wmax []string
		var wrot bool
		_ = json.Unmarshal(want[i][0], &wmin)
		_ = json.Unmarshal(want[i][1], &wmax)
		_ = json.Unmarshal(want[i][2], &wrot)
		same := rot == wrot
		for j := 0; j < 3; j++ {
			pmin, _ := strconv.ParseFloat(wmin[j], 64)
			pmax, _ := strconv.ParseFloat(wmax[j], 64)
			if mins[j] != pmin || maxs[j] != pmax {
				same = false
			}
		}
		if !same {
			if rot {
				mismatchRotated++
				continue // see below
			}
			t.Errorf("case %d (identity): Go %v %v, python %v %v", i, mins, maxs, wmin, wmax)
		}
	}
	// Go's math.Sin/Cos are pure Go, CPython's are the C runtime's; they may
	// differ by an ulp for some angles. Allowed only on the rotated path, and
	// only within an ulp-scale tolerance, so a real formula error still fails.
	if mismatchRotated > 0 {
		for i, c := range cases {
			mins, maxs, rot := WorldAABB(c.Min, c.Max, c.Origin, c.Angles, c.Scales)
			if !rot {
				continue
			}
			var wmin, wmax []string
			_ = json.Unmarshal(want[i][0], &wmin)
			_ = json.Unmarshal(want[i][1], &wmax)
			for j := 0; j < 3; j++ {
				pmin, _ := strconv.ParseFloat(wmin[j], 64)
				pmax, _ := strconv.ParseFloat(wmax[j], 64)
				if math.Abs(mins[j]-pmin) > 1e-9 || math.Abs(maxs[j]-pmax) > 1e-9 {
					t.Errorf("case %d (rotated): Go %v %v, python %v %v", i, mins, maxs, wmin, wmax)
				}
			}
		}
		t.Logf("%d rotated cases differed from CPython by less than 1e-9 (libm sin/cos)", mismatchRotated)
	}
}

// The whole extractor against a real CS2 install: Go's output must equal, by
// value, the seeds committed in map_zones/ (which an older CLI and the Node
// tool wrote, with integers where Python wrote floats). While
// mapzone_extract.py existed this was also compared byte-for-byte with its
// files; that half cannot be recorded, since its input is a local CS2 install.
func TestRealZoneExtractionMatchesSeeds(t *testing.T) {
	if testing.Short() {
		t.Skip("real extraction runs Source2Viewer-CLI over ten VPKs")
	}
	root := repo.Root(t)
	settings := filepath.Join(root, "data", "analysis_data")
	for _, f := range []string{"cs2_game_dir", "source2viewer_cli"} {
		if _, err := os.Stat(filepath.Join(settings, f)); err != nil {
			t.Skip("no CS2 install / Source2Viewer-CLI configured in data/analysis_data")
		}
	}
	setup := func() (string, *paths.Config) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "analysis_data"), 0o755)
		for _, f := range []string{"cs2_game_dir", "source2viewer_cli"} {
			raw, _ := os.ReadFile(filepath.Join(settings, f))
			_ = os.WriteFile(filepath.Join(dir, "analysis_data", f), raw, 0o644)
		}
		opts := paths.DefaultOptions(root)
		opts.Getenv = func(k string) string {
			if k == "CS2VIEWER_DATA_DIR" {
				return dir
			}
			return ""
		}
		return dir, paths.New(opts)
	}
	goDir, goCfg := setup()
	if !isFile(ResolveCLI(goCfg)) {
		t.Skip("configured Source2Viewer-CLI is not on disk")
	}
	ok, msg, _ := RunZones(goCfg, nil, nil)
	if !ok {
		t.Fatalf("Go extraction failed: %s", msg)
	}
	seeds, _ := filepath.Glob(filepath.Join(root, "map_zones", "*.json"))
	for _, seed := range seeds {
		name := filepath.Base(seed)
		got, err := os.ReadFile(filepath.Join(goDir, "analysis_data", "map_zones", name))
		if err != nil {
			t.Errorf("%s: not written by Go", name)
			continue
		}
		var a, b any
		raw, _ := os.ReadFile(seed)
		_ = json.Unmarshal(raw, &a)
		_ = json.Unmarshal(got, &b)
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if !bytes.Equal(ja, jb) {
			t.Errorf("%s: extracted zones differ from the committed seed", name)
		}
	}
	t.Logf("compared %d maps", len(seeds))
}
