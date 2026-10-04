package cliprecord

// record_clip() end to end, which test/clip_record_test.py never exercises:
// it needs HLAE, CS2 and ffmpeg. Here the test binary itself stands in for
// both tools (TestMain dispatches on CLIPRECORD_FAKE), copied to where
// Settings expects HLAE.exe and ffmpeg.exe. The fake HLAE reads the seek cfg
// the recorder wrote into the "CS2 install", and produces HLAE's nested
// take0000/<stream>/00000.tga layout plus audio.wav; the fake ffmpeg logs its
// argv and writes an mp4 whose mvhd carries the captured length.
//
// Each scenario runs through Go's RecordClip AND Python's record_clip over
// the same fakes - Python with its sleeps shortened and _kill_cs2 stubbed,
// because the real one taskkills every cs2.exe on the machine - and the
// progress messages, results, errors and ffmpeg argv must agree.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

func TestMain(m *testing.M) {
	switch os.Getenv("CLIPRECORD_FAKE") {
	case "hlae", "hlae_crash", "hlae_silent":
		os.Exit(fakeHLAE(os.Getenv("CLIPRECORD_FAKE")))
	case "ffmpeg", "ffmpeg_fail":
		os.Exit(fakeFFmpeg(os.Getenv("CLIPRECORD_FAKE")))
	}
	os.Exit(m.Run())
}

var (
	seekStartRe  = regexp.MustCompile(`(?m)^demo_gototick (\d+) 1\r?$`)
	seekEndRe    = regexp.MustCompile(`(?m)^mirv_cmd addAtTick (\d+) "mirv_streams record end`)
	seekStreamRe = regexp.MustCompile(`(?m)^mirv_streams add normal (\S+)\r?$`)
	seekNameRe   = regexp.MustCompile(`(?m)^mirv_streams record name "(.*)"\r?$`)
)

