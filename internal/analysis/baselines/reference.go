package baselines

// The reference distribution a value is scored against.
//
// Why not just the band cascade (exact band -> Premier sibling -> mode ->
// everything, see Store.pool): on a store of a few dozen matches
//
//   - rank conditioning is mostly off: bands hold 5-10 samples each, so
//     every one falls back to the whole mode or to everything - the "global
//     baselines just flag good players" mistake banding exists to prevent;
//   - a few players are most of the pool (the corpus owner and their team
//     can hold 30% of the samples), and a percentile treats every sample as
//     a separate person;
//   - the scored player sits in their own pool through their other matches.
//
// What scores a value:
//
//  1. Every sample the Query keeps, from every band, each weighted by
//     1/(that player's sample count): every PERSON counts once, so the pool
//     size that matters - N in Scored - is players, not samples.
//  2. A location-scale model by mode and skill: within each mode (Premier,
//     Competitive, Wingman, FACEIT, other server, unbanded Valve), a
//     weighted intercept plus a slope on the skill ordinal of the band, and a
//     residual spread. A thin mode's intercept, slope and spread are shrunk
//     toward the whole store's by refPriorPlayers, so 5 Global Elite samples
//     borrow the Competitive slope instead of being their own pool. Every
//     sample becomes a standardised residual r, and so does the value scored.
//  3. The weighted empirical p of r against the pool's r, and beyond the last
//     few pool players a generalised Pareto tail (stats.FitGPD) - so a value
//     past the whole pool gets a p below 1/(n+1) instead of stopping there.
//     ScoreCount scores a count of successes in trials (headshots in kills)
//     with a beta-binomial instead, which knows how much a 15-kill rate is
//     worth next to a 60-kill one.

import (
	"math"
	"sort"

	"github.com/cs2viewer/demoinfocs/internal/stats"
)

const (
	// refPriorPlayers is how many players' worth of weight the whole store's
	// intercept, slope and spread count for inside one mode. A mode with 5
	// players is mostly the store; one with 130 is mostly itself.
	refPriorPlayers = 10.0

	// tailQuantile: the GPD is fitted to the pool above this weighted
	// quantile of the suspicious-direction residual.
	tailQuantile = 0.9
	// tailMinPlayers: a tail needs at least this many players' weight above
	// the threshold to be fitted at all; below it the column stays empirical
	// (and its floor stays 1/(n+1)).
	tailMinPlayers = 10.0
	// tailHandover: the empirical p is used while at least this many players
	// are at least as extreme as the value; past that the fitted tail takes
	// over. Inside the pool the data speak for themselves; the model only
	// says what the pool is too small to say.
	tailHandover = 5.0

	// bbMinPlayers: ScoreCount needs this many players with stored trials to
	// fit the beta-binomial; below it the count is scored as a plain value.
	bbMinPlayers = 20.0
)

// skillOf places a band on (mode, skill ordinal). ranked is false for the
// unranked pools (faceit, other_server, unbanded, the cheater store's "all")
// and for a skill-group key outside every tier.
func skillOf(band string) (mode string, s float64, ranked bool) {
	for i, k := range premierBandKeys {
		if k == band {
			return "premier", float64(i), true
		}
	}
	for _, prefix := range []string{"mm_", "wingman_"} {
		if !hasPrefix(band, prefix) {
			continue
		}
		mode = prefix[:len(prefix)-1]
		rest := band[len(prefix):]
		for i, t := range skillTiers {
			if t.name == rest {
				return mode, float64(i), true
			}
		}
		// A legacy per-group key ("mm_12") folds into its tier.
		n := 0
		for _, c := range rest {
			if c < '0' || c > '9' {
				return mode, 0, false
			}
			n = n*10 + int(c-'0')
		}
		for i, t := range skillTiers {
			if n >= t.lo && n < t.hi {
				return mode, float64(i), true
			}
		}
		return mode, 0, false
	}
	return band, 0, false
}

type refSample struct {
	sample
	mode   string
	s      float64
	ranked bool
	w      float64 // 1 / (this player's samples in the pool)
	r      float64 // standardised residual
}

type modeFit struct {
	a, b, sBar, sigma float64
}

// locScale is the fitted location-scale model of one feature.
type locScale struct {
	modes          map[string]modeFit
	globalMean     float64
	globalSlope    float64
	globalSigma    float64
	hasGlobalSlope bool
}

func (ls *locScale) fit(mode string) modeFit {
	if f, ok := ls.modes[mode]; ok {
		return f
	}
	return modeFit{a: ls.globalMean, sigma: ls.globalSigma}
}

