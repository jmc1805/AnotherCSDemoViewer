package query

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

// TestRegistryMatchesPython compares the whole filter surface - every
// field's label/type/group/values/requires_cap/help, every preset and every
// breakdown - with analysis/query.py itself, entry by entry. Added in Phase
// 4 after the route-level differ found two help strings transcribed as
// "5s" where Python says "5 s"; a first-difference report can hide the
// next one, this cannot.
func TestRegistryMatchesPython(t *testing.T) {
	script := `
import json, sys
sys.path.insert(0, '.')
from analysis import query
caps = {'kill_coords': True, 'blind_pairs': True, 'util_coords': True, 'has_zones': True}
sys.stdout.buffer.write(json.dumps({
    'fields': query.field_registry(caps), 'fields_nocaps': query.field_registry({}),
    'presets': query.PRESETS, 'breakdowns': query.breakdowns(), 'units': query.UNITS,
}).encode())
`
	out := oracle.Output(t, script)
	var want map[string]any
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	allCaps := map[string]bool{"kill_coords": true, "blind_pairs": true, "util_coords": true, "has_zones": true}
	bds := []map[string]any{}
	for _, b := range Breakdowns() {
		bds = append(bds, map[string]any{"key": b.Key, "label": b.Label, "multi": b.Multi})
	}
	got := map[string]any{
		"fields": FieldRegistry(allCaps), "fields_nocaps": FieldRegistry(map[string]bool{}),
		"presets": Presets, "breakdowns": bds, "units": Units,
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var gotGeneric map[string]any
	_ = json.Unmarshal(raw, &gotGeneric)

	for _, section := range []string{"fields", "fields_nocaps", "units"} {
		w, _ := want[section].(map[string]any)
		g, _ := gotGeneric[section].(map[string]any)
		for _, k := range unionKeys(w, g) {
			if !reflect.DeepEqual(w[k], g[k]) {
				t.Errorf("%s[%s]:\n python %v\n     go %v", section, k, w[k], g[k])
			}
		}
	}
	for _, section := range []string{"presets", "breakdowns"} {
		w, _ := want[section].([]any)
		g, _ := gotGeneric[section].([]any)
		if len(w) != len(g) {
			t.Errorf("%s: %d entries in python, %d in go", section, len(w), len(g))
		}
		for i := 0; i < min(len(w), len(g)); i++ {
			if !reflect.DeepEqual(w[i], g[i]) {
				t.Errorf("%s[%d]:\n python %v\n     go %v", section, i, fmt.Sprint(w[i]), fmt.Sprint(g[i]))
			}
		}
	}
}

func unionKeys(a, b map[string]any) []string {
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
