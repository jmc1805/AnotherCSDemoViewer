package overwatch

// Cross-match evidence: the dashboard's persistence test and the cross-match
// level, in one place so the dashboard (internal/webserver) and the offline
// validation judge a player's history with the same code.
//
// Both read per-match numbers the caches already hold - each scored row's z
// and the player's composite_z_shrunk (the Stouffer half of p_null) - and
// judge a player's mean over m matches against a one-way random-effects model
// fitted over reference players (stats.FitRandomEffects): Between is stable
// personal style, Within the match-to-match noise, and a typical player's
// m-match mean spreads by sqrt(Between + Within/m). So a style does not turn
// into evidence just by being seen often.

import (
	"math"
	"sort"

	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
	"github.com/cs2viewer/demoinfocs/internal/stats"
)

// CrossMinMatches is how many scored matches a player needs before a
// cross-match level is read; with one match the per-match level says it all.
const CrossMinMatches = 2

// CrossHistory is one player's per-match evidence: per scored feature, the
// suspicion z of every match it was scored in, and the composite_z_shrunk of
// every match with a level. Pro matches are left out by the caller.
type CrossHistory struct {
	FeatZ map[string][]float64
	CompZ []float64
}

// CrossModels are the random-effects fits a history is judged against.
type CrossModels struct {
	Feature   map[string]stats.RandomEffects
	Composite stats.RandomEffects
	HasComp   bool
}

// FitCrossModels fits one model per feature and one for the composite over
// the reference histories - every player not labelled cheater, suspicious,
// professional or banned. The judged player is not left out: an extreme
// player raises Between, which makes the test more conservative, never less.
func FitCrossModels(ref []CrossHistory) CrossModels {
	groups := map[string][][]float64{}
	var comp [][]float64
	for _, h := range ref {
		for k, zs := range h.FeatZ {
			groups[k] = append(groups[k], zs)
		}
		if len(h.CompZ) > 0 {
			comp = append(comp, h.CompZ)
		}
	}
	cm := CrossModels{Feature: map[string]stats.RandomEffects{}}
	for k, g := range groups {
		if re, ok := stats.FitRandomEffects(g); ok {
			cm.Feature[k] = re
		}
	}
	cm.Composite, cm.HasComp = stats.FitRandomEffects(comp)
	return cm
}

// Persistent is one feature's cross-match evidence for one player.
type Persistent struct {
	Key  string
	M    int     // matches it was scored in
	Z    float64 // player-level z: GroupZ against the feature's model
	POne float64 // one-sided p of Z
	P    float64 // POne Sidak-corrected over the player's eligible features
	ICC  float64 // the feature's share of spread that is style
}

// Persistence judges every feature the player was scored on in
// CrossMinMatches or more matches, strongest first. P is Sidak-corrected over
// how many features were eligible; the dashboard lists those at or under its
// persistence rate.
func (cm CrossModels) Persistence(featZ map[string][]float64) []Persistent {
	keys := make([]string, 0, len(featZ))
	for k, zs := range featZ {
		if _, ok := cm.Feature[k]; ok && len(zs) >= CrossMinMatches {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]Persistent, 0, len(keys))
	for _, k := range keys {
		re := cm.Feature[k]
		z, ok := re.GroupZ(featZ[k])
		if !ok {
			continue
		}
		pOne := upperTail(z)
		out = append(out, Persistent{Key: k, M: len(featZ[k]), Z: z, POne: pOne,
			P: sidak(pOne, len(keys)), ICC: re.ICC()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].P < out[j].P })
	return out
}

// CrossVerdict is the cross-match level: the per-match level's rule applied
// to a player's history. Level is "insufficient" when fewer than
// CrossMinMatches matches carry a composite, or no model could be fitted.
type CrossVerdict struct {
	Level      string
	P          float64 // CombineHalves(family half, composite half)
	PFamily    float64 // best family, Sidak-corrected over the K families
	PComposite float64 // one-sided p of Z
	Z          float64 // the composite's player-level z
	M          int     // matches with a composite
	ICC        float64 // the composite's share of spread that is style
	Families   int     // families at or under CorroborateP
}

// Judge reads a history the way evaluateFamilies reads one match: within a
// family the best feature's one-sided p, Sidak-corrected for the family's
// size; across the K families the best of those, Sidak-corrected for K; and
// the composite's GroupZ as the second half, joined by CombineHalves. "high"
// needs two corroborating families, exactly as per match.
func (cm CrossModels) Judge(h CrossHistory) CrossVerdict {
	v := CrossVerdict{Level: "insufficient", P: 1, PFamily: 1, PComposite: 1, M: len(h.CompZ)}
	if !cm.HasComp || len(h.CompZ) < CrossMinMatches {
		return v
	}
	z, ok := cm.Composite.GroupZ(h.CompZ)
	if !ok {
		return v
	}
	v.Z, v.PComposite, v.ICC = z, upperTail(z), cm.Composite.ICC()

	type fam struct {
		minP float64
		m    int
	}
	fams := map[string]*fam{}
	for _, p := range cm.Persistence(h.FeatZ) {
		name := features.FeatureFamily[p.Key]
		if name == "" {
			name = p.Key
		}
		f := fams[name]
		if f == nil {
			f = &fam{minP: 1}
			fams[name] = f
		}
		f.minP = math.Min(f.minP, p.POne)
		f.m++
	}
	minFam := 1.0
	for _, f := range fams {
		p := sidak(f.minP, f.m)
		if p <= CorroborateP {
			v.Families++
		}
		minFam = math.Min(minFam, p)
	}
	if len(fams) > 0 {
		v.PFamily = sidak(minFam, len(fams))
	}
	v.P = CombineHalves(v.PFamily, z)
	switch {
	case v.P <= AlphaHigh && v.Families >= 2:
		v.Level = "high"
	case v.P <= AlphaElevated:
		v.Level = "elevated"
	default:
		v.Level = "low"
	}
	return v
}

// CombineHalves is the one rule that joins the two tests behind every level:
// the family half pFamily (already Sidak-corrected across families) and the
// Stouffer half z. Each is valid on its own, so twice the smaller p is valid
// for both together (Bonferroni over two tests).
func CombineHalves(pFamily, z float64) float64 {
	return math.Min(1, 2*math.Min(pFamily, upperTail(z)))
}

// upperTail is P(Z >= z) for a standard normal.
func upperTail(z float64) float64 { return 0.5 * math.Erfc(z/math.Sqrt2) }
