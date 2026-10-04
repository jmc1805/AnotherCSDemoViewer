// Command featurecorr prints how the Overwatch features correlate across the
// baseline population, and checks the declared feature families against it.
//
//	go run ./tools/featurecorr                      data/analysis_data/baselines.json
//	go run ./tools/featurecorr -baselines <path> -t 0.5
//
// The Overwatch level counts evidence per FAMILY (features.FeatureFamily), and
// the composite divides by the measured correlation (overwatch's
// correlatedStouffer). Both rest on this matrix, so a family table that
// disagrees with the data is a bug you cannot see in the UI: a family that
// holds two uncorrelated traits hides real evidence, and two families that
// move together still double-count. This prints every pair above the
// threshold and flags each disagreement. It exits non-zero when a strongly
// correlated pair (|r| >= t) sits in two families.
//
// Every r is DIRECTION-ADJUSTED: multiplied by the product of the two
// features' suspicious-direction signs, because the scoring combines z-scores
// that each point in their own suspicious direction. A raw r of -0.68 between
// a "high is suspicious" and a "low is suspicious" feature is +0.68 here -
// they agree - while the same raw r between two "high" features means they
// pull opposite ways and are not duplicates at all. Otherwise these are the
// same shrunk coefficients the scoring uses (baselines.Store.Correlations).
package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/analysis/features"
)

func main() {
	path := flag.String("baselines", filepath.Join("data", "analysis_data", "baselines.json"), "baselines.json to read")
	thresh := flag.Float64("t", 0.5, "|r| at or above which two features count as one trait")
	minN := flag.Int("min-n", 30, "joint samples needed before a pair is measured (the scoring's corrMinN)")
	flag.Parse()

	store := baselines.NewStore(*path)
	// Context-only features (features.ContextOnly) are never scored, so they
	// cannot be double-counted and their declared direction is a display
	// choice - leaving them in would flag pairs the scoring never combines.
	keys := make([]string, 0, len(features.FeatureDefs))
	for _, d := range features.FeatureDefs {
		if !features.ContextOnly[d.Key] {
			keys = append(keys, d.Key)
		}
	}
	raw := store.Correlations(keys, nil, 10, *minN)
	sign := map[string]float64{}
	for _, d := range features.FeatureDefs {
		sign[d.Key] = 1
		if d.Direction == "low" {
			sign[d.Key] = -1
		}
	}
	corr := map[[2]string]baselines.Corr{}
	for k, c := range raw {
		c.R *= sign[k[0]] * sign[k[1]]
		corr[k] = c
	}

	type pair struct {
		a, b string
		c    baselines.Corr
	}
	var strong []pair
	measured := 0
	for i, a := range keys {
		for _, b := range keys[i+1:] {
			c := corr[[2]string{a, b}]
			if c.N >= *minN {
				measured++
			}
			if c.R >= *thresh {
				strong = append(strong, pair{a, b, c})
			}
		}
	}
	sort.Slice(strong, func(i, j int) bool { return math.Abs(strong[i].c.R) > math.Abs(strong[j].c.R) })

	fmt.Printf("%d features, %d of %d pairs measured (>= %d joint samples)\n\n",
		len(keys), measured, len(keys)*(len(keys)-1)/2, *minN)
	fmt.Printf("pairs with direction-adjusted r >= %.2f (they agree on suspicion):\n", *thresh)
	bad := 0
	for _, p := range strong {
		fa, fb := features.FeatureFamily[p.a], features.FeatureFamily[p.b]
		mark := "  same family"
		if fa != fb {
			mark = "  !! different families (" + fa + " / " + fb + ")"
			bad++
		}
		fmt.Printf("  %-20s %-20s r=%+.2f n=%-4d%s\n", p.a, p.b, p.c.R, p.c.N, mark)
	}

	// Within each family: how tightly its members actually move together.
	fmt.Println("\nfamilies (every member pair, direction-adjusted r; low means the family may hold two traits):")
	fams := map[string][]string{}
	for _, k := range keys {
		fams[features.FeatureFamily[k]] = append(fams[features.FeatureFamily[k]], k)
	}
	names := make([]string, 0, len(fams))
	for f := range fams {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		ms := fams[f]
		if len(ms) < 2 {
			fmt.Printf("  %-13s %s\n", f, ms[0])
			continue
		}
		fmt.Printf("  %s\n", f)
		for i, a := range ms {
			for _, b := range ms[i+1:] {
				c := corr[[2]string{a, b}]
				fmt.Printf("      %-20s %-20s r=%+.2f n=%d\n", a, b, c.R, c.N)
			}
		}
	}
	if bad > 0 {
		fmt.Printf("\n%d strongly correlated pair(s) span two families - they are still double-counted.\n", bad)
		os.Exit(1)
	}
}
