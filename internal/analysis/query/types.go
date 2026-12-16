// Package query is the boolean predicate engine over
// internal/analysis/moments's moment index - what backs the Multi Match
// Analyser's Find tab: filter, aggregate, facet, break down and plot
// moment rows across many matches.
//
// Typing: a typed `Node` AST holds the boolean tree (all/any/not/leaf), and
// `any` is used in exactly the two places dynamic typing is unavoidable - a
// leaf's comparison value (`Node.V`, decoded from client JSON:
// bool/float64/string/slice) and a moment's `Attrs` map (built by
// internal/analysis/moments, same convention).
//
// encoding/json writes map keys sorted, so compare this package's JSON
// output by value (parse, then compare), never as text.
package query

import (
	"fmt"

	"github.com/cs2viewer/demoinfocs/internal/analysis/moments"
)

// Units are the result granularities, each naming the moment kinds it
// draws from.
var Units = map[string][]string{
	"kill":      {"kill"},
	"death":     {"death"},
	"duel":      {"kill", "death"},
	"clutch":    {"clutch"},
	"multikill": {"multikill"},
	"utility":   {"smoke", "molotov", "flash", "he"},
	"flash":     {"flash"},
	// One grenade type each, like "flash", so the Find tab's Utility switch
	// reads All · Smokes · Flashes · HE · Molotovs.
	"smoke":     {"smoke"},
	"he":        {"he"},
	"molotov":   {"molotov"},
	"round":     {"round"},
	"trade":     {"trade"},
	"support":   {"support"},
	"execute":   {"execute"},
	"crossfire": {"crossfire"},
	"teamplay":  {"trade", "support", "execute", "crossfire"},
	// Where players stood - one row per stay in a callout zone
	// (moments/zonevisits.go).
	"position": {"zone_visit"},
}

const (
	DefaultLimit = 300
	MaxLimit     = 2000
	PointsCap    = 20000
	BreakdownTop = 30
	// FacetTop is the facet list's default depth; FacetAllCap bounds
	// ?facets=all, which the Find tab uses so its "+N more" can expand in
	// place (131 corpus players, a few hundred zones - far under the cap).
	FacetTop    = 12
	FacetAllCap = 1000
)

// QueryError is a malformed spec (answered with a 400).
type QueryError struct{ Msg string }

func (e *QueryError) Error() string { return e.Msg }

func queryErrorf(format string, args ...any) *QueryError {
	return &QueryError{Msg: fmt.Sprintf(format, args...)}
}

// Node is one boolean-tree node of a query spec's `where` clause. Exactly
// one of All/Any/Not is set for an internal node, or F/Op/V for a leaf; a
// zero-value Node (or a nil *Node) matches everything. Pointers on All/Any
// distinguish an explicit empty list (`{"all": []}`, vacuously true) from
// the key being absent altogether - a plain slice field can't make that
// distinction through encoding/json.
type Node struct {
	All *[]Node `json:"all,omitempty"`
	Any *[]Node `json:"any,omitempty"`
	Not *Node   `json:"not,omitempty"`
	F   string  `json:"f,omitempty"`
	Op  string  `json:"op,omitempty"`
	V   any     `json:"v,omitempty"`
}

func (n *Node) isEmpty() bool {
	return n == nil || (n.All == nil && n.Any == nil && n.Not == nil && n.F == "")
}

// Scope narrows which match indexes a query runs over. Kind carries the
// client's "all maps" sentinel and is otherwise ignored, as are unknown
// keys.
type Scope struct {
	Kind       string   `json:"kind,omitempty"`
	Files      []string `json:"files,omitempty"`
	Maps       []string `json:"maps,omitempty"`
	Modes      []string `json:"modes,omitempty"`
	PlayedFrom int64    `json:"played_from,omitempty"`
	PlayedTo   int64    `json:"played_to,omitempty"`
}

// Spec is a full query request.
type Spec struct {
	Unit    string   `json:"unit,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
	Where   *Node    `json:"where,omitempty"`
	Scope   *Scope   `json:"scope,omitempty"`
	Sort    string   `json:"sort,omitempty"`
	GroupBy string   `json:"group_by,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Points  bool     `json:"points,omitempty"`
	// FacetsAll asks for every facet value up to FacetAllCap instead of the
	// top FacetTop. Like Points it is set from the URL (?facets=all), never
	// part of the shareable spec: it is how much of the answer the client
	// wants to draw, not the question.
	FacetsAll bool `json:"facets_all,omitempty"`
}

