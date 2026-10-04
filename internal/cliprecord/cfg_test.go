package cliprecord

// Literal ports of test/clip_record_test.py's non-netcon sections (the
// netcon tests are in netcon_test.go, the settings round trip in
// settings_test.go). Each Go test names the Python test it comes from.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeCS2Install is _make_cs2_install: returns the game dir.
func makeCS2Install(t *testing.T, dir, name string) string {
	gameDir := filepath.Join(dir, name)
	touch(t, CS2ExePath(gameDir))
	return gameDir
}

// makeHLAEInstall is _make_hlae_install: returns HLAE.exe's path.
func makeHLAEInstall(t *testing.T, dir, name string) string {
	exe := filepath.Join(dir, name, "HLAE.exe")
	touch(t, exe)
	touch(t, HLAEHookDLLPath(exe))
	return exe
}

func mustIndex(t *testing.T, s, sub string) int {
	t.Helper()
	i := strings.Index(s, sub)
	if i < 0 {
		t.Fatalf("%q not found in:\n%s", sub, s)
	}
	return i
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func contains(items []string, s string) bool { return indexOf(items, s) >= 0 }

// ── clip duration / launch args ──────────────────────────────────────────

func TestCaptureTimeout(t *testing.T) {
	short := CaptureTimeoutSeconds(1000, 1000+64)
	long := CaptureTimeoutSeconds(1000, 1000+64*60)
	if !(long > short) || !(short > GameStartupSeconds) {
		t.Errorf("scales with clip length and allows startup: %v %v", short, long)
	}
	if CaptureTimeoutSeconds(0, 64*100000) > 1800 {
		t.Error("timeout is capped")
	}
	if CaptureTimeoutSeconds(2000, 1000) <= 0 {
		t.Error("end before start still yields a positive timeout")
	}
}

func TestHLAEHookDLLPath(t *testing.T) {
	base := string(filepath.Separator) + "HLAE"
	if got, want := HLAEHookDLLPath(filepath.Join(base, "HLAE.exe")), filepath.Join(base, "x64", "AfxHookSource2.dll"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestHLAELaunchArgs(t *testing.T) {
	args := HLAELaunchArgs(`C:\HLAE\HLAE.exe`, `C:\CS2\game\bin\win64\cs2.exe`,
		`C:\HLAE\x64\AfxHookSource2.dll`, "abc123.cfg", true, nil, nil)
	if args[0] != `C:\HLAE\HLAE.exe` || !contains(args, "-customLoader") ||
		!contains(args, `C:\HLAE\x64\AfxHookSource2.dll`) || !contains(args, `C:\CS2\game\bin\win64\cs2.exe`) {
		t.Errorf("argv: %v", args)
	}
	if got := argAfter(args, "-cmdLine"); got != "-steam -console -insecure +exec abc123.cfg" {
		t.Errorf("cmdLine %q", got)
	}
	args = HLAELaunchArgs(`C:\HLAE\HLAE.exe`, `C:\CS2\cs2.exe`, `C:\HLAE\x64\AfxHookSource2.dll`, "abc123.cfg", false, nil, nil)
	if got := argAfter(args, "-cmdLine"); got != "-steam -console +exec abc123.cfg" {
		t.Errorf("insecure=False cmdLine %q", got)
	}
}

func TestHLAELaunchArgsResolution(t *testing.T) {
	base := argAfter(HLAELaunchArgs("H.exe", "cs2.exe", "hook.dll", "a.cfg", true, nil, nil), "-cmdLine")
	if strings.Contains(base, "-w ") || strings.Contains(base, "-windowed") {
		t.Errorf("no size configured: %q", base)
	}
	sized := argAfter(HLAELaunchArgs("H.exe", "cs2.exe", "hook.dll", "a.cfg", true, 1920, 1080), "-cmdLine")
	for _, want := range []string{"-w 1920", "-h 1080", "-windowed", "-insecure"} {
		if !strings.Contains(sized, want) {
			t.Errorf("sized cmdLine %q lacks %q", sized, want)
		}
	}
	odd := argAfter(HLAELaunchArgs("H.exe", "cs2.exe", "hook.dll", "a.cfg", true, 1921, 1081), "-cmdLine")
	if !strings.Contains(odd, "-w 1920") || !strings.Contains(odd, "-h 1080") {
		t.Errorf("odd size normalised: %q", odd)
	}
}

// ── .cfg generation ──────────────────────────────────────────────────────

func TestBuildInitCfgLines(t *testing.T) {
	joined := strings.Join(BuildInitCfgLines(`C:\demos\a.dem`, "clip1"), "\n")
	if !strings.Contains(joined, `playdemo "C:\demos\a.dem"`) ||
		!strings.Contains(joined, `mirv_cmd addAtTick 1 "exec clip1_seek.cfg"`) {
		t.Errorf("init cfg:\n%s", joined)
	}
	for _, banned := range []string{"cl_drawhud", "demo_gototick", "mirv_streams"} {
		if strings.Contains(joined, banned) {
			t.Errorf("%s must not be in the init cfg - it would race playdemo", banned)
		}
	}
}

func TestBuildSeekCfgLines(t *testing.T) {
	joined := strings.Join(BuildSeekCfgLines(5000, 8000, "Alice", "clip1", `C:\frames`, false, true), "\n")
	for _, want := range append([]string{"demo_gototick 5000 1", `spec_player "Alice"`,
		"mirv_streams add normal clip1", `mirv_streams record name "C:\frames"`,
		"mirv_streams record fps 64", "host_framerate 64", "host_timescale 0",
		"mirv_streams record start", `mirv_cmd addAtTick 8000 "mirv_streams record end`},
		HUDCfgLines(false, true)...) {
		if !strings.Contains(joined, want) {
			t.Errorf("seek cfg lacks %q", want)
		}
	}
	if mustIndex(t, joined, "cl_drawhud 0") > mustIndex(t, joined, "mirv_streams record start") {
		t.Error("the HUD is hidden before capture starts")
	}
	if mustIndex(t, joined, "host_framerate") > mustIndex(t, joined, "mirv_streams record start") {
		t.Error("host_framerate before recording starts")
	}
	if mustIndex(t, joined, "record start") > mustIndex(t, joined, "addAtTick 8000") {
		t.Error("the stop is scheduled after recording has started")
	}
}

// TestSpecReassertLine pins that the re-assert schedules an EXEC rather than
// inlining the name. Python inlined it, which is why a name with a space
// silently lost its POV - see BuildSpecCfgLines for the measurement.
func TestSpecReassertLine(t *testing.T) {
	off := SpecReassertOffsetTicks
	cases := []struct {
		start, end int
		name, want string
	}{
		{5000, 8000, "Alice", `mirv_cmd addAtTick 5008 "exec clipX_spec.cfg"`},
		{5000, 8000, "La fleche", `mirv_cmd addAtTick 5008 "exec clipX_spec.cfg"`},
		{5000, 8000, `we"ird`, ""},
		{5000, 8000, "", ""},
		{5000, 5002, "Alice", ""},
	}
	if off != 8 {
		t.Fatalf("offset %d", off)
	}
	for _, c := range cases {
		if got := SpecReassertLine(c.start, c.end, c.name, "clipX"); got != c.want {
			t.Errorf("SpecReassertLine(%d,%d,%q)=%q want %q", c.start, c.end, c.name, got, c.want)
		}
	}
}

// TestSpecCfgQuotesTheName is the regression for the reported bug: a name
// with a space has to reach spec_player as ONE argument. CS2 reads Arg(1),
// so an unquoted "depre??ed melkiy" ends at the space and spectates nobody.
func TestSpecCfgQuotesTheName(t *testing.T) {
	for _, name := range []string{"depre??ed melkiy", "Va'Vi MaG (:", "Alice", "a;quit"} {
		got := BuildSpecCfgLines(name)
		want := `spec_player "` + name + `"`
		if len(got) != 1 || got[0] != want {
			t.Errorf("BuildSpecCfgLines(%q)=%q want [%q]", name, got, want)
		}
	}
	seek := strings.Join(BuildSeekCfgLines(5000, 8000, "depre??ed melkiy", "clipX", `C:\f`, false, true), "\n")
	if strings.Contains(seek, "spec_player depre??ed melkiy") {
		t.Errorf("seek cfg still inlines the name unquoted:\n%s", seek)
	}
}

func TestSeekCfgSpectatorHandling(t *testing.T) {
	joined := strings.Join(BuildSeekCfgLines(5000, 8000, "Alice", "clip1", `C:\frames`, false, true), "\n")
	if mustIndex(t, joined, `spec_player "Alice"`) > mustIndex(t, joined, "addAtTick 5008") {
		t.Error("the re-assert ADDS to the pre-seek call")
	}
	// Bug #7: spec_player BEFORE demo_gototick, and no spec_mode line.
	if mustIndex(t, joined, `spec_player "Alice"`) > mustIndex(t, joined, "demo_gototick") {
		t.Error("spec_player must come BEFORE demo_gototick")
	}
	if strings.Contains(joined, "spec_mode") {
		t.Error("no spec_mode line")
	}
	if !strings.Contains(joined, `addAtTick 5008 "exec clip1_spec.cfg"`) {
		t.Errorf("the re-assert must schedule the spec cfg, not inline the name:\n%s", joined)
	}
	weird := strings.Join(BuildSeekCfgLines(5000, 8000, `we"ird`, "clip1", `C:\frames`, false, true), "\n")
	if strings.Contains(weird, "_spec.cfg") || !strings.Contains(weird, "mirv_streams record start") {
		t.Errorf("unquotable name: %s", weird)
	}
}

func TestWriteCfgsWritesBothFiles(t *testing.T) {
	dir := t.TempDir()
	cfgPath, seekPath := filepath.Join(dir, "clip.cfg"), filepath.Join(dir, "clipX_seek.cfg")
	specPath := filepath.Join(dir, "clipX_spec.cfg")
	framesDir := filepath.Join(dir, "clipX_frames")
	if err := WriteCfgs(cfgPath, seekPath, specPath, `C:\demos\a.dem`, 100, 500, "Bob", "clipX", framesDir, false, true); err != nil {
		t.Fatal(err)
	}
	initContent, _ := os.ReadFile(cfgPath)
	seekContent, _ := os.ReadFile(seekPath)
	specContent, _ := os.ReadFile(specPath)
	if !strings.Contains(string(initContent), "clipX_seek.cfg") ||
		!strings.Contains(string(seekContent), framesDir) ||
		!strings.Contains(string(seekContent), "clipX_spec.cfg") {
		t.Errorf("init:\n%s\nseek:\n%s", initContent, seekContent)
	}
	// The name lives in the spec cfg now, quoted, and nowhere unquoted.
	if strings.TrimSpace(string(specContent)) != `spec_player "Bob"` {
		t.Errorf("spec cfg: %q", specContent)
	}
}

// A clip with no POV to re-assert leaves exactly the two files it always did.
func TestWriteCfgsSkipsTheSpecCfgWhenNothingSchedulesIt(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "clip.cfg")
	seekPath := filepath.Join(dir, "clipX_seek.cfg")
	specPath := filepath.Join(dir, "clipX_spec.cfg")
	// 100..104 is shorter than SpecReassertOffsetTicks, so nothing execs it.
	if err := WriteCfgs(cfgPath, seekPath, specPath, `C:\demos\a.dem`, 100, 104, "Bob", "clipX",
		filepath.Join(dir, "f"), false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Errorf("spec cfg written with nothing to exec it (err=%v)", err)
	}
}

// ── settings readiness ───────────────────────────────────────────────────

func strp(s string) *string { return &s }

func TestSettingsReadyRequiresAllPaths(t *testing.T) {
	dir := t.TempDir()
	gameDir := makeCS2Install(t, dir, "CS2")
	hlae := makeHLAEInstall(t, dir, "HLAE")
	realFile := filepath.Join(dir, "tool.exe")
	touch(t, realFile)
	cases := []struct {
		s    Settings
		want bool
		why  string
	}{
		{Settings{CS2GameDir: strp(gameDir), VACRiskAck: true}, false, "hlae/ffmpeg missing"},
		{Settings{CS2GameDir: strp(gameDir), HLAEPath: "/nope", FFmpegPath: realFile, VACRiskAck: true}, false, "path not on disk"},
		{Settings{CS2GameDir: strp(dir), HLAEPath: hlae, FFmpegPath: realFile, VACRiskAck: true}, false, "no cs2.exe in game dir"},
		{Settings{CS2GameDir: strp(gameDir), HLAEPath: realFile, FFmpegPath: realFile, VACRiskAck: true}, false, "no hook DLL"},
		{Settings{CS2GameDir: strp(gameDir), HLAEPath: hlae, FFmpegPath: realFile, VACRiskAck: true}, true, "all present"},
		{Settings{CS2GameDir: strp(gameDir), HLAEPath: hlae, FFmpegPath: realFile, VACRiskAck: false}, false, "risk not acknowledged"},
	}
	for _, c := range cases {
		if got := SettingsReady(&c.s); got != c.want {
			t.Errorf("%s: got %v", c.why, got)
		}
	}
}

func TestCS2CfgDir(t *testing.T) {
	if got, want := CS2CfgDir(`C:\CS2`), filepath.Join(`C:\CS2`, "game", "csgo", "cfg"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestHUDCfgLines(t *testing.T) {
	off := HUDCfgLines(false, true)
	if off[0] != "sv_cheats 1" || !contains(off, "cl_drawhud 0") || !contains(off, "crosshair 1") || !contains(off, "cl_showfps 0") {
		t.Errorf("defaults: %v", off)
	}
	on := HUDCfgLines(true, false)
	if !contains(on, "cl_drawhud 1") || !contains(on, "crosshair 0") || !contains(on, "cl_showfps 0") ||
		indexOf(on, "crosshair 0") < indexOf(on, "cl_drawhud 1") {
		t.Errorf("explicit: %v", on)
	}
	joined := strings.Join(BuildSeekCfgLines(5000, 8000, "Alice", "clip1", `C:\frames`, true, false), "\n")
	if !strings.Contains(joined, "cl_drawhud 1") || !strings.Contains(joined, "crosshair 0") ||
		mustIndex(t, joined, "cl_drawhud 1") > mustIndex(t, joined, "mirv_streams record start") {
		t.Errorf("seek cfg carries the capture options:\n%s", joined)
	}
}

// ── offline-only guard ───────────────────────────────────────────────────

func TestCfgLinesNeverConnectOnline(t *testing.T) {
	lines := append(BuildInitCfgLines(`C:\demos\a.dem`, "clip1"),
		BuildSeekCfgLines(5000, 8000, "Alice", "clip1", `C:\frames`, false, true)...)
	if err := AssertOfflineOnly(lines); err != nil {
		t.Fatal(err)
	}
	joined := strings.ToLower(strings.Join(lines, " "))
	for _, tok := range ForbiddenTokens {
		if strings.Contains(joined, tok) {
			t.Errorf("generated cfg contains %q", tok)
		}
	}
}

// TestForbiddenTokensAreTheSourceList is GO_MIGRATION.md Risk #3's check:
// the blacklist diffed against clip_record.py's own literal, not retyped.
func TestForbiddenTokensAreTheSourceList(t *testing.T) {
	out := runClipRecord(t, t.TempDir(), "import json, clip_record\nprint(json.dumps(list(clip_record._FORBIDDEN_TOKENS)))", nil)
	var want []string
	if err := jsonUnmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ForbiddenTokens, want) {
		t.Errorf("ForbiddenTokens %q, clip_record.py has %q", ForbiddenTokens, want)
	}
	for _, tok := range want {
		for _, line := range []string{tok + "x", strings.ToUpper(tok) + "x", "echo a; " + tok} {
			if err := AssertOfflineOnly([]string{"playdemo a", line}); !IsClipError(err) {
				t.Errorf("%q passed the guard", line)
			}
		}
	}
}

func TestAssertOfflineOnlyRejectsConnectCommand(t *testing.T) {
	err := AssertOfflineOnly([]string{`playdemo "a.dem"`, "connect 1.2.3.4:27015"})
	if !IsClipError(err) {
		t.Fatalf("got %v", err)
	}
	if want := "Refusing to write a clip .cfg containing 'connect ' - this module must only ever drive offline demo playback."; err.Error() != want {
		t.Errorf("message %q", err.Error())
	}
}

func TestWriteCfgsRejectsDangerousLines(t *testing.T) {
	dir := t.TempDir()
	orig := buildSeekCfgLines
	buildSeekCfgLines = func(int, int, string, string, string, bool, bool) []string {
		return []string{"connect 1.2.3.4:27015"}
	}
	defer func() { buildSeekCfgLines = orig }()
	err := WriteCfgs(filepath.Join(dir, "clip.cfg"), filepath.Join(dir, "clip_seek.cfg"),
		filepath.Join(dir, "clip_spec.cfg"), `C:\a.dem`, 100, 500, "Bob", "clipX", `C:\frames`, false, true)
	if !IsClipError(err) {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{"clip.cfg", "clip_seek.cfg", "clip_spec.cfg"} {
		if isFile(filepath.Join(dir, name)) {
			t.Errorf("rejected %s was written", name)
		}
	}
}

// ── recorded-frame discovery ─────────────────────────────────────────────

// makeHLAETake is _make_hlae_take: HLAE's real nested output layout.
func makeHLAETake(t *testing.T, framesDir, stream string, n int, ext string, audio bool) string {
	take := filepath.Join(framesDir, "take0000")
	seq := filepath.Join(take, stream)
	for i := 0; i < n; i++ {
		touch(t, filepath.Join(seq, pad5(i)+ext))
	}
	if audio {
		touch(t, filepath.Join(take, "audio.wav"))
	}
	return seq
}

func pad5(i int) string { s := "0000" + itoa(i); return s[len(s)-5:] }

func TestFindRecordedFrames(t *testing.T) {
	if d, names := FindRecordedFrames(filepath.Join(t.TempDir(), "nonexistent")); d != "" || names != nil {
		t.Error("missing dir")
	}
	if d, names := FindRecordedFrames(t.TempDir()); d != "" || names != nil {
		t.Error("empty dir")
	}

	dir := t.TempDir()
	seq := makeHLAETake(t, dir, "clipX", 3, ".tga", true)
	touch(t, filepath.Join(dir, "take0000", "notes.txt"))
	d, names := FindRecordedFrames(dir)
	if d != seq || !reflect.DeepEqual(names, []string{"00000.tga", "00001.tga", "00002.tga"}) {
		t.Errorf("nested layout: %q %v", d, names)
	}

	dir = t.TempDir()
	big, small := filepath.Join(dir, "take0000", "streamA"), filepath.Join(dir, "take0001", "streamB")
	for i := 0; i < 5; i++ {
		touch(t, filepath.Join(big, pad5(i)+".tga"))
	}
	touch(t, filepath.Join(small, "00000.tga"))
	if d, names := FindRecordedFrames(dir); d != big || len(names) != 5 {
		t.Errorf("largest take: %q %d", d, len(names))
	}
}

func TestWaitForCapture(t *testing.T) {
	dir := t.TempDir()
	makeHLAETake(t, dir, "clipX", 4, ".tga", true)
	t0 := time.Now()
	if n := WaitForCapture(dir, 20*time.Second, nil, 600*time.Millisecond, 100*time.Millisecond); n != 4 {
		t.Errorf("settled count %d", n)
	}
	if time.Since(t0) > 10*time.Second {
		t.Error("returns promptly on a settled recording")
	}

	dir = t.TempDir()
	seq := makeHLAETake(t, dir, "clipX", 1, ".tga", true)
	go func() {
		for i := 1; i < 5; i++ {
			time.Sleep(250 * time.Millisecond)
			_ = os.WriteFile(filepath.Join(seq, pad5(i)+".tga"), nil, 0o644)
		}
	}()
	if n := WaitForCapture(dir, 20*time.Second, nil, 800*time.Millisecond, 100*time.Millisecond); n != 5 {
		t.Errorf("kept waiting while frames arrived: %d", n)
	}

	dir = t.TempDir()
	t0 = time.Now()
	if n := WaitForCapture(dir, time.Second, nil, 300*time.Millisecond, 100*time.Millisecond); n != 0 {
		t.Errorf("nothing recorded: %d", n)
	}
	if el := time.Since(t0); el < time.Second || el > 10*time.Second {
		t.Errorf("timeout wait %v", el)
	}
}

func TestFindRecordedAudio(t *testing.T) {
	dir := t.TempDir()
	makeHLAETake(t, dir, "clipX", 1, ".tga", true)
	if got, want := FindRecordedAudio(dir), filepath.Join(dir, "take0000", "audio.wav"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	dir = t.TempDir()
	makeHLAETake(t, dir, "clipX", 1, ".tga", false)
	if got := FindRecordedAudio(dir); got != "" {
		t.Errorf("absent: %q", got)
	}
}

func TestFFmpegInputPattern(t *testing.T) {
	cases := []struct {
		names   []string
		pattern string
		start   int64
		ok      bool
	}{
		{[]string{"00000.tga", "00001.tga", "00002.tga"}, "%05d.tga", 0, true},
		{[]string{"00007.tga", "00008.tga"}, "%05d.tga", 7, true},
		{[]string{"frame_a.tga", "frame_b.tga"}, "", 0, false},
		{[]string{"0001.tga", "00002.tga"}, "", 0, false},
	}
	for _, c := range cases {
		p, s, ok := FFmpegInputPattern(c.names)
		if p != c.pattern || s != c.start || ok != c.ok {
			t.Errorf("%v: got %q %d %v", c.names, p, s, ok)
		}
	}
}

// ── post-recording cleanup ───────────────────────────────────────────────

// test_kill_cs2_degrades_gracefully_when_not_running - which in Python runs
// the real `taskkill /IM cs2.exe /F`. That kills every CS2 on the machine,
// so here it only runs when none is up.
func TestKillCS2DegradesGracefullyWhenNotRunning(t *testing.T) {
	if cs2IsRunning() {
		t.Skip("a cs2.exe is running; the real taskkill would close it")
	}
	if killCS2(5 * time.Second) {
		t.Error("KillCS2 should report false when there is nothing to kill")
	}
}

// ── path auto-detection ──────────────────────────────────────────────────

func TestAutodetectPathsWithInjectedCandidates(t *testing.T) {
	dir := t.TempDir()
	good := makeCS2Install(t, dir, "CS2")
	found := AutodetectPaths(Candidates{
		CS2:  []string{filepath.Join(dir, "missing_install"), good},
		HLAE: []string{filepath.Join(dir, "HLAE.exe")},
	})
	if found != (DetectedPaths{CS2GameDir: good}) {
		t.Errorf("got %+v", found)
	}
}

// ── watch mode ───────────────────────────────────────────────────────────

func TestWatchCfg(t *testing.T) {
	lines := BuildWatchCfgLines(`C:\demos\x.dem`, 20000, "Alice", WatchJumpKey)
	bind, play := -1, -1
	for i, ln := range lines {
		if bind < 0 && strings.HasPrefix(ln, "bind ") {
			bind = i
		}
		if play < 0 && strings.HasPrefix(ln, "playdemo ") {
			play = i
		}
	}
	if !(bind >= 0 && bind < play) || !strings.Contains(lines[play], "x.dem") || !anyHasPrefix(lines, "echo ") {
		t.Errorf("watch cfg: %v", lines)
	}
	joined := strings.ToLower(strings.Join(BuildWatchCfgLines(`C:\d.dem`, 500, "Alice", WatchJumpKey), " "))
	for _, tok := range []string{"mirv", "hlae", "host_timescale", "host_framerate"} {
		if strings.Contains(joined, tok) {
			t.Errorf("no %s in a watch cfg", tok)
		}
	}
	if err := AssertOfflineOnly(BuildWatchCfgLines(`C:\d.dem`, 500, "Alice", WatchJumpKey)); err != nil {
		t.Error(err)
	}
}

func TestWatchLaunchArgsAreAPlainCS2Launch(t *testing.T) {
	args := CS2WatchLaunchArgs(`C:\cs2.exe`, "cs2viewer_watch", 0, true)
	if args[0] != `C:\cs2.exe` || !contains(args, "-insecure") || !contains(args, "-console") ||
		!contains(args, "+exec") || !contains(args, "cs2viewer_watch") {
		t.Errorf("args %v", args)
	}
	for _, a := range args {
		if strings.Contains(strings.ToLower(a), "hook") || strings.Contains(strings.ToLower(a), "hlae") {
			t.Errorf("no hook DLL, no custom loader: %v", args)
		}
	}
	if contains(CS2WatchLaunchArgs(`C:\cs2.exe`, "c", 0, false), "-insecure") {
		t.Error("insecure=False drops the flag")
	}
}

func TestWatchJumpCommand(t *testing.T) {
	cmd := WatchJumpCommand(20000, "Alice", 0)
	if mustIndex(t, cmd, "spec_player") > mustIndex(t, cmd, "demo_gototick") ||
		strings.Contains(cmd, "spec_mode") || !strings.HasSuffix(cmd, "demo_pause") {
		t.Errorf("cmd %q", cmd)
	}
	if !strings.Contains(cmd, "demo_gototick "+itoa(20000-WatchPrerollTicks)) ||
		!strings.Contains(WatchJumpCommand(10, "Alice", 0), "demo_gototick 0") {
		t.Errorf("preroll: %q", cmd)
	}
	if c := WatchJumpCommand(20000, "", 0); strings.Contains(c, "spec_player") || !strings.Contains(c, "demo_gototick") {
		t.Errorf("no player: %q", c)
	}
	for _, bad := range []string{`He"llo`, "a;quit"} {
		if c := WatchJumpCommand(20000, bad, 0); strings.Contains(c, "spec_player") || !strings.Contains(c, "demo_gototick") {
			t.Errorf("%q embedded: %q", bad, c)
		}
	}
}

func TestWriteWatchCfgWritesOneFile(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteWatchCfg(dir, `C:\d.dem`, 5000, "Alice", WatchCfgName)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(path)
	if filepath.Base(path) != WatchCfgName+".cfg" || !strings.Contains(string(body), "spec_player Alice") ||
		!strings.Contains(string(body), WatchJumpKey) {
		t.Errorf("%s:\n%s", path, body)
	}
}

func TestWatchReadyNeedsOnlyCS2(t *testing.T) {
	gameDir := makeCS2Install(t, t.TempDir(), "game_dir")
	s := &Settings{CS2GameDir: strp(gameDir), HLAEPath: "", FFmpegPath: ""}
	if !WatchReady(s) || SettingsReady(s) {
		t.Error("watching needs only CS2; recording needs all of it")
	}
	if WatchReady(&Settings{CS2GameDir: strp("")}) {
		t.Error("but it does need a real CS2 install")
	}
}

// ── watch session reuse ──────────────────────────────────────────────────

type fakeProc struct{ alive bool }

func (p *fakeProc) Running() bool { return p.alive }
func (p *fakeProc) ExitCode() int { return 0 }

func withSession(proc process, port int, demPath string) {
	watchSession.mu.Lock()
	defer watchSession.mu.Unlock()
	setWatchSession(proc, port, demPath)
}

// stubWatch is _stub_watch_ready plus the jump-thread stub; the returned
// slice records the jumps that would have been driven. The console probe is
// stubbed to "answers" - the fake console accepts one connection only, and a
// probe would spend it.
func stubWatch(t *testing.T) *[]watchRequest {
	jumped := &[]watchRequest{}
	realReady, realJump, realProbe := watchReadyFn, startJumpThread, consoleAnswers
	watchReadyFn = func(*Settings) bool { return true }
	startJumpThread = func(j *watchJob, r watchRequest) { *jumped = append(*jumped, r) }
	consoleAnswers = func(int) bool { return true }
	t.Cleanup(func() {
		watchReadyFn, startJumpThread, consoleAnswers = realReady, realJump, realProbe
		withSession(nil, 0, "")
	})
	return jumped
}

func testCfg(t *testing.T) *paths.Config { return testCfgAt(t, t.TempDir()) }

func testCfgAt(t *testing.T, dataDir string) *paths.Config {
	cfg := paths.New(paths.Options{Root: dataDir, Getenv: func(k string) string {
		if k == "CS2VIEWER_DATA_DIR" {
			return dataDir
		}
		return ""
	}})
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func itoa(i int) string { return strconv.Itoa(i) }

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestWatchSessionPortTracksTheLaunchedGame(t *testing.T) {
	defer withSession(nil, 0, "")
	withSession(nil, 0, "")
	if WatchSessionPort() != 0 {
		t.Error("nothing launched yet -> no port")
	}
	proc := &fakeProc{alive: true}
	withSession(proc, 51000, `C:\d.dem`)
	if WatchSessionPort() != 51000 {
		t.Error("a live game reports its port")
	}
	proc.alive = false
	if WatchSessionPort() != 0 {
		t.Error("once CS2 exits the port is disowned")
	}
}

func thisDemo(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "match.dem")
	touch(t, p)
	return p
}

func TestLaunchDemoAtReusesARunningCS2ForTheSameDemo(t *testing.T) {
	jumped := stubWatch(t)
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem)
	watchSession.verified = true // CS2 confirmed this demo earlier
	msg, id, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "already open on this demo") || id == "" || len(*jumped) != 1 ||
		(*jumped)[0].port != 51000 || (*jumped)[0].mode != modeVerified {
		t.Errorf("msg %q id %q jumped %+v", msg, id, *jumped)
	}
}

func TestLaunchDemoAtSwitchesDemoInARunningCS2(t *testing.T) {
	jumped := stubWatch(t)
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, `C:\some_other.dem`)
	watchSession.verified = true
	msg, _, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "loading this demo") || len(*jumped) != 1 || (*jumped)[0].mode != modeLoad {
		t.Errorf("msg %q jumped %+v", msg, *jumped)
	}
	watchSession.mu.Lock()
	gotDem, verified, loading := watchSession.demPath, watchSession.verified, watchSession.loading
	watchSession.mu.Unlock()
	if gotDem != dem || verified || !loading {
		t.Errorf("session demo %q verified %v loading %v - want the new demo, loading, unconfirmed", gotDem, verified, loading)
	}
}

func TestLaunchDemoAtRefusesACS2ItDidNotStart(t *testing.T) {
	stubWatch(t)
	realRunning := cs2IsRunning
	cs2IsRunning = func() bool { return true }
	defer func() { cs2IsRunning = realRunning }()
	withSession(nil, 0, "")
	_, _, err := LaunchDemoAt(testCfg(t), thisDemo(t), 20000, "Alice")
	var ce *ClipError
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "not started from here") {
		t.Errorf("got %v", err)
	}
}

