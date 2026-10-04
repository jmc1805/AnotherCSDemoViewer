package moments

import "testing"

// Parses before 2026-09-27 carry every flash twice, the same frame and
// thrower a few hundredths of a unit apart. The index counts it once.
func TestADoubledFlashIsOneMoment(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Flashes = []UtilEvent{
		{Tick: ip(25 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a1"},
		{Tick: ip(25 * tr), X: fp(1.01), Y: fp(2.0), ThrowerName: "a1"},
		{Tick: ip(25 * tr), X: fp(9.0), Y: fp(9.0), ThrowerName: "a2"},
		{Tick: ip(27 * tr), X: fp(1.0), Y: fp(2.0), ThrowerName: "a1"},
	}
	before := len(data.Flashes)
	idx := BuildMatchIndex(data, testMeta(), nil)
	eqInt(t, len(kinds(idx, "flash")), 3, "one row per flash, not per dispatch")
	eqInt(t, len(data.Flashes), before, "the caller's data is not modified")
}

type stubZones struct{}

func (s *stubZones) HasZones(string) bool                          { return true }
func (s *stubZones) ZoneOf(string, float64, float64, *float64) string { return "" }
func (s *stubZones) ZoneUnder(_ string, _, _, _ float64) string {
	return "Middle"
}

// A flash or HE row is zoned by the region it burst over; a standing moment
// (a kill, a smoke) keeps the strict containment test.
func TestAirborneUtilityIsZonedByTheRegionBelow(t *testing.T) {
	data := newMatch([]Kill{mkKill(30*tr, 1, "a1", "b1")}, nil)
	data.Flashes = []UtilEvent{{Tick: ip(25 * tr), X: fp(1), Y: fp(2), Z: fp(435), ThrowerName: "a1"}}
	data.HE = []UtilEvent{{Tick: ip(26 * tr), X: fp(1), Y: fp(2), Z: fp(300), ThrowerName: "a1"}}
	data.Smokes = []UtilEvent{{StartTick: ip(27 * tr), X: fp(1), Y: fp(2), Z: fp(-100), ThrowerName: "a1"}}
	idx := BuildMatchIndex(data, testMeta(), &stubZones{})
	for _, k := range []string{"flash", "he"} {
		if z := kinds(idx, k)[0].Attrs["zone"]; z != "Middle" {
			t.Errorf("%s: zone %v, want Middle", k, z)
		}
	}
	if z := kinds(idx, "smoke")[0].Attrs["zone"]; z != nil {
		t.Errorf("smoke: zone %v, want the strict lookup's none", z)
	}
}
