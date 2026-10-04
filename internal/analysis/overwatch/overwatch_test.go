package overwatch

// Analyze()'s caching/I-O mechanics have no Python oracle to replay (the
// fixture test above covers the scoring math) - tested directly here, the
// same convention internal/analysis/utilityrating uses for its own
// Analyze().

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
)

func writeRawExtract(t *testing.T, path string, raw features.RawExtract) {
	t.Helper()
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func sampleRaw() features.RawExtract {
	return features.RawExtract{
		Tickrate: 64.0,
		Players:  []features.RawPlayer{{SteamID: "P1", Name: "Alice"}},
		Kills: []features.RawKill{
			{Tick: 100, Round: 1, AttackerID: "P1", VictimID: "P2", Weapon: "AK-47", Headshot: true},
		},
	}
}

func TestOverwatchAnalyzeMissingRawReturnsNotExist(t *testing.T) {
	dir := t.TempDir()
	_, err := Analyze("nope", dir, dir, dir, false, nil, nil)
	if !os.IsNotExist(err) {
		t.Fatalf("Analyze on missing raw extract: err = %v, want os.ErrNotExist", err)
	}
}

func TestOverwatchAnalyzeWritesAndReusesCache(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw")
	processedDir := filepath.Join(dir, "processed")
	dataDir := filepath.Join(dir, "data")
	writeRawExtract(t, filepath.Join(rawDir, "m1.json"), sampleRaw())

	res, err := Analyze("m1", processedDir, rawDir, dataDir, false, nil, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !res.OK || res.Match != "m1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	cachePath := filepath.Join(processedDir, "m1.overwatch.json")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("cache not written: %v", err)
	}

	// Tamper with the cache in a detectable way; a non-forced re-analyze
	// with an unchanged (older) source should reuse it verbatim.
	var onDisk Result
	raw, _ := os.ReadFile(cachePath)
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	onDisk.Match = "tampered"
	tampered, _ := json.Marshal(onDisk)
	if err := os.WriteFile(cachePath, tampered, 0o644); err != nil {
		t.Fatal(err)
	}

	res2, err := Analyze("m1", processedDir, rawDir, dataDir, false, nil, nil)
	if err != nil {
		t.Fatalf("Analyze (cached): %v", err)
	}
	if res2.Match != "tampered" {
		t.Errorf("Analyze should have reused the cache; got Match=%q", res2.Match)
	}

	res3, err := Analyze("m1", processedDir, rawDir, dataDir, true, nil, nil)
	if err != nil {
		t.Fatalf("Analyze (force): %v", err)
	}
	if res3.Match != "m1" {
		t.Errorf("Analyze(force=true) should recompute; got Match=%q", res3.Match)
	}
}

func TestOverwatchAnalyzeStaleCacheIsRecomputed(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw")
	processedDir := filepath.Join(dir, "processed")
	dataDir := filepath.Join(dir, "data")
	rawPath := filepath.Join(rawDir, "m2.json")
	writeRawExtract(t, rawPath, sampleRaw())

	cachePath := filepath.Join(processedDir, "m2.overwatch.json")
	if err := os.MkdirAll(processedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte(`{"ok":true,"match":"stale","players":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(rawPath, future, future); err != nil {
		t.Fatal(err)
	}

	res, err := Analyze("m2", processedDir, rawDir, dataDir, false, nil, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.Match != "m2" {
		t.Errorf("stale cache should be recomputed; got Match=%q", res.Match)
	}
}

func TestOverwatchAnalyzeProMatchLevelOverride(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw")
	processedDir := filepath.Join(dir, "processed")
	dataDir := filepath.Join(dir, "data")
	writeRawExtract(t, filepath.Join(rawDir, "pro1.json"), sampleRaw())

	res, err := Analyze("pro1", processedDir, rawDir, dataDir, false, nil, map[string]bool{"pro1": true})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	found := false
	for _, p := range res.Players {
		if p.SteamID == "P1" {
			found = true
			if p.Level != "verified_pro" {
				t.Errorf("is_pro_match=true should force level=verified_pro, got %q", p.Level)
			}
		}
	}
	if !found {
		t.Fatal("P1 missing from result")
	}

	baselinePath := filepath.Join(dataDir, "baselines.json")
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("baselines.json not written: %v", err)
	}
	var stored struct {
		Samples map[string]map[string][]any `json:"samples"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for feature, bands := range stored.Samples {
		for band, lst := range bands {
			if len(lst) > 0 {
				t.Errorf("is_pro_match=true should exclude all players from baseline, found %s/%s with %d samples", feature, band, len(lst))
			}
		}
	}
}