func TestLaunchDemoAtRefusesWithoutCS2(t *testing.T) {
	_, _, err := LaunchDemoAt(testCfg(t), thisDemo(t), 20000, "Alice")
	if !IsClipError(err) || !strings.HasPrefix(err.Error(), "Not configured") {
		t.Errorf("got %v", err)
	}
}

// ── settings I/O (literal ports) ─────────────────────────────────────────

func TestSettingsRoundTrip(t *testing.T) {
	cfg := testCfg(t)
	got, err := LoadSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := &Settings{ClipCrosshair: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("missing settings file: %+v", got)
	}
	if err := SaveCS2GameDir(cfg, "C:/CS2"); err != nil {
		t.Fatal(err)
	}
	if err := SaveSettings(cfg, "", "C:/ffmpeg.exe", true, 1921, 1081, true, false); err != nil {
		t.Fatal(err)
	}
	got, err = LoadSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.CS2GameDir == nil || *got.CS2GameDir != "C:/CS2" || got.HLAEPath != nil ||
		got.FFmpegPath != "C:/ffmpeg.exe" || !got.VACRiskAck || *got.ClipWidth != 1920 ||
		*got.ClipHeight != 1080 || !got.ClipHUD || got.ClipCrosshair {
		t.Errorf("round trip: %+v", got)
	}
	if !isFile(cfg.CS2GameDirFile) {
		t.Error("cs2_game_dir is written to the shared app-wide file")
	}
	raw, _ := os.ReadFile(SettingsPath(cfg))
	if strings.Contains(string(raw), "CS2") {
		t.Errorf("clip_settings.json never stores the CS2 path:\n%s", raw)
	}
}

func TestLoadSettingsMigratesLegacyCS2Path(t *testing.T) {
	cfg := testCfg(t)
	gameDir := makeCS2Install(t, t.TempDir(), "CS2")
	legacy, _ := json.Marshal(map[string]any{"cs2_path": CS2ExePath(gameDir), "hlae_path": nil,
		"ffmpeg_path": nil, "vac_risk_ack": true})
	if err := os.WriteFile(SettingsPath(cfg), legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.CS2GameDir == nil || *got.CS2GameDir != gameDir || !isFile(cfg.CS2GameDirFile) {
		t.Errorf("legacy cs2_path migrated and persisted: %+v", got)
	}
}

func TestFrameBytesPerSecondIsTheUncompressedCost(t *testing.T) {
	if FrameBytesPerSecond(1920, 1080) != 1920*1080*3*TickRate || FrameBytesPerSecond(0, 0) != 0 {
		t.Error("w*h*3 per frame at one frame per tick; no size, no estimate")
	}
}
