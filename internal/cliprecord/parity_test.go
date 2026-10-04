package cliprecord

// Cross-language checks: clip_record.py is run live and every string this
// package builds - cfg lines, argv, the offline guard's verdict, files as
// written to disk, discovery results - must come out identical for the same
// inputs. The literal test ports (cfg_test.go) check the properties; this
// checks there is no drift in the exact text.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var parityNames = []string{"Alice", "La fleche", `we"ird`, "a;quit", "МасяК", "", "  spaced  ",
	"x%dy", "{name}", "🙂 emoji", `back\slash`}

func TestCfgTextMatchesPython(t *testing.T) {
	type window struct{ Start, End int }
	windows := []window{{5000, 8000}, {5000, 5008}, {5000, 5009}, {0, 0}, {100, 50}}
	sizes := [][2]any{{nil, nil}, {1920, 1080}, {1921, 1081}, {"1600", "900"}, {1920.7, 1080.2},
		{true, true}, {"abc", 1080}, {99999, 10}, {0, 0}, {-5, 720}, {" 1_280 ", "720"}}
	lineSets := [][]string{
		{`playdemo "a.dem"`, "connect 1.2.3.4:27015"},
		{"CONNECT_x"}, {"echo MatchMaking"}, {"mm_dedicated_force_servers"}, {"retry"},
		{"echo connected"}, {"echo reconnect "}, {`playdemo "C:\connect_dir\a.dem"`}, {"harmless"},
	}
	frameSets := [][]string{
		{"00000.tga", "00001.tga"}, {"00007.png"}, {"frame_a.tga"}, {"0001.tga", "00002.tga"},
		{"٠٠١.tga", "٠٠٢.tga"}, {"12.TGA"}, {".tga"}, {"a.b.tga"}, {"00001"},
	}
	input := map[string]any{"names": parityNames, "windows": windows, "sizes": sizes,
		"line_sets": lineSets, "frame_sets": frameSets}
	script := `
import json, clip_record as cr
inp = json.loads(sys.stdin.buffer.read().decode('utf-8'))
out = {'init': [], 'seek': [], 'reassert': [], 'watch': [], 'jump': [], 'hlae': [],
       'watch_args': [], 'timeout': [], 'offline': [], 'pattern': [], 'hud': []}
for name in inp['names']:
    out['init'].append(cr.build_init_cfg_lines('C:\\demos\\' + name + '.dem', 'clip' + name))
    for w in inp['windows']:
        for hud in (False, True):
            for cross in (False, True):
                out['seek'].append(cr.build_seek_cfg_lines(w['Start'], w['End'], name, 'c1', '/fr/' + name, hud=hud, crosshair=cross))
        out['reassert'].append(cr.spec_reassert_line(w['Start'], w['End'], name))
    for tick in (0, 10, 320, 20000):
        out['watch'].append(cr.build_watch_cfg_lines('D:\\x\\' + name + '.dem', tick, name))
        for off in (0, 1):
            out['jump'].append(cr.watch_jump_command(tick, name, off))
for hud in (False, True):
    for cross in (False, True):
        out['hud'].append(list(cr.hud_cfg_lines(hud, cross)))
for w, h in inp['sizes']:
    for insecure in (True, False):
        out['hlae'].append(cr.hlae_launch_args('C:\\H\\HLAE.exe', 'C:\\g\\cs2.exe', 'C:\\H\\x64\\d.dll', 'id.cfg', insecure=insecure, width=w, height=h))
for port in (None, 0, 51423):
    for insecure in (True, False):
        out['watch_args'].append(cr.cs2_watch_launch_args('C:\\cs2.exe', 'cs2viewer_watch', netcon_port=port, insecure=insecure))
for w in inp['windows']:
    out['timeout'].append(cr.capture_timeout_seconds(w['Start'], w['End']))
for lines in inp['line_sets']:
    try:
        cr.assert_offline_only(lines)
        out['offline'].append(None)
    except cr.ClipError as e:
        out['offline'].append(str(e))
for names in inp['frame_sets']:
    out['pattern'].append(list(cr.ffmpeg_input_pattern(names)))
sys.stdout.write(json.dumps(out))
`
	var want map[string]json.RawMessage
	if err := json.Unmarshal(runClipRecord(t, t.TempDir(), script, input), &want); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	var initL, seekL, watchL [][]string
	var reassert []any
	var jumps []string
	for _, name := range parityNames {
		initL = append(initL, BuildInitCfgLines(`C:\demos\`+name+".dem", "clip"+name))
		for _, w := range windows {
			for _, hud := range []bool{false, true} {
				for _, cross := range []bool{false, true} {
					seekL = append(seekL, BuildSeekCfgLines(w.Start, w.End, name, "c1", "/fr/"+name, hud, cross))
				}
			}
			reassert = append(reassert, noneIfEmpty(SpecReassertLine(w.Start, w.End, name, "c1")))
		}
		for _, tick := range []int{0, 10, 320, 20000} {
			watchL = append(watchL, BuildWatchCfgLines(`D:\x\`+name+".dem", tick, name, WatchJumpKey))
			for _, off := range []int{0, 1} {
				jumps = append(jumps, WatchJumpCommand(tick, name, off))
			}
		}
	}
	got["init"], got["seek"], got["reassert"], got["watch"], got["jump"] = initL, seekL, reassert, watchL, jumps
	var hudL [][]string
	for _, hud := range []bool{false, true} {
		for _, cross := range []bool{false, true} {
			hudL = append(hudL, HUDCfgLines(hud, cross))
		}
	}
	got["hud"] = hudL
	var hlae [][]string
	for _, s := range sizes {
		for _, insecure := range []bool{true, false} {
			hlae = append(hlae, HLAELaunchArgs(`C:\H\HLAE.exe`, `C:\g\cs2.exe`, `C:\H\x64\d.dll`, "id.cfg", insecure, s[0], s[1]))
		}
	}
	got["hlae"] = hlae
	var watchArgs [][]string
	for _, port := range []int{0, 0, 51423} {
		for _, insecure := range []bool{true, false} {
			watchArgs = append(watchArgs, CS2WatchLaunchArgs(`C:\cs2.exe`, WatchCfgName, port, insecure))
		}
	}
	got["watch_args"] = watchArgs
	var timeouts []float64
	for _, w := range windows {
		timeouts = append(timeouts, CaptureTimeoutSeconds(w.Start, w.End))
	}
	got["timeout"] = timeouts
	var offline []any
	for _, lines := range lineSets {
		if err := AssertOfflineOnly(lines); err != nil {
			offline = append(offline, err.Error())
		} else {
			offline = append(offline, nil)
		}
	}
	got["offline"] = offline
	var patterns [][]any
	for _, names := range frameSets {
		p, s, ok := FFmpegInputPattern(names)
		if ok {
			patterns = append(patterns, []any{p, s})
		} else {
			patterns = append(patterns, []any{nil, nil})
		}
	}
	got["pattern"] = patterns

	if len(want) != len(got) {
		t.Fatalf("python returned %d sections, go built %d", len(want), len(got))
	}
	// DELIBERATE DIVERGENCE (2026-09-18). Python's spec_reassert_line()
	// inlined the focus player's name inside mirv_cmd's quoted argument,
	// where it cannot be quoted - so CS2's spec_player, which reads Arg(1),
	// silently spectated nobody for any name containing a space. Go
	// schedules `exec <clip>_spec.cfg` instead and puts the quoted name in
	// that cfg, so these two sections can no longer match the recording and
	// SHOULD NOT: Python was wrong. Their replacements are
	// TestSpecReassertLine and TestSpecCfgQuotesTheName in cfg_test.go,
	// which argue for the expected text directly. Everything else here
	// still has to be byte-identical, so the sections stay built and
	// counted above - only the comparison is skipped.
	divergedFromPython := map[string]string{
		"seek":     "spec re-assert now execs a cfg (see BuildSpecCfgLines)",
		"reassert": "spec re-assert now execs a cfg (see BuildSpecCfgLines)",
	}
	for key, raw := range want {
		if _, ok := got[key]; !ok || len(raw) < 3 {
			t.Fatalf("section %q missing or empty", key)
		}
		if why, skip := divergedFromPython[key]; skip {
			t.Logf("section %q not compared with python: %s", key, why)
			continue
		}
		gotJSON, _ := json.Marshal(got[key])
		var a, b any
		_ = json.Unmarshal(raw, &a)
		_ = json.Unmarshal(gotJSON, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s differs:\npython %s\ngo     %s", key, raw, gotJSON)
		}
	}
}

// relSlash is p relative to base with forward slashes, so a path recorded on
// one OS compares with the same path found on another.
func relSlash(base, p string) string {
	return strings.ReplaceAll(strings.TrimPrefix(p, base), `\`, "/")
}

func noneIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TestWrittenFilesAndDiscoveryMatchPython compares the cfg files as bytes
// on disk (text-mode newlines included) and frame/audio discovery over a
// messy capture tree.
func TestWrittenFilesAndDiscoveryMatchPython(t *testing.T) {
	root := t.TempDir()
	pyDir, goDir := filepath.Join(root, "py"), filepath.Join(root, "go")
	for _, d := range []string{pyDir, goDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree := filepath.Join(root, "frames")
	for _, rel := range []string{
		"take0000/audio.WAV", "take0000/zz/00000.tga", "take0000/zz/00001.TGA", "take0000/zz/notes.txt",
		"take0000/aa/00000.png", "take0000/aa/00001.png", "take0001/s/00000.tga", "take0001/s/00001.jpeg",
		"take0001/b.wav", "x.bmp",
	} {
		touch(t, filepath.Join(tree, filepath.FromSlash(rel)))
	}
	script := `
import json, os, clip_record as cr
inp = json.loads(sys.stdin.buffer.read().decode('utf-8'))
d = inp['dir']
cr.write_cfgs(os.path.join(d, 'i.cfg'), os.path.join(d, 'i_seek.cfg'), 'C:\\d\\М.dem', 100, 900, 'МасяК', 'i', 'C:\\fr', hud=True, crosshair=False)
cr.write_watch_cfg(d, 'C:\\d\\М.dem', 5000, 'МасяК')
fd, names = cr.find_recorded_frames(inp['tree'])
files = {n: open(os.path.join(d, n), 'rb').read().decode('utf-8') for n in ('i.cfg', 'i_seek.cfg', 'cs2viewer_watch.cfg')}
sys.stdout.write(json.dumps({'frames': [fd, names], 'audio': cr.find_recorded_audio(inp['tree']), 'files': files,
    'missing': [list(cr.find_recorded_frames(os.path.join(inp['tree'], 'nope'))), cr.find_recorded_audio(os.path.join(inp['tree'], 'nope'))]}))
`
	var want struct {
		Frames  []json.RawMessage
		Audio   *string
		Files   map[string]string
		Missing []json.RawMessage
	}
	// The recording carries the bytes Python wrote (text-mode newlines
	// included), since replay has no Python to write them.
	if err := json.Unmarshal(runClipRecord(t, t.TempDir(), script, map[string]string{"dir": pyDir, "tree": tree}, root), &want); err != nil {
		t.Fatal(err)
	}
	if err := WriteCfgs(filepath.Join(goDir, "i.cfg"), filepath.Join(goDir, "i_seek.cfg"),
		filepath.Join(goDir, "i_spec.cfg"), `C:\d\М.dem`, 100, 900, "МасяК", "i", `C:\fr`, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteWatchCfg(goDir, `C:\d\М.dem`, 5000, "МасяК", WatchCfgName); err != nil {
		t.Fatal(err)
	}
	// i_seek.cfg is excluded on purpose - see divergedFromPython above; it
	// now execs i_spec.cfg where Python inlined the name. That cfg is
	// asserted natively instead, since Python never wrote one.
	if spec, err := os.ReadFile(filepath.Join(goDir, "i_spec.cfg")); err != nil ||
		strings.TrimSpace(string(spec)) != `spec_player "МасяК"` {
		t.Errorf("i_spec.cfg = %q (err %v)", spec, err)
	}
	for _, name := range []string{"i.cfg", WatchCfgName + ".cfg"} {
		p := want.Files[name]
		g, _ := os.ReadFile(filepath.Join(goDir, name))
		if len(p) == 0 || p != string(g) {
			t.Errorf("%s differs:\npython %q\ngo     %q", name, p, g)
		}
	}

	var wantDir string
	var wantNames []string
	_ = json.Unmarshal(want.Frames[0], &wantDir)
	_ = json.Unmarshal(want.Frames[1], &wantNames)
	gotDir, gotNames := FindRecordedFrames(tree)
	if relSlash(tree, gotDir) != relSlash(tree, wantDir) || !reflect.DeepEqual(gotNames, wantNames) {
		t.Errorf("frames: go %q %v, python %q %v", gotDir, gotNames, wantDir, wantNames)
	}
	if got := FindRecordedAudio(tree); want.Audio == nil || relSlash(tree, got) != relSlash(tree, *want.Audio) {
		t.Errorf("audio: go %q, python %v", got, want.Audio)
	}
	if d, n := FindRecordedFrames(filepath.Join(tree, "nope")); d != "" || n != nil ||
		string(want.Missing[0]) != "[null, []]" || string(want.Missing[1]) != "null" {
		t.Errorf("missing tree: go %q %v, python %s %s", d, n, want.Missing[0], want.Missing[1])
	}
}
