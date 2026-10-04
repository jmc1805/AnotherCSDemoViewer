package features

import (
	"math"
	"testing"
)

func infoOcclusion() RawOcclusion {
	r1 := RawInfo{Round: 1,
		SoloGen: RawInfoSums{Track: 40, Total: 1500}, SoloReal: RawInfoSums{Track: 50, Total: 1600},
		TeamGen: RawInfoSums{Track: 30, Total: 1400}, TeamReal: RawInfoSums{Track: 45, Total: 1550},
		Informed: RawInfoSums{Track: 60, Total: 1500}}
	r2 := RawInfo{Round: 2,
		SoloGen: RawInfoSums{Track: 20, Total: 1500}, SoloReal: RawInfoSums{Track: 25, Total: 1600},
		TeamGen: RawInfoSums{Track: 10, Total: 1400}, TeamReal: RawInfoSums{Track: 20, Total: 1550},
		Informed: RawInfoSums{Track: 20, Total: 1000}}
	sum := func(a, b RawInfoSums) RawInfoSums { return RawInfoSums{a.Track + b.Track, a.Total + b.Total} }
	tot := RawInfo{
		SoloGen: sum(r1.SoloGen, r2.SoloGen), SoloReal: sum(r1.SoloReal, r2.SoloReal),
		TeamGen: sum(r1.TeamGen, r2.TeamGen), TeamReal: sum(r1.TeamReal, r2.TeamReal),
		Informed: sum(r1.Informed, r2.Informed),
	}
	return RawOcclusion{Info: &tot, InfoRounds: []RawInfo{r1, r2}}
}

func TestInfoFeatures(t *testing.T) {
	feats := map[string]map[string]float64{"p": {}}
	meta := map[string]map[string]FeatMeta{"p": {}}
	infoFeatures("p", infoOcclusion(), feats, meta)
	f := feats["p"]

	want := map[string]float64{
		"occl_track_solo":      100 * 60.0 / 3000,
		"occl_track_team":      100 * 40.0 / 2800,
		"occl_track_solo_real": 100 * 75.0 / 3200,
		"occl_track_team_real": 100 * 65.0 / 3100,
		"occl_info_lift":       (40.0 / 2800) / (80.0 / 2500),
	}
	for k, v := range want {
		if math.Abs(f[k]-v) > 1e-9 {
			t.Errorf("%s = %v, want %v", k, f[k], v)
		}
	}
	// the round-block reducers reproduce the point estimate from the rows
	for _, k := range []string{"occl_track_solo", "occl_track_team", "occl_info_lift"} {
		m := meta["p"][k]
		if m.Kind != KindRoundBlocks || len(m.RoundsRaw) != 2 {
			t.Fatalf("%s meta = %+v", k, m)
		}
		v, ok := RoundBlockStatFns[k](m.RoundsRaw)
		if !ok || math.Abs(v-f[k]) > 1e-9 {
			t.Errorf("%s from round blocks = %v, point = %v", k, v, f[k])
		}
	}
	// *_real values are the other end of a range, not features in their own
	// right: no FeatureDef, so they are never flagged on their own
	for _, d := range FeatureDefs {
		if d.Key == "occl_track_solo_real" || d.Key == "occl_track_team_real" {
			t.Fatalf("%s must not be a flaggable feature", d.Key)
		}
	}
}

func TestInfoFeaturesGateAndOldRaws(t *testing.T) {
	small := infoOcclusion()
	small.Info.TeamGen.Total = infoMinWeight - 1
	feats := map[string]map[string]float64{"p": {}}
	meta := map[string]map[string]FeatMeta{"p": {}}
	infoFeatures("p", small, feats, meta)
	if _, ok := feats["p"]["occl_track_team"]; ok {
		t.Fatal("below the weighted gate there is no opinion")
	}
	if _, ok := feats["p"]["occl_info_lift"]; ok {
		t.Fatal("lift needs the uninformed side to clear the gate too")
	}
	if _, ok := feats["p"]["occl_track_solo"]; !ok {
		t.Fatal("solo clears its own gate independently")
	}

	noTrack := infoOcclusion()
	noTrack.Info.Informed.Track = 0
	feats = map[string]map[string]float64{"p": {}}
	infoFeatures("p", noTrack, feats, map[string]map[string]FeatMeta{"p": {}})
	if _, ok := feats["p"]["occl_info_lift"]; ok {
		t.Fatal("no informed tracking at all: the ratio is undefined, not infinite")
	}
}

func TestEveryFeatureHasAFamily(t *testing.T) {
	for _, d := range FeatureDefs {
		if FeatureFamily[d.Key] == "" {
			t.Errorf("%s has no family - the Overwatch level would count it on its own", d.Key)
		}
	}
	for k := range FeatureFamily {
		if _, ok := FeatureIndex[k]; !ok {
			t.Errorf("family entry %s names no feature", k)
		}
	}
}
