// Package killmodel scores one kill with a small gradient-boosted tree model:
// the probability that the kill's aim pattern came from a cheater.
//
// The model is trained offline on CS2CD, a public labelled CS2 dataset
// (Loo, Luzkov, Burelli, ITU Copenhagen, 2025, CC-BY-4.0). It is LightGBM's
// own dump_model() JSON, embedded, evaluated here in pure Go - no runtime, no
// cgo. Inputs are features.KillVectors; the names it was trained on are
// checked against features.KillVectorNames at load.
//
// A probability here is NEVER a verdict on its own: internal/analysis/
// features turns a player's kills into kill_model_rate, which is scored
// against the same leave-one-out null pool as every other Overwatch feature,
// so the level's false-positive rate holds even if the model is wrong.
package killmodel

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sync"
)

//go:embed model.json
var modelJSON []byte

// Model is a loaded tree ensemble.
type Model struct {
	FeatureNames []string `json:"feature_names"`
	Objective    string   `json:"objective"`
	// Threshold: a kill at or above this probability counts toward
	// kill_model_rate. Chosen in training as the out-of-fold probability 10%
	// of clean kills reach, so it belongs to this model, not to the code.
	Threshold float64 `json:"threshold"`
	TreeInfo  []struct {
		Tree *node `json:"tree_structure"`
	} `json:"tree_info"`
}

type node struct {
	// split node
	SplitFeature *int     `json:"split_feature"`
	Threshold    float64  `json:"threshold"`
	DecisionType string   `json:"decision_type"`
	DefaultLeft  bool     `json:"default_left"`
	MissingType  string   `json:"missing_type"`
	Left         *node    `json:"left_child"`
	Right        *node    `json:"right_child"`
	LeafValue    *float64 `json:"leaf_value"`
}

// Parse loads a dump_model() JSON and checks it is one this evaluator
// understands (numerical "<=" splits only).
func Parse(b []byte) (*Model, error) {
	var m Model
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if len(m.TreeInfo) == 0 {
		return nil, fmt.Errorf("killmodel: no trees")
	}
	if !(m.Threshold > 0 && m.Threshold < 1) {
		return nil, fmt.Errorf("killmodel: threshold %v outside (0, 1)", m.Threshold)
	}
	var check func(n *node) error
	check = func(n *node) error {
		if n == nil {
			return fmt.Errorf("killmodel: nil node")
		}
		if n.LeafValue != nil {
			return nil
		}
		if n.SplitFeature == nil || n.DecisionType != "<=" {
			return fmt.Errorf("killmodel: unsupported split %q", n.DecisionType)
		}
		if *n.SplitFeature < 0 || *n.SplitFeature >= len(m.FeatureNames) {
			return fmt.Errorf("killmodel: feature index %d out of range", *n.SplitFeature)
		}
		if err := check(n.Left); err != nil {
			return err
		}
		return check(n.Right)
	}
	for _, t := range m.TreeInfo {
		if err := check(t.Tree); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

// Raw is the summed leaf value (log-odds) for x, LightGBM's raw_score.
// NaN means missing and follows each split's learned default direction.
func (m *Model) Raw(x []float64) float64 {
	var s float64
	for _, t := range m.TreeInfo {
		n := t.Tree
		for n.LeafValue == nil {
			v := x[*n.SplitFeature]
			var left bool
			switch {
			case n.MissingType == "NaN" && math.IsNaN(v):
				left = n.DefaultLeft
			case n.MissingType == "Zero" && (math.IsNaN(v) || math.Abs(v) <= 1e-35):
				left = n.DefaultLeft
			default:
				if math.IsNaN(v) { // missing_type None: LightGBM reads NaN as 0
					v = 0
				}
				left = v <= n.Threshold
			}
			if left {
				n = n.Left
			} else {
				n = n.Right
			}
		}
		s += *n.LeafValue
	}
	return s
}

// Prob is the cheater probability for x.
func (m *Model) Prob(x []float64) float64 { return 1 / (1 + math.Exp(-m.Raw(x))) }

var (
	once     sync.Once
	embedded *Model
	loadErr  error
)

// OverrideEnv names a model file to use instead of the embedded one. It
// exists for leak-free evaluation only (scoring each half of a labelled
// corpus with a model trained on the other half); the app never sets it.
const OverrideEnv = "CS2VIEWER_KILLMODEL"

// Default is the embedded model, checked against the feature names the
// caller computes. A mismatch (features changed without retraining) returns
// an error and the caller scores no kill_model feature at all.
func Default(featureNames []string) (*Model, error) {
	once.Do(func() {
		b := modelJSON
		if path := os.Getenv(OverrideEnv); path != "" {
			if b, loadErr = os.ReadFile(path); loadErr != nil {
				return
			}
		}
		embedded, loadErr = Parse(b)
	})
	if loadErr != nil {
		return nil, loadErr
	}
	if len(featureNames) != len(embedded.FeatureNames) {
		return nil, fmt.Errorf("killmodel: trained on %d features, given %d", len(embedded.FeatureNames), len(featureNames))
	}
	for i, n := range featureNames {
		if embedded.FeatureNames[i] != n {
			return nil, fmt.Errorf("killmodel: feature %d is %q, model expects %q", i, n, embedded.FeatureNames[i])
		}
	}
	return embedded, nil
}
