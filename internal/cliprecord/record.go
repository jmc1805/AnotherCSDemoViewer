package cliprecord

// The recording flow of clip_record.py: frame discovery, the capture wait,
// the CS2 kill, and record_clip() itself. The live path needs Steam, CS2,
// HLAE, ffmpeg and a GPU, so - as in Python - it is the least-proven code in
// the repo; record_test.go drives it end to end against stand-in HLAE and
// ffmpeg processes instead.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// frameExtensions matches _FRAME_EXTENSIONS.
var frameExtensions = map[string]bool{".tga": true, ".png": true, ".bmp": true, ".jpg": true, ".jpeg": true}

// splitext is os.path.splitext on a bare filename: the extension starts at
// the last dot, unless every dot before it is leading (".hidden").
func splitext(name string) (string, string) {
	i := strings.LastIndex(name, ".")
	if i <= 0 || strings.TrimLeft(name[:i], ".") == "" {
		return name, ""
	}
	return name[:i], name[i:]
}

// pyWalk visits root and every directory under it top-down, handing each
// directory's file names over in the order os.walk would list them. os.walk
// uses the OS's directory order; os.ReadDir sorts by name, which is what
// NTFS returns anyway and what makes this deterministic elsewhere. Only a
// tie between two takes of equal length could tell them apart.
func pyWalk(root string, visit func(dir string, files []string)) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var files, dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		} else {
			files = append(files, e.Name())
		}
	}
	visit(root, files)
	for _, d := range dirs {
		pyWalk(filepath.Join(root, d), visit)
	}
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// FindRecordedFrames matches find_recorded_frames(): the directory holding
// HLAE's image sequence and its sorted filenames, or ("", nil). HLAE nests
// the sequence as <frames_dir>/take<NNNN>/<stream>/00000.tga, so this walks
// rather than lists (bug #5: a flat listing reported "no frames" while 1422
// sat on disk). When several directories hold frames, the one with the most
// wins - first in walk order on a tie, as max() picks.
func FindRecordedFrames(framesDir string) (string, []string) {
	if !isDir(framesDir) {
		return "", nil
	}
	best, bestNames := "", []string(nil)
	pyWalk(framesDir, func(dir string, files []string) {
		var names []string
		for _, n := range files {
			if _, ext := splitext(n); frameExtensions[pyval.Lower(ext)] {
				names = append(names, n)
			}
		}
		if len(names) > len(bestNames) {
			sort.Strings(names) // code-point order, as sorted() on str
			best, bestNames = dir, names
		}
	})
	return best, bestNames
}

// FindRecordedAudio matches find_recorded_audio(): the first .wav in walk
// order, or "".
func FindRecordedAudio(framesDir string) string {
	if !isDir(framesDir) {
		return ""
	}
	found := ""
	pyWalk(framesDir, func(dir string, files []string) {
		if found != "" {
			return
		}
		sorted := append([]string(nil), files...)
		sort.Strings(sorted)
		for _, n := range sorted {
			if strings.HasSuffix(pyval.Lower(n), ".wav") {
				found = filepath.Join(dir, n)
				return
			}
		}
	})
	return found
}

// FFmpegInputPattern matches ffmpeg_input_pattern(): a printf pattern and
// start number for HLAE's zero-padded numbering, or ok=false (non-numeric or
// mixed-width names) meaning "use a glob".
func FFmpegInputPattern(frameNames []string) (pattern string, startNumber int64, ok bool) {
	if len(frameNames) == 0 {
		return "", 0, false
	}
	stems := make([]string, len(frameNames))
	for i, n := range frameNames {
		stems[i], _ = splitext(n)
		if !pyval.IsDigit(stems[i]) {
			return "", 0, false
		}
	}
	width := utf8.RuneCountInString(stems[0])
	for _, s := range stems {
		if utf8.RuneCountInString(s) != width {
			return "", 0, false
		}
	}
	start, err := pyval.Int(stems[0])
	if err != nil {
		return "", 0, false
	}
	_, ext := splitext(frameNames[0])
	return fmt.Sprintf("%%0%dd%s", width, ext), start, true
}

