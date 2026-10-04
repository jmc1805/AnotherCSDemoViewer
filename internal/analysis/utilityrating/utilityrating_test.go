package utilityrating

// Analyze()'s caching/I-O mechanics have no Python oracle to replay (the
// fixture tests above cover the pure math) - tested directly here, the same
// convention Phase 1 used for untested-in-Python plumbing.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeMatchJSON(t *testing.T, path string, data MatchData) {
	t.Helper()
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func sampleMatch() MatchData {
	f64 := func(v float64) *float64 { return &v }
	return MatchData{
		Rounds: []Round{{Start: f64(0), End: f64(900)}, {Start: f64(1000), End: f64(1900)}},
		Flashes: []NadeEvent{
			{Tick: f64(100), ThrowerName: "Alice"},
			{Tick: f64(150), ThrowerName: "Alice"},
		},
		Blind: []BlindEvent{
			{Tick: f64(100), AttackerName: "Alice", AttackerSide: "ct", VictimName: "Bob", VictimSide: "t", BlindDuration: 2.0},
		},
		Kills: []KillEvent{{Tick: f64(120), AttackerName: "Cara", VictimName: "Bob"}},
		Ranks: []RankRow{{Name: "Alice", SteamID: "76500000000000009", RankType: 12, Rank: 5}},
	}
}

func TestAnalyzeMissingMatchReturnsNotExist(t *testing.T) {
	dir := t.TempDir()
	_, err := Analyze("nope", dir, dir, false, nil, false)
	if !os.IsNotExist(err) {
		t.Fatalf("Analyze on missing match: err = %v, want os.ErrNotExist", err)
	}
}

func TestAnalyzeWritesAndReusesCache(t *testing.T) {
	dir := t.TempDir()
	matchPath := filepath.Join(dir, "m1.json")
	writeMatchJSON(t, matchPath, sampleMatch())

	res, err := Analyze("m1", dir, dir, false, nil, false)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !res.OK || res.Match != "m1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	cachePath := filepath.Join(dir, "m1.utility.json")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("cache file not written: %v", err)
	}

	// Corrupt the cache's content in a detectable way, then confirm a
	// second Analyze() call (force=false) reuses the cache rather than
	// recomputing - cache mtime is newer than the source, so this should
	// come back byte-identical to what's on disk, not a fresh computation.
	var onDisk Result
	raw, _ := os.ReadFile(cachePath)
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("reading cache: %v", err)
	}
	onDisk.Match = "tampered"
	tampered, _ := json.Marshal(onDisk)
	if err := os.WriteFile(cachePath, tampered, 0o644); err != nil {
		t.Fatalf("writing tampered cache: %v", err)
	}

	res2, err := Analyze("m1", dir, dir, false, nil, false)
	if err != nil {
		t.Fatalf("Analyze (cached): %v", err)
	}
	if res2.Match != "tampered" {
		t.Errorf("Analyze should have reused the cache; got Match=%q", res2.Match)
	}

	// force=true recomputes regardless of the cache.
	res3, err := Analyze("m1", dir, dir, true, nil, false)
	if err != nil {
		t.Fatalf("Analyze (force): %v", err)
	}
	if res3.Match != "m1" {
		t.Errorf("Analyze(force=true) should recompute; got Match=%q", res3.Match)
	}
}

func TestAnalyzeStaleCacheIsRecomputed(t *testing.T) {
	dir := t.TempDir()
	matchPath := filepath.Join(dir, "m2.json")
	writeMatchJSON(t, matchPath, sampleMatch())

	cachePath := filepath.Join(dir, "m2.utility.json")
	if err := os.WriteFile(cachePath, []byte(`{"ok":true,"match":"stale","players":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make the source newer than the cache.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(matchPath, future, future); err != nil {
		t.Fatal(err)
	}

	res, err := Analyze("m2", dir, dir, false, nil, false)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.Match != "m2" {
		t.Errorf("stale cache should be recomputed; got Match=%q", res.Match)
	}
}

func TestAnalyzeProMatchExcludesFromBaseline(t *testing.T) {
	dir := t.TempDir()
	writeMatchJSON(t, filepath.Join(dir, "pro1.json"), sampleMatch())

	if _, err := Analyze("pro1", dir, dir, false, nil, true); err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	baselinePath := filepath.Join(dir, "baselines.json")
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("baselines.json not written: %v", err)
	}
	var stored struct {
		Samples map[string]map[string][]any `json:"samples"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("decoding baselines.json: %v", err)
	}
	for feature, bands := range stored.Samples {
		for band, lst := range bands {
			if len(lst) > 0 {
				t.Errorf("is_pro_match=true should exclude all players from baseline, found %s/%s with %d samples", feature, band, len(lst))
			}
		}
	}
}
