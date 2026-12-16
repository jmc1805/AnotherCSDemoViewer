package cliprecord

// Clip settings and clip identity, which routes need even when they never
// launch CS2: /settings renders the capture options, and every moment row
// (/analyser/query, /match/highlights, /player/<name>/highlights,
// /overwatch) re-attaches clip_url by looking for a recorded clip on disk.

import (
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// RiskNotice is the VAC-risk warning shown on Settings.
const RiskNotice = "HLAE injects a DLL into CS2 to capture frames. While used safely here " +
	"for offline demo review, this workflow isn't officially sanctioned by " +
	"Valve. CS2 force-closes after recording as a safeguard, but verify it " +
	"is completely closed before joining VAC-secured servers."

// ClipMinDim/ClipMaxDim match CLIP_MIN_DIM/CLIP_MAX_DIM.
const (
	ClipMinDim = 320
	ClipMaxDim = 7680
)

// ResolutionPreset is one CLIP_RESOLUTION_PRESETS row; Width/Height are 0
// for "Game default".
type ResolutionPreset struct {
	Label         string
	Width, Height int
}

// ClipResolutionPresets are the capture sizes Settings offers, in order.
var ClipResolutionPresets = []ResolutionPreset{
	{"Game default", 0, 0},
	{"1280 x 720 (16:9)", 1280, 720},
	{"1600 x 900 (16:9)", 1600, 900},
	{"1920 x 1080 (16:9)", 1920, 1080},
	{"2560 x 1440 (16:9)", 2560, 1440},
	{"1280 x 800 (16:10)", 1280, 800},
	{"1680 x 1050 (16:10)", 1680, 1050},
	{"1024 x 768 (4:3)", 1024, 768},
	{"1280 x 960 (4:3)", 1280, 960},
}

// cs2ExeSuffix matches _CS2_EXE_SUFFIX: where cs2.exe lives in an install.
var cs2ExeSuffix = filepath.Join("game", "bin", "win64", "cs2.exe")

// CS2ExePath is cs2.exe under the game dir.
func CS2ExePath(gameDir string) string { return filepath.Join(gameDir, cs2ExeSuffix) }

// HLAEHookDLLPath is AfxHookSource2.dll in
// HLAE's x64/ subfolder.
func HLAEHookDLLPath(hlaeExe string) string {
	return filepath.Join(filepath.Dir(hlaeExe), "x64", "AfxHookSource2.dll")
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// LoadCS2GameDir returns the saved CS2 game dir, or "" when unset.
func LoadCS2GameDir(cfg *paths.Config) string {
	raw, err := os.ReadFile(cfg.CS2GameDirFile)
	if err != nil {
		return ""
	}
	return pyStrip(string(raw))
}

// pyStrip trims Unicode whitespace from both ends.
func pyStrip(s string) string { return strings.TrimSpace(s) }

// SaveCS2GameDir saves the CS2 game dir; an empty value deletes the file.
func SaveCS2GameDir(cfg *paths.Config, value string) error {
	if err := os.MkdirAll(cfg.AnalysisDataDir, 0o755); err != nil {
		return err
	}
	value = pyStrip(value)
	if value == "" {
		_ = os.Remove(cfg.CS2GameDirFile)
		return nil
	}
	return atomicWriteFile(cfg.CS2GameDirFile, pyval.TextMode(value+"\n")) // open(tmp, 'w')
}

func atomicWriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Settings are the loaded clip settings. Optional paths/sizes are nil when
// unset.
type Settings struct {
	CS2GameDir    *string
	HLAEPath      any // whatever JSON value the file holds (normally str|None)
	FFmpegPath    any
	VACRiskAck    bool
	ClipWidth     *int
	ClipHeight    *int
	ClipHUD       bool
	ClipCrosshair bool
}

// SettingsPath is clip_settings.json in the analysis data dir.
func SettingsPath(cfg *paths.Config) string {
	return filepath.Join(cfg.AnalysisDataDir, "clip_settings.json")
}

// LoadSettings reads the clip settings, including the one-time migration of
// the legacy per-tool cs2_path key. A malformed clip_settings.json is an
// error.
func LoadSettings(cfg *paths.Config) (*Settings, error) {
	data := pyval.NewDict()
	if raw, err := os.ReadFile(SettingsPath(cfg)); err == nil {
		v, err := pyval.Loads(raw)
		if err != nil {
			return nil, fmt.Errorf("clip_settings.json: %w", err)
		}
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, errors.New("clip_settings.json: not an object")
		}
		data = d
	}
	gameDir := LoadCS2GameDir(cfg)
	if legacy, ok := data.GetOr("cs2_path", nil).(string); gameDir == "" && ok && legacy != "" &&
		strings.HasSuffix(legacy, cs2ExeSuffix) {
		candidate := strings.TrimRight(legacy[:len(legacy)-len(cs2ExeSuffix)], `\/`)
		if isFile(CS2ExePath(candidate)) {
			if err := SaveCS2GameDir(cfg, candidate); err == nil {
				gameDir = candidate
			}
		}
	}
	w, h := NormalizeResolution(data.GetOr("clip_width", nil), data.GetOr("clip_height", nil))
	s := &Settings{
		HLAEPath:      data.GetOr("hlae_path", nil),
		FFmpegPath:    data.GetOr("ffmpeg_path", nil),
		VACRiskAck:    pyval.Truthy(data.GetOr("vac_risk_ack", nil)),
		ClipWidth:     w,
		ClipHeight:    h,
		ClipHUD:       pyval.Truthy(data.GetOr("clip_hud", false)),
		ClipCrosshair: pyval.Truthy(data.GetOr("clip_crosshair", true)),
	}
	if gameDir != "" {
		s.CS2GameDir = &gameDir
	}
	return s, nil
}

// SaveSettings writes the keys the Settings route passes (it never passes
// cs2_game_dir).
func SaveSettings(cfg *paths.Config, hlaePath, ffmpegPath string, vacAck bool, width, height any, hud, crosshair bool) error {
	w, h := NormalizeResolution(width, height)
	if err := os.MkdirAll(cfg.AnalysisDataDir, 0o755); err != nil {
		return err
	}
	orNone := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	intOrNone := func(p *int) any {
		if p == nil {
			return nil
		}
		return *p
	}
	doc := pyval.NewDict(
		"hlae_path", orNone(hlaePath),
		"ffmpeg_path", orNone(ffmpegPath),
		"vac_risk_ack", vacAck,
		"clip_width", intOrNone(w),
		"clip_height", intOrNone(h),
		"clip_hud", hud,
		"clip_crosshair", crosshair,
	)
	text, err := pyval.Dumps(doc, pyval.DumpOptions{ItemSep: ", ", KeySep: ": ", EnsureASCII: true, Indent: "  "})
	if err != nil {
		return err
	}
	return atomicWriteFile(SettingsPath(cfg), pyval.TextMode(text))
}

// NormalizeResolution returns even ints clamped to [ClipMinDim, ClipMaxDim],
// or (nil, nil) for "game default". Accepts ints, floats (truncated), bools
// and integer strings.
func NormalizeResolution(width, height any) (*int, *int) {
	w, ok1 := pyInt(width)
	h, ok2 := pyInt(height)
	if !ok1 || !ok2 || w <= 0 || h <= 0 {
		return nil, nil
	}
	w = max(ClipMinDim, min(ClipMaxDim, w))
	h = max(ClipMinDim, min(ClipMaxDim, h))
	w -= w % 2
	h -= h % 2
	return &w, &h
}

// pyInt is int(v) where only TypeError/ValueError are caught. An overflow
// (int(float('inf'))) degrades to "no value" here too; see pyval.Int.
func pyInt(v any) (int, bool) {
	i, err := pyval.Int(v)
	return int(i), err == nil
}

// FrameBytesPerSecond is the raw 24-bit frame data captured per second of
// demo; 0 when the size is the game default (unknown).
func FrameBytesPerSecond(width, height int) int64 {
	if width == 0 || height == 0 {
		return 0
	}
	return int64(width) * int64(height) * 3 * TickRate
}

// SettingsReady reports whether everything recording needs is configured.
func SettingsReady(s *Settings) bool {
	if !s.VACRiskAck || s.CS2GameDir == nil || !isFile(CS2ExePath(*s.CS2GameDir)) {
		return false
	}
	hlae, ok := s.HLAEPath.(string)
	if !ok || hlae == "" || !isFile(hlae) || !isFile(HLAEHookDLLPath(hlae)) {
		return false
	}
	ff, ok := s.FFmpegPath.(string)
	return ok && ff != "" && isFile(ff)
}

// cs2Candidates matches _CS2_CANDIDATES.
var cs2Candidates = []string{
	`C:\Program Files (x86)\Steam\steamapps\common\Counter-Strike Global Offensive`,
}

// AutodetectCS2GameDir is the first candidate that is a CS2 install, or ""
// when none is.
func AutodetectCS2GameDir() string {
	for _, c := range append(append([]string{}, cs2Candidates...), linuxCS2Candidates()...) {
		if CS2Installed(c) {
			return c
		}
	}
	return ""
}

// ── Clip identity / persistence ───────────────────────────────────────────

// ClipIDFor is the first 12 hex chars of
// sha1("<match>|<start>|<end>|<player>"). Content-addressed, so moving a
// tick window orphans the recording.
func ClipIDFor(matchID string, startTick, endTick int, focusPlayer string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%s", matchID, startTick, endTick, focusPlayer)))
	return hex.EncodeToString(sum[:])[:12]
}

// ClipFilePath is <ClipsDir>/<matchID>/<clipID>.mp4.
func ClipFilePath(cfg *paths.Config, matchID, clipID string) string {
	return filepath.Join(cfg.ClipsDir, matchID, clipID+".mp4")
}

// CustomClipsPath is the user's saved custom clips for one match - a list of
// named windows kept beside the recordings they name. Without it a
// hand-picked window is orphaned the moment its page
// closes, because nothing else remembers the ticks its hash was built from.
func CustomClipsPath(cfg *paths.Config, matchID string) string {
	return filepath.Join(clipsDir(cfg, matchID), "custom.json")
}

// Custom clip length bounds, in ticks at 64/s. Capture runs at about real
// time with CS2 held open, so a typo'd 40-minute window must be refused, not
// recorded; 120 s holds any single round's play. 1 s is the shortest window
// that is more than a frame-step.
const (
	MinCustomClipTicks = 64
	MaxCustomClipTicks = 120 * 64
)

// ExistingClipFile is the recorded clip's file name, "<id>.mp4", or "" when
// there is none.
func ExistingClipFile(cfg *paths.Config, matchID string, startTick, endTick int, focusPlayer string) string {
	id := ClipIDFor(matchID, startTick, endTick, focusPlayer)
	if isFile(ClipFilePath(cfg, matchID, id)) {
		return id + ".mp4"
	}
	return ""
}

// ClipLengthTolerance is how much shorter than its window (seconds) a clip
// may be before it counts as cut short.
const ClipLengthTolerance = 0.15

// MP4DurationSeconds is the moov/mvhd
// duration, or ok=false when the file can't be read or isn't an mp4.
func MP4DurationSeconds(path string) (float64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, false
	}
	return mvhdDuration(f, 0, info.Size(), 0)
}