// FieldDef is one filterable field: its row path, label, type, group, and
// optional enum values, capability gate and help text.
type FieldDef struct {
	Path        string
	Label       string
	Type        string // "player" | "enum" | "bool" | "number" | "playerlist"
	Group       string
	Values      []any
	RequiresCap string
	Help        string
}

func f(path, label, typ, group string) FieldDef {
	return FieldDef{Path: path, Label: label, Type: typ, Group: group}
}

// Fields is the filterable surface - the single source of truth the
// client's filter panel is built from.
var Fields = buildFields()

func buildFields() map[string]FieldDef {
	m := map[string]FieldDef{}
	add := func(name string, fd FieldDef) { m[name] = fd }

	add("player", f("player", "Player", "player", "Who"))
	other := f("other", "Opponent", "player", "Who")
	other.Help = "The other side of the duel: the victim on a kill, the killer on a death."
	add("other", other)
	side := f("side", "Side", "enum", "Who")
	side.Values = []any{"ct", "t"}
	add("side", side)
	team := f("team", "Team", "enum", "Who")
	team.Values = []any{1, 2}
	team.Help = "Fixed identity: 1 = first-half CT, 2 = first-half T. Survives the halftime swap."
	add("team", team)
	add("assist", f("attrs.assist", "Assisted by", "player", "Who"))
	add("flash_assist", f("attrs.flash_assist", "Flash-assisted", "bool", "Who"))

	add("weapon", f("attrs.weapon_label", "Weapon", "enum", "Duel"))
	wc := f("attrs.weapon_class", "Weapon class", "enum", "Duel")
	wc.Values = []any{"rifle", "sniper", "smg", "pistol", "shotgun", "lmg", "nade", "knife", "zeus", "bomb", "world", "other"}
	add("weapon_class", wc)
	add("hs", f("attrs.hs", "Headshot", "bool", "Duel"))
	add("wallbang", f("attrs.wallbang", "Wallbang", "bool", "Duel"))
	add("through_smoke", f("attrs.through_smoke", "Through smoke", "bool", "Duel"))
	add("noscope", f("attrs.noscope", "No-scope", "bool", "Duel"))
	add("attacker_blind", f("attrs.attacker_blind", "Attacker blind", "bool", "Duel"))
	add("attacker_air", f("attrs.attacker_air", "Mid-air", "bool", "Duel"))
	add("opening", f("attrs.opening", "Opening duel", "bool", "Duel"))
	trade := f("attrs.trade", "Trade kill", "bool", "Duel")
	trade.Help = "This kill avenged a teammate within 5 s. A property of the kill, so it is true on the attacker's row and on the victim's alike. For \"was MY death avenged\", use Death was traded."
	add("trade", trade)
	dist := f("attrs.distance", "Distance", "number", "Duel")
	dist.RequiresCap = "kill_coords"
	add("distance", dist)

	situation := f("attrs.situation", "Man count", "enum", "Situation")
	situation.Help = "Alive counts before the moment, from the subject's view - \"3v5\"."
	add("situation", situation)
	manAdv := f("attrs.man_adv", "Man advantage", "number", "Situation")
	manAdv.Help = "Signed for the subject: +1 means they were a player up."
	add("man_adv", manAdv)
	add("alive_own", f("attrs.alive_own", "Own team alive", "number", "Situation"))
	add("alive_opp", f("attrs.alive_opp", "Enemies alive", "number", "Situation"))
	add("clutch_n", f("attrs.clutch_n", "Clutch opponents", "number", "Situation"))
	add("multikill_n", f("attrs.multikill_n", "Kills in round", "number", "Situation"))
	add("won", f("attrs.won", "Clutch won", "bool", "Situation"))

	add("round", f("round", "Round number", "number", "Round"))
	roundPhase := f("attrs.round_phase", "Round phase", "enum", "Round")
	roundPhase.Values = []any{"freeze", "early", "mid", "late", "postplant"}
	add("round_phase", roundPhase)
	add("t_into_round", f("attrs.t_into_round", "Seconds into round", "number", "Round"))
	add("t_since_plant", f("attrs.t_since_plant", "Seconds since plant", "number", "Round"))
	add("bomb_planted", f("attrs.bomb_planted", "Bomb planted", "bool", "Round"))
	bombSite := f("attrs.bomb_site", "Bomb site", "enum", "Round")
	bombSite.Values = []any{"A", "B"}
	add("bomb_site", bombSite)
	zone := f("attrs.zone", "Zone", "enum", "Round")
	zone.RequiresCap = "has_zones"
	zone.Help = "Valve's own named callout region for this position (env_cs_place) - finer than bomb_site, and it varies per map."
	add("zone", zone)
	add("won_round", f("attrs.won_round", "Won the round", "bool", "Round"))
	add("round_reason", f("attrs.round_reason", "Round ended by", "enum", "Round"))
	half := f("attrs.half", "Half", "enum", "Round")
	half.Values = []any{1, 2}
	add("half", half)
	buySelf := f("attrs.buy_self", "Own buy", "enum", "Round")
	buySelf.Values = []any{"pistol", "eco", "force", "semi", "full"}
	add("buy_self", buySelf)
	buyEnemy := f("attrs.buy_enemy", "Enemy buy", "enum", "Round")
	buyEnemy.Values = []any{"pistol", "eco", "force", "semi", "full"}
	add("buy_enemy", buyEnemy)

	utilKind := f("attrs.util_kind", "Utility", "enum", "Utility")
	utilKind.Values = []any{"smoke", "molotov", "flash", "he"}
	add("util_kind", utilKind)

	withPlayer := f("attrs.mates", "With teammate", "playerlist", "Teamplay")
	withPlayer.Help = "A teammate involved in this moment - who assisted, traded, flashed for you, or was in the crossfire. Every moment carries the list, empty when nobody else was in it, so \"not with X\" means exactly that and never \"we do not record this here\"."
	add("with_player", withPlayer)
	vsPlayer := f("attrs.opps", "Against", "playerlist", "Teamplay")
	vsPlayer.Help = "An opponent involved in this moment. A superset of \"Opponent\": it also covers the enemies a clutch faced, a multi-kill's victims and the players a flash blinded."
	add("vs_player", vsPlayer)
	partner := f("attrs.partner", "Partner", "player", "Teamplay")
	partner.Help = "The one teammate a trade, flash support or crossfire was shared with."
	add("partner", partner)
	traded := f("attrs.traded", "Death was traded", "bool", "Teamplay")
	traded.Help = "My death was avenged within 5 s. Death rows only - the kill-side question is \"Trade\"."
	add("traded", traded)
	add("traded_by", f("attrs.traded_by", "Avenged by", "player", "Teamplay"))
	tradedFor := f("attrs.traded_for", "Avenged", "player", "Teamplay")
	tradedFor.Help = "The teammate whose death this kill traded."
	add("traded_for", tradedFor)
	add("trade_latency", f("attrs.trade_latency", "Trade delay (s)", "number", "Teamplay"))
	setUpBy := f("attrs.set_up_by", "Flashed for me by", "player", "Teamplay")
	setUpBy.RequiresCap = "blind_pairs"
	add("set_up_by", setUpBy)
	enabledKills := f("attrs.enabled_kills", "Kills this flash enabled", "number", "Teamplay")
	enabledKills.RequiresCap = "blind_pairs"
	enabledKills.Help = "On a flash: how many kills a teammate got on someone it was still blinding. 0 on a flash that led to nothing, absent on anything that is not a flash."
	add("enabled_kills", enabledKills)
	supportLead := f("attrs.support_lead", "Flash lead time (s)", "number", "Teamplay")
	supportLead.RequiresCap = "blind_pairs"
	add("support_lead", supportLead)
	add("crossfire_gap", f("attrs.crossfire_gap", "Crossfire gap (s)", "number", "Teamplay"))
	utilN := f("attrs.util_n", "Utility in the execute", "number", "Teamplay")
	utilN.RequiresCap = "util_coords"
	add("util_n", utilN)
	execSite := f("attrs.exec_site", "Execute site", "enum", "Teamplay")
	execSite.Values = []any{"A", "B"}
	execSite.RequiresCap = "util_coords"
	execSite.Help = "Read from where this match's own bomb plants happened, so an execute nowhere near a planted site is unlabelled rather than guessed."
	add("exec_site", execSite)
	execSpread := f("attrs.exec_spread", "Execute spread (u)", "number", "Teamplay")
	execSpread.RequiresCap = "util_coords"
	add("exec_spread", execSpread)
	execSpan := f("attrs.exec_span", "Execute duration (s)", "number", "Teamplay")
	execSpan.RequiresCap = "util_coords"
	add("exec_span", execSpan)
	add("entry_player", f("attrs.entry_player", "Entry frag by", "player", "Teamplay"))

	add("enemies_flashed", f("attrs.enemies_flashed", "Enemies flashed", "number", "Utility"))
	add("friends_flashed", f("attrs.friends_flashed", "Teammates flashed", "number", "Utility"))
	add("blind_time", f("attrs.blind_time", "Enemy blind time (s)", "number", "Utility"))
	add("damage", f("attrs.damage", "Damage dealt", "number", "Utility"))
	add("team_damage", f("attrs.team_damage", "Team damage", "number", "Utility"))
	add("friendly_blind_time", f("attrs.friendly_blind_time", "Teammate blind time (s)", "number", "Utility"))
	add("enemies_hit", f("attrs.enemies_hit", "Enemies hit", "number", "Utility"))
	// Smoke effect (moments/smokeeffect.go).
	facing := f("attrs.enemies_facing", "Enemies holding toward it", "number", "Utility")
	facing.RequiresCap = "has_zones"
	facing.Help = "On a smoke: enemies holding still and looking toward it when it bloomed, within 2500 u. Read from where they stood and looked, with no line-of-sight test, so a smoke behind a wall can count."
	add("enemies_facing", facing)
	gaveUp := f("attrs.enemies_gave_up", "Enemies who gave up", "number", "Utility")
	gaveUp.RequiresCap = "has_zones"
	gaveUp.Help = "On a smoke: of the enemies holding toward it, how many turned away (for a second) or backed off 300 u within 5 s. Dying in that time does not count. About 12% of holders do this anyway with no smoke, against 18% after one - compare over many smokes, not one."
	add("enemies_gave_up", gaveUp)

	// What makes the "Moment type" facet clickable, on a unit that spans
	// several kinds.
	kind := f("kind", "Moment type", "enum", "Match")
	kind.Values = []any{"kill", "death", "clutch", "multikill", "smoke", "molotov", "flash", "he",
		"round", "trade", "support", "execute", "crossfire", "zone_visit"}
	add("kind", kind)

	// Zone visits (unit "position").
	duration := f("attrs.duration", "Time in zone (s)", "number", "Position")
	duration.RequiresCap = "has_zones"
	duration.Help = "How long the player stayed in the zone, from entering until leaving it (or dying)."
	add("duration", duration)
	tLeft := f("attrs.t_left", "Left zone at (s into round)", "number", "Position")
	tLeft.RequiresCap = "has_zones"
	add("t_left", tLeft)
	diedHere := f("attrs.died_here", "Died in the zone", "bool", "Position")
	diedHere.RequiresCap = "has_zones"
	add("died_here", diedHere)
	killsHere := f("attrs.kills_here", "Kills from the zone", "number", "Position")
	killsHere.RequiresCap = "has_zones"
	add("kills_here", killsHere)
	add("map", f("map", "Map", "enum", "Match"))
	add("mode", f("mode", "Mode", "enum", "Match"))
	add("match", f("match", "Match file", "enum", "Match"))
	add("played_epoch", f("played_epoch", "Played", "number", "Match"))

	return m
}

// Row is one flattened moment row, stamped with its match context (see
// flatten). See moments.Moment's own doc comment for why Attrs is
// map[string]any.
type Row struct {
	Kind        string
	Match       string
	MatchStem   string
	Map         string
	MapKey      string
	Mode        string
	PlayedEpoch *int64
	PlayedLabel string
	Caps        moments.Caps
	Round       *int
	Tick        *int
	StartTick   *int
	EndTick     *int
	Player      string
	Side        string
	Team        int
	Other       string
	OtherSide   string
	OtherTeam   int
	X, Y, Z     *float64
	Label       string
	Detail      string
	Attrs       map[string]any
}
