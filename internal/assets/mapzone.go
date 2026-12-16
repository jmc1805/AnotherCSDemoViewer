package assets

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Zone extraction. Source2Viewer-CLI decompiles a map's
// entity lump and exports each env_cs_place's block model as glTF; an
// entity's origin/angles/scales plus its model's local AABB give an exact
// world-space box per named callout region.

var (
	mapLibraryRe    = regexp.MustCompile(`(?s)MAP_LIBRARY` + pySpace + `*=` + pySpace + `*\{(.*?)\n` + pySpace + `*\};`)
	mapLibraryKeyRe = regexp.MustCompile(`"([a-z0-9_]+)"` + pySpace + `*:` + pySpace + `*\{`)
	blockSplitRe    = regexp.MustCompile(`(?m)^====` + pyDigit + `+====` + pySpace + `*$`)
	classnameRe     = regexp.MustCompile(`classname` + pySpace + `+"env_cs_place"`)
	modelRe         = regexp.MustCompile(`model` + pySpace + `+resource_name:"([^"]+)"`)
)

// CalibratedMaps returns MAP_LIBRARY's keys, read from
// static/match2d.logic.js as text.
func CalibratedMaps(cfg *paths.Config) []string {
	raw, err := os.ReadFile(filepath.Join(cfg.StaticDir, "match2d.logic.js"))
	if err != nil {
		return nil
	}
	m := mapLibraryRe.FindSubmatch(raw)
	if m == nil {
		return nil
	}
	var out []string
	for _, k := range mapLibraryKeyRe.FindAllSubmatch(m[1], -1) {
		out = append(out, string(k[1]))
	}
	return out
}

// ZonesDir is where this install's extracted zone files are written.
func ZonesDir(cfg *paths.Config) string { return filepath.Join(cfg.AnalysisDataDir, "map_zones") }

