package overwatch

import (
	"math"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
)

func TestCorrelatedStouffer(t *testing.T) {
	none := map[[2]string]baselines.Corr{}
	// independent features: exactly the old sum(z)/sqrt(n)
	z := correlatedStouffer([]float64{2, 1, 3}, []string{"a", "b", "c"}, none)
	if math.Abs(z-6/math.Sqrt(3)) > 1e-12 {
		t.Fatalf("independent: %v", z)
	}
	// three perfectly correlated copies of one z count once
	full := map[[2]string]baselines.Corr{}
	for _, a := range []string{"a", "b", "c"} {
		for _, b := range []string{"a", "b", "c"} {
			full[[2]string{a, b}] = baselines.Corr{R: 1}
		}
	}
	if z := correlatedStouffer([]float64{2, 2, 2}, []string{"a", "b", "c"}, full); math.Abs(z-2) > 1e-12 {
		t.Fatalf("identical features must count once: %v", z)
	}
	// partial correlation lands in between
	half := map[[2]string]baselines.Corr{{"a", "b"}: {R: 0.5}, {"b", "a"}: {R: 0.5}}
	zh := correlatedStouffer([]float64{2, 2}, []string{"a", "b"}, half)
	if !(zh > 2 && zh < 4/math.Sqrt(2)) {
		t.Fatalf("r = 0.5 should sit between one feature and two independent ones: %v", zh)
	}
	// negative correlation counts as independence: the correction may only
	// ever lower the composite below the old sum(z)/sqrt(n), never raise it
	neg := map[[2]string]baselines.Corr{{"a", "b"}: {R: -0.7}, {"b", "a"}: {R: -0.7}}
	if z := correlatedStouffer([]float64{2, 2}, []string{"a", "b"}, neg); math.Abs(z-4/math.Sqrt(2)) > 1e-12 {
		t.Fatalf("negative r must read as 0: %v", z)
	}
	if correlatedStouffer(nil, nil, none) != 0 {
		t.Fatal("nothing to combine is 0")
	}
}

func TestFamiliesCollapseDuplicates(t *testing.T) {
	// The whole point of families: the three flick columns are one trait.
	f := features.FeatureFamily
	if f["flick_speed"] != f["flick_rifle"] || f["flick_speed"] != f["flick_sniper"] {
		t.Fatal("flick columns must share a family")
	}
	if f["occl_track_rate"] != f["occl_track_team"] || f["occl_track_rate"] == f["flick_speed"] {
		t.Fatal("occlusion columns share a family distinct from aim")
	}
}

func TestSuspicionCorrelationsFlipOppositeDirections(t *testing.T) {
	// reaction_ms is "low is suspicious", hs_rate "high": a raw -0.6 means
	// the two agree on suspicion.
	raw := map[[2]string]baselines.Corr{
		{"hs_rate", "reaction_ms"}:     {R: -0.6},
		{"hs_rate", "first_bullet_hs"}: {R: 0.5},
	}
	got := suspicionCorrelations(raw)
	if got[[2]string{"hs_rate", "reaction_ms"}].R != 0.6 {
		t.Fatalf("opposite directions must flip: %v", got[[2]string{"hs_rate", "reaction_ms"}].R)
	}
	if got[[2]string{"hs_rate", "first_bullet_hs"}].R != 0.5 {
		t.Fatal("same direction is unchanged")
	}
}
