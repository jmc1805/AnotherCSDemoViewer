package stats

// Parametric pieces behind the Overwatch scoring (internal/analysis/baselines)
// and its cross-match rollup (internal/webserver's dashboard). Each one exists
// because an empirical answer alone could not say something the level needs:
//
//   - BetaBinomialTail: a count of k successes in n trials (headshots in n
//     kills) scored against a population whose true rates vary. An empirical
//     percentile of k/n compares players with 15 kills against players with
//     60 as if their rates were equally precise, and cannot go past 1/(n+1).
//   - GPDTail: a continuous value beyond the last few pool samples. A pool of
//     n players cannot say anything rarer than 1/(n+1) on its own, which made
//     a single extreme trait undetectable at any corpus size this app sees.
//   - RandomEffects: a player's average over m matches. Their matches are not
//     independent draws - a stable style persists - so the spread of an
//     m-match mean is between + within/m, not 1/m.

import (
	"math"
	"sort"
)

// BetaBinomialTail is the one-sided tail of k under BetaBinomial(n, a, b):
// P(X >= k) when upper, P(X <= k) otherwise, and the mid-p version that
// counts P(X = k) half (what a Stouffer sum needs - the plain tail puts a
// tie-heavy feature's common value at p ~ 1). ok is false for unusable
// parameters.
func BetaBinomialTail(k, n int, a, b float64, upper bool) (p, mid float64, ok bool) {
	if n < 0 || k < 0 || k > n || !(a > 0) || !(b > 0) {
		return 0, 0, false
	}
	lb := lbeta(a, b)
	pmf := func(j int) float64 {
		lc := lgamma(float64(n)+1) - lgamma(float64(j)+1) - lgamma(float64(n-j)+1)
		return math.Exp(lc + lbeta(float64(j)+a, float64(n-j)+b) - lb)
	}
	var tail, eq float64
	for j := 0; j <= n; j++ {
		in := j >= k
		if !upper {
			in = j <= k
		}
		if !in {
			continue
		}
		pj := pmf(j)
		tail += pj
		if j == k {
			eq = pj
		}
	}
	tail = math.Min(1, tail)
	return tail, math.Max(0, tail-0.5*eq), true
}

func lgamma(x float64) float64 {
	v, _ := math.Lgamma(x)
	return v
}

func lbeta(a, b float64) float64 { return lgamma(a) + lgamma(b) - lgamma(a+b) }

// GPD is a generalised Pareto tail fitted to the exceedances over a threshold:
// P(T > u + y | T > u) = (1 + Xi*y/Sigma)^(-1/Xi), exp(-y/Sigma) at Xi = 0.
type GPD struct {
	Xi, Sigma float64
}

// GPD shape bounds. A NEGATIVE shape is a bounded tail: past its endpoint
// every value gets p = 0, so one fit on ~20 points could declare any value
// beyond the pool impossible for a clean player. Clamping at 0 (exponential)
// is the conservative side. The upper bound keeps the mean finite, and the
// fit stable on a handful of points.
const (
	gpdXiMin = 0.0
	gpdXiMax = 0.5
)

