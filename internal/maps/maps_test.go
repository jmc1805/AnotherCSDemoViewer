package maps

// Ported literally from test/maps_test.py.

import (
	"reflect"
	"testing"
)

func eq(t *testing.T, got, want any, msg string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s (got %#v, want %#v)", msg, got, want)
	}
}

func TestCanonicalFoldsTheLegacyAlias(t *testing.T) {
	eq(t, Canonical("de_dust"), "de_dust2", "legacy de_dust folds onto de_dust2")
	eq(t, Canonical("de_dust2"), "de_dust2", "canonical name is a fixed point")
	eq(t, Canonical("DE_DUST"), "de_dust2", "canonical is case-insensitive")
	eq(t, Canonical("  de_dust  "), "de_dust2", "canonical trims")
}

func TestCanonicalPassesUnknownMapsThrough(t *testing.T) {
	eq(t, Canonical("de_mirage"), "de_mirage", "unaliased map passes through")
	eq(t, Canonical("de_somecommunitymap"), "de_somecommunitymap",
		"unknown map passes through so it still groups with itself")
}

func TestCanonicalIsTotal(t *testing.T) {
	eq(t, Canonical(""), "", "empty stays empty")
}

func TestAliasesOfListsEveryStoredSpelling(t *testing.T) {
	eq(t, AliasesOf("de_dust2"), []string{"de_dust2", "de_dust"},
		"dust2 knows the spelling older matches were stored under")
	eq(t, AliasesOf("de_dust"), []string{"de_dust2", "de_dust"},
		"asking by the legacy name gives the same list")
	eq(t, AliasesOf("de_mirage"), []string{"de_mirage"}, "unaliased map is alone in its list")
}

func TestLabelReadsAsAHumanWouldSayIt(t *testing.T) {
	eq(t, Label("de_dust2"), "Dust 2", `dust2 is spelled "Dust 2", not "Dust2"`)
	eq(t, Label("de_dust"), "Dust 2", "a legacy-named match reads as Dust 2 too")
	eq(t, Label("de_mirage"), "Mirage", "prefix stripped and capitalised")
	eq(t, Label("cs_office"), "Office", "cs_ prefix stripped")
	eq(t, Label("ar_baggage"), "Baggage", "ar_ prefix stripped")
	eq(t, Label("de_train_night"), "Train Night", "underscores become spaces")
	eq(t, Label("workshop_thing"), "Workshop Thing", "unknown prefix kept as a word")
}

func TestRadarFilenamesPreferValvesExportNames(t *testing.T) {
	eq(t, RadarFilenames("de_mirage"),
		[]string{"de_mirage_radar_psd.png", "de_mirage_radar.png",
			"de_mirage_radar_tga.png", "de_mirage.png"},
		"extracted _radar_psd first, hand-copied spellings after")
	got := RadarFilenames("de_nuke_lower")
	eq(t, got[0], "de_nuke_lower_radar_psd.png", "the lower-floor radar resolves the same way")
}

func TestRadarFilenamesNeverServeTheRetiredDust(t *testing.T) {
	names := RadarFilenames("de_dust")
	eq(t, names[0], "de_dust2_radar_psd.png", "a legacy-named match asks for Dust II's radar")
	for _, n := range names {
		if n == "de_dust.png" || (len(n) >= len("de_dust_") && n[:len("de_dust_")] == "de_dust_") {
			t.Errorf("de_dust_radar_psd.png is the retired map's own radar and must never be tried, got %q", n)
		}
	}
	eq(t, RadarFilenames(""), []string{}, "no name, no candidates")
}

func TestLabelIsTotal(t *testing.T) {
	eq(t, Label(""), "", "empty stays empty")
}