func (ls *locScale) mu(mode string, s float64, ranked bool) float64 {
	f := ls.fit(mode)
	if !ranked {
		return f.a
	}
	return f.a + f.b*(s-f.sBar)
}

func (ls *locScale) standardise(v float64, mode string, s float64, ranked bool) float64 {
	return (v - ls.mu(mode, s, ranked)) / ls.fit(mode).sigma
}

// Ref is one feature's reference distribution under one Query.
type Ref struct {
	samples []refSample
	W       float64 // total weight = distinct players
	ls      locScale
	// tails, by direction, built lazily
	tails map[string]*refTail
	// bounds: the pool's smallest and largest raw value, when several
	// samples share it, and the one residual every such sample gets.
	bounds []boundTie
}

// boundTie is a censoring point: a raw value at the edge of the pool that
// many samples share - the 0 of a mostly-zero feature (89% of
// blind_kill_rate, 94% of occl_follow), a 100% rate. Standardising a 0 by
// mode would give each mode's zeros a different residual, inventing an order
// among values that are equal: the zeros of two unrelated zero-heavy features
// then line up by mode (measured: occl_follow vs blind_kill_rate read r =
// +0.65 against a raw co-occurrence at chance), and a zero-holder in the
// mode where 0 standardises highest gets a mid-p near the top of the pool's
// zeros, a positive z in the Stouffer sum. So every sample at a shared edge
// value gets the group's weighted-mean residual, and a scored value equal to
// it does too. Interior ties (a tick-quantised reaction time) are left alone:
// collapsing those would remove the mode and skill adjustment entirely.
type boundTie struct {
	v, r float64
}

// rOf is the residual a raw value is compared on: the shared one at an edge
// tie, else its standardised residual.
func (ref *Ref) rOf(v float64, mode string, s float64, ranked bool) float64 {
	for _, b := range ref.bounds {
		if v == b.v {
			return b.r
		}
	}
	return ref.ls.standardise(v, mode, s, ranked)
}

type refTail struct {
	ok  bool
	u   float64 // threshold on the oriented residual
	pU  float64 // (1 + weight above u) / (1 + W)
	gpd stats.GPD
}

// buildRef collects the samples q keeps for feature (every band) and fits the
// location-scale model. Callers must hold storeMu.
func (s *Store) buildRef(feature string, q Query) *Ref {
	data := s.load()
	feat := data.Samples[feature]
	ref := &Ref{tails: map[string]*refTail{}}
	count := map[string]int{}
	for _, b := range data.bands(feature) {
		mode, sk, ranked := skillOf(b)
		for _, sm := range feat[b] {
			if !q.keeps(sm) {
				continue
			}
			ref.samples = append(ref.samples, refSample{sample: sm, mode: mode, s: sk, ranked: ranked})
			count[sm.P]++
		}
	}
	for i := range ref.samples {
		ref.samples[i].w = 1 / float64(count[ref.samples[i].P])
	}
	ref.W = float64(len(count))
	ref.ls = fitLocScale(ref.samples, func(rs refSample) float64 { return rs.V })
	for i := range ref.samples {
		rs := &ref.samples[i]
		rs.r = ref.ls.standardise(rs.V, rs.mode, rs.s, rs.ranked)
	}
	if len(ref.samples) > 0 {
		lo, hi := ref.samples[0].V, ref.samples[0].V
		for _, rs := range ref.samples {
			lo, hi = math.Min(lo, rs.V), math.Max(hi, rs.V)
		}
		for _, edge := range []float64{lo, hi} {
			var n int
			var w, wr float64
			for _, rs := range ref.samples {
				if rs.V == edge {
					n++
					w += rs.w
					wr += rs.w * rs.r
				}
			}
			if n < 2 || (len(ref.bounds) == 1 && ref.bounds[0].v == edge) {
				continue
			}
			b := boundTie{v: edge, r: wr / w}
			ref.bounds = append(ref.bounds, b)
			for i := range ref.samples {
				if ref.samples[i].V == edge {
					ref.samples[i].r = b.r
				}
			}
		}
	}
	return ref
}

