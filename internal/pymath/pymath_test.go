package pymath

import (
	"encoding/json"
	"math"
	"math/rand"
	"strconv"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

// Oracle: CPython 3.13's answers, recorded (3.12+ is what the compensated
// sum() needs; the recording script asserted it rather than silently
// comparing against an older interpreter).
func TestSumAndMeanMatchCPython(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	var cases [][]float64
	for i := 0; i < 400; i++ {
		n := 1 + r.Intn(60)
		vals := make([]float64, n)
		for j := range vals {
			switch i % 5 {
			case 0:
				vals[j] = r.Float64() * 100
			case 1:
				vals[j] = float64(r.Intn(2000)) / 100
			case 2:
				vals[j] = (r.Float64() - 0.5) * math.Pow(10, float64(r.Intn(30)-10))
			case 3:
				vals[j] = float64(r.Intn(500))
			default:
				vals[j] = []float64{1e16, 1, -1e16, 0.1, 0.2, -0.3}[j%6] * (1 + r.Float64())
			}
		}
		cases = append(cases, vals)
	}
	hexes := make([][]string, len(cases))
	for i, c := range cases {
		for _, v := range c {
			hexes[i] = append(hexes[i], strconv.FormatFloat(v, 'x', -1, 64))
		}
	}
	payload, _ := json.Marshal(hexes)
	script := `
import json, sys, statistics
assert sys.version_info >= (3, 12), "compensated sum() needs CPython 3.12+"
out = []
for hs in json.load(sys.stdin):
    vals = [float.fromhex(h) for h in hs]
    out.append([sum(vals).hex(), statistics.mean(vals).hex(), round(sum(vals) / len(vals), 2).hex()])
json.dump(out, sys.stdout)
`
	out := oracle.Output(t, script+"\x00"+string(payload))
	var want [][3]string
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	naiveMismatch := 0
	for i, vals := range cases {
		wantSum, _ := strconv.ParseFloat(want[i][0], 64)
		wantMean, _ := strconv.ParseFloat(want[i][1], 64)
		if got := Sum(vals); got != wantSum && !(math.IsNaN(got) && math.IsNaN(wantSum)) {
			t.Errorf("case %d: Sum = %v, CPython %v", i, got, wantSum)
		}
		if got, _ := Mean(vals); got != wantMean {
			t.Errorf("case %d: Mean = %v, CPython %v", i, got, wantMean)
		}
		naive := 0.0
		for _, v := range vals {
			naive += v
		}
		if naive != wantSum {
			naiveMismatch++
		}
	}
	t.Logf("a naive left-to-right sum disagreed with CPython on %d of %d cases", naiveMismatch, len(cases))
}
