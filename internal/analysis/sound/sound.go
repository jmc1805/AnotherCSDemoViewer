// Package sound is the Go twin of static/sound.logic.js: how far a CS2 sound
// carries, and whether it reaches a given listener.
//
// The browser needs these numbers to draw audibility rings; the Overwatch
// analysis needs them to answer a different and much more consequential
// question - "could this player legitimately have known where that enemy
// was?" - so the table lives in both languages and sound_parity_test.go reads
// the JavaScript as text and fails if the two drift. Same arrangement, and the
// same reason, as internal/maps ↔ static/maps.logic.js.
//
// CS2_SOUND.md is the research behind every constant and
// tools/extract_sound_params.py re-derives them from the game's own VPK. Do
// not adjust one by eye; the point of keeping a pair of files is that neither
// is a place where a number can be quietly nudged.
package sound

import (
	"math"
	"regexp"
	"strings"
)

// Audible distances in world units, transcribed from the named soundevent's
// distance_volume_mapping_curve. static/sound.logic.js carries the full
// commentary on why a curve reduces to a single radius (the engine culls the
// voice at the curve's zero) and why loud sounds take their ceiling from a
// *Distant child rather than the parent event.
const (
	Footstep   = 1100.0 // Base.Footstep - identical on all 144 surfaces
	Gunshot    = 2869.0 // Weapon_*.Single + *.SingleDistant (2868.57)
	GunshotSil = 1400.0 // Weapon_USP.SilencedShot - no distant layer exists
	Explosion  = 2800.0 // BaseGrenade/Flashbang .Explode + .ExplodeDistant
	FireIgnite = 3000.0 // Molotov.Start
	FireLoop   = 1200.0 // Inferno.Loop
	BombPlant  = 4100.0 // c4.plant - the loudest sound in the game
	BombDefuse = 2000.0 // c4.disarmstart / c4.disarmfinish
)

// GrenadeThrow is how far a grenade throw is heard: Flashbang.Throw,
// Decoy.Throw and Grenade.Throw.Gear all end at 1100u (the pin pull,
// Flashbang.PullPin, at 1107u). Transcribed 2026-09-18 with
// tools/extract_sound_params.py --all. It localises the THROWER, which is why
// cmd/overwatch counts it as information; the 2D viewer does not draw it, so
// it is not in Radii and sound.logic.js has no twin to keep in parity.
const GrenadeThrow = 1100.0

// Radii is the same table under the keys sound.logic.js uses, so the parity
// test can compare the two without spelling the pairing out a second time.
var Radii = map[string]float64{
	"footstep":    Footstep,
	"gunshot":     Gunshot,
	"gunshot_sil": GunshotSil,
	"explosion":   Explosion,
	"fire_ignite": FireIgnite,
	"fire_loop":   FireLoop,
	"bomb_plant":  BombPlant,
	"bomb_defuse": BombDefuse,
}

// The silent-movement cutoff is the one quantity here that is NOT in the game
// files: whether to emit a footstep is game code, and every surface's event
// carries the same 1100u curve regardless. scripts/weapons.vdata bounds it -
// the slowest run is the Negev at 150 u/s, the fastest shift-walk is the knife
// at ~130 - so any fixed threshold in (130, 150] makes every walk silent and
// every run audible.
//
// Rather than pick one and pretend, MovementAudible reports the band between
// them as uncertain and callers drop those samples. An analysis that accuses
// people should not resolve its own ambiguity by guessing.
const (
	MoveCutoffQuiet = 130.0 // at or below: certainly silent
	MoveCutoffLoud  = 150.0 // at or above: certainly audible
)

// CueMemoryTicks is how long a one-shot cue still counts as knowledge.
//
// A gunshot tells you where someone was, and that stays useful for a while: at
// the 250 u/s maximum run speed an enemy covers 500 units in this window,
// small against the 2869u the shot carried. There is nothing in the game files
// to measure this against - it is a claim about human memory, not about audio -
// so the value is deliberately GENEROUS.
//
// The direction matters. A longer memory means more enemies count as heard,
// so fewer pair-ticks count as unknowable, so the features built on this
// accuse fewer people. Erring long is erring safe.
const CueMemoryTicks = 128 // 2 s at 64 tick

// silenced matches the three weapons whose fire event carries the suppressed
// curve and has no *Distant layer, per m_eSilencerType in scripts/weapons.vdata.
// The MP5-SD is the one that is easy to miss: its soundevent is named
// Weapon_MP5.Single, exactly like an ordinary rifle's.
var silenced = regexp.MustCompile(`(usps|usp_silencer|m4a1_silencer|mp5sd)`)

// Silenced reports whether a weapon name is one of CS2's suppressed weapons.
func Silenced(weapon string) bool {
	return silenced.MatchString(strings.ToLower(weapon))
}

// ShotRadius is how far one shot from this weapon carries, in world units. An
// unknown weapon is assumed loud, which is the safe direction here: it credits
// the listener with having heard it.
func ShotRadius(weapon string) float64 {
	if Silenced(weapon) {
		return GunshotSil
	}
	return Gunshot
}

// SliceRadius is the ground-plane radius of an audible sphere seen from dz
// above or below its centre.
//
// CS2 attenuates on a straight-line 3-D distance, so a sound fills a sphere
// and a flat circle is only its widest slice. Callers holding both z
// coordinates should use Reaches instead; this exists for the plan-view case
// and mirrors SoundLogic.sliceRadius.
func SliceRadius(radius, dz float64) float64 {
	if math.IsNaN(dz) || math.IsInf(dz, 0) {
		return radius
	}
	r2 := radius*radius - dz*dz
	if r2 <= 0 {
		return 0
	}
	return math.Sqrt(r2)
}

// Reaches reports whether a sound of the given radius made at (sx,sy,sz) is
// audible to a listener at (lx,ly,lz).
//
// Straight-line 3-D distance, because that is what CS2's calc_distance
// operator does: two float3s, no flattening anywhere in the stack. It ignores
// occlusion entirely - CS2 runs Steam Audio, where a wall applies a per-band
// transmission filter rather than a cutoff - so this is an UPPER BOUND on
// audibility. For anything that scores a player that is the right way to be
// wrong: it over-credits the legitimate information channel.
func Reaches(sx, sy, sz, lx, ly, lz, radius float64) bool {
	dx, dy, dz := sx-lx, sy-ly, sz-lz
	return dx*dx+dy*dy+dz*dz <= radius*radius
}

// MovementAudible reports whether a player moving at this speed is making
// footstep noise, and whether that answer is certain.
//
// certain is false inside the (130, 150) band weapons.vdata leaves open, where
// the same speed is a run with one weapon and a walk with another. A caller
// scoring a player must drop those samples rather than resolve the ambiguity
// in either direction.
func MovementAudible(speed float64) (audible, certain bool) {
	switch {
	case math.IsNaN(speed):
		return false, false
	case speed >= MoveCutoffLoud:
		return true, true
	case speed <= MoveCutoffQuiet:
		return false, true
	default:
		return false, false
	}
}
