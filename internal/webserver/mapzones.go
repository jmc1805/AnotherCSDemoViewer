package webserver

import (
	"net/http"
	"regexp"

	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

var mapNameRe = regexp.MustCompile(`^[a-z0-9_]+$`)

// GET /map-zones?map=<name> - {ok, map, zones: [{name, mins, maxs}]}: the
// map's Valve callout regions (internal/analysis/mapzones), for the Multi
// Match Analyser's zone labels, Positions tab and outlines. A map with no
// extracted zones answers an empty list - that is a normal state, not an
// error (Settings extracts them).
func (s *Server) handleMapZones(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	name, _ := arg(r, "map")
	canon := maps.Canonical(name)
	if !mapNameRe.MatchString(canon) {
		// Map names are [a-z0-9_]; anything else ("../x") is not a map and
		// must not reach the zone store, which reads <name>.json from disk.
		s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "map", canon, "zones", []any{}))
		return
	}
	zones := s.zones.Zones(canon)
	out := make([]any, len(zones))
	for i, z := range zones {
		out[i] = pyval.NewDict("name", z.Name,
			"mins", []any{z.Mins[0], z.Mins[1], z.Mins[2]},
			"maxs", []any{z.Maxs[0], z.Maxs[1], z.Maxs[2]})
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "map", canon, "zones", out))
}
