package pyval

import (
	"encoding/json"
	"testing"
)

// TestIntAgainstCPython runs int() in CPython over the JSON values a request
// body can carry and checks Int agrees on the value or the exception class.
func TestIntAgainstCPython(t *testing.T) {
	inputs := []any{
		nil, true, false, int64(0), int64(-7), int64(20000), 1.9, -1.9, 1e18, "12", " 12 ", "+5", "-5",
		"1_000", "_1", "1_", "1__0", "1.5", "", "   ", "abc", "٣٤", "１２", " 12　", "0x10",
		"00012", "9223372036854775807", "9223372036854775808", "-9223372036854775808", []any{1},
		map[string]any{"a": 1}, "²", "12\n",
	}
	script := `
import json, sys
out = []
for v in json.loads(sys.stdin.buffer.read().decode("utf-8")):
    try:
        out.append(['ok', int(v)])
    except (TypeError, ValueError, OverflowError) as e:
        out.append([type(e).__name__, None])
print(json.dumps(out))
`
	var want [][2]any
	if err := json.Unmarshal(runPython(t, script, inputs), &want); err != nil {
		t.Fatal(err)
	}
	for i, in := range inputs {
		got, err := Int(in)
		wantKind := want[i][0].(string)
		switch {
		case wantKind == "ok" && err == nil:
			wv := want[i][1].(float64)
			if float64(got) != wv {
				t.Errorf("int(%#v): go %d, python %v", in, got, wv)
			}
		case wantKind == "ok":
			// Python's big ints: only values past int64 may differ.
			if wv := want[i][1].(float64); wv > -9.3e18 && wv < 9.2e18 {
				t.Errorf("int(%#v): go %v, python %v", in, err, wv)
			}
		case err == nil:
			t.Errorf("int(%#v): go %d, python %s", in, got, wantKind)
		case err.Error() != wantKind:
			t.Errorf("int(%#v): go %v, python %s", in, err, wantKind)
		}
	}
	// NaN and infinities cannot travel as standard JSON; Python raises
	// ValueError and OverflowError.
	nan, inf := 0.0, 1.0
	nan /= nan
	inf /= 0
	if _, err := Int(nan); err != ErrIntValue {
		t.Errorf("int(nan): %v", err)
	}
	if _, err := Int(inf); err != ErrIntOverflow {
		t.Errorf("int(inf): %v", err)
	}
	if !IsDigit("٣") || !IsDigit("²") || IsDigit("") || IsDigit("1a") {
		t.Error("IsDigit")
	}
}