func appendLog(argv []string) {
	f, err := os.OpenFile(os.Getenv("CLIPRECORD_FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(argv)
	_, _ = f.Write(append(b, '\n'))
}

func fakeHLAE(mode string) int {
	appendLog(append([]string{"hlae"}, os.Args[1:]...))
	if mode == "hlae_crash" {
		return 3
	}
	args := os.Args[1:]
	cmdline, program := argAfter(args, "-cmdLine"), argAfter(args, "-programPath")
	cfgName := cmdline[strings.LastIndex(cmdline, "+exec ")+len("+exec "):]
	// <game>/game/bin/win64/cs2.exe -> <game>/game/csgo/cfg
	gameDir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(program))))
	seek, err := os.ReadFile(filepath.Join(CS2CfgDir(gameDir), strings.TrimSuffix(cfgName, ".cfg")+"_seek.cfg"))
	if err != nil {
		return 4
	}
	if mode == "hlae_silent" {
		time.Sleep(1500 * time.Millisecond)
		return 0
	}
	start, _ := strconv.Atoi(string(seekStartRe.FindSubmatch(seek)[1]))
	end, _ := strconv.Atoi(string(seekEndRe.FindSubmatch(seek)[1]))
	stream := string(seekStreamRe.FindSubmatch(seek)[1])
	frames := string(seekNameRe.FindSubmatch(seek)[1])
	// Build the take beside the frames dir and move it in whole, so a poll
	// never sees a half-written count (which would make progress messages
	// timing-dependent).
	staging := frames + "_staging"
	seq := filepath.Join(staging, stream)
	_ = os.MkdirAll(seq, 0o755)
	for i := 0; i < end-start; i++ {
		_ = os.WriteFile(filepath.Join(seq, fmt.Sprintf("%05d.tga", i)), []byte("tga"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(staging, "audio.wav"), []byte("wav"), 0o644)
	time.Sleep(200 * time.Millisecond)
	_ = os.Rename(staging, filepath.Join(frames, "take0000"))
	time.Sleep(1500 * time.Millisecond)
	return 0
}

func fakeFFmpeg(mode string) int {
	appendLog(append([]string{"ffmpeg"}, os.Args[1:]...))
	if mode == "ffmpeg_fail" {
		fmt.Fprint(os.Stderr, "ffmpeg version fake-banner\n"+strings.Repeat("configuration: --enable-everything\n", 80)+
			"frame=    1 fps=0.0\rframe=    2 fps=0.0\r\nError opening input: boom\r\n")
		return 1
	}
	args := os.Args[1:]
	pattern := argAfter(args, "-i")
	n, _ := filepath.Glob(filepath.Join(filepath.Dir(pattern), "*.tga"))
	writeFakeMP4(args[len(args)-1], float64(len(n))/TickRate)
	return 0
}

// writeFakeMP4 is the test file's _mp4_with_duration.
func writeFakeMP4(path string, secondsF float64) {
	const timescale = 64000
	mvhd := make([]byte, 108)
	binary.BigEndian.PutUint32(mvhd[0:], 108)
	copy(mvhd[4:], "mvhd")
	binary.BigEndian.PutUint32(mvhd[20:], timescale)
	binary.BigEndian.PutUint32(mvhd[24:], uint32(secondsF*timescale+0.5))
	moov := append(binary.BigEndian.AppendUint32(nil, uint32(8+len(mvhd))), "moov"...)
	ftyp := append(binary.BigEndian.AppendUint32(nil, 20), "ftypisom\x00\x00\x02\x00isom"...)
	_ = os.WriteFile(path, append(append(ftyp, moov...), mvhd...), 0o644)
}

func copySelf(t *testing.T, dst string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	out.Close()
}

type recordRig struct {
	tools, gameDir, hlae, ffmpeg, demo string
}

func newRecordRig(t *testing.T) *recordRig {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	tools := t.TempDir()
	r := &recordRig{tools: tools, gameDir: makeCS2Install(t, tools, "CS2"),
		hlae: filepath.Join(tools, "HLAE", "HLAE"+exe), ffmpeg: filepath.Join(tools, "ffmpeg", "ffmpeg"+exe),
		demo: filepath.Join(tools, "demos", "m.dem")}
	copySelf(t, r.hlae)
	touch(t, HLAEHookDLLPath(r.hlae))
	copySelf(t, r.ffmpeg)
	touch(t, r.demo)
	return r
}

type recordOutcome struct {
	Progress []string `json:"progress"`
	Result   any      `json:"result"`
	Error    *string  `json:"error"`
	Kind     string   `json:"kind"` // "clip" for ClipError, "other" otherwise
	Log      []any    `json:"log"`
	Killed   int      `json:"killed"`
	Leftover []string `json:"leftover"` // what is left under clips/<match>/ and the cfg dir
}

type recordScenario struct {
	name       string
	hlaeMode   string
	ffmpegMode string
	ack        bool
	configured bool
	demo       bool
	width      any
}

func (r *recordRig) settle(t *testing.T, dataDir string, sc recordScenario) {
	cfg := cfgFor(t, dataDir)
	hlae, ffmpeg := r.hlae, r.ffmpeg
	if !sc.configured {
		ffmpeg = ""
	}
	var w, h any
	if sc.width != nil {
		w, h = sc.width, 720
	}
	if err := SaveSettings(cfg, hlae, ffmpeg, sc.ack, w, h, false, true); err != nil {
		t.Fatal(err)
	}
	if err := SaveCS2GameDir(cfg, r.gameDir); err != nil {
		t.Fatal(err)
	}
}

func listTree(root string) []string {
	out := []string{}
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func (r *recordRig) normalize(s, dataDir string) string {
	for _, form := range []string{dataDir, r.tools} {
		label := "<DATA>"
		if form == r.tools {
			label = "<TOOLS>"
		}
		s = strings.ReplaceAll(s, form, label)
	}
	return s
}

func (r *recordRig) runGo(t *testing.T, sc recordScenario) recordOutcome {
	dataDir := t.TempDir()
	r.settle(t, dataDir, sc)
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("CLIPRECORD_FAKE_LOG", logPath)
	t.Setenv("CLIPRECORD_FAKE", "")
	var o recordOutcome
	realKill := killCS2
	killCS2 = func(time.Duration) bool { o.Killed++; return true }
	defer func() { killCS2 = realKill }()
	saved := []any{hlaeFailFastWait, captureStable, capturePoll, captureTimeoutScale}
	hlaeFailFastWait, captureStable, capturePoll, captureTimeoutScale = 300*time.Millisecond, 500*time.Millisecond, 100*time.Millisecond, 0.04
	defer func() {
		hlaeFailFastWait, captureStable, capturePoll = saved[0].(time.Duration), saved[1].(time.Duration), saved[2].(time.Duration)
		captureTimeoutScale = saved[3].(float64)
	}()
	// The fakes read their mode from the environment the launched process
	// inherits; HLAE and ffmpeg run one after the other, so switch between.
	setMode := func(mode string) { t.Setenv("CLIPRECORD_FAKE", mode) }
	setMode(sc.hlaeMode)
	o.Progress = []string{}
	demo := r.demo
	if !sc.demo {
		demo = filepath.Join(r.tools, "demos", "missing.dem")
	}
	res, err := RecordClip(cfgFor(t, dataDir), "m1", demo, 100, 132, "Alice", func(msg string) {
		o.Progress = append(o.Progress, r.normalize(msg, dataDir))
		if strings.HasPrefix(msg, "Encoding clip") {
			setMode(sc.ffmpegMode)
		}
	})
	if err != nil {
		msg := r.normalize(err.Error(), dataDir)
		o.Error = &msg
		o.Kind = "other"
		if IsClipError(err) {
			o.Kind = "clip"
		}
	} else {
		o.Result = map[string]any{"clip_file": res.ClipFile, "warning": res.Warning, "cs2_closed": res.CS2Closed}
	}
	o.Log = readFakeLog(t, logPath, func(s string) string { return r.normalize(s, dataDir) })
	o.Leftover = append(listTree(filepath.Join(dataDir, "clips")), listTree(CS2CfgDir(r.gameDir))...)
	return o
}

const pyRecordScript = `
import json, os, functools, time as _t, clip_record as cr
inp = json.loads(sys.stdin.buffer.read().decode('utf-8'))
class _Time:
    monotonic = staticmethod(_t.monotonic)
    time = staticmethod(_t.time)
    @staticmethod
    def sleep(s):
        _t.sleep(0.3 if s == 3 else s)
cr.time = _Time
killed = [0]
def _kill(timeout=15):
    killed[0] += 1
    return True
cr._kill_cs2 = _kill
_real_wait = cr.wait_for_capture
def _wait(frames_dir, max_seconds, on_tick=None, stable_seconds=6.0, poll_seconds=2.0):
    return _real_wait(frames_dir, max_seconds * 0.04, on_tick=on_tick, stable_seconds=0.5, poll_seconds=0.1)
cr.wait_for_capture = _wait
progress = []
def on_progress(msg):
    progress.append(msg)
    if msg.startswith('Encoding clip'):
        os.environ['CLIPRECORD_FAKE'] = inp['ffmpeg_mode']
os.environ['CLIPRECORD_FAKE'] = inp['hlae_mode']
out = {'progress': progress, 'result': None, 'error': None, 'kind': ''}
try:
    out['result'] = cr.record_clip('m1', inp['demo'], 100, 132, 'Alice', on_progress=on_progress)
except cr.ClipError as e:
    out['error'], out['kind'] = str(e), 'clip'
except Exception as e:
    out['error'], out['kind'] = str(e), 'other'
out['killed'] = killed[0]
sys.stdout.write(json.dumps(out))
`

// runPython returns Python's normalized outcome for a scenario - recorded.
// What is recorded is the whole outcome after normalize(), i.e. exactly what
// used to be compared against runGo's, so replaying it is the same check.
func (r *recordRig) runPython(t *testing.T, sc recordScenario) recordOutcome {
	request := oracle.ForOS(fmt.Sprintf("%s\x00%+v", pyRecordScript, sc))
	raw := oracle.Output(t, request)
	var o recordOutcome
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return o
}

func readFakeLog(t *testing.T, path string, norm func(string) string) []any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []any{}
	}
	out := []any{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var argv []string
		if json.Unmarshal([]byte(line), &argv) == nil {
			for i := range argv {
				argv[i] = norm(argv[i])
			}
			out = append(out, argv)
		}
	}
	return out
}

