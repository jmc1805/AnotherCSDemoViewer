// Package mapzones is the Go destination for analysis/mapzones.py, per
// GO_MIGRATION.md's Phase 1 - Valve's own named callout regions
// (env_cs_place entities), lazily loaded per canonical map name and cached
// in memory.
//
// Two places a map's zones can live, the install's own extraction winning
// when both exist:
//
//	<AnalysisDataDir>/map_zones/<map>.json   an install's own extraction -
//	                                          fresher, e.g. after a map
//	                                          update changed a callout
//	<SeedDir>/map_zones/<map>.json           committed, ships with the app
//
// A map covered by neither degrades to "no opinion" (no zones, HasZones
// false) rather than erroring - every lookup here must stay total, since
// an uncalibrated or freshly-added map is a normal, expected state, not an
// error.
//
// NO PYTHON TEST ORACLE EXISTS for analysis/mapzones.py (confirmed: no
// test/mapzones*.py file in the repo) - this port's tests are written
// directly against the docstring/algorithm rather than translated from a
// fixture, which is lower-risk here than it would be for a statistically
// dense function (see matchsummary's oracle note for the contrast) because
// the logic is simple, deterministic axis-aligned-box containment with no
// tuned constants - but it is still flagged, per GO_MIGRATION.md's
// convention of calling out where the "oracle, never re-derive" rule
// couldn't be followed.
package mapzones

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/maps"
)

// Zone is one Valve env_cs_place callout region: an axis-aligned box plus
// its name (e.g. "LongA", "MidDoors"). Matches the shape written by
// mapzone_extract.py / tools/extract_map_zones.mjs.
type Zone struct {
	Name string     `json:"name"`
	Mins [3]float64 `json:"mins"`
	Maxs [3]float64 `json:"maxs"`
}

// Store loads and queries zone data, caching every result (including a
// miss) per canonical map name for the store's lifetime - matches
// analysis/mapzones.py's module-level _CACHE, which is deliberately
// "cache forever, including misses" since zone data is static for a
// process's run (see that file's comment). A Go map's two-value read
// (v, ok := cache[key]) is what lets a cached "no zones for this map" be
// represented at all, distinct from "never looked up" - a plain nil-slice
// zero value can't do that on its own.
type Store struct {
	// AnalysisDataDir/SeedDir are paths.Config's AnalysisDataDir and
	// MapZonesSeedDir - passed explicitly (not read from a global) so this
	// package has no hidden dependency on process-wide state, matching
	// this migration's paths.go pattern.
	AnalysisDataDir string
	SeedDir         string

	mu    sync.Mutex
	cache map[string][]Zone
}

// NewStore constructs a Store. analysisDataDir and seedDir are
// paths.Config.AnalysisDataDir and paths.Config.MapZonesSeedDir.
func NewStore(analysisDataDir, seedDir string) *Store {
	return &Store{
		AnalysisDataDir: analysisDataDir,
		SeedDir:         seedDir,
		cache:           map[string][]Zone{},
	}
}

func (s *Store) zonesPath(canon string) string {
	return filepath.Join(s.AnalysisDataDir, "map_zones", canon+".json")
}

func (s *Store) seedPath(canon string) string {
	return filepath.Join(s.SeedDir, canon+".json")
}

func (s *Store) load(canon string) []Zone {
	s.mu.Lock()
	defer s.mu.Unlock()
	if zones, ok := s.cache[canon]; ok {
		return zones
	}
	var zones []Zone
	for _, p := range []string{s.zonesPath(canon), s.seedPath(canon)} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var z []Zone
		if err := json.Unmarshal(data, &z); err != nil {
			continue
		}
		zones = z
		break
	}
	s.cache[canon] = zones
	return zones
}

// HasZones is the "has_zones" cap: whether this map's callout regions have
// actually been extracted. A map with no zone file must hide the Zone
// filter, not show one that always answers "unknown". Matches
// analysis/mapzones.py's has_zones().
func (s *Store) HasZones(mapName string) bool {
	return len(s.load(maps.Canonical(mapName))) > 0
}

