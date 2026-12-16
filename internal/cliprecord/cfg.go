package cliprecord

// The pure half of launching and recording: HLAE and CS2 argv, the
// three-stage clip .cfg set, the watch cfg, and the offline-only guard
// (AssertOfflineOnly). Everything here is string building; each rule is
// explained where getting it wrong has cost a real bug.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// GameStartupSeconds is how long CS2 is given to start: a guess, not a
// measurement - HLAE gives no "ready" signal.
const GameStartupSeconds = 15

// PostRecordWarning / PostRecordClosedConfirmation are shown after a
// recording, depending on whether CS2 could be closed automatically.
const (
	PostRecordWarning = "Could not confirm CS2 closed automatically - fully close it yourself " +
		"now and restart it (without -insecure) before joining any official/" +
		"VAC-secured match."
	PostRecordClosedConfirmation = "CS2 was automatically closed after recording. Safe to relaunch " +
		"normally (without -insecure) for official/VAC-secured play."
)

// ForbiddenTokens are the console commands a generated cfg must never
// contain - anything that could join a server or matchmaking. It is a
// literal substring blacklist on purpose: never
// "improve" it into something smarter that could miss what this catches.
var ForbiddenTokens = []string{"connect ", "connect_", "matchmaking", "mm_", "retry"}

// ClipError is a failure whose message is shown to
// the user as-is.
type ClipError struct{ Msg string }

func (e *ClipError) Error() string { return e.Msg }

func clipErrorf(format string, a ...any) error { return &ClipError{fmt.Sprintf(format, a...)} }

// IsClipError reports whether err is (or wraps) a ClipError.
func IsClipError(err error) bool {
	var ce *ClipError
	return errors.As(err, &ce)
}

// CS2CfgDir is <game>/game/csgo/cfg: the only place Source's `exec` looks.
func CS2CfgDir(gameDir string) string { return filepath.Join(gameDir, "game", "csgo", "cfg") }

// Candidates are the paths autodetection tries, per tool (a test hook).
type Candidates struct{ CS2, HLAE, FFmpeg []string }

// DefaultCandidates matches _CS2_CANDIDATES / _HLAE_CANDIDATES /
// _FFMPEG_CANDIDATES.
var DefaultCandidates = Candidates{
	CS2:    append(append([]string{}, cs2Candidates...), linuxCS2Candidates()...),
	HLAE:   []string{`C:\Program Files\HLAE\HLAE.exe`, `C:\HLAE\HLAE.exe`},
	FFmpeg: []string{`C:\ffmpeg\bin\ffmpeg.exe`, `C:\Program Files\ffmpeg\bin\ffmpeg.exe`},
}

// DetectedPaths are the autodetected tool paths; "" when not found.
type DetectedPaths struct{ CS2GameDir, HLAEPath, FFmpegPath string }

// AutodetectPaths matches autodetect_paths(search_roots): the first
// candidate that exists, per tool. CS2 candidates are game directories.
func AutodetectPaths(c Candidates) DetectedPaths {
	var d DetectedPaths
	for _, p := range c.CS2 {
		if CS2Installed(p) {
			d.CS2GameDir = p
			break
		}
	}
	for _, p := range c.HLAE {
		if isFile(p) {
			d.HLAEPath = p
			break
		}
	}
	for _, p := range c.FFmpeg {
		if isFile(p) {
			d.FFmpegPath = p
			break
		}
	}
	return d
}

// WatchReady reports whether watch mode can run: only a real CS2 install is
// needed.
func WatchReady(s *Settings) bool {
	return s.CS2GameDir != nil && *s.CS2GameDir != "" && CS2Installed(*s.CS2GameDir)
}

// CaptureTimeoutSeconds is WaitForCapture's safety net for one clip.
func CaptureTimeoutSeconds(startTick, endTick int) float64 {
	clipSeconds := max(0.0, float64(endTick-startTick)/float64(TickRate))
	return min(1800.0, GameStartupSeconds+60.0+clipSeconds*6.0)
}

// HLAELaunchArgs is argv to launch CS2 *through* HLAE's custom loader
// (launching cs2.exe directly gives an un-hooked game
// that silently captures nothing). width/height are normalised here too, so
// an odd size never reaches the encoder.
func HLAELaunchArgs(hlaeExe, cs2Exe, hookDLL, cfgName string, insecure bool, width, height any) []string {
	w, h := NormalizeResolution(width, height)
	flags := []string{"-steam", "-console"}
	if insecure {
		flags = append(flags, "-insecure")
	}
	if w != nil && h != nil && *w != 0 && *h != 0 {
		flags = append(flags, "-windowed", "-w", fmt.Sprint(*w), "-h", fmt.Sprint(*h))
	}
	cmdline := strings.Join(flags, " ") + " +exec " + cfgName
	return []string{
		hlaeExe,
		"-customLoader", "-noGui", "-autoStart",
		"-hookDllPath", hookDLL,
		"-programPath", cs2Exe,
		"-cmdLine", cmdline,
	}
}