// fitLocScale fits the per-mode intercept, slope and spread of val, each
// shrunk toward the whole pool's by refPriorPlayers.
func fitLocScale(samples []refSample, val func(refSample) float64) locScale {
	ls := locScale{modes: map[string]modeFit{}}
	var W, sum float64
	for _, rs := range samples {
		W += rs.w
		sum += rs.w * val(rs)
	}
	if W == 0 {
		ls.globalSigma = 1
		return ls
	}
	ls.globalMean = sum / W

	byMode := map[string][]refSample{}
	var modes []string
	for _, rs := range samples {
		if _, ok := byMode[rs.mode]; !ok {
			modes = append(modes, rs.mode)
		}
		byMode[rs.mode] = append(byMode[rs.mode], rs)
	}
	sort.Strings(modes)

	// The whole store's slope: pooled within-mode, over ranked samples only,
	// so the gap between two modes' levels is not read as a skill effect.
	slopeOf := func(rs []refSample) (b, sBar, n float64, ok bool) {
		var w, ws, wv float64
		for _, x := range rs {
			if x.ranked {
				w += x.w
				ws += x.w * x.s
				wv += x.w * val(x)
			}
		}
		if w == 0 {
			return 0, 0, 0, false
		}
		sBar = ws / w
		vBar := wv / w
		var sxy, sxx float64
		for _, x := range rs {
			if x.ranked {
				sxy += x.w * (x.s - sBar) * (val(x) - vBar)
				sxx += x.w * (x.s - sBar) * (x.s - sBar)
			}
		}
		if sxx <= 1e-12 {
			return 0, sBar, w, false
		}
		return sxy / sxx, sBar, w, true
	}
	var gsxy, gsxx, gw float64
	for _, m := range modes {
		rs := byMode[m]
		_, sBar, _, ok := slopeOf(rs)
		if !ok {
			continue
		}
		var wv, w float64
		for _, x := range rs {
			if x.ranked {
				wv += x.w * val(x)
				w += x.w
			}
		}
		vBar := wv / w
		for _, x := range rs {
			if x.ranked {
				gsxy += x.w * (x.s - sBar) * (val(x) - vBar)
				gsxx += x.w * (x.s - sBar) * (x.s - sBar)
				gw += x.w
			}
		}
	}
	if gsxx > 1e-12 {
		ls.globalSlope = gsxy / gsxx * gw / (gw + refPriorPlayers)
		ls.hasGlobalSlope = true
	}

	for _, m := range modes {
		rs := byMode[m]
		var w, wv float64
		for _, x := range rs {
			w += x.w
			wv += x.w * val(x)
		}
		f := modeFit{a: (wv + refPriorPlayers*ls.globalMean) / (w + refPriorPlayers)}
		if b, sBar, nr, ok := slopeOf(rs); ok {
			f.b = (nr*b + refPriorPlayers*ls.globalSlope) / (nr + refPriorPlayers)
			f.sBar = sBar
		} else if _, sBar, nr, _ := slopeOf(rs); nr > 0 {
			f.b, f.sBar = ls.globalSlope, sBar
		}
		ls.modes[m] = f
	}

	// Spread: the residual variance per mode, shrunk toward the store's.
	var gss float64
	modeSS := map[string][2]float64{}
	for _, rs := range samples {
		f := ls.modes[rs.mode]
		mu := f.a
		if rs.ranked {
			mu += f.b * (rs.s - f.sBar)
		}
		e := val(rs) - mu
		gss += rs.w * e * e
		c := modeSS[rs.mode]
		c[0] += rs.w
		c[1] += rs.w * e * e
		modeSS[rs.mode] = c
	}
	gVar := gss / W
	ls.globalSigma = math.Sqrt(gVar)
	if ls.globalSigma <= 1e-12 {
		ls.globalSigma = 1
	}
	for m, c := range modeSS {
		f := ls.modes[m]
		v := (c[1] + refPriorPlayers*gVar) / (c[0] + refPriorPlayers)
		f.sigma = math.Sqrt(v)
		if f.sigma <= 1e-12 {
			f.sigma = ls.globalSigma
		}
		ls.modes[m] = f
	}
	return ls
}

// oriented turns a residual into "larger is more suspicious".
func oriented(r float64, direction string) float64 {
	if direction == "high" {
		return r
	}
	return -r
}

// tail fits (once per direction) the GPD above the tailQuantile of the
// oriented residual.
func (ref *Ref) tail(direction string) *refTail {
	if t, ok := ref.tails[direction]; ok {
		return t
	}
	t := &refTail{}
	ref.tails[direction] = t
	if ref.W == 0 {
		return t
	}
	type tw struct{ t, w float64 }
	xs := make([]tw, len(ref.samples))
	for i, rs := range ref.samples {
		xs[i] = tw{oriented(rs.r, direction), rs.w}
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i].t < xs[j].t })
	var cum float64
	u := xs[len(xs)-1].t
	for _, x := range xs {
		cum += x.w
		if cum >= tailQuantile*ref.W {
			u = x.t
			break
		}
	}
	var ys, ws []float64
	var above float64
	for _, x := range xs {
		if x.t > u {
			ys = append(ys, x.t-u)
			ws = append(ws, x.w)
			above += x.w
		}
	}
	if above < tailMinPlayers {
		return t
	}
	g, ok := stats.FitGPD(ys, ws)
	if !ok {
		return t
	}
	t.ok, t.u, t.pU, t.gpd = true, u, (1+above)/(1+ref.W), g
	return t
}

