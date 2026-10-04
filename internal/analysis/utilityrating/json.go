package utilityrating

import "github.com/cs2viewer/demoinfocs/internal/pyval"

// MarshalJSON writes steam_id as null for a player the match's ranks[]
// never named - Python's steam_by_name.get(name) is None there, and both the
// .utility.json cache and /utility-rating carry it.
func (p PlayerResult) MarshalJSON() ([]byte, error) {
	type plain PlayerResult
	var sid any
	if p.SteamID != "" {
		sid = p.SteamID
	}
	return pyval.Marshal(struct {
		plain
		SteamID any `json:"steam_id"`
	}{plain(p), sid})
}
