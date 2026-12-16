// Package stats holds generic small-sample statistics helpers: confidence
// intervals, empirical-Bayes-style shrinkage, deterministic seeding,
// rounding, and the parametric tail/random-effects models in models.go.
// Stdlib only, with no dependency on the analysis packages:
// features/baselines/overwatch import from here, never the reverse.
//
// These exist because Tier-1 features are often backed by very few events
// (a handful of sniper kills, a dozen flashes) and reporting a bare point
// estimate hides how little that number should be trusted.
//
// BootstrapCI's randomness: it draws from a local *rand.Rand seeded by the
// caller (usually with StableSeed). The same seed always reproduces the
// same intervals, which is what lets cached analysis JSON stay
// byte-identical across re-runs. The replicate stream itself is not meant
// to match any other implementation.
package stats

import (
	"hash/crc32"
	"math"
	"math/rand"
	"sort"
	"strconv"
)

// Z95 is the two-sided 95% confidence z-constant.
const Z95 = 1.959963985

// WilsonInterval is the Wilson score interval for a binomial proportion.
// Returns ok=false if n <= 0. Unlike a naive normal approximation, stays
// non-degenerate at successes=0 or successes=n.
func WilsonInterval(successes, n int, z float64) (lo, hi float64, ok bool) {
	if n <= 0 {
		return 0, 0, false
	}
	nf := float64(n)
	p := float64(successes) / nf
	denom := 1.0 + z*z/nf
	center := p + z*z/(2*nf)
	margin := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf))
	lo = math.Max(0.0, (center-margin)/denom)
	hi = math.Min(1.0, (center+margin)/denom)
	return lo, hi, true
}

// percentile is a linear-interpolation percentile over an already-sorted
// slice. The features package has its own copy so this package stays a
// dependency-free leaf; keep the two formulas identical.
func percentile(sortedVals []float64, q float64) (float64, bool) {
	if len(sortedVals) == 0 {
		return 0, false
	}
	if len(sortedVals) == 1 {
		return sortedVals[0], true
	}
	pos := float64(len(sortedVals)-1) * q
	loI := int(math.Floor(pos))
	hiI := loI + 1
	if hiI > len(sortedVals)-1 {
		hiI = len(sortedVals) - 1
	}
	frac := pos - float64(loI)
	return sortedVals[loI]*(1-frac) + sortedVals[hiI]*frac, true
}

// BootstrapCI is a percentile-method bootstrap confidence interval for an
// arbitrary statistic over values of any type T (a float, an (x, y) pair
// for a correlation, an int for a block-count sum - statFn owns
// interpretation). Resamples values with replacement nBoot times via a LOCAL
// *rand.Rand seeded with seed (never the package-level math/rand source, so
// this can't perturb anything else in the process, and the same seed gives
// the same interval). Replicates where statFn returns ok=false (a
// degenerate resample) are dropped. Returns ok=false if len(values) < 2 or
// fewer than minValid replicates survive.
//
// nBoot commonly defaults to 300 in callers, not the textbook 1000+: at
// these sample sizes (typically 5-50 events) precision is bottlenecked by
// the underlying sample, not by replicate count.
func BootstrapCI[T any](values []T, statFn func([]T) (float64, bool), nBoot int, alpha float64, seed int64, minValid int) (lo, hi float64, ok bool) {
	n := len(values)
	if n < 2 {
		return 0, 0, false
	}
	rng := rand.New(rand.NewSource(seed))
	var reps []float64
	sample := make([]T, n)
	for i := 0; i < nBoot; i++ {
		for j := 0; j < n; j++ {
			sample[j] = values[rng.Intn(n)]
		}
		if v, valid := statFn(sample); valid {
			reps = append(reps, v)
		}
	}
	if len(reps) < minValid {
		return 0, 0, false
	}
	sort.Float64s(reps)
	lo, _ = percentile(reps, alpha/2)
	hi, _ = percentile(reps, 1-alpha/2)
	return lo, hi, true
}

// ShrinkTowardPrior is empirical-Bayes-style shrinkage: weight = n / (n +
// priorN). Pulls value toward priorMean when the observation's own sample
// size n is small relative to the pseudo-count priorN, and toward the raw
// value as n grows. Pass-through (returns value unchanged) if priorMean or
// n is nil (both are optional), or n <= 0.
func ShrinkTowardPrior(value float64, n *int, priorMean *float64, priorN float64) float64 {
	if priorMean == nil || n == nil || *n <= 0 {
		return value
	}
	nf := float64(*n)
	w := nf / (nf + priorN)
	return w*value + (1-w)*(*priorMean)
}

// StableSeed is a deterministic integer seed from arbitrary string parts
// (e.g. match_id, steam_id, feature_key), so re-analyzing the same match
// reproduces byte-identical cached JSON: the CRC-32 (IEEE 802.3, the same
// as zlib.crc32) of the parts joined with "|". A caller with a non-string
// part must stringify it itself, always the same way, or the seed changes.
func StableSeed(parts ...string) uint32 {
	s := joinPipe(parts)
	return crc32.ChecksumIEEE([]byte(s))
}

func joinPipe(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "|"
		}
		out += p
	}
	return out
}

// NormalCDF is the standard normal cumulative distribution function, via the
// erf identity (Go's math package has no direct equivalent).
func NormalCDF(z float64) float64 {
	return 0.5 * (1 + math.Erf(z/math.Sqrt2))
}

// NormalQuantile is NormalCDF's inverse: the z below which a standard normal
// falls with probability p. ±Inf at p = 0 / 1, NaN outside [0, 1].
func NormalQuantile(p float64) float64 {
	return math.Sqrt2 * math.Erfinv(2*p-1)
}

// RoundHalfEven rounds x to an integer with ties to even (2.5 -> 2,
// 3.5 -> 4), Python's round(x) rule. Go's math.Round rounds ties away from
// zero, so use this, never bare math.Round, for any value used as a lookup
// key or printed.
func RoundHalfEven(x float64) float64 {
	floor := math.Floor(x)
	diff := x - floor
	switch {
	case diff < 0.5:
		return floor
	case diff > 0.5:
		return floor + 1
	default:
		if math.Mod(floor, 2) == 0 {
			return floor
		}
		return floor + 1
	}
}

// RoundTo is Python's round(x, places), exactly: the correctly rounded
// decimal of x's exact binary value, ties to even, which is what
// strconv's fixed-precision formatting computes. So round(2.675, 2) ==
// 2.67, because 2.675 is stored as 2.67499999....
//
// Do not replace it with scale, round-half-even, unscale: x*10^n is itself
// rounded before the tie test sees it, which gets ~0.6% of inputs wrong
// (round(55.135, 2) would come out 55.14 instead of 55.13).
func RoundTo(x float64, places int) float64 {
	return exactRound(x, places)
}

func exactRound(x float64, places int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || places < 0 {
		mult := math.Pow(10, float64(places))
		return RoundHalfEven(x*mult) / mult
	}
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', places, 64), 64)
	if err != nil {
		return x
	}
	return v
}
