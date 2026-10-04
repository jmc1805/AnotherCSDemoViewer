package stats

// Ported literally from test/overwatch_stats_test.py's stats-only sections
// (wilson_interval, bootstrap_ci, shrink_toward_prior, stable_seed). The
// feat_meta/compute_features/FEATURE_STAT_FNS sections belong to
// analysis/features.py, ported in Phase 2 - not duplicated here.

import (
	"testing"
)

func approx(t *testing.T, got, want, tol float64, msg string) {
	t.Helper()
	diff := got - want
	if diff < 0 {
		diff = -diff
	}
	if diff > tol {
		t.Errorf("%s (got %v, want ~%v +/- %v)", msg, got, want, tol)
	}
}

// ── wilson_interval ────────────────────────────────────────────────────────

func TestWilsonIntervalBounds(t *testing.T) {
	if _, _, ok := WilsonInterval(0, 0, Z95); ok {
		t.Error("n=0 -> not ok")
	}

	lo, hi, ok := WilsonInterval(0, 10, Z95)
	if !ok {
		t.Fatal("expected ok")
	}
	if lo != 0.0 {
		t.Errorf("0 successes -> lower bound 0, got %v", lo)
	}
	if !(hi > 0.0) {
		t.Errorf("0 successes -> nonzero upper bound (non-degenerate), got %v", hi)
	}

	lo, hi, _ = WilsonInterval(10, 10, Z95)
	if hi != 1.0 {
		t.Errorf("all successes -> upper bound 1, got %v", hi)
	}
	if !(lo < 1.0) {
		t.Errorf("all successes -> lower bound < 1 (non-degenerate), got %v", lo)
	}

	lo, hi, _ = WilsonInterval(50, 100, Z95)
	if !(lo < 0.5 && 0.5 < hi) {
		t.Errorf("50/100 interval should contain 0.5, got [%v, %v]", lo, hi)
	}
}

func TestWilsonIntervalShrinksWithN(t *testing.T) {
	lo1, hi1, _ := WilsonInterval(50, 100, Z95)
	lo2, hi2, _ := WilsonInterval(500, 1000, Z95)
	if !((hi2 - lo2) < (hi1 - lo1)) {
		t.Error("interval should narrow as n grows at same proportion")
	}
}

func TestWilsonIntervalContainsPointEstimate(t *testing.T) {
	cases := []struct{ succ, n int }{{1, 5}, {3, 20}, {19, 20}, {0, 3}}
	for _, c := range cases {
		lo, hi, _ := WilsonInterval(c.succ, c.n, Z95)
		p := float64(c.succ) / float64(c.n)
		if !(lo <= p && p <= hi) {
			t.Errorf("interval [%v,%v] should contain p=%v for (%d,%d)", lo, hi, p, c.succ, c.n)
		}
	}
}

// ── bootstrap_ci ───────────────────────────────────────────────────────────

func mean(sample []float64) (float64, bool) {
	if len(sample) == 0 {
		return 0, false
	}
	sum := 0.0
	for _, v := range sample {
		sum += v
	}
	return sum / float64(len(sample)), true
}

func TestBootstrapCIRecoversMean(t *testing.T) {
	var values []float64
	for i := 0; i < 40; i++ {
		values = append(values, 10.0)
	}
	for i := 0; i < 10; i++ {
		values = append(values, 20.0)
	}
	trueMean := 0.0
	for _, v := range values {
		trueMean += v
	}
	trueMean /= float64(len(values))

	lo, hi, ok := BootstrapCI(values, mean, 500, 0.05, 42, 20)
	if !ok {
		t.Fatal("expected ok")
	}
	if !(lo <= trueMean && trueMean <= hi) {
		t.Errorf("bootstrap CI [%v,%v] should contain true mean %v", lo, hi, trueMean)
	}
	if !((hi - lo) < 5.0) {
		t.Errorf("bootstrap CI should be reasonably tight, got width %v", hi-lo)
	}
}

func TestBootstrapCIDeterministicSeed(t *testing.T) {
	// Non-integer, non-uniformly-spaced values (unlike the Python oracle's
	// plain {1..7}): with only 7 integers and nBoot=200, the resampled
	// mean has just 43 distinct possible values, and this package
	// deliberately uses Go's math/rand rather than reproducing Python's
	// Mersenne Twister bit-for-bit (see this package's doc comment) - so
	// two arbitrary seeds landing on the exact same 2.5th/97.5th
	// percentile value by coincidence is a real, observed risk (caught
	// live: seeds 7 and 99 tied on {1..7}), not a hypothetical one.
	// Fractional values give the resampled mean's distribution enough
	// distinct outcomes that an exact tie across two different seeds is
	// vanishingly unlikely, which is all this test is actually checking -
	// that the seed is wired in at all, not a specific pair of seed
	// values (those never had cross-language significance to begin with).
	values := []float64{1.1, 2.3, 3.7, 4.2, 5.9, 6.1, 7.8}
	loA, hiA, _ := BootstrapCI(values, mean, 200, 0.05, 7, 20)
	loB, hiB, _ := BootstrapCI(values, mean, 200, 0.05, 7, 20)
	if loA != loB || hiA != hiB {
		t.Errorf("same seed should give identical bootstrap CI: (%v,%v) vs (%v,%v)", loA, hiA, loB, hiB)
	}
	loC, hiC, _ := BootstrapCI(values, mean, 200, 0.05, 99, 20)
	if loA == loC && hiA == hiC {
		t.Error("different seed should give a different bootstrap CI")
	}
}

