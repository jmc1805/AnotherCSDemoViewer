package mapzones

// No Python test oracle exists for analysis/mapzones.py (see this
// package's doc comment) - these are written directly against its
// docstring/algorithm, flagged rather than silently treated as
// oracle-backed.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeZones(t *testing.T, dir, name string, zones []Zone) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(zones)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHasZonesFalseForAnUncoveredMap(t *testing.T) {
	s := NewStore(t.TempDir(), t.TempDir())
	if s.HasZones("de_somebrandnewmap") {
		t.Error("an uncovered map should report no zones, not raise or guess")
	}
	if s.ZoneOf("de_somebrandnewmap", 0, 0, nil) != "" {
		t.Error("ZoneOf on an uncovered map should return empty")
	}
}

func TestSeedZonesUsedWhenNoInstallExtractionExists(t *testing.T) {
	analysisDir := t.TempDir()
	seedDir := t.TempDir()
	writeZones(t, seedDir, "de_dust2", []Zone{
		{Name: "LongA", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{100, 100, 100}},
	})

	s := NewStore(analysisDir, seedDir)
	if !s.HasZones("de_dust2") {
		t.Error("expected the seed zones to be found")
	}
	if got := s.ZoneOf("de_dust2", 50, 50, nil); got != "LongA" {
		t.Errorf("got %q want LongA", got)
	}
}

func TestInstallExtractionWinsOverSeed(t *testing.T) {
	analysisDir := t.TempDir()
	seedDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_dust2", []Zone{
		{Name: "FreshCallout", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{100, 100, 100}},
	})
	writeZones(t, seedDir, "de_dust2", []Zone{
		{Name: "StaleCallout", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{100, 100, 100}},
	})

	s := NewStore(analysisDir, seedDir)
	if got := s.ZoneOf("de_dust2", 50, 50, nil); got != "FreshCallout" {
		t.Errorf("expected the fresher install extraction to win: got %q", got)
	}
}

func TestZoneOfPicksTheSmallestContainingBox(t *testing.T) {
	analysisDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_nuke", []Zone{
		// A large outer region and a small nested one, both containing the
		// same point - the smaller, more specific box must win.
		{Name: "Outside", Mins: [3]float64{-1000, -1000, -1000}, Maxs: [3]float64{1000, 1000, 1000}},
		{Name: "Vents", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{10, 10, 10}},
	})

	s := NewStore(analysisDir, "")
	if got := s.ZoneOf("de_nuke", 5, 5, nil); got != "Vents" {
		t.Errorf("expected the smallest containing box (Vents), got %q", got)
	}
}

func TestZoneOfWithoutZIgnoresFloorSplit(t *testing.T) {
	analysisDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_nuke", []Zone{
		{Name: "Upper", Mins: [3]float64{0, 0, 100}, Maxs: [3]float64{10, 10, 200}},
	})
	s := NewStore(analysisDir, "")

	// No z given: a 2D-only match still succeeds (can't disambiguate
	// floors, but still answers rather than reporting nothing).
	if got := s.ZoneOf("de_nuke", 5, 5, nil); got != "Upper" {
		t.Errorf("expected a 2D match with no z given, got %q", got)
	}

	z := 150.0
	if got := s.ZoneOf("de_nuke", 5, 5, &z); got != "Upper" {
		t.Errorf("expected a 3D match inside the z bounds, got %q", got)
	}

	zOutside := 5.0
	if got := s.ZoneOf("de_nuke", 5, 5, &zOutside); got != "" {
		t.Errorf("expected z outside the box's range to exclude the match, got %q", got)
	}
}

func TestHasZonesCachesAMissWithoutRepeatedDiskReads(t *testing.T) {
	analysisDir := t.TempDir()
	s := NewStore(analysisDir, "")
	if s.HasZones("de_never_extracted") {
		t.Fatal("expected no zones initially")
	}
	// Writing a file after the first (cached) lookup must not change the
	// answer - matches analysis/mapzones.py's "tried once either way"
	// cache semantics.
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_never_extracted", []Zone{
		{Name: "TooLate", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{1, 1, 1}},
	})
	if s.HasZones("de_never_extracted") {
		t.Error("expected the cached miss to stick even after a file appears on disk")
	}
}

func TestCanonicalNameIsUsedForLookup(t *testing.T) {
	// de_dust -> de_dust2 (maps.Canonical's legacy alias) must resolve to
	// the same zone file as the canonical name.
	analysisDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_dust2", []Zone{
		{Name: "TSpawn", Mins: [3]float64{0, 0, 0}, Maxs: [3]float64{10, 10, 10}},
	})
	s := NewStore(analysisDir, "")
	if got := s.ZoneOf("de_dust", 5, 5, nil); got != "TSpawn" {
		t.Errorf("expected the legacy alias to resolve through canonicalisation, got %q", got)
	}
}

// A pop-flash bursts far above the floor-to-head-height box Valve drew, so
// ZoneOf finds nothing. Measured on de_mirage_20260917_2220: a flash at
// z=435 over a Middle box whose top is z=-16.
func TestZoneUnderNamesTheRegionABurstIsOver(t *testing.T) {
	analysisDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_mirage", []Zone{
		{Name: "Middle", Mins: [3]float64{-1000, -1000, -280}, Maxs: [3]float64{0, 0, -16}},
	})
	s := NewStore(analysisDir, "")
	if got := s.ZoneOf("de_mirage", -733, -818, ptr(435)); got != "" {
		t.Fatalf("precondition: ZoneOf should miss a burst above the box, got %q", got)
	}
	if got := s.ZoneUnder("de_mirage", -733, -818, 435); got != "Middle" {
		t.Errorf("got %q want Middle", got)
	}
	// Inside a box, ZoneUnder is ZoneOf.
	if got := s.ZoneUnder("de_mirage", -733, -818, -100); got != "Middle" {
		t.Errorf("inside the box: got %q want Middle", got)
	}
	// Under the box's floor is not "over" it.
	if got := s.ZoneUnder("de_mirage", -733, -818, -500); got != "" {
		t.Errorf("below the box: got %q want none", got)
	}
}

// On a stacked map both floors' boxes share an x/y footprint. A burst over
// the upper floor names the upper region, and one on the lower floor never
// names the upper one.
func TestZoneUnderPicksTheNearestFloorBelow(t *testing.T) {
	analysisDir := t.TempDir()
	writeZones(t, filepath.Join(analysisDir, "map_zones"), "de_nuke", []Zone{
		{Name: "Ramp", Mins: [3]float64{0, 0, -700}, Maxs: [3]float64{100, 100, -500}},
		{Name: "BombsiteA", Mins: [3]float64{0, 0, -420}, Maxs: [3]float64{100, 100, -300}},
	})
	s := NewStore(analysisDir, "")
	if got := s.ZoneUnder("de_nuke", 50, 50, -100); got != "BombsiteA" {
		t.Errorf("above A: got %q want BombsiteA", got)
	}
	if got := s.ZoneUnder("de_nuke", 50, 50, -460); got != "Ramp" {
		t.Errorf("between the floors: got %q want Ramp", got)
	}
}

func ptr(v float64) *float64 { return &v }