// ZoneOf returns the smallest Valve-named callout region containing
// (x, y[, z]), or "" when the map has no zone data or the point falls
// outside every box. Matches analysis/mapzones.py's zone_of().
//
// Boxes are exact axis-aligned volumes - env_cs_place entities are
// authored as literal box brushes - so the smallest CONTAINING box is the
// correct most-specific answer for any deliberately nested/overlapping
// regions, not a heuristic.
//
// z is optional (nil skips the z bound): a moment with no reliable Z (an
// execute's centroid, an old parse) still gets a 2D-only match rather than
// no zone at all - it just can't disambiguate two floors stacked in the
// same X/Y footprint on Nuke/Vertigo, which is exactly the case z exists
// to resolve when it IS available.
//
// Unlike analysis/mapzones.py, x and y themselves are plain (non-optional)
// float64 here rather than accepting a "missing" state - every real caller
// (moments.py's index-build pass) already guards for a moment having a
// position before calling this, so "x is None" was never actually reached
// in practice; making that a Go type-level guarantee instead of a runtime
// check is a deliberate, documented simplification, not an oversight.
func (s *Store) ZoneOf(mapName string, x, y float64, z *float64) string {
	zone, _ := s.ZoneAt(mapName, x, y, z)
	return zone.Name
}

// ZoneAt is ZoneOf returning the whole region - its box as well as its name -
// and whether one was found. cmd/overwatch uses the box as the extent a
// callout ("one B apps") conveys.
func (s *Store) ZoneAt(mapName string, x, y float64, z *float64) (Zone, bool) {
	zones := s.load(maps.Canonical(mapName))
	var best Zone
	bestVol := math.Inf(1)
	found := false
	for _, zone := range zones {
		if !(zone.Mins[0] <= x && x <= zone.Maxs[0]) {
			continue
		}
		if !(zone.Mins[1] <= y && y <= zone.Maxs[1]) {
			continue
		}
		if z != nil && !(zone.Mins[2] <= *z && *z <= zone.Maxs[2]) {
			continue
		}
		vol := (zone.Maxs[0] - zone.Mins[0]) * (zone.Maxs[1] - zone.Mins[1]) * (zone.Maxs[2] - zone.Mins[2])
		if !found || vol < bestVol {
			best, bestVol, found = zone, vol, true
		}
	}
	return best, found
}

// ZoneUnder names the region a point in the AIR is over, or "" when none is.
// A detonation point is not a standing position: a pop-flash goes off hundreds
// of units above the floor, above every env_cs_place box, which Valve authors
// from floor to about head height. So ZoneOf answered "no zone" for 40 of one
// player's 44 flashes over Mirage mid (bursts at z≈435 above a Middle box
// topping out at z=-16).
//
// A point inside a box still gets that box (ZoneAt, unchanged). Otherwise the
// candidates are the boxes whose x/y contain the point and whose FLOOR is below
// it, and the one whose top is nearest below the point wins (smallest volume on
// a tie). Taking the nearest top rather than dropping z altogether is what keeps
// a stacked map right: a flash over Nuke's A site lies above both floors' boxes
// and must name the upper one, and one in Ramp lies below the upper floor's
// floor, so the upper boxes are not candidates at all.
func (s *Store) ZoneUnder(mapName string, x, y, z float64) string {
	if zone, ok := s.ZoneAt(mapName, x, y, &z); ok {
		return zone.Name
	}
	zones := s.load(maps.Canonical(mapName))
	var best Zone
	bestTop, bestVol := math.Inf(-1), math.Inf(1)
	found := false
	for _, zone := range zones {
		if !(zone.Mins[0] <= x && x <= zone.Maxs[0] && zone.Mins[1] <= y && y <= zone.Maxs[1]) {
			continue
		}
		if zone.Mins[2] > z {
			continue
		}
		top := zone.Maxs[2]
		vol := (zone.Maxs[0] - zone.Mins[0]) * (zone.Maxs[1] - zone.Mins[1]) * (zone.Maxs[2] - zone.Mins[2])
		if !found || top > bestTop || (top == bestTop && vol < bestVol) {
			best, bestTop, bestVol, found = zone, top, vol, true
		}
	}
	return best.Name
}
