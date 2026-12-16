// Package weaponclass maps a weapon name to its class ("rifle", "smg",
// ...). A leaf package shared by internal/analysis/moments and
// internal/analysis/features.
package weaponclass

import "strings"

// weaponClassMap is lower-cased weapon name (without "weapon_") -> class.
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
// "other", never a guess.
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