// WaitForCapture matches wait_for_capture(): block until HLAE's frame count
// stops growing (the scheduled `mirv_streams record end` fired) and return
// it, or return whatever was counted when maxWait runs out. Polling the
// output is the only reliable signal - under host_timescale 0 wall-clock time
// says nothing about how much demo time has been captured (bug #6).
func WaitForCapture(framesDir string, maxWait time.Duration, onTick func(int), stable, poll time.Duration) int {
	deadline := time.Now().Add(maxWait)
	count := 0
	lastChange := time.Now()
	for time.Now().Before(deadline) {
		_, names := FindRecordedFrames(framesDir)
		if len(names) != count {
			count = len(names)
			lastChange = time.Now()
			if onTick != nil {
				onTick(count)
			}
		} else if count > 0 && time.Since(lastChange) >= stable {
			return count
		}
		time.Sleep(poll)
	}
	return count
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// runHelper runs a windowless helper with a timeout, as subprocess.run with
// capture_output and **procutil.NO_WINDOW. err is non-nil when it could not
// run or timed out; a non-zero exit is reported through the exit code.
func runHelper(timeout time.Duration, argv ...string) (stdout, stderr []byte, exitCode int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = procutil.SysProcAttr()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return out.Bytes(), errb.Bytes(), -1, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return out.Bytes(), errb.Bytes(), exitErr.ExitCode(), nil
	}
	if runErr != nil {
		return nil, nil, -1, runErr
	}
	return out.Bytes(), errb.Bytes(), 0, nil
}

// killCS2 matches _kill_cs2(): taskkill every cs2.exe and report whether it
// confirmed a kill. A var, because the real one kills EVERY cs2.exe on the
// machine - a test must never reach it.
var killCS2 = func(timeout time.Duration) bool {
	_, _, code, err := runHelper(timeout, "taskkill", "/IM", "cs2.exe", "/F")
	return err == nil && code == 0
}

// KillCS2 is killCS2 with _kill_cs2()'s default timeout.
func KillCS2() bool { return killCS2(15 * time.Second) }

// cs2IsRunning matches cs2_is_running(): false whenever tasklist can't
// answer, so it can only ever add a clearer error, never block a launch.
var cs2IsRunning = func() bool {
	if runtime.GOOS != "windows" {
		return cs2RunningPgrep()
	}
	out, _, _, err := runHelper(10*time.Second, "tasklist", "/FI", "IMAGENAME eq cs2.exe")
	return err == nil && bytes.Contains(bytes.ToLower(out), []byte("cs2.exe"))
}

// process is the part of a Popen handle this package uses: whether the
// launched program is still running, and its exit code once it isn't.
type process interface {
	Running() bool
	ExitCode() int
}

type execProcess struct {
	done chan struct{}
	code int
}

func (p *execProcess) Running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *execProcess) ExitCode() int { return p.code }

// startVisible launches CS2 or HLAE: deliberately WITHOUT procutil's
// no-window flag (their windows and consoles must be seen), and reaped on a
// goroutine so Running() is Popen.poll().
var startVisible = func(argv []string, dir string) (process, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProcess{done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.code = cmd.ProcessState.ExitCode()
		close(p.done)
	}()
	return p, nil
}

// Timings of record_clip() that tests shorten. The Python values are fixed.
var (
	hlaeFailFastWait    = 3 * time.Second // time.sleep(3) before hlae_proc.poll()
	captureStable       = 6 * time.Second
	capturePoll         = 2 * time.Second
	ffmpegTimeout       = 600 * time.Second
	captureTimeoutScale = 1.0
)

// RecordResult is record_clip()'s return dict.
type RecordResult struct {
	ClipFile  string
	Warning   string
	CS2Closed bool
}