// HUDCfgLines are the HUD and crosshair cvars. sv_cheats leads (several client draw
// cvars are cheat-protected); crosshair is written AFTER cl_drawhud so it has
// the last word if the two are independent in CS2, which is unverified.
func HUDCfgLines(hud, crosshair bool) []string {
	drawHUD, cross := "cl_drawhud 0", "crosshair 0"
	if hud {
		drawHUD = "cl_drawhud 1"
	}
	if crosshair {
		cross = "crosshair 1"
	}
	return []string{"sv_cheats 1", drawHUD, cross, "cl_showfps 0"}
}

// BuildInitCfgLines is playdemo and the deferred exec of the seek cfg, and
// NOTHING else - anything after the asynchronous playdemo in the same cfg
// races the load.
func BuildInitCfgLines(demPath, clipName string) []string {
	return []string{
		fmt.Sprintf(`playdemo "%s"`, demPath),
		fmt.Sprintf(`mirv_cmd addAtTick 1 "exec %s_seek.cfg"`, clipName),
	}
}

// SpecReassertOffsetTicks is how long after the clip start the POV is
// re-asserted.
const SpecReassertOffsetTicks = 8

// SpecCfgSuffix names the third cfg, <clipName>_spec.cfg - see
// BuildSpecCfgLines.
const SpecCfgSuffix = "_spec"

// BuildSpecCfgLines is the POV re-assert, alone in a cfg of its own.
//
// It is NOT inlined into the mirv_cmd that schedules it, and that is the
// whole point. Inlined, the name would sit inside mirv_cmd's quoted
// argument, where a Source cfg has no escape for a nested quote:
//
//	mirv_cmd addAtTick N "spec_player sle??y walrus"
//
// CS2's spec_player reads Arg(1), not the rest of the line, so the space
// ends the name there and the command spectates nobody - silently, because
// an ignored console command prints nothing.
//
// Measured on real recordings, reading the spectated player's name off the
// HUD frame by frame: all three clips focused on "PlayerOne" switch to that
// player on the frame the re-assert fires (start + 8), while five of the
// seven focused on "sle??y walrus" keep whatever POV CS2 happened to default
// to after the seek - and the two that looked right were ones where that
// default already was that player. The unquoted
// space is the only difference between the two sets. It also proves
// spec_player does not read ArgS(): "PlayerOne" would resolve either way, a
// spaced name only via Arg(1).
//
// Scheduling an exec instead is the same trick the init cfg already uses
// for the deferred seek, and the quoting problem goes away with
// the nesting.
func BuildSpecCfgLines(focusPlayer string) []string {
	if containsAny(focusPlayer, unquotableNameChars) {
		focusPlayer = "" // never written: SpecReassertLine schedules nothing for it
	}
	return []string{fmt.Sprintf(`spec_player "%s"`, focusPlayer)}
}

// SpecReassertLine schedules the spec cfg; "" when there is nothing to
// re-assert (no name, or a name carrying a quote that BuildSpecCfgLines
// could not express either), or when the clip is too short to re-assert
// without racing its own stop.
func SpecReassertLine(startTick, endTick int, focusPlayer, clipName string) string {
	if focusPlayer == "" || strings.Contains(focusPlayer, `"`) {
		return ""
	}
	tick := startTick + SpecReassertOffsetTicks
	if tick >= endTick {
		return ""
	}
	return fmt.Sprintf(`mirv_cmd addAtTick %d "exec %s%s.cfg"`, tick, clipName, SpecCfgSuffix)
}

// BuildSeekCfgLines is the seek cfg: POV and seek, HUD, then the capture,
// started at once and stopped by tick.
//
// ORDER IS LOAD-BEARING AND EMPIRICAL: spec_player BEFORE
// demo_gototick, and no spec_mode line. The opposite arrangement was tried
// on theory and produced a permanently free-roaming camera. Do not change it
// without testing a real recording.
func BuildSeekCfgLines(startTick, endTick int, focusPlayer, clipName, framesDir string, hud, crosshair bool) []string {
	// A cfg has no escape for a quote: a name carrying one would close the
	// argument and run the rest of the name as console commands. Such a
	// player gets the seek without the POV, as the spec re-assert already does.
	specName := focusPlayer
	if containsAny(specName, unquotableNameChars) {
		specName = ""
	}
	lines := []string{
		fmt.Sprintf(`spec_player "%s"`, specName),
		fmt.Sprintf("demo_gototick %d 1", startTick),
	}
	if re := SpecReassertLine(startTick, endTick, focusPlayer, clipName); re != "" {
		lines = append(lines, re)
	}
	lines = append(lines, HUDCfgLines(hud, crosshair)...)
	return append(lines,
		"mirv_streams add normal "+clipName,
		fmt.Sprintf(`mirv_streams record name "%s"`, framesDir),
		fmt.Sprintf("mirv_streams record fps %d", TickRate),
		fmt.Sprintf("host_framerate %d", TickRate),
		"host_timescale 0",
		"mirv_streams record start",
		// Stopping by TICK bounds the clip to exactly end-start frames (a
		// wall-clock stop turned a ~45s round into a 186s clip).
		fmt.Sprintf(`mirv_cmd addAtTick %d "mirv_streams record end; host_framerate 0"`, endTick),
	)
}

