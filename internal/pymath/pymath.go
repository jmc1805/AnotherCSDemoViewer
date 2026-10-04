// Package pymath reproduces the two ways Python aggregates floats that a
// naive Go loop does not: the built-in sum() and statistics.mean(). Found in
// Phase 4 of GO_MIGRATION.md, when the route-level parity differ caught a
// breakdown mean printing 33.26 against Python's 33.27.
//
//   - sum() over floats has used compensated (Neumaier) summation since
//     CPython 3.12, so `sum(vals) / len(vals)` is often one ulp away from a
//     left-to-right `total += v` - and one ulp is enough to move a value
//     across a round(x, 2) boundary. Sum is CPython's algorithm, step for
//     step.
//   - statistics.mean() sums exact fractions and converts once, so it is the
//     correctly rounded mean. Mean does the same with math/big.
//
// A leaf package (stdlib only) so the analysis packages that deliberately
// avoid importing each other can all use it. This is Risk #1 again: a
// numeric port must match the Python PRIMITIVE, not the formula.
package pymath

import (
	"math"
	"math/big"
)

// Sum is Python's sum(vals) for float items (start=0): the int start is
// added to the first item, then CPython's cs_add/cs_to_double compensated
// summation (Objects/bltinmodule.c, 3.12+).
func Sum(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	hi := 0.0 + vals[0] // int 0 + float, as PyNumber_Add does
	lo := 0.0
	for _, x := range vals[1:] {
		t := hi + x
		if math.Abs(hi) >= math.Abs(x) {
			lo += (hi - t) + x
		} else {
			lo += (x - t) + hi
		}
		hi = t
	}
	if lo != 0 && !math.IsInf(lo, 0) && !math.IsNaN(lo) {
		return hi + lo
	}
	return hi
}

// SumFunc is Sum over a mapped sequence - sum(f(v) for v in vals).
func SumFunc[T any](vals []T, f func(T) float64) float64 {
	mapped := make([]float64, len(vals))
	for i, v := range vals {
		mapped[i] = f(v)
	}
	return Sum(mapped)
}

// Mean is statistics.mean(vals) for float data: the exact rational mean,
// correctly rounded to a float. ok is false for empty input (Python raises
// StatisticsError). Non-finite inputs fall back to Sum/len.
func Mean(vals []float64) (float64, bool) {
	if len(vals) == 0 {
		return 0, false
	}
	total := new(big.Rat)
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return Sum(vals) / float64(len(vals)), true
		}
		total.Add(total, new(big.Rat).SetFloat64(v))
	}
	total.Quo(total, new(big.Rat).SetInt64(int64(len(vals))))
	f, _ := total.Float64()
	return f, true
}
