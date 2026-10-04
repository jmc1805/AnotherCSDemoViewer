// Package moments is the Go destination for analysis/moments.py, per
// GO_MIGRATION.md's Phase 3: the moment index - one flat, pre-derived,
// queryable record per interesting thing that happened in a match (every
// kill from both sides, every piece of utility, every round). This is the
// data layer behind internal/analysis/query's predicate engine.
//
// Sources entirely from the already-parsed match JSON - no 2nd-pass
// extractor, no .dem, no tick chunks. Same posture as
// internal/analysis/utilityrating.
//
// Two hard rules, both about size, carried over unchanged:
//  1. Never touch grenades[] - ~205k trajectory points, 95% of the
//     document, nothing a query would ever filter on. This package's
//     MatchData type has no field for it at all, so a caller literally
//     cannot pass it through by accident.
//  2. Build one match at a time - the resulting index is ~150 KB per
//     match, the source documents are not.
//
// DESIGN NOTE on Moment.Attrs: Python builds each moment as a dict whose
// key set genuinely differs by `kind` (a kill row and a clutch row share
// almost no attribute names). A fixed Go struct with `omitempty` cannot
// represent this correctly - many attributes are meaningful at their zero
// value (`hs: false`, `enabled_kills: 0`), so `omitempty` would silently
// drop real data instead of absent data, breaking the "absent != zero"
// rule CLAUDE.md states as a hard convention. `Attrs map[string]any` is
// therefore the honest translation of what this data actually is: a
// JSON object built dynamically per moment kind. `nil` inside the map is
// Python's `None` (marshals to JSON `null`); every attribute this package
// sets is set explicitly, including false/0/"" values, never omitted.
//
// DESIGN NOTE on optional fields outside Attrs: numeric fields that can be
// genuinely absent (a tick, a coordinate) use pointers, since 0 is a legal
// value for all of them. String fields that can be absent (player, side,
// bomb site, ...) use a plain string with "" standing in for Python's
// None - safe because no real value in this domain is ever the empty
// string, and every place Python spells `is None` on these fields is
// already a truthiness/equality check that "" satisfies identically. This
// keeps the huge surface of this port readable; where the wire-exact
// null-vs-"" distinction matters, Phase 4's JSON-semantic parity differ
// (GO_MIGRATION.md §5) is where it gets checked, not here.
package moments

// ── Input: the subset of match JSON this package reads ───────────────────

type Economy struct {
	CTEquip *int `json:"ct_equip,omitempty"`
	TEquip  *int `json:"t_equip,omitempty"`
}