// FitGPD fits a GPD to weighted exceedances y > 0 by probability-weighted
// moments (Hosking & Wallis 1987) - closed form, and better behaved than
// maximum likelihood on the 10-40 points a local pool's tail holds. The
// shape is clamped to [0, 0.5] (see gpdXiMin) and the scale then set so the
// fitted mean equals the weighted mean excess. ok is false for an empty or
// degenerate tail.
func FitGPD(y, w []float64) (GPD, bool) {
	if len(y) < 2 || len(y) != len(w) {
		return GPD{}, false
	}
	idx := make([]int, len(y))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool { return y[idx[i]] < y[idx[j]] })
	var W float64
	for _, wi := range w {
		W += wi
	}
	if !(W > 0) {
		return GPD{}, false
	}
	var a0, a1, cum float64
	for _, i := range idx {
		pp := (cum + 0.5*w[i]) / W // weighted plotting position
		cum += w[i]
		a0 += w[i] * y[i]
		a1 += w[i] * (1 - pp) * y[i]
	}
	a0 /= W
	a1 /= W
	if !(a0 > 0) {
		return GPD{}, false
	}
	xi := gpdXiMin
	if d := a0 - 2*a1; d > 0 {
		xi = 2 - a0/d
	}
	xi = math.Min(gpdXiMax, math.Max(gpdXiMin, xi))
	// Predictive, not plug-in: a tail read off k points and then used as if
	// exact is anti-conservative far out, because the fitted scale's error is
	// convex in the survival - under the null the plug-in fit flagged up to
	// 2x alpha at alpha = 0.002. For an exponential tail with k
	// exceedances the exact predictive distribution of the next one is a GPD
	// with shape 1/k at the same scale (Lomax), so 1/k (k the weights'
	// effective count) is added to the shape.
	var sw2 float64
	for _, wi := range w {
		sw2 += wi * wi
	}
	kEff := W * W / sw2
	return GPD{Xi: xi + 1/kEff, Sigma: a0 * (1 - xi)}, true
}

// Survival is P(Y > y) for an exceedance y >= 0.
func (g GPD) Survival(y float64) float64 {
	if y <= 0 {
		return 1
	}
	if g.Xi < 1e-9 {
		return math.Exp(-y / g.Sigma)
	}
	return math.Pow(1+g.Xi*y/g.Sigma, -1/g.Xi)
}

// RandomEffects is the one-way random-effects model y_gj = Mean + u_g + e_gj
// with Var(u) = Between and Var(e) = Within, fitted by the unbalanced ANOVA
// (method-of-moments) estimator. Here a group is a player and y a per-match
// suspicion z: Between is how much of a feature is the player's stable style.
type RandomEffects struct {
	Mean, Between, Within float64
	Groups, N             int
}

// FitRandomEffects needs at least two groups and more observations than
// groups (some group with two or more values); ok is false otherwise.
// Between is floored at 0, as the ANOVA estimator can go negative.
func FitRandomEffects(groups [][]float64) (RandomEffects, bool) {
	var re RandomEffects
	var sum, sumSqM float64
	for _, g := range groups {
		if len(g) == 0 {
			continue
		}
		re.Groups++
		re.N += len(g)
		sumSqM += float64(len(g) * len(g))
		for _, v := range g {
			sum += v
		}
	}
	if re.Groups < 2 || re.N <= re.Groups {
		return re, false
	}
	re.Mean = sum / float64(re.N)
	var ssb, ssw float64
	for _, g := range groups {
		if len(g) == 0 {
			continue
		}
		var m float64
		for _, v := range g {
			m += v
		}
		m /= float64(len(g))
		ssb += float64(len(g)) * (m - re.Mean) * (m - re.Mean)
		for _, v := range g {
			ssw += (v - m) * (v - m)
		}
	}
	msb := ssb / float64(re.Groups-1)
	re.Within = ssw / float64(re.N-re.Groups)
	m0 := (float64(re.N) - sumSqM/float64(re.N)) / float64(re.Groups-1)
	re.Between = math.Max(0, (msb-re.Within)/m0)
	return re, true
}

// GroupZ is how far one group's mean sits from the population mean, in units
// of what an m-observation mean of a typical group spreads by:
// (mean - Mean) / sqrt(Between + Within/m). Under the model this is N(0, 1)
// for a group drawn from the population, whatever m is - so a stable style
// (large Between) does not become stronger evidence just by being seen more
// often, which a count of repeated flags assumed it would.
func (re RandomEffects) GroupZ(vals []float64) (float64, bool) {
	m := len(vals)
	v := re.Between + re.Within/float64(max(m, 1))
	if m == 0 || !(v > 0) {
		return 0, false
	}
	var s float64
	for _, x := range vals {
		s += x
	}
	return (s/float64(m) - re.Mean) / math.Sqrt(v), true
}

// ICC is Between / (Between + Within): the share of a feature's spread that
// is the player rather than the match.
func (re RandomEffects) ICC() float64 {
	t := re.Between + re.Within
	if !(t > 0) {
		return 0
	}
	return re.Between / t
}