func TestBootstrapCIDegenerateInputs(t *testing.T) {
	if _, _, ok := BootstrapCI([]float64{}, mean, 300, 0.05, 1, 20); ok {
		t.Error("empty values -> not ok")
	}
	if _, _, ok := BootstrapCI([]float64{5.0}, mean, 300, 0.05, 1, 20); ok {
		t.Error("single value -> not ok")
	}
}

func TestBootstrapCIDropsNoneReplicates(t *testing.T) {
	flaky := func(sample []float64) (float64, bool) {
		first := sample[0]
		allSame := true
		for _, v := range sample {
			if v != first {
				allSame = false
				break
			}
		}
		if allSame {
			return 0, false
		}
		return mean(sample)
	}

	values := []float64{1, 2, 3, 4, 5}
	_, _, ok := BootstrapCI(values, flaky, 300, 0.05, 1, 20)
	if !ok {
		t.Error("enough valid replicates should survive with varied input")
	}

	homogeneous := []float64{7, 7, 7, 7}
	_, _, ok2 := BootstrapCI(homogeneous, flaky, 50, 0.05, 1, 20)
	if ok2 {
		t.Error("every replicate degenerate -> not ok (not enough valid reps)")
	}
}

// ── shrink_toward_prior ────────────────────────────────────────────────────

func intp(n int) *int         { return &n }
func f64p(f float64) *float64 { return &f }

func TestShrinkTowardPrior(t *testing.T) {
	heavilyShrunk := ShrinkTowardPrior(100, intp(1), f64p(10), 50)
	if !(heavilyShrunk < 20) {
		t.Errorf("tiny n should pull value near prior_mean, got %v", heavilyShrunk)
	}

	barelyShrunk := ShrinkTowardPrior(100, intp(10000), f64p(10), 50)
	approx(t, barelyShrunk, 100, 1.0, "huge n should stay near raw value")

	if got := ShrinkTowardPrior(100, intp(5), nil, 50); got != 100 {
		t.Errorf("prior_mean=nil -> pass-through, got %v", got)
	}
	if got := ShrinkTowardPrior(100, nil, f64p(10), 50); got != 100 {
		t.Errorf("n=nil -> pass-through, got %v", got)
	}
	if got := ShrinkTowardPrior(100, intp(0), f64p(10), 50); got != 100 {
		t.Errorf("n=0 -> pass-through, got %v", got)
	}

	v1 := ShrinkTowardPrior(100, intp(1), f64p(10), 50)
	v2 := ShrinkTowardPrior(100, intp(10), f64p(10), 50)
	v3 := ShrinkTowardPrior(100, intp(100), f64p(10), 50)
	if !(v1 < v2 && v2 < v3) {
		t.Errorf("shrinkage should be monotonic in n: %v < %v < %v", v1, v2, v3)
	}
}

// ── stable_seed ────────────────────────────────────────────────────────────

func TestStableSeed(t *testing.T) {
	a := StableSeed("match1", "steam1", "hs_rate")
	b := StableSeed("match1", "steam1", "hs_rate")
	if a != b {
		t.Errorf("same inputs should give the same seed: %d vs %d", a, b)
	}
	c := StableSeed("match1", "steam1", "flick_speed")
	if a == c {
		t.Error("different feature_key should give a different seed")
	}
}

// TestStableSeedCrossLanguage verifies Go's crc32.ChecksumIEEE agrees with
// Python's zlib.crc32 bit-for-bit on the same input string - GO_MIGRATION.md's
// risk register #6, "believed yes, but must be proven with a checked-in
// cross-language test vector before any derived seed is trusted." The vector
// below is that checked-in proof: each value is what CPython 3.13's
// zlib.crc32("|".join(parts).encode("utf-8")) returned, recorded when the
// Python implementation was retired.
func TestStableSeedCrossLanguage(t *testing.T) {
	cases := []struct {
		parts []string
		want  uint32
	}{
		{[]string{"match1", "steam1", "hs_rate"}, 2400724694},
		{[]string{"match1", "steam1", "flick_speed"}, 3649251072},
		{[]string{"pool", "76561198000000000", "avg_blind_time_per_flash"}, 1409994299},
		{[]string{""}, 0},
		{[]string{"a", "", "b"}, 3741575360},
	}
	for _, c := range cases {
		if got := StableSeed(c.parts...); got != c.want {
			t.Errorf("StableSeed(%v) = %d, python zlib.crc32 gave %d", c.parts, got, c.want)
		}
	}
}