// AssertOfflineOnly returns a ClipError when any line
// contains a forbidden token, case-insensitively. Never strips the line.
func AssertOfflineOnly(cfgLines []string) error {
	lowered := make([]string, len(cfgLines))
	for i, ln := range cfgLines {
		lowered[i] = pyval.Lower(ln)
	}
	for _, token := range ForbiddenTokens {
		for _, ln := range lowered {
			if strings.Contains(ln, token) {
				return clipErrorf("Refusing to write a clip .cfg containing %s - this "+
					"module must only ever drive offline demo playback.", pyval.Repr(token))
			}
		}
	}
	return nil
}

// buildSeekCfgLines is the seam a test poisons to prove WriteCfgs checks
// every file before writing any (test_write_cfgs_rejects_dangerous_lines).
var buildSeekCfgLines = BuildSeekCfgLines

// writeCfgFile writes lines newline-terminated, with the platform's line
// endings (pyval.TextMode).
func writeCfgFile(path string, lines []string) error {
	return os.WriteFile(path, pyval.TextMode(strings.Join(lines, "\n")+"\n"), 0o644)
}

// WriteCfgs writes a clip's cfgs. Nothing is written unless every line of
// every file passes AssertOfflineOnly, so a rejected set can't leave a
// half-written cfg in the real CS2 install. seekCfgPath's basename must be
// <clipName>_seek.cfg and specCfgPath's <clipName>_spec.cfg - the cfgs
// schedule exactly those names.
//
// The spec cfg is written only when something schedules it, so a clip with
// no POV to re-assert leaves only the init and seek cfgs.
func WriteCfgs(initCfgPath, seekCfgPath, specCfgPath, demPath string, startTick, endTick int, focusPlayer, clipName, framesDir string, hud, crosshair bool) error {
	initLines := BuildInitCfgLines(demPath, clipName)
	seekLines := buildSeekCfgLines(startTick, endTick, focusPlayer, clipName, framesDir, hud, crosshair)
	specLines := BuildSpecCfgLines(focusPlayer)
	wantSpec := SpecReassertLine(startTick, endTick, focusPlayer, clipName) != ""

	all := append(append([]string(nil), initLines...), seekLines...)
	if wantSpec {
		all = append(all, specLines...)
	}
	if err := AssertOfflineOnly(all); err != nil {
		return err
	}
	if err := writeCfgFile(initCfgPath, initLines); err != nil {
		return err
	}
	if err := writeCfgFile(seekCfgPath, seekLines); err != nil {
		return err
	}
	if !wantSpec {
		return nil
	}
	return writeCfgFile(specCfgPath, specLines)
}

// ── Watch mode cfg ───────────────────────────────────────────────────────

// WatchCfgName is the watch cfg's fixed name (one per install).
const WatchCfgName = "cs2viewer_watch"

// WatchLandingTick is where a watch-mode jump to tick lands.
func WatchLandingTick(tick int) int { return watchLandingTick(tick) }

// WatchJumpCommand is the console line that jumps to tick.
func WatchJumpCommand(tick int, focusPlayer string, offset int) string {
	return watchJumpCommand(tick, focusPlayer, offset)
}

// BuildWatchCfgLines is the watch cfg: bind first (instant,
// session-wide), playdemo second (asynchronous), then the hint.
func BuildWatchCfgLines(demPath string, tick int, focusPlayer, jumpKey string) []string {
	jump := watchJumpCommand(tick, focusPlayer, 0)
	landing := max(0, tick-WatchPrerollTicks)
	who := ""
	if focusPlayer != "" && !containsAny(focusPlayer, unquotableNameChars) {
		who = " as " + focusPlayer
	}
	return []string{
		fmt.Sprintf(`bind %s "%s"`, jumpKey, jump),
		fmt.Sprintf(`playdemo "%s"`, demPath),
		fmt.Sprintf(`echo "[CS2 Demo Viewer] Press %s to jump to tick %d%s."`, jumpKey, landing, who),
	}
}

// WriteWatchCfg writes the watch cfg under one fixed name per install,
// written only if it passes the offline guard. Returns the path.
func WriteWatchCfg(cfgDir, demPath string, tick int, focusPlayer, cfgName string) (string, error) {
	lines := BuildWatchCfgLines(demPath, tick, focusPlayer, WatchJumpKey)
	if err := AssertOfflineOnly(lines); err != nil {
		return "", err
	}
	path := filepath.Join(cfgDir, cfgName+".cfg")
	if err := writeCfgFile(path, lines); err != nil {
		return "", err
	}
	return path, nil
}

// clipsDir is where a match's clips live: <ClipsDir>/<matchID>.
func clipsDir(cfg *paths.Config, matchID string) string { return filepath.Join(cfg.ClipsDir, matchID) }