func mvhdDuration(f io.ReadSeeker, start, end int64, depth int) (float64, bool) {
	if depth > 2 {
		return 0, false
	}
	pos := start
	for pos+8 <= end {
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return 0, false
		}
		var header [8]byte
		if _, err := io.ReadFull(f, header[:]); err != nil {
			return 0, false
		}
		size := int64(binary.BigEndian.Uint32(header[:4]))
		kind := string(header[4:])
		body := pos + 8
		switch size {
		case 1:
			var ext [8]byte
			if _, err := io.ReadFull(f, ext[:]); err != nil {
				return 0, false
			}
			size = int64(binary.BigEndian.Uint64(ext[:]))
			body += 8
		case 0:
			size = end - pos
		}
		if size < 8 || pos+size > end {
			return 0, false
		}
		switch kind {
		case "moov":
			if d, ok := mvhdDuration(f, body, pos+size, depth+1); ok {
				return d, true
			}
		case "mvhd":
			if _, err := f.Seek(body, io.SeekStart); err != nil {
				return 0, false
			}
			var version [1]byte
			if _, err := io.ReadFull(f, version[:]); err != nil {
				return 0, false
			}
			var timescale uint32
			var duration uint64
			if version[0] == 1 {
				var buf [12]byte // after version+flags (4) and two 64-bit dates (16)
				if _, err := f.Seek(body+4+16, io.SeekStart); err != nil {
					return 0, false
				}
				if _, err := io.ReadFull(f, buf[:]); err != nil {
					return 0, false
				}
				timescale = binary.BigEndian.Uint32(buf[:4])
				duration = binary.BigEndian.Uint64(buf[4:12])
			} else {
				var buf [8]byte
				if _, err := f.Seek(body+4+8, io.SeekStart); err != nil {
					return 0, false
				}
				if _, err := io.ReadFull(f, buf[:]); err != nil {
					return 0, false
				}
				timescale = binary.BigEndian.Uint32(buf[:4])
				duration = uint64(binary.BigEndian.Uint32(buf[4:]))
			}
			if timescale == 0 {
				return 0, false
			}
			return float64(duration) / float64(timescale), true
		}
		pos += size
	}
	return 0, false
}

// ClipLengthMismatch returns (actual, expected, true)
// when the file is shorter than its window by more than the tolerance.
func ClipLengthMismatch(path string, startTick, endTick int) (actual, expected float64, short bool) {
	expected = math.Max(0, float64(endTick-startTick)/float64(TickRate))
	actual, ok := MP4DurationSeconds(path)
	if !ok || expected <= 0 {
		return 0, 0, false
	}
	if expected-actual > ClipLengthTolerance {
		return actual, expected, true
	}
	return 0, 0, false
}