// ExtractedMaps returns the canonical map names with zone data
// in this install's extraction or the committed seed.
func ExtractedMaps(cfg *paths.Config) []string {
	set := map[string]bool{}
	for _, dir := range []string{ZonesDir(cfg), cfg.MapZonesSeedDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if name := e.Name(); strings.HasSuffix(name, ".json") {
				stem, _ := splitext(name)
				set[stem] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func loadTextSetting(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// IsSource2ViewerCLIName reports whether path names the Source2Viewer CLI
// binary. The configured path is executed, so anything else - in particular
// an uploaded file under the data dir - is refused.
func IsSource2ViewerCLIName(path string) bool {
	base := filepath.Base(strings.ReplaceAll(path, `\`, "/"))
	return strings.EqualFold(base, "Source2Viewer-CLI") || strings.EqualFold(base, "Source2Viewer-CLI.exe")
}

// ResolveCLI finds Source2Viewer-CLI: the dedicated setting, then a sibling of
// the GUI app's setting, then PATH. "" when none is found.
func ResolveCLI(cfg *paths.Config) string {
	if direct := loadTextSetting(filepath.Join(cfg.AnalysisDataDir, "source2viewer_cli")); direct != "" && isFile(direct) && IsSource2ViewerCLIName(direct) {
		return direct
	}
	if gui := loadTextSetting(filepath.Join(cfg.AnalysisDataDir, "source2viewer_path")); gui != "" {
		for _, name := range []string{"Source2Viewer-CLI.exe", "Source2Viewer-CLI"} {
			if cand := filepath.Join(filepath.Dir(gui), name); isFile(cand) {
				return cand
			}
		}
	}
	if p, err := exec.LookPath("Source2Viewer-CLI"); err == nil {
		return p
	}
	return ""
}

func resolveMapVPK(gameDir, mapName string) string {
	for _, sub := range []string{"game/csgo/maps", "csgo/maps", "maps"} {
		cand := filepath.Join(append([]string{gameDir}, append(strings.Split(sub, "/"), mapName+".vpk")...)...)
		if isFile(cand) {
			return cand
		}
	}
	return ""
}

// Place is one env_cs_place entity.
type Place struct {
	Name                  string
	Origin, Angles, Scale []float64
	Model                 string
}

func strField(block, key string) (string, bool) {
	m := regexp.MustCompile(regexp.QuoteMeta(key) + pySpace + `+"([^"]*)"`).FindStringSubmatch(block)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func vecField(block, key string) ([]float64, bool, error) {
	m := regexp.MustCompile(regexp.QuoteMeta(key) + pySpace + `+\[` + pySpace + `*([^\]]+)\]`).FindStringSubmatch(block)
	if m == nil {
		return nil, false, nil
	}
	var out []float64
	for _, part := range strings.Split(m[1], ",") {
		v, err := pyFloat(part)
		if err != nil {
			return nil, false, err
		}
		out = append(out, v)
	}
	return out, true, nil
}

// pyFloat parses a number the way Python's float(str) does: surrounding
// whitespace allowed, as are "inf"/"nan" spellings and underscores between
// digits (the entity lump's text can carry any of these).
func pyFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	switch strings.ToLower(strings.TrimLeft(s, "+-")) {
	case "inf", "infinity":
		if strings.HasPrefix(s, "-") {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	case "nan":
		return math.NaN(), nil
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
	if err != nil {
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	return v, nil
}

// ParseEnvCsPlaces reads every env_cs_place entity (name, origin, angles,
// scales, model) from a decompiled entity lump.
func ParseEnvCsPlaces(text string) ([]Place, error) {
	blocks := blockSplitRe.Split(text, -1)
	var out []Place
	for _, b := range blocks[1:] {
		if !classnameRe.MatchString(b) {
			continue
		}
		name, _ := strField(b, "place_name")
		origin, hasOrigin, err := vecField(b, "origin")
		if err != nil {
			return nil, err
		}
		model := modelRe.FindStringSubmatch(b)
		// An empty name or an empty origin list skips the entity.
		if name == "" || !hasOrigin || len(origin) == 0 || model == nil {
			continue
		}
		angles, ok, err := vecField(b, "angles")
		if err != nil {
			return nil, err
		}
		if !ok || len(angles) == 0 {
			angles = []float64{0, 0, 0}
		}
		scales, ok, err := vecField(b, "scales")
		if err != nil {
			return nil, err
		}
		if !ok || len(scales) == 0 {
			scales = []float64{1, 1, 1}
		}
		out = append(out, Place{Name: name, Origin: origin, Angles: angles, Scale: scales, Model: model[1]})
	}
	return out, nil
}

// LocalAABB is the first VEC3 accessor's min/max in the model's
// *_physics.gltf, or ok=false.
func LocalAABB(gltfRoot, mapName, modelResource string) (min, max []float64, ok bool) {
	stem, _ := splitext(filepath.Base(filepath.FromSlash(modelResource)))
	raw, err := os.ReadFile(filepath.Join(gltfRoot, "maps", mapName, "entities", stem+"_physics.gltf"))
	if err != nil {
		return nil, nil, false
	}
	var doc struct {
		Accessors []struct {
			Type string    `json:"type"`
			Min  []float64 `json:"min"`
			Max  []float64 `json:"max"`
		} `json:"accessors"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil, nil, false
	}
	for _, a := range doc.Accessors {
		if a.Type == "VEC3" && len(a.Min) > 0 && len(a.Max) > 0 {
			return a.Min, a.Max, true
		}
	}
	return nil, nil, false
}

// WorldAABB scales the local box's eight corners, rotates them by Valve's
// AngleMatrix unless the angles are identity, takes min/max per axis, then
// translates by the origin - in that order (tools/assets/extract_map_zones.mjs
// does the same), since a different order changes the float results.
func WorldAABB(localMin, localMax, origin, angles, scales []float64) (mins, maxs []float64, rotated bool) {
	identity := true
	for _, a := range angles {
		if math.Abs(a) >= 1e-6 {
			identity = false
		}
	}
	var corners [][3]float64
	for _, x := range []float64{localMin[0], localMax[0]} {
		for _, y := range []float64{localMin[1], localMax[1]} {
			for _, z := range []float64{localMin[2], localMax[2]} {
				corners = append(corners, [3]float64{x * scales[0], y * scales[1], z * scales[2]})
			}
		}
	}
	world := corners
	if !identity {
		d := math.Pi / 180
		pitch, yaw, roll := angles[0], angles[1], angles[2]
		sy, cy := math.Sin(yaw*d), math.Cos(yaw*d)
		sp, cp := math.Sin(pitch*d), math.Cos(pitch*d)
		sr, cr := math.Sin(roll*d), math.Cos(roll*d)
		m := [3][3]float64{
			{cp * cy, sr*sp*cy - cr*sy, cr*sp*cy + sr*sy},
			{cp * sy, sr*sp*sy + cr*cy, cr*sp*sy - sr*cy},
			{-sp, sr * cp, cr * cp},
		}
		world = make([][3]float64, len(corners))
		for i, c := range corners {
			x, y, z := c[0], c[1], c[2]
			world[i] = [3]float64{
				m[0][0]*x + m[0][1]*y + m[0][2]*z,
				m[1][0]*x + m[1][1]*y + m[1][2]*z,
				m[2][0]*x + m[2][1]*y + m[2][2]*z,
			}
		}
	}
	mins, maxs = make([]float64, 3), make([]float64, 3)
	for i := 0; i < 3; i++ {
		lo, hi := world[0][i], world[0][i]
		for _, c := range world[1:] {
			if c[i] < lo { // the first of equal values wins
				lo = c[i]
			}
			if c[i] > hi {
				hi = c[i]
			}
		}
		mins[i], maxs[i] = lo+origin[i], hi+origin[i]
	}
	return mins, maxs, !identity
}

// Zone is one extracted box - the file format.
type Zone struct {
	Name       string
	Mins, Maxs []float64
}

// entityLumpPath: Source2Viewer-CLI 19.x writes
// <out>/maps/<map>/entities/default_ents.vents where older builds wrote the
// file <out> itself. Both forms are accepted; accepting only the old one
// would make every extraction fail with a current CLI.
func entityLumpPath(out, mapName string) string {
	if isFile(out) {
		return out
	}
	nested := filepath.Join(out, "maps", mapName, "entities", "default_ents.vents")
	if isFile(nested) {
		return nested
	}
	return ""
}

// cliTimeout bounds one Source2Viewer-CLI run: a hung CLI must not hold the
// zone job (and its one-at-a-time slot) forever.
const cliTimeout = 10 * time.Minute

// runCLI runs the CLI with a timeout, failing on a non-zero exit; it is a
// helper process, so it gets no console window (procutil).
var runCLI = func(cli string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.SysProcAttr = procutil.SysProcAttr()
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("Command '%s' timed out after %s", cli, cliTimeout)
	}
	if err != nil {
		var ee *exec.ExitError
		if asExit(err, &ee) {
			return fmt.Errorf("Command '%s' returned non-zero exit status %d.", strings.Join(append([]string{cli}, args...), " "), ee.ExitCode())
		}
		return err
	}
	_ = out
	return nil
}

// ExtractMap returns the zones of one map, or ok=false for
// "skip this map, not a hard failure".
func ExtractMap(mapName, cli, gameDir string, log func(string)) ([]Zone, bool) {
	vpk := resolveMapVPK(gameDir, mapName)
	if vpk == "" {
		log(fmt.Sprintf("skip  %s  no per-map VPK found (game/csgo/maps/%s.vpk)", mapName, mapName))
		return nil, false
	}
	work, err := os.MkdirTemp("", "cs2viewer_zones_"+mapName+"_")
	if err != nil {
		log(fmt.Sprintf("FAIL  %s  Source2Viewer-CLI failed: %v", mapName, err))
		return nil, false
	}
	defer os.RemoveAll(work)
	entsOut := filepath.Join(work, "ents.txt")
	gltfRoot := filepath.Join(work, "gltf")
	if err := runCLI(cli, "-i", vpk, "-f", "maps/"+mapName+"/entities/default_ents.vents_c", "-o", entsOut, "-d"); err != nil {
		log(fmt.Sprintf("FAIL  %s  Source2Viewer-CLI failed: %v", mapName, err))
		return nil, false
	}
	if err := runCLI(cli, "-i", vpk, "-f", "maps/"+mapName+"/entities/", "-o", gltfRoot, "-d", "--gltf_export_format", "gltf"); err != nil {
		log(fmt.Sprintf("FAIL  %s  Source2Viewer-CLI failed: %v", mapName, err))
		return nil, false
	}
	entsFile := entityLumpPath(entsOut, mapName)
	if entsFile == "" {
		log(fmt.Sprintf("FAIL  %s  no entity lump in the extraction", mapName))
		return nil, false
	}
	raw, err := os.ReadFile(entsFile)
	if err != nil {
		log(fmt.Sprintf("FAIL  %s  no entity lump in the extraction", mapName))
		return nil, false
	}
	places, err := ParseEnvCsPlaces(string(raw))
	if err != nil {
		log(fmt.Sprintf("FAIL  %s  %v", mapName, err))
		return nil, false
	}
	var zones []Zone
	names := map[string]bool{}
	missing, rotated := 0, 0
	for _, p := range places {
		lmin, lmax, ok := LocalAABB(gltfRoot, mapName, p.Model)
		if !ok {
			missing++
			continue
		}
		mins, maxs, isRot := WorldAABB(lmin, lmax, p.Origin, p.Angles, p.Scale)
		if isRot {
			rotated++
		}
		zones = append(zones, Zone{Name: p.Name, Mins: mins, Maxs: maxs})
		names[p.Name] = true
	}
	extra := ""
	if missing > 0 {
		extra += fmt.Sprintf(", %d skipped (no model export)", missing)
	}
	if rotated > 0 {
		extra += fmt.Sprintf(", %d rotated (verify by eye)", rotated)
	}
	log(fmt.Sprintf("ok    %s  %d zone box(es), %d named region(s)%s", mapName, len(zones), len(names), extra))
	return zones, true
}

// zonesJSON is the map_zones/<map>.json text: json.dump(zones, indent=2)
// format (floats as repr, ensure_ascii, ", "/": " with indent).
func zonesJSON(zones []Zone) (string, error) {
	list := make([]any, len(zones))
	for i, z := range zones {
		mins, maxs := make([]any, len(z.Mins)), make([]any, len(z.Maxs))
		for j, v := range z.Mins {
			mins[j] = v
		}
		for j, v := range z.Maxs {
			maxs[j] = v
		}
		list[i] = pyval.NewDict("name", z.Name, "mins", mins, "maxs", maxs)
	}
	return pyval.Dumps(list, pyval.DumpOptions{ItemSep: ", ", KeySep: ": ", EnsureASCII: true, Indent: "  "})
}

// RunZones extracts the given maps (default: every calibrated
// map) and writes map_zones/<canonical>.json for each that produced zones.
// -> (ok, one-line message, log lines); never an error of its own, so the
// route reports failures instead of answering 500.
func RunZones(cfg *paths.Config, mapNames []string, onLog func(string)) (bool, string, []string) {
	var lines []string
	emit := func(s string) {
		lines = append(lines, s)
		if onLog != nil {
			onLog(s)
		}
	}
	cli := ResolveCLI(cfg)
	if cli == "" {
		msg := "Source2Viewer-CLI not found (a SEPARATE download from the GUI) - " +
			"set its path on the Settings page (CS2 Installation card)."
		return false, msg, []string{msg}
	}
	gameDir := cliprecord.LoadCS2GameDir(cfg)
	if gameDir == "" {
		msg := "CS2 game directory not configured - set it on the Settings page first."
		return false, msg, []string{msg}
	}
	if len(mapNames) == 0 {
		mapNames = CalibratedMaps(cfg)
	}
	var wanted []string
	for _, m := range mapNames {
		wanted = append(wanted, maps.Canonical(m))
	}
	if len(wanted) == 0 {
		msg := "no calibrated maps to extract zones for"
		return false, msg, []string{msg}
	}
	emit("==> CLI: " + cli)
	outDir := ZonesDir(cfg)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		msg := err.Error()
		return false, msg, append(lines, msg)
	}
	okN, failedN := 0, 0
	for _, mapName := range wanted {
		zones, ok := ExtractMap(mapName, cli, gameDir, emit)
		if !ok || len(zones) == 0 {
			failedN++
			continue
		}
		text, err := zonesJSON(zones)
		if err == nil {
			err = atomicWrite(filepath.Join(outDir, mapName+".json"), pyval.TextMode(text)) // json.dump in text mode
		}
		if err != nil {
			emit(fmt.Sprintf("FAIL  %s  %v", mapName, err))
			failedN++
			continue
		}
		okN++
	}
	summary := fmt.Sprintf("%d map(s) written to %s", okN, outDir)
	if failedN > 0 {
		summary += fmt.Sprintf(", %d failed", failedN)
	}
	emit(summary)
	return okN > 0, summary, lines
}