// splitOffSpecCfg removes the Go-only <clip>_spec.cfg from a leftover
// listing so the rest can still be compared with Python byte for byte, and
// fails if it is not paired with the seek cfg it execs - left behind
// together, cleaned up together. A spec cfg outstaying its seek cfg would be
// a real leak into the user's CS2 install.
func splitOffSpecCfg(t *testing.T, leftover []string) []string {
	t.Helper()
	var rest []string
	specs, seeks := 0, 0
	for _, p := range leftover {
		switch {
		case strings.HasSuffix(p, SpecCfgSuffix+".cfg"):
			specs++
		default:
			if strings.HasSuffix(p, "_seek.cfg") {
				seeks++
			}
			rest = append(rest, p)
		}
	}
	if specs != seeks {
		t.Errorf("%d spec cfgs left against %d seek cfgs: %v", specs, seeks, leftover)
	}
	if specs == 0 {
		// Nothing removed - hand back the original, so an empty listing
		// keeps whatever nil/[] shape the comparison already expects.
		return leftover
	}
	return rest
}

func cfgFor(t *testing.T, dataDir string) *paths.Config { return testCfgAt(t, dataDir) }

func TestRecordClipEndToEndMatchesPython(t *testing.T) {
	if testing.Short() {
		t.Skip("launches stand-in HLAE/ffmpeg processes")
	}
	rig := newRecordRig(t)
	scenarios := []recordScenario{
		{name: "success", hlaeMode: "hlae", ffmpegMode: "ffmpeg", ack: true, configured: true, demo: true},
		{name: "success at 1281x720", hlaeMode: "hlae", ffmpegMode: "ffmpeg", ack: true, configured: true, demo: true, width: 1281},
		{name: "ffmpeg fails", hlaeMode: "hlae", ffmpegMode: "ffmpeg_fail", ack: true, configured: true, demo: true},
		{name: "hlae exits at once", hlaeMode: "hlae_crash", ffmpegMode: "ffmpeg", ack: true, configured: true, demo: true},
		{name: "nothing captured", hlaeMode: "hlae_silent", ffmpegMode: "ffmpeg", ack: true, configured: true, demo: true},
		{name: "risk not acknowledged", hlaeMode: "hlae", ffmpegMode: "ffmpeg", ack: false, configured: true, demo: true},
		{name: "not configured", hlaeMode: "hlae", ffmpegMode: "ffmpeg", ack: true, configured: false, demo: true},
		{name: "demo missing", hlaeMode: "hlae", ffmpegMode: "ffmpeg", ack: true, configured: true, demo: false},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			goOut := rig.runGo(t, sc)
			pyOut := rig.runPython(t, sc)
			// DELIBERATE DIVERGENCE (2026-09-18): Go writes a third cfg,
			// <clip>_spec.cfg, holding the QUOTED focus player - Python
			// inlined the name into mirv_cmd where it could not be quoted,
			// which is why any name with a space lost its POV (clip
			// recording bug #7's first correction). So Go leaves one more
			// file behind on the paths that leave any. Asserted here rather
			// than dropped: it must appear exactly where the seek cfg does.
			goOut.Leftover = splitOffSpecCfg(t, goOut.Leftover)
			gj, _ := json.MarshalIndent(goOut, "", " ")
			pj, _ := json.MarshalIndent(pyOut, "", " ")
			if string(gj) != string(pj) {
				t.Errorf("go:\n%s\npython:\n%s", gj, pj)
			}
			if sc.name == "success" {
				if goOut.Result == nil || !strings.Contains(string(gj), `"clip_file": "`+ClipIDFor("m1", 100, 132, "Alice")+`.mp4"`) {
					t.Errorf("no clip: %s", gj)
				}
			}
		})
	}
}