// RecordClip matches record_clip(): the blocking end-to-end recording, run
// on a background goroutine by /clip/record. A *ClipError carries a
// user-facing message; any other error is what Python would let escape as an
// unexpected exception. CS2 is force-closed on the way out once HLAE has
// launched, whatever happened.
func RecordClip(cfg *paths.Config, matchID, demPath string, startTick, endTick int, focusPlayer string, onProgress func(string)) (*RecordResult, error) {
	settings, err := LoadSettings(cfg)
	if err != nil {
		return nil, err
	}
	if !settings.VACRiskAck {
		return nil, &ClipError{"Clip recording requires acknowledging the VAC-risk notice in " +
			"Settings first (HLAE injects into the running CS2 process - " +
			"see the Clip Recording card)."}
	}
	if !SettingsReady(settings) {
		return nil, &ClipError{"Clip recording is not configured - set the CS2 game directory " +
			"(CS2 Installation card) and the HLAE/ffmpeg paths in Settings " +
			"first."}
	}
	if !isFile(demPath) {
		return nil, clipErrorf("Original demo not found: %s", demPath)
	}
	progress := func(msg string) {
		if onProgress != nil {
			onProgress(msg)
		}
	}

	// Content-addressed: a re-record overwrites its own .mp4.
	clipID := ClipIDFor(matchID, startTick, endTick, focusPlayer)
	clipDir := clipsDir(cfg, matchID)
	if err := os.MkdirAll(clipDir, 0o755); err != nil {
		return nil, err
	}
	framesDir := filepath.Join(clipDir, clipID+"_frames")
	// A previous attempt's frames would otherwise be encoded instead.
	_ = os.RemoveAll(framesDir)
	if err := os.MkdirAll(framesDir, 0o755); err != nil {
		return nil, err
	}

	// exec only resolves under <game>/cfg/ (bug #3).
	gameDir := *settings.CS2GameDir
	cfgDir := CS2CfgDir(gameDir)
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(cfgDir, clipID+".cfg")
	seekCfgPath := filepath.Join(cfgDir, clipID+"_seek.cfg")
	specCfgPath := filepath.Join(cfgDir, clipID+SpecCfgSuffix+".cfg")
	if err := WriteCfgs(cfgPath, seekCfgPath, specCfgPath, demPath, startTick, endTick, focusPlayer, clipID, framesDir,
		settings.ClipHUD, settings.ClipCrosshair); err != nil {
		return nil, err
	}
	progress("Launching CS2 through HLAE…")

	cs2Exe := CS2ExePath(gameDir)
	hlaePath := settings.HLAEPath.(string) // SettingsReady checked it is a real file
	hookDLL := HLAEHookDLLPath(hlaePath)
	if !isFile(hookDLL) {
		return nil, clipErrorf("HLAE hook DLL not found at %s - expected "+
			"AfxHookSource2.dll in the x64 subfolder next to HLAE.exe.", hookDLL)
	}
	var width, height any
	if settings.ClipWidth != nil {
		width, height = *settings.ClipWidth, *settings.ClipHeight
	}
	launchArgs := HLAELaunchArgs(hlaePath, cs2Exe, hookDLL, filepath.Base(cfgPath), true, width, height)
	// cwd matters: HLAE loads side-by-side DLLs relative to its own folder.
	hlae, err := startVisible(launchArgs, filepath.Dir(hlaePath))
	if err != nil {
		return nil, clipErrorf("Could not launch HLAE: %v", err)
	}

	// The custom loader can fail fast - say so now, not after a whole
	// capture timeout of "no frames".
	time.Sleep(hlaeFailFastWait)
	if !hlae.Running() {
		return nil, clipErrorf("HLAE exited immediately (code %d) instead "+
			"of staying running to launch CS2 - check the HLAE install is "+
			"intact and that -customLoader/-noGui/-autoStart are supported "+
			"by this HLAE version (see hlae_launch_args()).", hlae.ExitCode())
	}

	// From here CS2 (with the hook loaded) is running, so every exit path
	// must still try to close it.
	var clipFile string
	closed := false
	recordErr := func() (err error) {
		defer func() {
			progress("Closing CS2…")
			closed = killCS2(15 * time.Second)
			for _, p := range []string{cfgPath, seekCfgPath, specCfgPath} {
				_ = os.Remove(p)
			}
		}()
		progress("Waiting for CS2 to load…")
		captured := WaitForCapture(framesDir,
			seconds(CaptureTimeoutSeconds(startTick, endTick)*captureTimeoutScale),
			func(n int) { progress(fmt.Sprintf("Recording… (%d frames)", n)) },
			captureStable, capturePoll)
		if captured != 0 {
			progress(fmt.Sprintf("Recording finished (%d frames).", captured))
		}

		frameDir, frameFiles := FindRecordedFrames(framesDir)
		if len(frameFiles) == 0 {
			return clipErrorf("HLAE recorded no frames anywhere under %s - "+
				"recording never produced output. Check that CS2 actually "+
				"launched with HLAE loaded and that its console shows "+
				"mirv_streams recording (see build_seek_cfg_lines() for the "+
				"commands sent, and mirv_cmd addAtTick in "+
				"build_init_cfg_lines() for when they fire).", framesDir)
		}

		progress(fmt.Sprintf("Encoding clip (%d frames)…", len(frameFiles)))
		outPath := filepath.Join(clipDir, clipID+".mp4")

		var inArgs []string
		if pattern, start, ok := FFmpegInputPattern(frameFiles); ok {
			inArgs = []string{"-start_number", fmt.Sprint(start), "-i", filepath.Join(frameDir, pattern)}
		} else {
			_, ext := splitext(frameFiles[0])
			inArgs = []string{"-pattern_type", "glob", "-i", filepath.Join(frameDir, "*"+ext)}
		}
		// Mux HLAE's per-take .wav so the clip isn't silent.
		var audioIn, audioOut []string
		if audio := FindRecordedAudio(framesDir); audio != "" {
			audioIn = []string{"-i", audio}
			audioOut = []string{"-c:a", "aac", "-shortest"}
		}
		argv := []string{settings.FFmpegPath.(string), "-y", "-framerate", fmt.Sprint(TickRate)}
		argv = append(argv, inArgs...)
		argv = append(argv, audioIn...)
		argv = append(argv, "-c:v", "libx264", "-pix_fmt", "yuv420p")
		argv = append(argv, audioOut...)
		argv = append(argv, outPath)

		_, stderr, code, runErr := runHelper(ffmpegTimeout, argv...)
		if errors.Is(runErr, context.DeadlineExceeded) {
			return fmt.Errorf("Command %s timed out after %d seconds", pyval.Repr(stringsToAny(argv)),
				int(ffmpegTimeout/time.Second))
		}
		if runErr != nil {
			return runErr
		}
		if code != 0 || !isFile(outPath) {
			// The error is at the END of ffmpeg's stderr, after its banner.
			return clipErrorf("ffmpeg encode failed (%d frames captured "+
				"in %s): %s", len(frameFiles), frameDir, lastRunes(strings.TrimSpace(universalNewlines(string(stderr))), 1500))
		}
		clipFile = clipID + ".mp4"

		// ~2.3 MB of TGA per frame; only removed once the encode succeeded,
		// since on failure the frames are the one copy of the footage.
		progress("Cleaning up raw frames…")
		_ = os.RemoveAll(framesDir)
		return nil
	}()
	if recordErr != nil {
		return nil, recordErr
	}
	warning := PostRecordWarning
	if closed {
		warning = PostRecordClosedConfirmation
	}
	return &RecordResult{ClipFile: clipFile, Warning: warning, CS2Closed: closed}, nil
}

func stringsToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// universalNewlines is what subprocess.run(text=True) does to captured
// output: \r\n and a lone \r both become \n, and ffmpeg's progress lines end
// in a bare \r. (Python also decodes with the locale's code page, strictly;
// this decodes as UTF-8.)
func universalNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// lastRunes is s[-n:] on a Python str.
func lastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[len(r)-n:]
	}
	return string(r)
}
