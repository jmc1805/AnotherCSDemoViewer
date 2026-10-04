package webserver

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func postJSON(t *testing.T, s *Server, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", target, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// seedBaselineFiles writes a pool and the two per-match cache kinds that feed
// it, plus one file of every kind the action must leave alone.
func seedBaselineFiles(t *testing.T, s *Server) {
	t.Helper()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pool := `{"samples": {"hs_rate": {"mm_12": [{"m": "m1", "p": "p1", "v": 40.0}]}}}`
	write(filepath.Join(s.cfg.AnalysisDataDir, "baselines.json"), pool)
	write(filepath.Join(s.cfg.AnalysisDataDir, "cheater_baselines.json"), pool)
	write(filepath.Join(s.cfg.AnalysisDataDir, "labels.json"), `{"p1": {"label": "cheater"}}`)

	write(filepath.Join(s.cfg.ProcessedDir, "m1.overwatch.json"), `{"match": "m1"}`)
	write(filepath.Join(s.cfg.ProcessedDir, "m1.utility.json"), `{"match": "m1"}`)
	// Must survive: a different cache kind, and the match itself.
	write(filepath.Join(s.cfg.ProcessedDir, "m1.moments.json"), `[]`)
	write(filepath.Join(s.cfg.ProcessedDir, "m1.slim.json"), `{}`)
	write(filepath.Join(s.cfg.ProcessedDir, "m1.json"), `{"mapName": "de_dust2"}`)
}

// TestClearBaselinesRemovesThePoolsAndTheirCaches is the core contract: the
// two population files go, and so do the per-match caches that feed them -
// because overwatch.Analyze's cache gate would otherwise return early for
// every match and nothing would re-contribute.
func TestClearBaselinesRemovesThePoolsAndTheirCaches(t *testing.T) {
	s := newTestServer(t)
	seedBaselineFiles(t, s)

	rec := postJSON(t, s, "/overwatch/clear-baselines", map[string]any{"rebuild": false})
	if rec.Code != 200 {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}

	for _, name := range []string{"baselines.json", "cheater_baselines.json"} {
		if _, err := os.Stat(filepath.Join(s.cfg.AnalysisDataDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still present after clear (err=%v)", name, err)
		}
	}
	for _, name := range []string{"m1.overwatch.json", "m1.utility.json"} {
		if _, err := os.Stat(filepath.Join(s.cfg.ProcessedDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still present after clear - the match would never re-contribute", name)
		}
	}
}

// TestClearBaselinesKeepsLabelsAndOtherCaches - labels are human input, not
// derived data, and they decide who is excluded from the clean pool on the way
// back in. The moment index and slim JSON have nothing to do with baselines.
func TestClearBaselinesKeepsLabelsAndOtherCaches(t *testing.T) {
	s := newTestServer(t)
	seedBaselineFiles(t, s)

	if rec := postJSON(t, s, "/overwatch/clear-baselines", map[string]any{"rebuild": false}); rec.Code != 200 {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}

	for _, p := range []string{
		filepath.Join(s.cfg.AnalysisDataDir, "labels.json"),
		filepath.Join(s.cfg.ProcessedDir, "m1.moments.json"),
		filepath.Join(s.cfg.ProcessedDir, "m1.slim.json"),
		filepath.Join(s.cfg.ProcessedDir, "m1.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(p), err)
		}
	}
}

// TestClearBaselinesIsSafeOnAnEmptyDataDir - the action must work on a fresh
// install, where none of the files it deletes exist yet.
func TestClearBaselinesIsSafeOnAnEmptyDataDir(t *testing.T) {
	s := newTestServer(t)
	rec := postJSON(t, s, "/overwatch/clear-baselines", map[string]any{"rebuild": false})
	if rec.Code != 200 {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	got := decodeJSON(t, rec)
	if got["state"] != "done" {
		t.Errorf("state = %v, want done", got["state"])
	}
}

// TestBaselineInventoryCountsSamples backs the card's readout.
func TestBaselineInventoryCountsSamples(t *testing.T) {
	s := newTestServer(t)
	seedBaselineFiles(t, s)

	rec := get(t, s, "GET", "/overwatch/baselines")
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	got := decodeJSON(t, rec)
	pools, _ := got["baselines"].(map[string]any)
	clean, _ := pools["baselines.json"].(map[string]any)
	if clean == nil {
		t.Fatalf("no baselines.json entry in %v", got)
	}
	if clean["present"] != true {
		t.Errorf("present = %v, want true", clean["present"])
	}
	if n, _ := clean["samples"].(float64); n != 1 {
		t.Errorf("samples = %v, want 1", clean["samples"])
	}
	if n, _ := clean["matches"].(float64); n != 1 {
		t.Errorf("matches = %v, want 1", clean["matches"])
	}

	if _, _, err := s.clearBaselineFiles(); err != nil {
		t.Fatal(err)
	}
	got = decodeJSON(t, get(t, s, "GET", "/overwatch/baselines"))
	pools, _ = got["baselines"].(map[string]any)
	clean, _ = pools["baselines.json"].(map[string]any)
	if clean["present"] != false {
		t.Errorf("present = %v after clear, want false", clean["present"])
	}
}

// TestRebuildableMatchesUnionsBothSources - a match with a raw extract gets
// both analyzers, a match with only a parsed JSON still gets its utility
// rating, and neither source is allowed to hide the other.
func TestRebuildableMatchesUnionsBothSources(t *testing.T) {
	s := newTestServer(t)
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(s.cfg.OverwatchRawDir, "both.json"))
	write(filepath.Join(s.cfg.OverwatchRawDir, "rawonly.json.br"))
	write(filepath.Join(s.cfg.ProcessedDir, "both.json"))
	write(filepath.Join(s.cfg.ProcessedDir, "proconly.json"))

	all, withRaw := s.rebuildableMatches()
	seen := map[string]bool{}
	for _, id := range all {
		if seen[id] {
			t.Errorf("%s listed twice", id)
		}
		seen[id] = true
	}
	for _, want := range []string{"both", "rawonly", "proconly"} {
		if !seen[want] {
			t.Errorf("%s missing from %v", want, all)
		}
	}
	if !withRaw["both"] || !withRaw["rawonly"] {
		t.Errorf("withRaw = %v, want both+rawonly", withRaw)
	}
	if withRaw["proconly"] {
		t.Error("proconly has no raw extract but was marked as having one")
	}
}

// TestClearBaselinesRejectsASecondRun - a rebuild is minutes long and two at
// once would interleave writes to one store.
func TestClearBaselinesRejectsASecondRun(t *testing.T) {
	s := newTestServer(t)
	id, started := s.baselineJobs.start("baselines")
	if !started {
		t.Fatal("first start refused")
	}
	s.baselineJobs.update(id, func(j *logJob) { j.state = "running" })

	rec := postJSON(t, s, "/overwatch/clear-baselines", map[string]any{"rebuild": true})
	if rec.Code != 409 {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
}
