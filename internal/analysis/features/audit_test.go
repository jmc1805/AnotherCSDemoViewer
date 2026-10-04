package features

// Tests for the 2026-09-26 audit fixes. Go-native: each fix is a deliberate
// divergence from the Python original, so there is no recording to replay,
// and each test argues its expected value from the fix itself.

import (
	"math"
	"testing"
)

func TestTeamsFromKillsColoursTheKillGraph(t *testing.T) {
	kills := []RawKill{
		{AttackerID: "a1", VictimID: "b1"},
		{AttackerID: "b2", VictimID: "a2"},
		{AttackerID: "a1", VictimID: "b2"},
		{AttackerID: "b1", VictimID: "a2"},
	}
	team := teamsFromKills(kills)
	if team == nil {
		t.Fatal("a consistent kill graph must colour")
	}
	if team["a1"] != team["a2"] || team["b1"] != team["b2"] || team["a1"] == team["b1"] {
		t.Fatalf("wrong teams: %v", team)
	}
	// An odd cycle means someone changed team: no answer, not a guess.
	odd := append(kills, RawKill{AttackerID: "a1", VictimID: "a2"})
	if teamsFromKills(odd) != nil {
		t.Fatal("a non-2-colourable graph must return nil")
	}
}

func TestGunDamageDropsUtilityAndTeamDamage(t *testing.T) {
	raw := &RawExtract{
		Kills: []RawKill{{AttackerID: "a1", VictimID: "b1"}, {AttackerID: "a2", VictimID: "b1"}},
		Damage: []RawDamage{
			{AttackerID: "a1", VictimID: "b1", Weapon: "AK-47"},              // kept
			{AttackerID: "a1", VictimID: "b1", Weapon: "Molotov"},            // fire
			{AttackerID: "a1", VictimID: "b1", Weapon: "HE Grenade"},         // grenade
			{AttackerID: "a1", VictimID: "b1", Weapon: "Incendiary Grenade"}, // fire
			{AttackerID: "a1", VictimID: "b1", Weapon: "Knife"},              // knife
			{AttackerID: "a1", VictimID: "a2", Weapon: "AK-47"},              // team damage
			{AttackerID: "a1", VictimID: "zz", Weapon: "AWP"},                // unplaceable: kept
			{AttackerID: "a1", VictimID: "b1", Weapon: ""},                   // unknown weapon: kept
		},
	}
	got := GunDamage(raw)
	if len(got) != 3 {
		t.Fatalf("kept %d rows, want 3 (AK at an enemy, AWP at an unplaceable player, unknown weapon): %+v", len(got), got)
	}
	for _, d := range got {
		if d.VictimID == "a2" || (d.Weapon != "AK-47" && d.Weapon != "AWP" && d.Weapon != "") {
			t.Fatalf("kept a row it must drop: %+v", d)
		}
	}
}

// A molotov burning while its thrower runs away used to be a "hit while
// moving": with 10 bullet hits standing still and 10 fire ticks at running
// speed the old feature read 50%; the gun-only one reads 0%.
func TestHitsMovingIgnoresFireDamage(t *testing.T) {
	raw := &RawExtract{Players: []RawPlayer{{SteamID: "a"}, {SteamID: "b"}},
		Kills: []RawKill{{AttackerID: "a", VictimID: "b"}}}
	for i := 0; i < 10; i++ {
		raw.Damage = append(raw.Damage,
			RawDamage{Tick: i * 200, AttackerID: "a", VictimID: "b", Weapon: "AK-47", AttackerSpeed: 0},
			RawDamage{Tick: i*200 + 1, AttackerID: "a", VictimID: "b", Weapon: "Molotov", AttackerSpeed: 240})
	}
	feats, _, _ := ComputeFeatures(raw)
	if v, ok := feats["a"]["hits_moving"]; !ok || v != 0 {
		t.Fatalf("hits_moving = %v (present %v), want 0 - fire ticks are not hits", v, ok)
	}
}

// Two windows whose steps would correlate strongly if the last step of one
// were paired with the first step of the next - and a gap inside a window
// that must not be bridged either.
func TestPitchCorrPairsOnlyAdjacentStepsWithinAWindow(t *testing.T) {
	mk := func(pitches []float64, rels []int) [][]float64 {
		var rows [][]float64
		for i, p := range pitches {
			r := make([]float64, 17)
			r[ColRel] = float64(rels[i])
			r[ColPitch] = p
			r[ColAng] = 5
			rows = append(rows, r)
		}
		return rows
	}
	rels := []int{-10, -9, -8, -7, -5, -4, -3, -2} // gap between -7 and -5
	m := computeWindowMetrics(mk([]float64{0, 1, 3, 6, 100, 101, 103, 106}, rels))
	if m == nil {
		t.Fatal("window should qualify")
	}
	// Steps: (-9) 1, (-8) 2, (-7) 3, (-4) 1, (-3) 2, (-2) 3. Adjacent pairs:
	// (1,2), (2,3) before the gap and (1,2), (2,3) after it - never (3,1)
	// across it.
	want := [][2]float64{{1, 2}, {2, 3}, {1, 2}, {2, 3}}
	if len(m.PitchPairs) != len(want) {
		t.Fatalf("pairs = %v, want %v", m.PitchPairs, want)
	}
	for i := range want {
		if m.PitchPairs[i] != want[i] {
			t.Fatalf("pairs = %v, want %v", m.PitchPairs, want)
		}
	}
}

