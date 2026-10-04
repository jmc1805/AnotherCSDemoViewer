package pyval

import (
	"encoding/json"
	"math"
	"testing"
)

// TestLoadsNonFiniteLiteralsAgainstCPython: json.loads accepts NaN,
// Infinity and -Infinity outside strings and nowhere else.
func TestLoadsNonFiniteLiteralsAgainstCPython(t *testing.T) {
	docs := []string{
		`{"tick": Infinity}`, `{"a": -Infinity, "b": [NaN, 1]}`, `{"s": "NaN Infinity -Infinity"}`,
		`{"s": "a\"NaN"}`, `{"s": "\\", "t": NaN}`, `[Infinityx]`, `{"x": nan}`, `{"x": +Infinity}`,
		`NaN`, `{"k": 0e+7777777772}`,
	}
	script := `
import json, math, sys
out = []
for doc in json.loads(sys.stdin.buffer.read().decode("utf-8")):
    try:
        out.append(['ok', repr(json.loads(doc))])
    except ValueError:
        out.append(['error', None])
print(json.dumps(out))
`
	var want [][2]any
	if err := json.Unmarshal(runPython(t, script, docs), &want); err != nil {
		t.Fatal(err)
	}
	for i, doc := range docs {
		v, err := Loads([]byte(doc))
		if (want[i][0] == "ok") != (err == nil) {
			t.Errorf("%s: go err %v, python %v", doc, err, want[i][0])
			continue
		}
		if err == nil {
			if got := Repr(v); got != want[i][1] {
				t.Errorf("%s: go %s, python %s", doc, got, want[i][1])
			}
		}
	}
	v, _ := Loads([]byte(`[NaN]`))
	if f, ok := v.([]any)[0].(float64); !ok || !math.IsNaN(f) {
		t.Errorf("NaN decodes to a float NaN: %#v", v)
	}
}
