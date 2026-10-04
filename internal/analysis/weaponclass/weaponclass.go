// Package weaponclass is the Go destination for the weapon_class() leaf
// function of analysis/moments.py - split out ahead of the rest of that
// file (Phase 3 in GO_MIGRATION.md) because analysis/features.py's
// compute_timing_features() imports weapon_class() from moments.py and
// Phase 2 (this package's caller) lands before Phase 3. When moments.go is
// built, it should import this package rather than redeclaring the map -
// the same unification GO_MIGRATION.md §3.6 already did for clipwindow.
package weaponclass

import "strings"

// weaponClassMap matches analysis/moments.py's _WEAPON_CLASS table exactly -
// keep both in sync until moments.go unifies them.
var weaponClassMap = map[string]string{
	"ak47": "rifle", "m4a4": "rifle", "m4a1_silencer": "rifle", "galilar": "rifle",
	"famas": "rifle", "sg556": "rifle", "aug": "rifle",
	"awp": "sniper", "ssg08": "sniper", "scar20": "sniper", "g3sg1": "sniper",
	"mp9": "smg", "mac10": "smg", "mp7": "smg", "mp5sd": "smg", "p90": "smg",
	"ump45": "smg", "bizon": "smg",
	"usps": "pistol", "glock": "pistol", "deagle": "pistol", "p250": "pistol",
	"tec9": "pistol", "fiveseven": "pistol", "p2000": "pistol", "cz75a": "pistol",
	"dual_berettas": "pistol", "revolver": "pistol",
	"xm1014": "shotgun", "mag7": "shotgun", "nova": "shotgun", "sawedoff": "shotgun",
	"negev": "lmg", "m249": "lmg",
	"hegrenade": "nade", "molotov": "nade", "incgrenade": "nade", "inferno": "nade",
	"knife": "knife", "bayonet": "knife",
	"zeus_x27": "zeus", "c4": "bomb", "world": "world",
}

// Class returns e.g. "weapon_ak47" -> "rifle". Unknown weapons become
// "other", never a guess. Matches analysis/moments.py's weapon_class().
func Class(weapon string) string {
	w := strings.ToLower(weapon)
	w = strings.TrimPrefix(w, "weapon_")
	if w == "" {
		return "other"
	}
	if strings.Contains(w, "knife") || strings.Contains(w, "bayonet") {
		return "knife"
	}
	if c, ok := weaponClassMap[w]; ok {
		return c
	}
	return "other"
}