// Round is one processed_matches/<match>.json rounds[] entry. WinnerSide/
// Winner mirror internal/matchsummary.Round's same fallback (older field
// name), via roundWinner() in this package.
type Round struct {
	RoundNum   *int     `json:"round_num,omitempty"`
	Start      *int     `json:"start,omitempty"`
	FreezeEnd  *int     `json:"freeze_end,omitempty"`
	End        *int     `json:"end,omitempty"`
	WinnerSide string   `json:"winner_side,omitempty"`
	Winner     string   `json:"winner,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	BombPlant  *int     `json:"bomb_plant,omitempty"`
	BombSite   string   `json:"bomb_site,omitempty"`
	Economy    *Economy `json:"economy,omitempty"`
}

// Kill is one processed_matches/<match>.json kills[] entry. Coordinates
// are pointers with no omitempty semantics relied upon for decoding - a
// pre-2026-08-19 parse simply lacks the keys, leaving these nil, and 0 is
// a legal world coordinate once they exist.
type Kill struct {
	Tick          *int     `json:"tick,omitempty"`
	RoundNum      *int     `json:"round_num,omitempty"`
	AttackerName  string   `json:"attacker_name,omitempty"`
	AttackerSide  string   `json:"attacker_side,omitempty"`
	VictimName    string   `json:"victim_name,omitempty"`
	VictimSide    string   `json:"victim_side,omitempty"`
	AssisterName  string   `json:"assister_name,omitempty"`
	AssistFlash   bool     `json:"assist_flash,omitempty"`
	Weapon        string   `json:"weapon,omitempty"`
	Headshot      bool     `json:"headshot,omitempty"`
	Wallbang      bool     `json:"wallbang,omitempty"`
	ThroughSmoke  bool     `json:"through_smoke,omitempty"`
	NoScope       bool     `json:"noscope,omitempty"`
	AttackerBlind bool     `json:"attacker_blind,omitempty"`
	AttackerAir   bool     `json:"attacker_air,omitempty"`
	Suicide       bool     `json:"suicide,omitempty"`
	AttackerX     *float64 `json:"attacker_x,omitempty"`
	AttackerY     *float64 `json:"attacker_y,omitempty"`
	AttackerZ     *float64 `json:"attacker_z,omitempty"`
	VictimX       *float64 `json:"victim_x,omitempty"`
	VictimY       *float64 `json:"victim_y,omitempty"`
	VictimZ       *float64 `json:"victim_z,omitempty"`
}

// Damage is one processed_matches/<match>.json damage[] entry.
type Damage struct {
	Tick         *int   `json:"tick,omitempty"`
	RoundNum     *int   `json:"round_num,omitempty"`
	AttackerName string `json:"attacker_name,omitempty"`
	AttackerSide string `json:"attacker_side,omitempty"`
	VictimName   string `json:"victim_name,omitempty"`
	VictimSide   string `json:"victim_side,omitempty"`
	DmgHealth    *int   `json:"dmg_health,omitempty"`
	Weapon       string `json:"weapon,omitempty"`
}

// Blind is one processed_matches/<match>.json blind[] entry. RoundNum has
// no counterpart in the real parser today (confirmed by direct grep of
// cmd/parser) but is decoded anyway per this package's "additive field"
// convention - see round_lookup's fallback and _round_num_of's precedence
// test in moments_test.py.
type Blind struct {
	Tick          *int    `json:"tick,omitempty"`
	RoundNum      *int    `json:"round_num,omitempty"`
	AttackerName  string  `json:"attacker_name,omitempty"`
	AttackerSide  string  `json:"attacker_side,omitempty"`
	VictimName    string  `json:"victim_name,omitempty"`
	VictimSide    string  `json:"victim_side,omitempty"`
	BlindDuration float64 `json:"blind_duration,omitempty"`
}

// Shot is one processed_matches/<match>.json shots[] entry (only the
// fields roster_side_map needs).
type Shot struct {
	Tick       *int   `json:"tick,omitempty"`
	RoundNum   *int   `json:"round_num,omitempty"`
	PlayerName string `json:"player_name,omitempty"`
	PlayerSide string `json:"player_side,omitempty"`
}

// UtilEvent covers smokes[]/infernos[]/flashes[]/he[] - all four share the
// same fields this package reads (SmokeEvent and GrenadeDetonate in
// cmd/parser have different Go types but an identical JSON subset here).
type UtilEvent struct {
	Tick        *int     `json:"tick,omitempty"`       // flashes[]/he[]
	StartTick   *int     `json:"start_tick,omitempty"` // smokes[]/infernos[]
	RoundNum    *int     `json:"round_num,omitempty"`
	X           *float64 `json:"X,omitempty"`
	Y           *float64 `json:"Y,omitempty"`
	Z           *float64 `json:"Z,omitempty"`
	ThrowerName string   `json:"thrower_name,omitempty"`
	Weapon      string   `json:"weapon,omitempty"` // infernos[] only
}

// BombEvent is one processed_matches/<match>.json bomb[] entry (only
// plant events, read for _site_centroids).
type BombEvent struct {
	Tick     *int     `json:"tick,omitempty"`
	Event    string   `json:"event,omitempty"`
	X        *float64 `json:"X,omitempty"`
	Y        *float64 `json:"Y,omitempty"`
	Name     string   `json:"name,omitempty"`
	Bombsite string   `json:"bombsite,omitempty"`
}

// RankRow is one processed_matches/<match>.json ranks[] entry.
type RankRow struct {
	Name     string `json:"name,omitempty"`
	SteamID  string `json:"steam_id,omitempty"`
	RankType *int   `json:"rank_type,omitempty"`
	Rank     *int   `json:"rank,omitempty"`
}

// MatchData is the subset of processed match JSON this package reads -
// deliberately no field for grenades[] (see package doc, hard rule #1).
type MatchData struct {
	MapName  string      `json:"mapName,omitempty"`
	Rounds   []Round     `json:"rounds,omitempty"`
	Kills    []Kill      `json:"kills,omitempty"`
	Damage   []Damage    `json:"damage,omitempty"`
	Blind    []Blind     `json:"blind,omitempty"`
	Shots    []Shot      `json:"shots,omitempty"`
	Smokes   []UtilEvent `json:"smokes,omitempty"`
	Infernos []UtilEvent `json:"infernos,omitempty"`
	Flashes  []UtilEvent `json:"flashes,omitempty"`
	HE       []UtilEvent `json:"he,omitempty"`
	Bomb     []BombEvent `json:"bomb,omitempty"`
	Ranks    []RankRow   `json:"ranks,omitempty"`
}

// Meta is app.py's _match_meta() dict - map/mode/date come from here, NOT
// from MatchData, whose mode/timestamp fields are declared by the parser
// but always empty on disk (they're encoded in the filename instead).
type Meta struct {
	File        string
	Stem        string
	Map         string
	Mode        string
	PlayedEpoch *int64
	PlayedLabel string
	Demo        string
}

// ── Output: the built index ───────────────────────────────────────────────

// Moment is one row of the index - see this file's package doc for why
// Attrs is map[string]any rather than a fixed struct.
type Moment struct {
	Kind      string         `json:"kind"`
	Round     *int           `json:"round"`
	Tick      *int           `json:"tick"`
	StartTick *int           `json:"start_tick"`
	EndTick   *int           `json:"end_tick"`
	Player    string         `json:"player"`
	Side      string         `json:"side"`
	Team      int            `json:"team"`
	Other     string         `json:"other"`
	OtherSide string         `json:"other_side"`
	OtherTeam int            `json:"other_team"`
	X         *float64       `json:"x"`
	Y         *float64       `json:"y"`
	Z         *float64       `json:"z"`
	Label     string         `json:"label"`
	Detail    string         `json:"detail"`
	Attrs     map[string]any `json:"attrs"`
}

// RoundRow is one processed round context row - the join table every
// moment attaches to. Matches analysis/moments.py's _build_rounds() row
// shape (a different, richer shape than the input Round above).
type RoundRow struct {
	N            int         `json:"n"`
	Start        *int        `json:"start"`
	FreezeEnd    *int        `json:"freeze_end"`
	End          *int        `json:"end"`
	Winner       string      `json:"winner"`
	WinnerTeam   int         `json:"winner_team"`
	Reason       string      `json:"reason"`
	BombPlant    *int        `json:"bomb_plant"`
	BombSite     string      `json:"bomb_site"`
	Half         int         `json:"half"`
	CTEquip      *int        `json:"ct_equip"`
	TEquip       *int        `json:"t_equip"`
	BuyCT        string      `json:"buy_ct"`
	BuyT         string      `json:"buy_t"`
	FirstContact *int        `json:"first_contact"`
	TeamSizes    map[int]int `json:"team_sizes"`
}

// Caps are feature gates: which optional filters a match can answer. See
// analysis/moments.py's build_match_index() docstring for the full
// rationale on each one.
type Caps struct {
	KillCoords bool `json:"kill_coords"`
	BlindPairs bool `json:"blind_pairs"`
	UtilCoords bool `json:"util_coords"`
	HasZones   bool `json:"has_zones"`
}

// IndexPlayer is one players[] entry of the built index.
type IndexPlayer struct {
	Name     string `json:"name"`
	SteamID  string `json:"steam_id"`
	Team     int    `json:"team"`
	RankType *int   `json:"rank_type"`
	Rank     *int   `json:"rank"`
}

// Index is the full return value of BuildMatchIndex - matches
// analysis/moments.py's build_match_index() return dict field-for-field.
type Index struct {
	V           int           `json:"v"`
	Match       string        `json:"match"`
	Stem        string        `json:"stem"`
	Map         string        `json:"map"`
	MapKey      string        `json:"map_key"`
	Mode        string        `json:"mode"`
	PlayedEpoch *int64        `json:"played_epoch"`
	PlayedLabel string        `json:"played_label"`
	Demo        string        `json:"demo"`
	Tickrate    int           `json:"tickrate"`
	TeamSizes   map[int]int   `json:"team_sizes"`
	Caps        Caps          `json:"caps"`
	Players     []IndexPlayer `json:"players"`
	Rounds      []*RoundRow   `json:"rounds"`
	Moments     []*Moment     `json:"moments"`
}

// ZoneStore is the interface internal/analysis/mapzones.Store satisfies -
// declared here (rather than importing that package's concrete type
// directly into every call site) so BuildMatchIndex can be called with a
// nil store (no zone data available at all, e.g. in tests) without a
// special case: a nil *mapzones.Store would panic on HasZones/ZoneOf, so
// callers pass nil through this interface and BuildMatchIndex checks for
// it once, matching Python's mapzones module's own "a map covered by
// neither degrades to no opinion" contract.
type ZoneStore interface {
	HasZones(mapName string) bool
	ZoneOf(mapName string, x, y float64, z *float64) string
	// ZoneUnder is for a detonation in the air (flash, HE): the region the
	// burst was over. See mapzones.Store.ZoneUnder.
	ZoneUnder(mapName string, x, y, z float64) string
}