// scoreR scores a standardised residual against the pool's.
func (ref *Ref) scoreR(r float64, direction string) Scored {
	out := Scored{N: int(math.Round(ref.W)), NSamples: len(ref.samples), Model: ModelEmpirical}
	if ref.W < MinSamplesForPct {
		return out
	}
	t := oriented(r, direction)
	var extreme, eq float64
	for _, rs := range ref.samples {
		ti := oriented(rs.r, direction)
		if ti >= t {
			extreme += rs.w
		}
		if ti == t {
			eq += rs.w
		}
	}
	pct := 100 * (ref.W - extreme + 0.5*eq) / ref.W
	p := (1 + extreme) / (1 + ref.W)
	pMid := (0.5 + extreme - 0.5*eq) / (1 + ref.W)
	out.Floor = 1 / (1 + ref.W)
	if tl := ref.tail(direction); tl.ok {
		out.Floor = 0
		if t > tl.u && extreme < tailHandover {
			p = tl.pU * tl.gpd.Survival(t-tl.u)
			pMid = p
			out.Model = ModelTail
		}
	}
	out.Pct, out.P, out.PMid = &pct, &p, &pMid
	return out
}

// Model names which method produced a Scored's p.
const (
	ModelEmpirical    = "empirical"
	ModelTail         = "tail"
	ModelBetaBinomial = "betabinomial"
)

// Score reads value against the reference for feature under q. band is the
// scored player's band: it sets the mode and skill the value is standardised
// at, not which samples are read.
//
// P is the one-sided p in the suspicious direction. Inside the pool it is the
// weighted permutation p, (1 + players at least as extreme) / (1 + players),
// valid when the value and the pool are exchangeable - what leaving the
// current match AND the scored player out provides. Beyond the last
// tailHandover players it is the fitted tail's. Pct is the weighted mid-rank
// percentile, for display.
func (s *Store) Score(feature, band string, value float64, direction string, q Query) Scored {
	storeMu.Lock()
	ref := s.buildRef(feature, q)
	storeMu.Unlock()
	mode, sk, ranked := skillOf(band)
	sc := ref.scoreR(ref.rOf(value, mode, sk, ranked), direction)
	if sc.P != nil {
		m := ref.ls.mu(mode, sk, ranked)
		sc.Mean = &m
	}
	return sc
}

// ScoreShrunk is Score for a value pulled toward the expected value at the
// player's mode and skill by n/(n+priorN) first, so a value resting on a
// handful of events stops reaching the tail on noise alone. nEvents nil means
// no shrinkage. Returns the shrunk value alongside the score.
//
// The reported P (and PMid) is the LARGER of the raw and shrunk readings:
// shrinkage may only ever make a player look less suspicious. Shrinking a
// zero on a mostly-zero feature toward its mean moves it UP into the tail -
// 11.8% of clean players read p <= 0.05 on blind_kill_rate when the shrunk p
// was used alone.
func (s *Store) ScoreShrunk(feature, band string, value float64, nEvents *int, priorN float64, direction string, q Query) (Scored, float64) {
	storeMu.Lock()
	ref := s.buildRef(feature, q)
	storeMu.Unlock()
	mode, sk, ranked := skillOf(band)
	raw := ref.scoreR(ref.rOf(value, mode, sk, ranked), direction)
	m := ref.ls.mu(mode, sk, ranked)
	if raw.P != nil {
		raw.Mean = &m
	}
	if raw.P == nil || nEvents == nil || *nEvents <= 0 {
		return raw, value
	}
	w := float64(*nEvents) / (float64(*nEvents) + priorN)
	shrunk := w*value + (1-w)*m
	sc := ref.scoreR(ref.rOf(shrunk, mode, sk, ranked), direction)
	sc.Mean = &m
	if *raw.P > *sc.P {
		sc.P = raw.P
		sc.Model = raw.Model
	}
	if *raw.PMid > *sc.PMid {
		sc.PMid = raw.PMid
	}
	return sc, shrunk
}

