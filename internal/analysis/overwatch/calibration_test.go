package overwatch

import (
	"math"
	"math/rand"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
)

// simFamily mirrors a real family: m columns correlated at r (as featurecorr
// measured them), because correlated columns are exactly what a naive count
// of flags gets wrong.
type simFamily struct {
	name string
	m    int
	r    float64
}

var simFamilies = []simFamily{
	{"hs", 2, 0.56}, {"movement_acc", 1, 0}, {"reaction", 1, 0}, {"flick", 3, 0.3},
	{"settle", 4, 0.62}, {"settle_path", 1, 0}, {"pitch", 1, 0}, {"occlusion", 4, 0.93},
	{"info_lift", 1, 0}, {"follow", 1, 0}, {"placebo", 1, 0}, {"smoke", 1, 0}, {"wallbang", 1, 0},
}

// simPlayer scores one simulated player against fresh pools of nPool, the
// way Analyze does: an empirical p and a mid-rank p per column, families from
// the p's, Stouffer from the mid-p z's with the true correlations. shift[f]
// moves family f's columns into the suspicious direction (a cheater).
func simPlayer(rng *rand.Rand, nPool int, shift map[string]float64) famEval {
	acc := map[string]*famAcc{}
	corr := map[[2]string]baselines.Corr{}
	var zs, floor []float64
	var keys []string
	for _, f := range simFamilies {
		shared := rng.NormFloat64()
		a := &famAcc{minP: 2, maxN: nPool}
		var fkeys []string
		for c := 0; c < f.m; c++ {
			key := f.name + string(rune('a'+c))
			v := math.Sqrt(f.r)*shared + math.Sqrt(1-f.r)*rng.NormFloat64() + shift[f.name]
			extreme := 0
			for i := 0; i < nPool; i++ {
				if rng.NormFloat64() >= v {
					extreme++
				}
			}
			p := float64(1+extreme) / float64(nPool+1)
			pMid := (0.5 + float64(extreme)) / float64(nPool+1)
			a.m++
			if p < a.minP {
				a.minP, a.key = p, key
			}
			zs = append(zs, pToZ(pMid, nPool))
			floor = append(floor, pToZ(0.5/float64(nPool+1), nPool))
			keys = append(keys, key)
			fkeys = append(fkeys, key)
		}
		for _, x := range fkeys {
			for _, y := range fkeys {
				corr[[2]string{x, y}] = baselines.Corr{R: f.r, N: 1000}
			}
		}
		acc[f.name] = a
	}
	return evaluateFamilies(acc, correlatedStouffer(zs, keys, corr), correlatedStouffer(floor, keys, corr))
}

// The level's contract, checked by simulation: a clean player - drawn from
// the same distribution as the pool they are scored against - is "elevated
// or high" at most AlphaElevated of the time and "high" at most AlphaHigh.
// The old rule (>=1 family at the 99th percentile or >=2 at the 95th) fails
// this at about 35% elevated - the audit's headline finding.
//
// Run at the smallest pool the gates allow (MinBaselineForFlags) as well as a
// comfortable one: the Stouffer path uses mid-rank p, which is least exact in
// the tail of a small pool.
func TestLevelIsCalibratedUnderTheNull(t *testing.T) {
	for _, nPool := range []int{MinBaselineForFlags, 200} {
		const sims = 20000
		rng := rand.New(rand.NewSource(7))
		var elevOrHigh, high int
		for s := 0; s < sims; s++ {
			switch simPlayer(rng, nPool, nil).level() {
			case "high":
				high++
				elevOrHigh++
			case "elevated":
				elevOrHigh++
			}
		}
		rateE, rateH := float64(elevOrHigh)/sims, float64(high)/sims
		// Three binomial standard errors of slack: test the contract, not the seed.
		seE := 3 * math.Sqrt(AlphaElevated*(1-AlphaElevated)/sims)
		seH := 3 * math.Sqrt(AlphaHigh*(1-AlphaHigh)/sims)
		t.Logf("pool %d, clean players: elevated-or-high %.2f%%, high %.3f%%", nPool, 100*rateE, 100*rateH)
		if rateE > AlphaElevated+seE {
			t.Errorf("pool %d: elevated-or-high rate %.3f exceeds %.3f", nPool, rateE, AlphaElevated)
		}
		if rateH > AlphaHigh+seH {
			t.Errorf("pool %d: high rate %.4f exceeds %.4f", nPool, rateH, AlphaHigh)
		}
	}
}

// Calibration alone is easy - a rule that never flags passes it. A player
// shifted 2 SD on the three information families (a wallhack) and 1.5 SD on
// aim must be caught most of the time against a pool of 200.
func TestLevelHasPowerAgainstAShiftedPlayer(t *testing.T) {
	const sims = 2000
	rng := rand.New(rand.NewSource(11))
	shift := map[string]float64{"occlusion": 2, "follow": 2, "placebo": 2, "flick": 1.5, "settle": 1.5}
	var caught int
	for s := 0; s < sims; s++ {
		if l := simPlayer(rng, 200, shift).level(); l == "elevated" || l == "high" {
			caught++
		}
	}
	rate := float64(caught) / sims
	t.Logf("shifted player caught (elevated or high): %.1f%%", 100*rate)
	if rate < 0.5 {
		t.Errorf("power %.2f is too low - the level would miss an obvious cheat", rate)
	}
}

