// Package pymath sums and averages floats more precisely than a naive
// `total += v` loop, with the semantics of Python's sum() and
// statistics.mean():
//
//   - Sum uses compensated (Neumaier) summation, so `Sum(vals) / n` can be
//     one ulp away from a left-to-right loop - and one ulp is enough to move
//     a value across a round(x, 2) boundary (a breakdown mean printing 33.26
//     instead of 33.27).
//   - Mean sums exact fractions with math/big and converts once, so it is
//     the correctly rounded mean.
//
// Every displayed or cached mean/sum goes through here so the same input
// always prints the same digits. A leaf package (stdlib only), so the
// analysis packages, which avoid importing each other, can all use it.
package pymath

import (
	"math"
	"math/big"
)

// Sum is Python's sum(vals) for float items (start=0): the int start is
// added to the first item, then Neumaier compensated summation, step for
// step as Python 3.12+ does it.
func Sum(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	hi := 0.0 + vals[0] // start (0) + first item: turns -0.0 into 0.0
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
// correctly rounded to a float. ok is false for empty input. Non-finite
// inputs fall back to Sum/len.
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
