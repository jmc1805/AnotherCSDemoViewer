package baselines

// analysis/baselines.py has no dedicated Python test file (confirmed by
// search, same situation Phase 1 documented for mapzones.py) - these tests
// are written directly against its docstrings/algorithm rather than a
// translated fixture, flagged per GO_MIGRATION.md's parity-testing
// convention rather than silently presented as oracle-backed. Lower risk
// than an untested-fixture port since the logic is deterministic bucket
// arithmetic and percentile/mean/std over a real sample list, not a tuned
// statistical model.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBandForRank(t *testing.T) {
	cases := []struct {
		rankType, rank int
		want           string
	}{
		{11, 0, "unbanded"},
		{11, -5, "unbanded"},
		{11, 4999, "premier_0k_5k"},
		{11, 5000, "premier_5k_10k"},
		{11, 24999, "premier_20k_25k"},
		{11, 25000, "premier_25k_plus"},
		{11, 999999, "premier_25k_plus"},
		{12, 0, "unbanded"},
		{12, 1, "mm_silver"},
		{12, 6, "mm_silver"},
		{12, 7, "mm_gold"},
		{12, 10, "mm_gold"},
		{12, 11, "mm_mg"},
		{12, 12, "mm_mg"},
		{12, 14, "mm_mg"},
		{12, 15, "mm_eagle"},
		{12, 17, "mm_eagle"},
		{12, 18, "mm_global"},
		{12, 19, "mm_19"},
		{7, 7, "wingman_gold"},
		{7, 18, "wingman_global"},
		{99, 5, "unbanded"},
	}
	for _, c := range cases {
		if got := BandForRank(c.rankType, c.rank); got != c.want {
			t.Errorf("BandForRank(%d, %d) = %q, want %q", c.rankType, c.rank, got, c.want)
		}
	}
}

// An unranked player is banded by where the match was played; a ranked one
// never is.
func TestBandForPlayer(t *testing.T) {
	cases := []struct {
		rankType, rank int
		source         string
		want           string
	}{
		{-1, 0, "faceit", "faceit"},
		{-1, 0, "other", "other_server"},
		{-1, 0, "valve", "unbanded"},
		{12, 0, "valve", "unbanded"},
		{-1, 0, "", "unbanded"},
		{12, 12, "other", "mm_mg"},
		{11, 16000, "faceit", "premier_15k_20k"},
	}
	for _, c := range cases {
		if got := BandForPlayer(c.rankType, c.rank, c.source); got != c.want {
			t.Errorf("BandForPlayer(%d, %d, %q) = %q, want %q", c.rankType, c.rank, c.source, got, c.want)
		}
	}
}

func TestMatchSource(t *testing.T) {
	cases := []struct{ matchID, server, want string }{
		{"de_dust2_20260912_1130_faceit", "", "faceit"}, // parsed before "server" existed
		{"de_dust2_20260912_1130_mm", "", ""},           // an old ESL parse is "mm" too
		{"de_dust2_20260912_1130_mm", "other", "other"},
		{"de_dust2_20260912_1130_mm", "valve", "valve"},
	}
	for _, c := range cases {
		if got := MatchSource(c.matchID, c.server); got != c.want {
			t.Errorf("MatchSource(%q, %q) = %q, want %q", c.matchID, c.server, got, c.want)
		}
	}
}

func TestTierSiblings(t *testing.T) {
	sibs := tierSiblings("premier_10k_15k")
	want := []string{"premier_10k_15k", "premier_15k_20k"}
	if !equalStrs(sibs, want) {
		t.Errorf("tierSiblings(premier_10k_15k) = %v, want %v", sibs, want)
	}
	for _, band := range []string{"unbanded", "mm_mg", "wingman_silver"} {
		if got := tierSiblings(band); got != nil {
			t.Errorf("tierSiblings(%s) = %v, want nil", band, got)
		}
	}
}

// A tier's pool includes the per-skill-group keys a store written before
// tier banding holds, so existing baselines keep counting.
func TestBandMembers(t *testing.T) {
	cases := map[string][]string{
		"mm_eagle":       {"mm_eagle", "mm_15", "mm_16", "mm_17"},
		"mm_global":      {"mm_global", "mm_18"},
		"wingman_silver": {"wingman_silver", "wingman_1", "wingman_2", "wingman_3", "wingman_4", "wingman_5", "wingman_6"},
		"mm_19":          {"mm_19"},
		"premier_0k_5k":  {"premier_0k_5k"},
		"unbanded":       {"unbanded"},
	}
	for band, want := range cases {
		if got := bandMembers(band); !equalStrs(got, want) {
			t.Errorf("bandMembers(%s) = %v, want %v", band, got, want)
		}
	}
}

func TestPoolCountsLegacySkillGroupSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baselines.json")
	s := NewStore(path)
	var rows []PlayerRow
	for i := 0; i < 4; i++ {
		rows = append(rows, PlayerRow{SteamID: "old" + itoa(i), Band: "mm_12", Feats: map[string]float64{"f": float64(i)}})
		rows = append(rows, PlayerRow{SteamID: "new" + itoa(i), Band: "mm_mg", Feats: map[string]float64{"f": float64(i)}})
		rows = append(rows, PlayerRow{SteamID: "eag" + itoa(i), Band: "mm_16", Feats: map[string]float64{"f": 100}})
	}
	if err := s.UpdateMatch("m1", rows, nil); err != nil {
		t.Fatal(err)
	}
	// 4 legacy mm_12 + 4 mm_mg = 8, enough to stay in the tier: the
	// eagle-tier samples at 100 must not be pooled in.
	mean, _, n := s.FeatureStats("f", "mm_mg", nil)
	if n != 8 || mean == nil || *mean != 1.5 {
		t.Errorf("FeatureStats(mm_mg) = mean %v n %d, want 1.5 over 8", mean, n)
	}
}

func TestModePoolBands(t *testing.T) {
	all := []string{"mm_1", "mm_5", "wingman_3", "premier_0k_5k", "unbanded"}
	got := modePoolBands("mm_gold", all)
	want := []string{"mm_1", "mm_5"}
	if !equalStrs(got, want) {
		t.Errorf("modePoolBands(mm_gold) = %v, want %v", got, want)
	}
	if got := modePoolBands("unbanded", all); got != nil {
		t.Errorf("modePoolBands(unbanded) = %v, want nil", got)
	}
}

func equalStrs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestStoreUpdateAndPercentile(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "baselines.json"))

	// Seed 10 samples in band "mm_12" for feature "hs_rate": 10,20,...,100.
	rows := make([]PlayerRow, 10)
	for i := range rows {
		rows[i] = PlayerRow{
			SteamID: "p" + string(rune('0'+i)),
			Band:    "mm_12",
			Feats:   map[string]float64{"hs_rate": float64((i + 1) * 10), "n_kills": 5},
		}
	}
	if err := s.UpdateMatch("match1", rows, nil); err != nil {
		t.Fatalf("UpdateMatch: %v", err)
	}

	pct, n := s.Percentile("hs_rate", "mm_12", 55, "high", nil)
	if n != 10 {
		t.Fatalf("n = %d, want 10", n)
	}
	if pct == nil || *pct != 50.0 {
		t.Fatalf("Percentile(55, high) = %v, want 50.0", pct)
	}

	// "n_kills" must never be stored as a scored feature.
	if _, n2 := s.Percentile("n_kills", "mm_12", 5, "high", nil); n2 != 0 {
		t.Errorf("n_kills should never be stored, got n=%d", n2)
	}

	mean, std, n := s.FeatureStats("hs_rate", "mm_12", nil)
	if n != 10 || mean == nil || *mean != 55.0 {
		t.Fatalf("FeatureStats mean = %v n=%d, want 55.0/10", mean, n)
	}
	if std == nil || *std <= 0 {
		t.Fatalf("FeatureStats std = %v, want > 0", std)
	}

	// Re-analyzing the same match replaces its samples (idempotent).
	rows2 := []PlayerRow{{SteamID: "p0", Band: "mm_12", Feats: map[string]float64{"hs_rate": 999}}}
	if err := s.UpdateMatch("match1", rows2, nil); err != nil {
		t.Fatalf("UpdateMatch (replace): %v", err)
	}
	_, _, n = s.FeatureStats("hs_rate", "mm_12", nil)
	if n != 1 {
		t.Fatalf("after replacing match1, n = %d, want 1 (old samples must be gone)", n)
	}

	if got := s.UniquePlayerCount(); got != 1 {
		t.Errorf("UniquePlayerCount = %d, want 1", got)
	}
	if got := s.MatchCount(); got != 1 {
		t.Errorf("MatchCount = %d, want 1", got)
	}
}

func TestStorePercentileBelowMinSamples(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "baselines.json"))
	rows := []PlayerRow{
		{SteamID: "a", Band: "mm_1", Feats: map[string]float64{"hs_rate": 10}},
		{SteamID: "b", Band: "mm_1", Feats: map[string]float64{"hs_rate": 20}},
	}
	if err := s.UpdateMatch("m1", rows, nil); err != nil {
		t.Fatalf("UpdateMatch: %v", err)
	}
	if pct, n := s.Percentile("hs_rate", "mm_1", 15, "high", nil); pct != nil || n != 2 {
		t.Errorf("below MinSamplesForPct should return (nil, n); got (%v, %d)", pct, n)
	}
}

func TestStorePersistsAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "baselines.json")
	s1 := NewStore(path)
	rows := []PlayerRow{{SteamID: "a", Band: "mm_1", Feats: map[string]float64{"hs_rate": 42}}}
	if err := s1.UpdateMatch("m1", rows, nil); err != nil {
		t.Fatalf("UpdateMatch: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("baselines.json not written: %v", err)
	}

	s2 := NewStore(path)
	vals, n, matches := s2.PlayerSamples("hs_rate", "a", nil)
	if n != 1 || vals[0] != 42 || len(matches) != 1 || matches[0] != "m1" {
		t.Errorf("PlayerSamples from fresh Store = %v, %d, %v", vals, n, matches)
	}
}

func TestPlayerSamplesExcludesMatch(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "baselines.json"))
	if err := s.UpdateMatch("m1", []PlayerRow{{SteamID: "a", Band: "mm_1", Feats: map[string]float64{"hs_rate": 10}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMatch("m2", []PlayerRow{{SteamID: "a", Band: "mm_1", Feats: map[string]float64{"hs_rate": 20}}}, nil); err != nil {
		t.Fatal(err)
	}
	vals, n, _ := s.PlayerSamples("hs_rate", "a", map[string]bool{"m2": true})
	if n != 1 || vals[0] != 10 {
		t.Errorf("PlayerSamples excluding m2 = %v (n=%d), want [10]", vals, n)
	}
}

// TestTwoProducersDoNotEraseEachOther pins the defect that scoping the
// replace to an owned key set exists to prevent. Overwatch's Tier-1 features
// and the utility rating's Quality inputs share one baselines.json under the
// SAME match id, and before this an unscoped replace meant whichever analyzer
// ran second wiped the other's samples for that match. Measured on the real
// store 2026-09-19: 174 of 174 matches held Overwatch features and 0 held
// utility features, so every Quality score in the app was None.
func TestTwoProducersDoNotEraseEachOther(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "baselines.json"))

	owKeys := []string{"hs_rate", "occl_track_solo"}
	utilKeys := []string{"flash_assist_pct"}

	ow := []PlayerRow{{SteamID: "p1", Band: "mm_12", Feats: map[string]float64{"hs_rate": 40, "occl_track_solo": 3}}}
	util := []PlayerRow{{SteamID: "p1", Band: "mm_12", Feats: map[string]float64{"flash_assist_pct": 20}}}

	if err := s.UpdateMatch("m1", ow, owKeys); err != nil {
		t.Fatalf("UpdateMatch(overwatch): %v", err)
	}
	// The utility rating now analyzes the SAME match.
	if err := s.UpdateMatch("m1", util, utilKeys); err != nil {
		t.Fatalf("UpdateMatch(utility): %v", err)
	}

	for _, key := range owKeys {
		if _, _, n := s.FeatureStats(key, "mm_12", nil); n != 1 {
			t.Errorf("%s: n = %d after the utility rating ran, want 1 "+
				"(the second producer erased the first's samples)", key, n)
		}
	}
	if _, _, n := s.FeatureStats("flash_assist_pct", "mm_12", nil); n != 1 {
		t.Errorf("flash_assist_pct: n = %d, want 1", n)
	}

	// And the other order, which is the one the real corpus ended up in.
	if err := s.UpdateMatch("m1", ow, owKeys); err != nil {
		t.Fatalf("UpdateMatch(overwatch, again): %v", err)
	}
	if _, _, n := s.FeatureStats("flash_assist_pct", "mm_12", nil); n != 1 {
		t.Errorf("flash_assist_pct: n = %d after Overwatch re-ran, want 1", n)
	}

	// Scoping must not break same-producer replacement: re-analyzing one
	// match still replaces its own samples rather than doubling them.
	if err := s.UpdateMatch("m1", ow, owKeys); err != nil {
		t.Fatalf("UpdateMatch(overwatch, third): %v", err)
	}
	if _, _, n := s.FeatureStats("hs_rate", "mm_12", nil); n != 1 {
		t.Errorf("hs_rate: n = %d, want 1 (same-match replace must stay idempotent)", n)
	}
	if got := s.MatchCount(); got != 1 {
		t.Errorf("MatchCount = %d, want 1", got)
	}
}

// TestNilOwnedReplacesEverything pins the documented nil case - a
// single-producer store keeps the old whole-store replace.
func TestNilOwnedReplacesEverything(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(filepath.Join(dir, "baselines.json"))
	if err := s.UpdateMatch("m1", []PlayerRow{{SteamID: "p1", Band: "mm_12",
		Feats: map[string]float64{"a": 1, "b": 2}}}, nil); err != nil {
		t.Fatalf("UpdateMatch: %v", err)
	}
	if err := s.UpdateMatch("m1", []PlayerRow{{SteamID: "p1", Band: "mm_12",
		Feats: map[string]float64{"a": 5}}}, nil); err != nil {
		t.Fatalf("UpdateMatch: %v", err)
	}
	if _, _, n := s.FeatureStats("b", "mm_12", nil); n != 0 {
		t.Errorf("b: n = %d, want 0 (nil owned replaces across every feature)", n)
	}
}
