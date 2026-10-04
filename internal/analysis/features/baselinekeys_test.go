package features

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestComputeFeaturesEmitsOnlyBaselineKeys reads features.go as text - the
// same trick test/maps.logic.test.mjs uses against maps.go - and asserts that
// every key ComputeFeatures writes into its feats map is declared in
// BaselineKeys (or is n_kills, which the store never keeps).
//
// Why a drift test rather than a comment: BaselineKeys is the owned set this
// package hands baselines.Store.UpdateMatch, and the store is SHARED with the
// utility rating. A key that is emitted but not listed is a sample that never
// gets replaced when a match is re-analyzed - it goes stale in the population
// silently, which is exactly the class of bug that left every utility Quality
// score at None until 2026-09-19.
func TestComputeFeaturesEmitsOnlyBaselineKeys(t *testing.T) {
	src, err := os.ReadFile("features.go")
	if err != nil {
		t.Fatalf("reading features.go: %v", err)
	}
	text := strings.ReplaceAll(string(src), " ", "")

	declared := map[string]bool{"n_kills": true}
	for _, k := range BaselineKeys {
		declared[k] = true
	}

	emitted := map[string]string{} // key -> how it was written
	for _, m := range regexp.MustCompile(`feats\[pid\]\["([a-z_0-9]+)"\]`).FindAllStringSubmatch(text, -1) {
		emitted[m[1]] = "feats[pid][" + m[1] + "]"
	}
	// rate("<key>", …) assigns through feats[pid][key].
	for _, m := range regexp.MustCompile(`rate\("([a-z_0-9]+)"`).FindAllStringSubmatch(text, -1) {
		emitted[m[1]] = `rate("` + m[1] + `")`
	}
	// feats[pid]["flick_"+wclass] and friends: expand over the classes the
	// same file loops on, so adding a weapon class here fails this test too.
	classes := regexp.MustCompile(`for_,wclass:=range\[\]string\{([^}]*)\}`).FindStringSubmatch(text)
	if classes == nil {
		t.Fatal("could not find the weapon-class loop - has it been renamed?")
	}
	var wclasses []string
	for _, c := range strings.Split(classes[1], ",") {
		if c = strings.Trim(c, `"`); c != "" {
			wclasses = append(wclasses, c)
		}
	}
	if len(wclasses) == 0 {
		t.Fatal("weapon-class loop parsed to no classes")
	}
	for _, m := range regexp.MustCompile(`feats\[pid\]\["([a-z_0-9]+)"\+wclass\]`).FindAllStringSubmatch(text, -1) {
		for _, c := range wclasses {
			emitted[m[1]+c] = `feats[pid]["` + m[1] + `"+wclass]`
		}
	}

	if len(emitted) < len(BaselineKeys) {
		t.Fatalf("scanned only %d emitted keys against %d declared - the scan has "+
			"stopped matching the source", len(emitted), len(BaselineKeys))
	}
	for key, how := range emitted {
		if !declared[key] {
			t.Errorf("%s emits %q, which is not in BaselineKeys - a match's samples for it "+
				"would never be replaced on re-analysis", how, key)
		}
	}
}

// TestBaselineKeysCoversEveryColumn - every displayed column must be baselined,
// or the table has a column with no population behind it.
func TestBaselineKeysCoversEveryColumn(t *testing.T) {
	have := map[string]bool{}
	for _, k := range BaselineKeys {
		have[k] = true
	}
	for _, d := range FeatureDefs {
		if !have[d.Key] {
			t.Errorf("FeatureDefs column %q is missing from BaselineKeys", d.Key)
		}
	}
	seen := map[string]bool{}
	for _, k := range BaselineKeys {
		if seen[k] {
			t.Errorf("BaselineKeys lists %q twice", k)
		}
		seen[k] = true
	}
}
