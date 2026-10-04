package webserver

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
)

// customClipServer is a test server holding one two-round match whose roster
// is alice (ct) and bob (t).
func customClipServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t)
	match := `{"mapName": "de_dust2",
		"rounds": [
			{"round_num": 1, "start": 1000, "end": 9000, "winner": "ct"},
			{"round_num": 2, "start": 10000, "end": 20000, "winner": "t"}],
		"kills": [
			{"tick": 5000, "round_num": 1, "attacker_name": "alice", "attacker_side": "ct",
			 "victim_name": "bob", "victim_side": "t", "weapon": "ak47"}]}`
	if err := os.MkdirAll(s.cfg.ProcessedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.cfg.ProcessedDir, "m1.json"), []byte(match), 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

func postClip(t *testing.T, s *Server, target, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, decodeJSON(t, rec)
}

func TestCustomClipSaveListDelete(t *testing.T) {
	s := customClipServer(t)

	code, d := postClip(t, s, "/clips/custom",
		`{"match": "m1.json", "name": "  entry frag  ", "start_tick": 4000, "end_tick": 4800, "focus_player": "alice"}`)
	if code != 200 || d["ok"] != true {
		t.Fatalf("save: %d %v", code, d)
	}
	row := d["clip"].(map[string]any)
	if row["label"] != "entry frag" || row["type"] != "custom" || row["round"] != float64(1) ||
		row["player"] != "alice" || row["detail"] != "12.5 s · POV alice" {
		t.Fatalf("saved row = %v", row)
	}
	id := row["id"].(string)

	// A second clip with the same window and POV, and a default name.
	_, d2 := postClip(t, s, "/clips/custom",
		`{"match": "m1.json", "start_tick": 4000, "end_tick": 4800, "focus_player": "alice"}`)
	row2 := d2["clip"].(map[string]any)
	if row2["label"] != "R1 · alice" || row2["id"] == id {
		t.Fatalf("second row = %v", row2)
	}

	// A recording on disk under the window's content hash shows up as clip_url.
	clipPath := cliprecord.ClipFilePath(s.cfg, "m1", cliprecord.ClipIDFor("m1", 4000, 4800, "alice"))
	if err := os.WriteFile(clipPath, []byte("not really an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := decodeJSON(t, get(t, s, "GET", "/clips/custom?match=m1.json"))
	clips := list["clips"].([]any)
	if len(clips) != 2 {
		t.Fatalf("list = %v", list)
	}
	if r := list["roster"].([]any); len(r) != 2 {
		t.Fatalf("roster = %v, want alice and bob", r)
	}
	if u := clips[0].(map[string]any)["clip_url"]; !strings.HasPrefix(u.(string), "/clips/m1/") {
		t.Fatalf("clip_url = %v", u)
	}

	// Deleting one of two clips that share the footage keeps the file.
	_, del := postClip(t, s, "/clips/custom/delete", `{"match": "m1.json", "id": "`+id+`"}`)
	if del["ok"] != true || del["file_deleted"] != false {
		t.Fatalf("first delete = %v", del)
	}
	if _, err := os.Stat(clipPath); err != nil {
		t.Fatalf("shared footage was removed: %v", err)
	}
	// Deleting the last one removes it.
	_, del2 := postClip(t, s, "/clips/custom/delete", `{"match": "m1.json", "id": "`+row2["id"].(string)+`"}`)
	if del2["file_deleted"] != true {
		t.Fatalf("last delete = %v", del2)
	}
	if _, err := os.Stat(clipPath); !os.IsNotExist(err) {
		t.Fatalf("footage still on disk after its last clip was deleted: %v", err)
	}
	if code, _ := postClip(t, s, "/clips/custom/delete", `{"match": "m1.json", "id": "`+id+`"}`); code != 404 {
		t.Fatalf("deleting a deleted clip: %d, want 404", code)
	}
}

func TestCustomClipSaveRejects(t *testing.T) {
	s := customClipServer(t)
	cases := []struct{ name, body, want string }{
		{"backwards", `"start_tick": 5000, "end_tick": 4000, "focus_player": "alice"`, "end after"},
		{"too short", `"start_tick": 4000, "end_tick": 4030, "focus_player": "alice"`, "at least 1 second"},
		{"too long", `"start_tick": 1000, "end_tick": 9000, "focus_player": "alice"`, "at most 120"},
		{"before the rounds", `"start_tick": 100, "end_tick": 1100, "focus_player": "alice"`, "inside the match"},
		{"after the rounds", `"start_tick": 19900, "end_tick": 20500, "focus_player": "alice"`, "inside the match"},
		{"unknown player", `"start_tick": 4000, "end_tick": 4800, "focus_player": "mallory"`, "Unknown player"},
		{"no player", `"start_tick": 4000, "end_tick": 4800`, "missing focus_player"},
		{"not ticks", `"start_tick": "soon", "end_tick": 4800, "focus_player": "alice"`, "must be integers"},
	}
	for _, c := range cases {
		code, d := postClip(t, s, "/clips/custom", `{"match": "m1.json", `+c.body+`}`)
		if code != 400 || !strings.Contains(d["error"].(string), c.want) {
			t.Errorf("%s: %d %v, want 400 containing %q", c.name, code, d, c.want)
		}
	}
	if code, _ := postClip(t, s, "/clips/custom",
		`{"match": "nope.json", "start_tick": 4000, "end_tick": 4800, "focus_player": "alice"}`); code != 404 {
		t.Errorf("unknown match: %d, want 404", code)
	}
	if _, err := os.Stat(cliprecord.CustomClipsPath(s.cfg, "m1")); !os.IsNotExist(err) {
		t.Errorf("a rejected save wrote the clip list: %v", err)
	}
}

// The jump-status route answers 404 for a job it never issued (or long
// forgot), which demojump.js treats as "stop following quietly".
func TestDemoWatchStatusUnknownJob(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "GET", "/demo/watch/status/nope")
	if rec.Code != 404 || decodeJSON(t, rec)["ok"] != false {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
