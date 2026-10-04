package cliprecord

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

// Oracle: clip_record.py itself, run with its data dir redirected - recorded,
// see internal/testutil/oracle. subst names temp paths inside script/input.

func runClipRecord(t *testing.T, dataDir, script string, input any, subst ...string) []byte {
	t.Helper()
	payload, _ := json.Marshal(input)
	return oracle.Output(t, script+"\x00"+string(payload), subst...)
}

func TestClipIDAndResolutionMatchPython(t *testing.T) {
	ids := [][]any{
		{"de_dust2_20260612_2220_mm", 1000, 1256, "player"},
		{"m", 0, 0, "МасяК"},
		{"x_y", 123456, 125000, `we"ird;name`},
	}
	res := [][]any{
		{1920, 1080}, {1921, 1081}, {100, 100}, {99999, 99999}, {"1920", "1080"}, {1920.7, 1080.2},
		{nil, 1080}, {0, 1080}, {-5, 10}, {"abc", 10}, {true, true}, {"19.5", 10},
	}
	script := `
import json, clip_record
inp = json.loads(sys.stdin.buffer.read().decode('utf-8'))
out = {"ids": [clip_record.clip_id_for(*a) for a in inp["ids"]],
       "res": [list(clip_record.normalize_resolution(*r)) for r in inp["res"]]}
sys.stdout.write(json.dumps(out))
`
	var want struct {
		IDs []string  `json:"ids"`
		Res [][2]*int `json:"res"`
	}
	raw := runClipRecord(t, t.TempDir(), script, map[string]any{"ids": ids, "res": res})
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for i, a := range ids {
		if got := ClipIDFor(a[0].(string), a[1].(int), a[2].(int), a[3].(string)); got != want.IDs[i] {
			t.Errorf("ClipIDFor(%v) = %s, python %s", a, got, want.IDs[i])
		}
	}
	for i, r := range res {
		w, h := NormalizeResolution(r[0], r[1])
		pw, ph := want.Res[i][0], want.Res[i][1]
		if (w == nil) != (pw == nil) || (w != nil && (*w != *pw || *h != *ph)) {
			t.Errorf("NormalizeResolution(%v) = %v,%v, python %v,%v", r, deref(w), deref(h), deref(pw), deref(ph))
		}
	}
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// writeMP4 builds a minimal ISO-BMFF file with a moov/mvhd box.
func writeMP4(t *testing.T, path string, version byte, timescale uint32, duration uint64, extendedSize bool) {
	t.Helper()
	var mvhd []byte
	if version == 1 {
		mvhd = make([]byte, 4+16+12)
		mvhd[0] = 1
		binary.BigEndian.PutUint32(mvhd[20:], timescale)
		binary.BigEndian.PutUint64(mvhd[24:], duration)
	} else {
		mvhd = make([]byte, 4+8+8)
		binary.BigEndian.PutUint32(mvhd[12:], timescale)
		binary.BigEndian.PutUint32(mvhd[16:], uint32(duration))
	}
	box := func(kind string, body []byte, ext bool) []byte {
		if ext {
			out := make([]byte, 16, 16+len(body))
			binary.BigEndian.PutUint32(out, 1)
			copy(out[4:], kind)
			binary.BigEndian.PutUint64(out[8:], uint64(16+len(body)))
			return append(out, body...)
		}
		out := make([]byte, 8, 8+len(body))
		binary.BigEndian.PutUint32(out, uint32(8+len(body)))
		copy(out[4:], kind)
		return append(out, body...)
	}
	file := append(box("ftyp", []byte("isom0000"), false), box("free", make([]byte, 5), extendedSize)...)
	file = append(file, box("moov", box("mvhd", mvhd, false), extendedSize)...)
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMP4DurationMatchesPython(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for i, c := range []struct {
		version byte
		ts      uint32
		dur     uint64
		ext     bool
	}{{0, 1000, 14020, false}, {1, 12800, 179200, true}, {0, 0, 5, false}} {
		p := filepath.Join(dir, "c"+string(rune('a'+i))+".mp4")
		writeMP4(t, p, c.version, c.ts, c.dur, c.ext)
		files = append(files, p)
	}
	garbage := filepath.Join(dir, "garbage.mp4")
	_ = os.WriteFile(garbage, []byte("not an mp4 at all"), 0o644)
	files = append(files, garbage, filepath.Join(dir, "missing.mp4"))
	// This used to append the checkout's real recordings under data/clips too.
	// They differ per machine, so their Python answers cannot be recorded; the
	// synthetic boxes above cover both mvhd versions and both size forms.

	script := `
import json, clip_record
out = []
for p in json.loads(sys.stdin.buffer.read().decode('utf-8')):
    d = clip_record.mp4_duration_seconds(p)
    s = clip_record.clip_length_mismatch(p, 0, 960)
    out.append([d, list(s) if s else None])
sys.stdout.write(json.dumps(out))
`
	var want [][2]*json.RawMessage
	if err := json.Unmarshal(runClipRecord(t, t.TempDir(), script, files, dir), &want); err != nil {
		t.Fatal(err)
	}
	for i, p := range files {
		d, ok := MP4DurationSeconds(p)
		var wd *float64
		if want[i][0] != nil {
			_ = json.Unmarshal(*want[i][0], &wd)
		}
		if ok != (wd != nil) || (ok && d != *wd) {
			t.Errorf("%s: duration %v,%v python %v", filepath.Base(p), d, ok, deref64(wd))
		}
		a, e, short := ClipLengthMismatch(p, 0, 960)
		var ws []float64
		if want[i][1] != nil {
			_ = json.Unmarshal(*want[i][1], &ws)
		}
		if short != (ws != nil) || (short && (a != ws[0] || e != ws[1])) {
			t.Errorf("%s: mismatch %v,%v,%v python %v", filepath.Base(p), a, e, short, ws)
		}
	}
}

func deref64(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestSettingsRoundTripWithPython(t *testing.T) {
	dataDir := t.TempDir()
	cfg := paths.New(paths.Options{Root: dataDir, Getenv: func(k string) string {
		if k == "CS2VIEWER_DATA_DIR" {
			return dataDir
		}
		return ""
	}})
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := SaveSettings(cfg, "C:\\HLAE\\HLAE.exe", "", true, "1921", 1081, false, true); err != nil {
		t.Fatal(err)
	}
	script := `
import json, clip_record
sys.stdout.write(json.dumps(clip_record.load_settings()))
`
	var want map[string]any
	if err := json.Unmarshal(runClipRecord(t, dataDir, script, nil, dataDir), &want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want["hlae_path"] != got.HLAEPath || want["ffmpeg_path"] != got.FFmpegPath ||
		want["vac_risk_ack"] != got.VACRiskAck || want["clip_hud"] != got.ClipHUD ||
		want["clip_crosshair"] != got.ClipCrosshair ||
		want["clip_width"] != float64(*got.ClipWidth) || want["clip_height"] != float64(*got.ClipHeight) {
		t.Errorf("python read %v, go read %+v", want, got)
	}
}