// ScoreCount scores k successes in n trials - a feature stored as
// scale*k/n (scale 100 for a percentage) with its trials in the sample's
// N - against a beta-binomial population.
//
// The population's true rates are Beta(mu*phi, (1-mu)*phi): mu is the
// location-scale model's expected rate at the player's mode and skill, and
// phi is fitted by moments - the spread of observed rates minus the part
// binomial noise explains at each sample's own n. The p is then exact for
// this player's n: 3 headshots out of 3 kills is unremarkable, 30 out of 30
// is not, which a percentile of k/n cannot tell apart. And it has no floor.
//
// Use it only where the trials are close to independent (kills, engagements);
// a count over autocorrelated trials (hits inside one spray, frames) would
// understate the noise and overstate the evidence. With fewer than
// bbMinPlayers stored trial counts it falls back to Score on the rate.
// Pct is the plain weighted percentile of the rate, for display.
func (s *Store) ScoreCount(feature, band string, k, n int, scale float64, direction string, q Query) Scored {
	storeMu.Lock()
	ref := s.buildRef(feature, q)
	storeMu.Unlock()
	mode, sk, ranked := skillOf(band)
	value := 0.0
	if n > 0 {
		value = scale * float64(k) / float64(n)
	}
	sc := ref.scoreR(ref.rOf(value, mode, sk, ranked), direction)
	if sc.P == nil || n <= 0 {
		return sc
	}
	var counted []refSample
	players := map[string]bool{}
	for _, rs := range ref.samples {
		if rs.N > 0 {
			counted = append(counted, rs)
			players[rs.P] = true
		}
	}
	if float64(len(players)) < bbMinPlayers {
		return sc
	}
	// Reweight among the samples that carry trials.
	cnt := map[string]int{}
	for _, rs := range counted {
		cnt[rs.P]++
	}
	for i := range counted {
		counted[i].w = 1 / float64(cnt[counted[i].P])
	}
	rate := func(rs refSample) float64 { return rs.V / scale }
	ls := fitLocScale(counted, rate)
	var W, obsVar, binVar, muBar float64
	for _, rs := range counted {
		mu := clampRate(ls.mu(rs.mode, rs.s, rs.ranked))
		e := rate(rs) - mu
		W += rs.w
		obsVar += rs.w * e * e
		binVar += rs.w * mu * (1 - mu) / float64(rs.N)
		muBar += rs.w * mu
	}
	obsVar /= W
	binVar /= W
	muBar /= W
	tau2 := math.Max(obsVar-binVar, 1e-6)
	phi := math.Min(1e6, math.Max(1, muBar*(1-muBar)/tau2-1))
	mu := clampRate(ls.mu(mode, sk, ranked))
	p, mid, ok := stats.BetaBinomialTail(k, n, mu*phi, (1-mu)*phi, direction == "high")
	if !ok {
		return sc
	}
	sc.P, sc.PMid = &p, &mid
	m := scale * mu
	sc.Mean = &m
	sc.Floor = 0
	sc.Model = ModelBetaBinomial
	return sc
}

func clampRate(p float64) float64 { return math.Min(1-1e-4, math.Max(1e-4, p)) }

// normalScores maps every sample's standardised residual to the normal
// quantile of its weighted mid-rank: rank-based, so a zero-heavy or skewed
// feature correlates on the same scale the Stouffer sum adds on, and robust
// to the outliers Pearson on raw values is not.
func (ref *Ref) normalScores() map[[2]string]float64 {
	out := make(map[[2]string]float64, len(ref.samples))
	if ref.W == 0 {
		return out
	}
	idx := make([]int, len(ref.samples))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return ref.samples[idx[a]].r < ref.samples[idx[b]].r })
	var tot float64
	for _, rs := range ref.samples {
		tot += rs.w
	}
	var below float64
	for i := 0; i < len(idx); {
		j := i
		var tieW float64
		for j < len(idx) && ref.samples[idx[j]].r == ref.samples[idx[i]].r {
			tieW += ref.samples[idx[j]].w
			j++
		}
		u := (below + 0.5*tieW) / tot
		z := stats.NormalQuantile(math.Min(1-1e-9, math.Max(1e-9, u)))
		for _, k := range idx[i:j] {
			rs := ref.samples[k]
			out[[2]string{rs.M, rs.P}] = z
		}
		below += tieW
		i = j
	}
	return out
}

// NormalScores is normalScores for feature under q, keyed by (match, player).
// The Overwatch rollup reads these as each sample's suspicion-neutral z when
// it fits how much of a feature is a player's stable style.
func (s *Store) NormalScores(feature string, q Query) map[[2]string]float64 {
	storeMu.Lock()
	ref := s.buildRef(feature, q)
	storeMu.Unlock()
	return ref.normalScores()
}
