package overwatch

import (
	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

// MinPooledMatches is how many stored matches of a player a Pooled read
// needs. The random-effects model already discounts a short history (a
// 3-match mean spreads by Between + Within/3), so the gate only keeps a
// one- or two-match "pooled" read from repeating the match's own row.
const MinPooledMatches = 3

// pooledModel is one feature's random-effects fit over the store, on the
// suspicion-oriented normal scores (larger = more suspicious), and every
// player's per-match scores.
type pooledModel struct {
	re       stats.RandomEffects
	byPlayer map[string][]float64
}

// buildPooledModels fits, per scored feature, how much of its spread is the
// player rather than the match. Context-only features get none: Pooled is
// suspicion evidence, and they have no suspicious direction.
func buildPooledModels(store *baselines.Store, keys []string, q baselines.Query) map[string]*pooledModel {
	out := map[string]*pooledModel{}
	for _, key := range keys {
		if features.ContextOnly[key] {
			continue
		}
		sign := 1.0
		if features.FeatureIndex[key].Direction == "low" {
			sign = -1
		}
		byPlayer := map[string][]float64{}
		for mp, z := range store.NormalScores(key, q) {
			byPlayer[mp[1]] = append(byPlayer[mp[1]], sign*z)
		}
		groups := make([][]float64, 0, len(byPlayer))
		for _, zs := range byPlayer {
			groups = append(groups, zs)
		}
		re, ok := stats.FitRandomEffects(groups)
		if !ok {
			continue
		}
		out[key] = &pooledModel{re: re, byPlayer: byPlayer}
	}
	return out
}

// countTrials is the trial count behind each count feature a player has, for
// the baseline store (baselines.sample.N).
func countTrials(meta map[string]features.FeatMeta) map[string]int {
	var out map[string]int
	for key := range features.CountFeatures {
		if m, ok := meta[key]; ok && m.Kind == features.KindProp && m.PropTrials > 0 {
			if out == nil {
				out = map[string]int{}
			}
			out[key] = m.PropTrials
		}
	}
	return out
}

// scoredModel is the row's model name, only for a scored row.
func scoredModel(sc baselines.Scored, scored bool) string {
	if !scored {
		return ""
	}
	return sc.Model
}
