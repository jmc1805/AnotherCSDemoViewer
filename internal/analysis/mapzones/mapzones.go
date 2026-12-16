// Package mapzones serves Valve's own named callout regions (env_cs_place
// entities), lazily loaded per canonical map name and cached in memory.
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
package mapzones

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/maps"
)

// Zone is one Valve env_cs_place callout region: an axis-aligned box plus
// its name (e.g. "LongA", "MidDoors"). The shape written by
// internal/assets' zone extraction and tools/assets/extract_map_zones.mjs.
type Zone struct {
	Name string     `json:"name"`
	Mins [3]float64 `json:"mins"`
	Maxs [3]float64 `json:"maxs"`
}

// Store loads and queries zone data, caching every result (including a
// miss) per canonical map name for the store's lifetime: zone data is
// static while the process runs. The map's two-value read (v, ok :=
// cache[key]) is what tells a cached "no zones for this map" apart from
// "never looked up".
type Store struct {
	// AnalysisDataDir/SeedDir are paths.Config's AnalysisDataDir and
	// MapZonesSeedDir - passed explicitly (not read from a global) so this
	// package has no hidden dependency on process-wide state.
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

// Zones returns every callout region of a map (nil when it has none), for
// the browser - static/zones.logic.js runs the same smallest-box lookup on
// the client, so the Multi Match Analyser can name a player's zone at every
// frame without a request per frame. The slice is shared: don't modify it.
func (s *Store) Zones(mapName string) []Zone {
	return s.load(maps.Canonical(mapName))
}

// Reset forgets every loaded map, so zones extracted while the app runs are
// read on the next lookup.
func (s *Store) Reset() {
	s.mu.Lock()
	s.cache = map[string][]Zone{}
	s.mu.Unlock()
}

// ModTime is the modification time of the zone file a lookup for mapName
// reads (the extracted file, else the seed), or the zero time when neither
// exists. Caches built from zones compare against it.
func (s *Store) ModTime(mapName string) time.Time {
	canon := maps.Canonical(mapName)
	for _, p := range []string{s.zonesPath(canon), s.seedPath(canon)} {
		if info, err := os.Stat(p); err == nil {
			return info.ModTime()
		}
	}
	return time.Time{}
}

// HasZones is the "has_zones" cap: whether this map's callout regions have
// actually been extracted. A map with no zone file must hide the Zone
// filter, not show one that always answers "unknown".
func (s *Store) HasZones(mapName string) bool {
	return len(s.load(maps.Canonical(mapName))) > 0
}

// ZoneOf returns the smallest Valve-named callout region containing
// (x, y[, z]), or "" when the map has no zone data or the point falls
// outside every box.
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
// to resolve when it IS available. x and y are required: callers check that
// a moment has a position before asking.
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

// Label is a callout name as people say it: "BombsiteB" → "B Site",
// "CTSpawn" → "CT Spawn", "TopofMid" → "Top of Mid", "MidDoors" →
// "Mid Doors". Same rules as static/zones.logic.js's label(); the Go and JS
// tests read the same shared label cases.
func Label(name string) string {
	if len(name) == len("BombsiteA") && strings.HasPrefix(name, "Bombsite") && isUpper(name[8]) {
		return name[8:] + " Site"
	}
	b := []byte(name)
	var out []byte
	for i := 0; i < len(b); i++ {
		c := b[i]
		// "…of" glued to the next word: TopofMid, BackofB.
		if i > 0 && c == 'o' && i+2 < len(b) && b[i+1] == 'f' && isLower(b[i-1]) && isUpper(b[i+2]) {
			out = append(out, " of "...)
			i++
			continue
		}
		if i > 0 && len(out) > 0 && out[len(out)-1] != ' ' {
			prev := b[i-1]
			switch {
			case isLower(prev) && (isUpper(c) || isDigit(c)): // MidDoors, Stairs2
				out = append(out, ' ')
			case isUpper(prev) && isUpper(c) && i+1 < len(b) && isLower(b[i+1]): // CTSpawn, ABoost
				out = append(out, ' ')
			}
		}
		out = append(out, c)
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
