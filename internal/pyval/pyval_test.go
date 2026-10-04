package pyval

import (
	"encoding/json"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

// The oracle for everything in this package is CPython itself: each test
// compares against what the interpreter answered for its inputs, rather than
// against hand-derived expectations (GO_MIGRATION.md §5). Those answers are
// recorded (internal/testutil/oracle), so no Python is needed to run them.

func sampleFloats() []float64 {
	r := rand.New(rand.NewSource(7))
	vals := []float64{
		0, math.Copysign(0, -1), 1, -1, 0.5, 1.5, 2.5, -2.5, 2.675, 1.005, 0.125, 0.375,
		80, 85.3, 100, 1e15, 1e16, 1.5e16, 123456789012345678, 1e-4, 1e-5, 0.0001234,
		16.5, 33.33333333333333, 2.0 / 3, 1.0 / 3, 0.1, 0.2, 0.30000000000000004,
		99.95, 4.35, 4.45, 12.345, 0.045, 1234.5, 5e-324, math.MaxFloat64,
	}
	for i := 0; i < 400; i++ {
		switch i % 4 {
		case 0:
			vals = append(vals, r.Float64()*100)
		case 1:
			vals = append(vals, float64(r.Intn(100000))/1000)
		case 2:
			vals = append(vals, math.Float64frombits(r.Uint64()))
		default:
			vals = append(vals, (r.Float64()-0.5)*1e6)
		}
	}
	return vals
}

func runPython(t *testing.T, script string, input any) []byte {
	t.Helper()
	payload, _ := json.Marshal(input)
	return oracle.Output(t, script+"\x00"+string(payload))
}

func TestNumbersAgainstCPython(t *testing.T) {
	vals := sampleFloats()
	hexes := make([]string, len(vals))
	for i, v := range vals {
		hexes[i] = strconv.FormatFloat(v, 'x', -1, 64)
	}
	script := `
import json, sys, math
out = []
for h in json.load(sys.stdin):
    x = float.fromhex(h)
    row = {"repr": repr(x)}
    if math.isfinite(x):
        row["round"] = [repr(round(x, n)) for n in (0, 1, 2, 3, 4)]
        row["roundint"] = str(round(x)) if abs(x) < 1e15 else None
        row["fmt"] = ['%.0f' % x, '%.1f' % x, '%.2f' % x, '%g' % x, '%d' % x if abs(x) < 1e300 else None]
    out.append(row)
json.dump(out, sys.stdout)
`
	var want []struct {
		Repr     string    `json:"repr"`
		Round    []string  `json:"round"`
		RoundInt *string   `json:"roundint"`
		Fmt      []*string `json:"fmt"`
	}
	if err := json.Unmarshal(runPython(t, script, hexes), &want); err != nil {
		t.Fatal(err)
	}
	for i, x := range vals {
		w := want[i]
		if got := FloatRepr(x); got != w.Repr {
			t.Errorf("FloatRepr(%v) = %q, python %q", x, got, w.Repr)
		}
		if w.Round == nil {
			continue
		}
		for n := 0; n <= 4; n++ {
			if got := FloatRepr(Round(x, n)); got != w.Round[n] {
				t.Errorf("round(%v, %d) = %q, python %q", x, n, got, w.Round[n])
			}
		}
		if w.RoundInt != nil {
			if got := strconv.Itoa(RoundInt(x)); got != *w.RoundInt {
				t.Errorf("round(%v) = %s, python %s", x, got, *w.RoundInt)
			}
		}
		for j, f := range []string{"%.0f", "%.1f", "%.2f", "%g", "%d"} {
			if w.Fmt[j] == nil {
				continue
			}
			got, err := PercentFormat(f, []any{x})
			if err != nil || got != *w.Fmt[j] {
				t.Errorf("%q %% %v = %q (%v), python %q", f, x, got, err, *w.Fmt[j])
			}
		}
	}
}

func TestPercentFormatErrorsWherePythonRaises(t *testing.T) {
	for _, arg := range []any{nil, "x"} {
		if _, err := PercentFormat("%.2f", []any{arg}); err == nil {
			t.Errorf("'%%.2f' %% %#v should fail like Python's TypeError", arg)
		}
	}
	if got, _ := PercentFormat("%.1f%%", []any{12}); got != "12.0%" {
		t.Errorf("int through %%.1f = %q", got)
	}
}

func TestDumpsMatchesFlaskProvider(t *testing.T) {
	doc := NewDict(
		"zeta", 1, "alpha", 2.0, "name", "МасяК <b>&'é😀 ", "none", nil,
		"list", []any{true, false, 1.5, int64(-3), NewDict("b", 1, "a", "x")},
		"empty", NewDict(), "emptylist", []any{}, "ctl", "a\tb\x01\x7f",
	)
	gotCompact, err := Dumps(doc, FlaskCompact)
	if err != nil {
		t.Fatal(err)
	}
	gotTemplate, _ := Dumps(doc, FlaskTemplate)
	literal, _ := Dumps(doc, DumpOptions{ItemSep: ", ", KeySep: ": "}) // order + unicode preserved
	script := `
import json, sys
doc = json.loads(sys.stdin.buffer.read().decode('utf-8'))
json.dump([json.dumps(doc, sort_keys=True, ensure_ascii=True, separators=(",", ":")),
           json.dumps(doc, sort_keys=True, ensure_ascii=True)], sys.stdout)
`
	var want []string
	if err := json.Unmarshal(runPython(t, script, json.RawMessage(literal)), &want); err != nil {
		t.Fatal(err)
	}
	if gotCompact != want[0] {
		t.Errorf("compact:\n go %s\npy %s", gotCompact, want[0])
	}
	if gotTemplate != want[1] {
		t.Errorf("template:\n go %s\npy %s", gotTemplate, want[1])
	}
}

func TestLoadsKeepsOrderAndNumberKinds(t *testing.T) {
	v, err := Loads([]byte(`{"b": 1, "a": 1.0, "c": [2e3, -0], "d": {"z": null}}`))
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*Dict)
	if strings.Join(d.Keys(), ",") != "b,a,c,d" {
		t.Errorf("order lost: %v", d.Keys())
	}
	if got := Str(d.GetOr("b", nil)); got != "1" {
		t.Errorf("int literal = %q", got)
	}
	if got := Str(d.GetOr("a", nil)); got != "1.0" {
		t.Errorf("float literal = %q", got)
	}
	if got := Str(d.GetOr("c", nil).([]any)[0]); got != "2000.0" {
		t.Errorf("exponent literal = %q", got)
	}
}

