package weaponclass

// analysis/moments.py has test/moments_test.py, but weapon_class() itself
// isn't ported yet (it belongs to Phase 3 - see this package's doc comment
// for why it exists ahead of schedule). Cross-checked directly against a
// live .venv run of the real weapon_class() below rather than waiting for
// Phase 3's fixture translation.

import "testing"

func TestClass(t *testing.T) {
	cases := []struct{ weapon, want string }{
		{"weapon_ak47", "rifle"},
		{"weapon_m4a1_silencer", "rifle"},
		{"weapon_awp", "sniper"},
		{"weapon_mp9", "smg"},
		{"weapon_usps", "pistol"},
		{"weapon_xm1014", "shotgun"},
		{"weapon_negev", "lmg"},
		{"weapon_hegrenade", "nade"},
		{"weapon_knife", "knife"},
		{"weapon_knife_karambit", "knife"},
		{"weapon_bayonet", "knife"},
		{"weapon_zeus_x27", "zeus"},
		{"weapon_c4", "bomb"},
		{"", "other"},
		{"weapon_", "other"},
		{"weapon_totallymadeup", "other"},
		{"AK47", "rifle"}, // no weapon_ prefix needed - the bare name is in the table too
	}
	for _, c := range cases {
		if got := Class(c.weapon); got != c.want {
			t.Errorf("Class(%q) = %q, want %q", c.weapon, got, c.want)
		}
	}
}
