package baselines

import (
	"math"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCorrelationsJoinOnMatchAndPlayer(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "b.json"))
	var rows []PlayerRow
	for i := 0; i < 40; i++ {
		x := float64(i)
		band := "premier_0k_5k"
		if i%2 == 0 {
			band = "premier_20k_25k" // pooled across bands on purpose
		}
		rows = append(rows, PlayerRow{SteamID: "p" + strconv.Itoa(i), Band: band,
			Feats: map[string]float64{"a": x, "b": 2*x + 1, "c": -x, "d": float64(i % 3)}})
	}
	if err := s.UpdateMatch("m1", rows, nil); err != nil {
		t.Fatal(err)
	}
	c := s.Correlations([]string{"a", "b", "c"}, nil, 10, 30)
	shrink := 40.0 / 50.0
	if got := c[[2]string{"a", "b"}]; math.Abs(got.R-shrink) > 1e-9 || got.N != 40 {
		t.Fatalf("a~b = %+v, want r=%v n=40", got, shrink)
	}
	if got := c[[2]string{"a", "c"}]; math.Abs(got.R+shrink) > 1e-9 {
		t.Fatalf("a~c = %+v", got)
	}
	if c[[2]string{"b", "a"}] != c[[2]string{"a", "b"}] || c[[2]string{"a", "a"}].R != 1 {
		t.Fatal("symmetric with a unit diagonal")
	}
	// below minN a pair reads as independent
	if thin := s.Correlations([]string{"a", "b"}, nil, 10, 41); thin[[2]string{"a", "b"}].R != 0 {
		t.Fatal("fewer joint samples than minN must read as r = 0")
	}
	// excluded players drop out of the join
	ex := map[string]bool{}
	for i := 0; i < 20; i++ {
		ex["p"+strconv.Itoa(i)] = true
	}
	if n := s.Correlations([]string{"a", "b"}, ex, 10, 1)[[2]string{"a", "b"}].N; n != 20 {
		t.Fatalf("excluded ids still joined: n = %d", n)
	}
}
