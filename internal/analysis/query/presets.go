package query

// Preset is one shipped query - doubles as grammar documentation and the
// page's empty state. Matches analysis/query.py's PRESETS entries.
type Preset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Spec Spec   `json:"spec"`
}

func leaf(field, op string, v any) Node { return Node{F: field, Op: op, V: v} }
func all(nodes ...Node) *Node           { return &Node{All: &nodes} }

// Presets matches analysis/query.py's PRESETS verbatim, same order and ids.
var Presets = []Preset{
	{"opening_lost", "Opening duels lost", Spec{
		Unit: "death", Where: all(leaf("opening", "is", true)), Sort: "recent",
	}},
	{"opening_won", "Opening duels won", Spec{
		Unit: "kill", Where: all(leaf("opening", "is", true)), Sort: "recent",
	}},
	{"awp_kills", "AWP kills", Spec{
		Unit: "kill", Where: all(leaf("weapon_class", "eq", "sniper")),
	}},
	{"smoke_kills", "Kills through smoke", Spec{
		Unit: "kill", Where: all(leaf("through_smoke", "is", true)),
	}},
	{"clutches", "1vX clutches won", Spec{
		Unit: "clutch", Where: all(leaf("won", "is", true)), Sort: "impact",
	}},
	{"clutch_lost", "1vX clutches lost", Spec{
		Unit: "clutch", Where: all(leaf("won", "is", false)), Sort: "impact",
	}},
	{"early_deaths", "Deaths in the first 20 s", Spec{
		Unit: "death", Where: all(leaf("t_into_round", "between", []any{0, 20})),
	}},
	{"untraded_deaths", "Deaths nobody traded", Spec{
		Unit: "death", Where: all(leaf("traded", "is", false)),
	}},
	{"dead_molotovs", "Molotovs that dealt nothing", Spec{
		Unit: "utility", Where: all(leaf("util_kind", "eq", "molotov"), leaf("damage", "eq", 0)),
	}},
	{"team_flashes", "Flashes that only blinded teammates", Spec{
		Unit: "flash", Where: all(leaf("friends_flashed", "gte", 1), leaf("enemies_flashed", "eq", 0)),
	}},
	{"lost_man_up", "Deaths while a man up", Spec{
		Unit: "death", Where: all(leaf("man_adv", "gte", 1)),
	}},
	{"eco_kills", "Kills on an eco", Spec{
		Unit: "kill", Where: all(leaf("buy_self", "in", []any{"eco", "pistol"})),
	}},
	{"postplant_kills", "Post-plant kills", Spec{
		Unit: "kill", Where: all(leaf("bomb_planted", "is", true)),
	}},
	{"aces", "Aces and 4Ks", Spec{
		Unit: "multikill", Where: all(leaf("multikill_n", "gte", 4)), Sort: "impact",
	}},

	// ── teamplay ───────────────────────────────────────────────────────────
	{"trade_partners", "Who I trade for", Spec{Unit: "trade", GroupBy: "by_mate", Sort: "recent"}},
	{"untraded_openings", "Opening deaths nobody traded", Spec{
		Unit: "death", Where: all(leaf("opening", "is", true), leaf("traded", "is", false)),
	}},
	{"flash_support", "Flashes a teammate converted", Spec{Unit: "support", GroupBy: "by_mate", Sort: "recent"}},
	{"dead_flashes", "Flashes nobody converted", Spec{
		Unit: "flash", Where: all(leaf("enemies_flashed", "gte", 1), leaf("enabled_kills", "eq", 0)),
	}},
	{"executes", "Executes, by site", Spec{Unit: "execute", GroupBy: "by_site", Sort: "impact"}},
	{"executes_lost", "Executes that lost the round", Spec{
		Unit: "execute", Where: all(leaf("won_round", "is", false)), Sort: "impact",
	}},
	{"duos", "Who I fight alongside", Spec{Unit: "crossfire", GroupBy: "by_mate", Sort: "recent"}},
	{"nemesis", "Who kills me most", Spec{Unit: "death", GroupBy: "by_opp", Sort: "recent"}},
}
