package main

import (
	"math"
	"testing"

	"github.com/markus-wa/demoinfocs-golang/v5/pkg/demoinfocs/common"

	"github.com/cs2viewer/demoinfocs/internal/analysis/sound"
)

// shotRadiusOf switches on the demoinfocs equipment TYPE rather than a name,
// because this file's weaponName emits display names ("M4A1") while the econ
// name weapon_m4a1 is a different gun (the M4A4). These cases are the
// inversion that makes a string bridge dangerous.
func TestShotRadiusOfUsesTheTypeNotTheName(t *testing.T) {
	cases := []struct {
		eq   common.EquipmentType
		want float64
		why  string
	}{
		{common.EqAK47, sound.Gunshot, "ordinary rifle"},
		{common.EqAWP, sound.Gunshot, "ordinary sniper"},
		{common.EqUSP, sound.GunshotSil, "USP-S is suppressed"},
		{common.EqM4A1, sound.GunshotSil, "EqM4A1 is the M4A1-S, despite displaying as M4A1"},
		{common.EqMP5, sound.GunshotSil, "MP5-SD is suppressed, and its event is named like a rifle's"},
		{common.EqM4A4, sound.Gunshot, "the M4A4 is NOT the silenced M4 - the near miss that matters"},
		{common.EqMP7, sound.Gunshot, "the MP7 is not an MP5-SD"},
		{common.EqP2000, sound.Gunshot, "the P2000 is not a USP-S"},
	}
	for _, c := range cases {
		eq := &common.Equipment{Type: c.eq}
		if got := shotRadiusOf(eq); got != c.want {
			t.Errorf("%v (%s): got %v want %v", c.eq, c.why, got, c.want)
		}
	}
	// A weapon we could not read is assumed loud, which credits the listener
	// with having heard it - the direction that accuses fewer people.
	if got := shotRadiusOf(nil); got != sound.Gunshot {
		t.Errorf("nil weapon: got %v want %v (assume loud)", got, sound.Gunshot)
	}
}

// at builds a player state; only the fields audible() reads are set.
func at(x, y, z, speed float64) *pstate {
	return &pstate{x: x, y: y, z: z, ex: x, ey: y, ez: z + 64, speed: speed}
}

func TestAudibleMovement(t *testing.T) {
	c := newExtractor(nil)
	obs := at(0, 0, 0, 0)

	// Running well inside the 1100u footstep radius.
	if heard, certain := c.audible(1, at(500, 0, 0, 250), obs, 1000); !heard || !certain {
		t.Errorf("running at 500u: got (%v,%v) want (true,true)", heard, certain)
	}
	// Running, but too far for a footstep to carry.
	if heard, certain := c.audible(1, at(2000, 0, 0, 250), obs, 1000); heard || !certain {
		t.Errorf("running at 2000u: got (%v,%v) want (false,true)", heard, certain)
	}
	// Standing still makes no noise at any distance.
	if heard, certain := c.audible(1, at(100, 0, 0, 0), obs, 1000); heard || !certain {
		t.Errorf("stationary: got (%v,%v) want (false,true)", heard, certain)
	}
	// Shift-walking: certainly silent.
	if heard, certain := c.audible(1, at(100, 0, 0, 120), obs, 1000); heard || !certain {
		t.Errorf("walking: got (%v,%v) want (false,true)", heard, certain)
	}
}

// The (130, 150) speed band is the part weapons.vdata does not settle, and a
// feature that can contribute to accusing someone must abstain there rather
// than pick a side.
func TestAudibleAbstainsInTheSpeedBand(t *testing.T) {
	c := newExtractor(nil)
	obs := at(0, 0, 0, 0)
	for _, speed := range []float64{131, 135, 140, 149} {
		heard, certain := c.audible(1, at(200, 0, 0, speed), obs, 1000)
		if heard || certain {
			t.Errorf("speed %v: got (%v,%v) want (false,false) - undecidable", speed, heard, certain)
		}
	}
	// NaN speed is undecidable too, not silent.
	if heard, certain := c.audible(1, at(200, 0, 0, math.NaN()), obs, 1000); heard || certain {
		t.Errorf("NaN speed: got (%v,%v) want (false,false)", heard, certain)
	}
}

func TestAudibleGunshotSettlesTheAmbiguousCase(t *testing.T) {
	c := newExtractor(nil)
	obs := at(0, 0, 0, 0)

	// An enemy moving at an ambiguous speed who ALSO just fired is decided:
	// the gunshot is checked first precisely so this returns certain.
	c.lastShot[7] = shotCue{tick: 990, x: 1500, y: 0, z: 64, radius: sound.Gunshot}
	if heard, certain := c.audible(7, at(1500, 0, 0, 140), obs, 1000); !heard || !certain {
		t.Errorf("ambiguous speed + recent gunshot: got (%v,%v) want (true,true)", heard, certain)
	}

	// Older than the memory window: the cue no longer counts.
	c.lastShot[8] = shotCue{tick: 1000 - sound.CueMemoryTicks - 1, x: 100, y: 0, z: 64, radius: sound.Gunshot}
	if heard, certain := c.audible(8, at(100, 0, 0, 0), obs, 1000); heard || !certain {
		t.Errorf("stale gunshot: got (%v,%v) want (false,true)", heard, certain)
	}

	// A suppressed shot carries 1400, not 2869, so at 2000u it is not heard -
	// this is the whole reason shotRadiusOf exists.
	c.lastShot[9] = shotCue{tick: 1000, x: 2000, y: 0, z: 64, radius: sound.GunshotSil}
	if heard, certain := c.audible(9, at(2000, 0, 0, 0), obs, 1000); heard || !certain {
		t.Errorf("suppressed shot at 2000u: got (%v,%v) want (false,true)", heard, certain)
	}
	// The same shot from an unsuppressed weapon IS heard at that distance.
	c.lastShot[10] = shotCue{tick: 1000, x: 2000, y: 0, z: 64, radius: sound.Gunshot}
	if heard, certain := c.audible(10, at(2000, 0, 0, 0), obs, 1000); !heard || !certain {
		t.Errorf("unsuppressed shot at 2000u: got (%v,%v) want (true,true)", heard, certain)
	}
}

// CS2 attenuates on a 3-D distance, and on Nuke and Vertigo that is the
// difference between "audible" and "a floor away".
func TestAudibleIs3D(t *testing.T) {
	c := newExtractor(nil)
	obs := at(0, 0, 0, 0)

	// 1000u out on the flat: inside the footstep radius.
	if heard, _ := c.audible(1, at(1000, 0, 0, 250), obs, 1000); !heard {
		t.Error("running 1000u away on the flat should be audible")
	}
	// The same 1000u out, but 900 units up. The observer's ears are at z+64,
	// so the separation is ~836 and the true distance ~1304 - beyond 1100.
	// A 2-D test would call this audible.
	if heard, _ := c.audible(1, at(1000, 0, 900, 250), obs, 1000); heard {
		t.Error("running 1000u away and 900u up is >1100u in 3-D - should NOT be audible")
	}
}
