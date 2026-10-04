package sound

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// The browser and the analysis must agree about how far a sound carries, or
// the replayer draws one answer and the Overwatch percentile is computed from
// another. static/sound.logic.js is read as TEXT rather than executed - the
// same trick test/maps.logic.test.mjs uses in the other direction - so this
// stays a plain `go test` with no node in the loop.

func readLogicJS(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "..", "static", "sound.logic.js")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("reading %s: %v", p, err)
	}
	return string(raw)
}

var jsRadiiBlock = regexp.MustCompile(`(?s)const RADII = \{(.*?)\};`)
var jsRadiusLine = regexp.MustCompile(`(\w+)\s*:\s*(\d+)`)

func jsRadii(t *testing.T) map[string]float64 {
	t.Helper()
	block := jsRadiiBlock.FindStringSubmatch(readLogicJS(t))
	if block == nil {
		t.Fatal("no `const RADII = {...}` in static/sound.logic.js - did the module change shape?")
	}
	out := map[string]float64{}
	for _, m := range jsRadiusLine.FindAllStringSubmatch(block[1], -1) {
		v, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			t.Fatalf("RADII.%s is not a number: %q", m[1], m[2])
		}
		out[m[1]] = v
	}
	if len(out) == 0 {
		t.Fatal("parsed no entries out of the JS RADII block")
	}
	return out
}

func TestRadiiAgreeWithTheBrowser(t *testing.T) {
	js := jsRadii(t)

	// Both directions. A key added on one side only is drift just as much as a
	// value that differs, and it is the easier of the two to miss.
	for k, want := range js {
		got, ok := Radii[k]
		if !ok {
			t.Errorf("RADII.%s = %v exists in sound.logic.js but not in Go", k, want)
			continue
		}
		if got != want {
			t.Errorf("RADII.%s: Go has %v, sound.logic.js has %v", k, got, want)
		}
	}
	for k, got := range Radii {
		if _, ok := js[k]; !ok {
			t.Errorf("Radii[%q] = %v exists in Go but not in sound.logic.js", k, got)
		}
	}
}

func TestSilencedListAgreesWithTheBrowser(t *testing.T) {
	src := readLogicJS(t)
	m := regexp.MustCompile(`const SILENCED = /\((.*?)\)/`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("no `const SILENCED = /(...)/` in static/sound.logic.js")
	}
	if got, want := silenced.String(), `(`+m[1]+`)`; got != want {
		t.Errorf("SILENCED differs: Go %q, sound.logic.js %q", got, want)
	}

	// The three weapons the pattern exists for, spelled out so a regex edit
	// that still compiles but stops matching one of them fails here.
	for _, w := range []string{"weapon_usp_silencer", "weapon_m4a1_silencer", "weapon_mp5sd"} {
		if !Silenced(w) {
			t.Errorf("%s should be suppressed", w)
		}
	}
	for _, w := range []string{"weapon_ak47", "weapon_m4a4", "weapon_mp7", "weapon_mp9", ""} {
		if Silenced(w) {
			t.Errorf("%s should not be suppressed", w)
		}
	}
}

func TestMovementCutoffBandContainsTheBrowsersNominal(t *testing.T) {
	// The browser draws a ring and needs one number; this package scores a
	// player and refuses to guess inside the band weapons.vdata leaves open.
	// They are allowed to differ in that way, but the JS value has to sit
	// inside the Go band or the two disagree about a specific speed.
	src := readLogicJS(t)
	m := regexp.MustCompile(`opts\.cutoff === undefined \? (\d+)`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("no default movement cutoff found in static/sound.logic.js")
	}
	nominal, _ := strconv.ParseFloat(m[1], 64)
	if nominal < MoveCutoffQuiet || nominal > MoveCutoffLoud {
		t.Errorf("sound.logic.js cutoff %v is outside the Go band [%v, %v]",
			nominal, MoveCutoffQuiet, MoveCutoffLoud)
	}
}

func TestShotRadius(t *testing.T) {
	if got := ShotRadius("weapon_ak47"); got != Gunshot {
		t.Errorf("AK: got %v want %v", got, Gunshot)
	}
	if got := ShotRadius("weapon_mp5sd"); got != GunshotSil {
		t.Errorf("MP5-SD: got %v want %v", got, GunshotSil)
	}
	// Unknown weapons are assumed loud: that credits the listener with having
	// heard it, which is the conservative direction for an accusation feature.
	if got := ShotRadius(""); got != Gunshot {
		t.Errorf("unknown weapon: got %v want %v (assume loud)", got, Gunshot)
	}
}

func TestSliceRadius(t *testing.T) {
	if got := SliceRadius(1100, 0); got != 1100 {
		t.Errorf("same height: got %v want 1100", got)
	}
	if got := SliceRadius(1000, 600); math.Abs(got-800) > 1e-9 {
		t.Errorf("3-4-5: got %v want 800", got)
	}
	if got := SliceRadius(1000, -600); math.Abs(got-800) > 1e-9 {
		t.Errorf("sign should not matter: got %v want 800", got)
	}
	if got := SliceRadius(1100, 1100); got != 0 {
		t.Errorf("at the reach: got %v want 0", got)
	}
	if got := SliceRadius(1100, 5000); got != 0 {
		t.Errorf("beyond the reach: got %v want 0 (never negative)", got)
	}
	if got := SliceRadius(1100, math.NaN()); got != 1100 {
		t.Errorf("unknown dz must not shrink the ring: got %v want 1100", got)
	}
}

func TestReachesIs3D(t *testing.T) {
	// 1000 units away on the ground is inside a footstep's 1100...
	if !Reaches(1000, 0, 0, 0, 0, 0, Footstep) {
		t.Error("1000u flat should be audible at the footstep radius")
	}
	// ...but the same 1000 units with 600 of height is 1166 away, and is not.
	// A 2-D test would get this wrong, which is the whole reason it is 3-D.
	if Reaches(1000, 0, 600, 0, 0, 0, Footstep) {
		t.Error("1000u out and 600u up is 1166u away - should NOT be audible")
	}
	if !Reaches(0, 0, 0, 0, 0, 0, Footstep) {
		t.Error("zero distance is always audible")
	}
}

func TestMovementAudibleRefusesToGuessInTheBand(t *testing.T) {
	cases := []struct {
		speed            float64
		audible, certain bool
		why              string
	}{
		{250, true, true, "sprinting"},
		{150, true, true, "the slowest run (Negev) is audible"},
		{149.9, false, false, "just inside the band: unknown, not silent"},
		{135, false, false, "the browser's nominal cutoff sits inside the band"},
		{130.1, false, false, "still in the band"},
		{130, false, true, "the fastest shift-walk is silent"},
		{0, false, true, "standing still"},
		{math.NaN(), false, false, "no speed recorded"},
	}
	for _, c := range cases {
		a, ok := MovementAudible(c.speed)
		if a != c.audible || ok != c.certain {
			t.Errorf("speed %v: got (audible=%v certain=%v), want (%v, %v) - %s",
				c.speed, a, ok, c.audible, c.certain, c.why)
		}
	}
}
