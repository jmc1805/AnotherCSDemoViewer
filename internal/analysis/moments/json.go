package moments

import "github.com/cs2viewer/demoinfocs/internal/pyval"

// This package stores "no value" as "" in string fields (see types.go's
// package doc). In the .moments.json cache and every JSON route built on
// the index these fields are written as null instead.

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// MarshalJSON writes player/side/other/other_side as null when empty.
func (m Moment) MarshalJSON() ([]byte, error) {
	type plain Moment
	return pyval.Marshal(struct {
		plain
		Player    any `json:"player"`
		Side      any `json:"side"`
		Other     any `json:"other"`
		OtherSide any `json:"other_side"`
	}{plain(m), nullIfEmpty(m.Player), nullIfEmpty(m.Side), nullIfEmpty(m.Other), nullIfEmpty(m.OtherSide)})
}

// MarshalJSON writes bomb_site as null when no bomb was planted.
func (r RoundRow) MarshalJSON() ([]byte, error) {
	type plain RoundRow
	return pyval.Marshal(struct {
		plain
		BombSite any `json:"bomb_site"`
	}{plain(r), nullIfEmpty(r.BombSite)})
}

// MarshalJSON writes steam_id as null for a player with no ranks[] row.
func (p IndexPlayer) MarshalJSON() ([]byte, error) {
	type plain IndexPlayer
	return pyval.Marshal(struct {
		plain
		SteamID any `json:"steam_id"`
	}{plain(p), nullIfEmpty(p.SteamID)})
}