func TestCaseMappingMatchesCPython(t *testing.T) {
	inputs := []string{"rifle", "SMG", "", "éa", "cccJİTEMccc", "ΟΔΥΣΣΕΥΣ", "straße", "ﬁle", "ǅemal", "МасяК",
		"1abc", "ÀÉÎ", "ΣΑΣ Σ", "ẞ", "ŉ", "Hello World", "ǈ", "ﬀ"}
	script := `
import json, sys
vals = json.loads(sys.stdin.buffer.read().decode('utf-8'))
sys.stdout.buffer.write(json.dumps([[v.lower(), v.upper(), v.capitalize()] for v in vals]).encode())
`
	var want [][3]string
	if err := json.Unmarshal(runPython(t, script, inputs), &want); err != nil {
		t.Fatal(err)
	}
	for i, in := range inputs {
		if got := Lower(in); got != want[i][0] {
			t.Errorf("Lower(%q) = %q, python %q", in, got, want[i][0])
		}
		if got := Upper(in); got != want[i][1] {
			t.Errorf("Upper(%q) = %q, python %q", in, got, want[i][1])
		}
		if got := Capitalize(in); got != want[i][2] {
			t.Errorf("Capitalize(%q) = %q, python %q", in, got, want[i][2])
		}
	}
}