// A single trait, however extreme, is never "high": the second family is the
// point of "high".
func TestHighNeedsTwoFamilies(t *testing.T) {
	one := evaluateFamilies(map[string]*famAcc{
		"flick": {minP: 1e-6, m: 1, maxN: 10000, key: "flick_speed"},
		"hs":    {minP: 0.6, m: 1, maxN: 10000, key: "hs_rate"},
	}, 0, 10)
	if got := one.level(); got != "elevated" {
		t.Fatalf("one extreme family: level %q, want elevated", got)
	}
	two := evaluateFamilies(map[string]*famAcc{
		"flick": {minP: 1e-6, m: 1, maxN: 10000, key: "flick_speed"},
		"hs":    {minP: 0.01, m: 1, maxN: 10000, key: "hs_rate"},
	}, 0, 10)
	if got := two.level(); got != "high" {
		t.Fatalf("two families: level %q, want high", got)
	}
}

// With one family scored against a pool of 25, the most extreme possible
// reading (above all 25) has a Stouffer p of 0.5/26, 0.038 after the factor
// 2: "elevated" is reachable - rightly, a clean value lands there 1 time in 26
// - but "high" is not, and the floor must say so rather than the level
// silently never reaching it.
func TestFloorReportsAnUnreachableLevel(t *testing.T) {
	floorZ := pToZ(0.5/26, 25)
	ev := evaluateFamilies(map[string]*famAcc{"a": {minP: 1.0 / 26, m: 1, maxN: 25, key: "a"}}, floorZ, floorZ)
	if *ev.pFloor <= AlphaHigh || *ev.pFloor > AlphaElevated {
		t.Fatalf("floor %v should sit between %v and %v", *ev.pFloor, AlphaHigh, AlphaElevated)
	}
	if ev.level() != "elevated" {
		t.Fatalf("level %q, want elevated", ev.level())
	}
}

// Four traits each at the edge of a pool of 25 are no single extreme - the
// min-p path cannot resolve them - but together they are strong evidence, and
// the Stouffer path is what lets the level say so. With the four columns
// measured as strongly correlated, the same readings are one trait said four
// times, and the evidence must shrink.
func TestSeveralModerateTraitsCombine(t *testing.T) {
	fams := map[string]*famAcc{}
	keys := []string{"a", "b", "c", "d"}
	var zs []float64
	for _, k := range keys {
		fams[k] = &famAcc{minP: 1.0 / 26, m: 1, maxN: 25, key: k}
		zs = append(zs, pToZ(1.5/26, 25))
	}
	indep := evaluateFamilies(fams, correlatedStouffer(zs, keys, nil), 10)
	if indep.level() == "low" {
		t.Fatalf("four traits near the pool's edge should combine past 'low', pNull %v", *indep.pNull)
	}
	corr := map[[2]string]baselines.Corr{}
	for _, a := range keys {
		for _, b := range keys {
			corr[[2]string{a, b}] = baselines.Corr{R: 0.9}
		}
	}
	dup := evaluateFamilies(fams, correlatedStouffer(zs, keys, corr), 10)
	if *dup.pNull <= *indep.pNull {
		t.Fatalf("correlated traits must count for less: %v vs independent %v", *dup.pNull, *indep.pNull)
	}
}

// Unmeasured correlation inside a family reads as a duplicate, never as
// independence; across families it stays 0.
func TestSameFamilyUnmeasuredIsDuplicate(t *testing.T) {
	c := sameFamilyUnmeasuredIsDuplicate(map[[2]string]baselines.Corr{})
	if c[[2]string{"flick_speed", "flick_rifle"}].R != 1 {
		t.Fatal("two unmeasured flick columns must count as one")
	}
	if c[[2]string{"flick_speed", "hs_rate"}].R != 0 {
		t.Fatal("columns of different families are not touched")
	}
	m := sameFamilyUnmeasuredIsDuplicate(map[[2]string]baselines.Corr{
		{"flick_speed", "flick_rifle"}: {R: 0.3, N: 500},
	})
	if m[[2]string{"flick_speed", "flick_rifle"}].R != 0.3 {
		t.Fatal("a measured r is kept")
	}
}

func TestPToZIsCentredForAMedianValue(t *testing.T) {
	if z := pToZ(0.5, 1000); math.Abs(z) > 1e-9 {
		t.Fatalf("pToZ(0.5) = %v, want 0", z)
	}
	if z := pToZ(1, 99); math.IsInf(z, 0) || z >= 0 {
		t.Fatalf("pToZ(1) must be finite and negative, got %v", z)
	}
}
