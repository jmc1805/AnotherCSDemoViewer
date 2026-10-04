package pyval

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type inner struct {
	A float64 `json:"a"`
}

type Embedded struct {
	E    int     `json:"e"`
	Name string  `json:"name"`
	F    float64 `json:"f"`
}

type outer struct {
	Embedded
	Name     string          `json:"name"`
	Skip     string          `json:"-"`
	Opt      *int            `json:"opt,omitempty"`
	OptF     float64         `json:"optf,omitempty"`
	Nums     []float64       `json:"nums"`
	NilSlice []int           `json:"nil_slice"`
	M        map[int]float64 `json:"m"`
	Any      map[string]any  `json:"any"`
	In       *inner          `json:"in"`
	Raw      json.RawMessage `json:"raw"`
	D        *Dict           `json:"d"`
	private  int
}

// Marshal must agree with encoding/json on everything except how an
// integral float64 is spelled.
func TestMarshalAgreesWithEncodingJSONApartFromFloats(t *testing.T) {
	v := outer{
		Embedded: Embedded{E: 1, Name: "shadowed", F: 2},
		Name:     "é<x>", Skip: "no", Nums: []float64{1, 1.5, 1e20},
		M:   map[int]float64{10: 3, 2: 0.25},
		Any: map[string]any{"z": 5.0, "a": []any{int64(3), nil, true}},
		In:  &inner{A: 524}, Raw: json.RawMessage(`{"k": 1}`), D: NewDict("b", 1.0, "a", 2),
	}
	got, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"f": 2.0`, `"a": 524.0`, `[1.0, 1.5, 1e+20]`, `"z": 5.0`, `"2": 0.25`, `"10": 3.0`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	var viaPy, viaStd any
	std, _ := json.Marshal(v)
	if err := json.Unmarshal(got, &viaPy); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, got)
	}
	_ = json.Unmarshal(std, &viaStd)
	if !reflect.DeepEqual(viaPy, viaStd) {
		t.Errorf("semantic mismatch:\n py %s\nstd %s", got, std)
	}
}
