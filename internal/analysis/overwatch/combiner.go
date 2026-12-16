package overwatch

// The learned combiner: per-column weights for the Stouffer half of p_null and
// for composite_z / composite_z_shrunk.
//
// The equal-weight sum treats every scored column as equally informative.
// The weights are learned offline: NON-NEGATIVE (a negative one would reward
// the unsuspicious direction), by penalised logistic regression on labelled
// CS2CD player-matches, cross-fitted by match half. The weighted sum
//
//	z_w = sum_i w_i z_i / sqrt(sum_ij w_i w_j max(r_ij, 0))
//
// is N(0, 1) for a clean player whenever the equal-weight one is, because the
// weights are fixed before the player is seen - so p_null keeps its
// guarantee unchanged.
//
// combiner.json ships the learned weights (shrinkage lam 20 over all of
// CS2CD). Held out, they raise cheaters' elevated-or-high rate from 63% to
// 70% while clean players move from 5.6% to 5.9%. A retrain is a data
// change: replace the file.
//
// A column with no learned weight - never scored in training, like the
// occlusion family, which CS2CD cannot feed - gets DefaultWeight (1): exactly
// the equal weighting it had before. Learned weights are scaled to mean 1, so
// such a column is neither inflated nor drowned.

import (
	_ "embed"
	"encoding/json"
	"math"
	"os"
	"sync"
)

//go:embed combiner.json
var combinerJSON []byte

// CombinerEnv names a weights file to use instead of the embedded one - for
// leak-free offline evaluation only; the app never sets it.
const CombinerEnv = "CS2VIEWER_COMBINER"

type combinerWeights struct {
	Weights       map[string]float64 `json:"weights"`
	DefaultWeight float64            `json:"default_weight"`
}

var (
	combinerOnce sync.Once
	combiner     *combinerWeights
)

// loadCombiner returns the weights, or nil (equal weights) if the file is
// missing or malformed: a broken combiner must fall back to the equal-weight,
// still calibrated sum, never to a crash or to zero weights.
func loadCombiner() *combinerWeights {
	combinerOnce.Do(func() {
		b := combinerJSON
		if path := os.Getenv(CombinerEnv); path != "" {
			var err error
			if b, err = os.ReadFile(path); err != nil {
				return
			}
		}
		var c combinerWeights
		if json.Unmarshal(b, &c) != nil || !(c.DefaultWeight > 0) {
			return
		}
		for _, w := range c.Weights {
			if w < 0 || math.IsNaN(w) || math.IsInf(w, 0) {
				return
			}
		}
		combiner = &c
	})
	return combiner
}

// stoufferWeight is column key's weight in the combined sum.
func stoufferWeight(key string) float64 {
	c := loadCombiner()
	if c == nil {
		return 1
	}
	if w, ok := c.Weights[key]; ok {
		return w
	}
	return c.DefaultWeight
}

// weightsFor returns one weight per key, in order.
func weightsFor(keys []string) []float64 {
	ws := make([]float64, len(keys))
	for i, k := range keys {
		ws[i] = stoufferWeight(k)
	}
	return ws
}