func TestContextFeaturesAreDeclaredAndDirected(t *testing.T) {
	for key := range ContextOnly {
		def, ok := FeatureIndex[key]
		if !ok {
			t.Fatalf("context feature %q is not a FeatureDef", key)
		}
		if FeatureFamily[key] == "" {
			t.Fatalf("context feature %q has no family", key)
		}
		_ = def
	}
	// The direction must match what the description calls suspicious - the
	// bug that started this: "small values" suspicious, direction "high".
	if FeatureIndex["first_sight_div"].Direction != "low" {
		t.Fatal("first_sight_div: small divergence is the suspicious reading")
	}
	if FeatureIndex["tot_median"].Direction != "low" {
		t.Fatal("tot_median: the description reads short time-on-target as suspicious")
	}
}

func TestInfoFeaturesFollowAndPlacebo(t *testing.T) {
	info := &RawInfo{
		TeamGen:  RawInfoSums{Track: 60, Total: 3000}, // 2%
		SoloGen:  RawInfoSums{Track: 60, Total: 3000},
		Informed: RawInfoSums{Track: 100, Total: 2500},
		Follow:   RawInfoSums{Track: 9, Total: 400},   // 2.25%
		Placebo:  RawInfoSums{Track: 40, Total: 4000}, // 1%
	}
	o := RawOcclusion{Info: info, InfoRounds: []RawInfo{*info}}
	feats := map[string]map[string]float64{"p": {}}
	meta := map[string]map[string]FeatMeta{"p": {}}
	infoFeatures("p", o, feats, meta)
	if v := feats["p"]["occl_follow"]; math.Abs(v-2.25) > 1e-12 {
		t.Fatalf("occl_follow = %v, want 2.25", v)
	}
	if v := feats["p"]["occl_placebo_ratio"]; math.Abs(v-2) > 1e-12 {
		t.Fatalf("occl_placebo_ratio = %v, want 2 (2%% real / 1%% placebo)", v)
	}
	// Below the weight gates: no opinion.
	thin := *info
	thin.Follow.Total, thin.Placebo.Total = followMinWeight-1, infoMinWeight-1
	feats2 := map[string]map[string]float64{"p": {}}
	infoFeatures("p", RawOcclusion{Info: &thin}, feats2, map[string]map[string]FeatMeta{"p": {}})
	if _, ok := feats2["p"]["occl_follow"]; ok {
		t.Fatal("occl_follow under its gate must be absent")
	}
	if _, ok := feats2["p"]["occl_placebo_ratio"]; ok {
		t.Fatal("occl_placebo_ratio under its gate must be absent")
	}
}

func TestInfoFeaturesSurpriseRatio(t *testing.T) {
	info := &RawInfo{
		TeamGen:  RawInfoSums{Track: 60, Total: 3000},
		Placebo:  RawInfoSums{Track: 40, Total: 4000},
		Surprise: RawSurpriseSums{Obs: 30, Exp: 10, W: 400},
	}
	r1, r2 := *info, *info
	r1.Surprise = RawSurpriseSums{Obs: 25, Exp: 4}
	r2.Surprise = RawSurpriseSums{Obs: 5, Exp: 6}
	o := RawOcclusion{Info: info, InfoRounds: []RawInfo{r1, r2}}
	feats := map[string]map[string]float64{"p": {}}
	meta := map[string]map[string]FeatMeta{"p": {}}
	infoFeatures("p", o, feats, meta)
	if v := feats["p"]["occl_surprise_ratio"]; math.Abs(v-3) > 1e-12 {
		t.Fatalf("occl_surprise_ratio = %v, want 3 (30 bits / 10 expected)", v)
	}
	// The round blocks reduce to the same ratio, so the bootstrap is centred on it.
	if v, ok := RoundBlockStatFns["occl_surprise_ratio"](meta["p"]["occl_surprise_ratio"].RoundsRaw); !ok || math.Abs(v-3) > 1e-12 {
		t.Fatalf("round-block ratio = %v, %v; want 3", v, ok)
	}
	// An older raw (no surprise sums) and a thin placebo population: no opinion.
	for _, in := range []RawInfo{
		{TeamGen: info.TeamGen, Placebo: info.Placebo},
		{TeamGen: info.TeamGen, Placebo: RawInfoSums{Track: 1, Total: infoMinWeight - 1}, Surprise: info.Surprise},
	} {
		f := map[string]map[string]float64{"p": {}}
		infoFeatures("p", RawOcclusion{Info: &in}, f, map[string]map[string]FeatMeta{"p": {}})
		if _, ok := f["p"]["occl_surprise_ratio"]; ok {
			t.Fatalf("occl_surprise_ratio must be absent for %+v", in)
		}
	}
}
