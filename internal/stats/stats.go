// Package stats is the Go destination for analysis/stats.py, per
// GO_MIGRATION.md's Phase 1: generic small-sample statistics helpers -
// confidence intervals and empirical-Bayes-style shrinkage. Pure stdlib,
// zero dependency on the rest of analysis/ - features/baselines/overwatch
// import from here, never the reverse.
//
// These exist because Tier-1 features are often backed by very few events
// (a handful of sniper kills, a dozen flashes) and reporting a bare point
// estimate hides how little that number should be trusted.
//
// SCOPING NOTE on BootstrapCI's randomness (read before assuming more than
// this promises): Python's bootstrap_ci uses a local random.Random(seed)
// (Mersenne Twister); this package uses Go's math/rand with a local
// *rand.Rand. The two produce DIFFERENT replicate sequences from the same
// seed integer - reproducing Python's exact PRNG algorithm bit-for-bit was
// never a stated goal anywhere in GO_MIGRATION.md, only that (a) the same
// seed always reproduces the same Go output (internal determinism, what
// analysis/overwatch.py's stable_seed()-keyed caching actually needs), and
// (b) the statistical properties hold (the interval contains the true
// value, narrows with more data, etc.) - both of which this package's
// tests check directly, mirroring test/overwatch_stats_test.py's own
// assertions rather than a byte-identical replicate stream.
package stats

import (
	"hash/crc32"
	"math"
	"math/rand"
	"sort"
	"strconv"
)

// Z95 matches analysis/stats.py's Z_95 - the 95% confidence z-constant.
const Z95 = 1.959963985

// WilsonInterval is the Wilson score interval for a binomial proportion.
// Returns ok=false if n <= 0. Unlike a naive normal approximation, stays
// non-degenerate at successes=0 or successes=n. Matches
// analysis/stats.py's wilson_interval().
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
// slice. Matches analysis/stats.py's _percentile() - itself a local copy
// of analysis/features.py's _pctile so this package stays a
// zero-dependency leaf; keep the formula identical if either changes.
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
// interpretation, matching Python's duck-typed `values`). Resamples values
// with replacement nBoot times via a LOCAL *rand.Rand (never the package-
// level math/rand default source, so this can't perturb anything else in
// the process - the same reasoning as Python's local random.Random(seed)).
// Replicates where statFn returns ok=false (a degenerate resample) are
// dropped. Returns ok=false if len(values) < 2 or fewer than minValid
// replicates survive. Matches analysis/stats.py's bootstrap_ci() - see
// this file's SCOPING NOTE on what "matches" means for the RNG itself.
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
// n is nil, or n <= 0 - mirroring Python's "prior_mean is None or n is
// None or n<=0" via nilable pointers for the two optional inputs. Matches
// analysis/stats.py's shrink_toward_prior().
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
// reproduces byte-identical cached JSON. Uses CRC-32 (IEEE 802.3) - the
// same algorithm as Python's zlib.crc32, verified bit-for-bit identical
// against the real Python interpreter in stats_test.go's
// TestStableSeedCrossLanguage, not merely assumed from "both are CRC-32".
// Matches analysis/stats.py's stable_seed(), restricted to string parts
// (every real caller passes match_id/steam_id/feature_key strings; a
// caller with a non-string part must stringify it the same way Python's
// str() would before calling this, since Go has no single universal
// str()-equivalent to lean on here).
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

// NormalCDF is the standard normal cumulative distribution function, used by
// analysis/utility_rating.py's statistics.NormalDist().cdf() (Python's
// statistics module) - Go's math stdlib has no direct equivalent, so this is
// the textbook erf-based identity, per GO_MIGRATION.md's Risk #1.
func NormalCDF(z float64) float64 {
	return 0.5 * (1 + math.Erf(z/math.Sqrt2))
}

// NormalQuantile is NormalCDF's inverse: the z below which a standard normal
// falls with probability p. ±Inf at p = 0 / 1, NaN outside [0, 1].
func NormalQuantile(p float64) float64 {
	return math.Sqrt2 * math.Erfinv(2*p-1)
}

// RoundHalfEven mimics Python's round(x) round-half-to-even rule, which
// Go's math.Round (round-half-away-from-zero) does NOT implement. Ported
// from internal/matchsummary's identically-named helper (see its comment
// for the live bug this caught) so every Phase 2+ package that rounds a
// value used as a lookup key or display value can share one implementation
// instead of re-deriving it. Per GO_MIGRATION.md's Risk #1: never use bare
// math.Round for a Python-parity rounding.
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
// strconv's fixed-precision formatting computes (and what CPython's
// double_round does through dtoa). So round(2.675, 2) == 2.67, because
// 2.675 is stored as 2.67499999....
//
// It used to scale, round-half-even and unscale. That disagreed with
// Python on ~0.6% of inputs (measured over 8M values in Phase 4: e.g.
// round(55.135, 2) is 55.13 in Python and came out 55.14) because x*10^n
// is itself rounded before the tie test sees it - Risk #1 again, in every
// package that had copied the helper. internal/pyval's tests check the
// algorithm against CPython directly.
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
