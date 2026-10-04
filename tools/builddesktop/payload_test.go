package main

// The expected answers in cases below agreed with tools/build_desktop.py's
// payload_problems() - the gate this replaced - on every case, checked by
// running both while the Python build existed (GO_MIGRATION.md Phase 7).

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// tree is one synthetic bundle: directories to create and files to write.
type tree struct {
	name  string
	dirs  []string
	files []string
	// want is what the check must report, relative and slash-separated.
	want []string
}

// cases covers every branch of the policy plus the shapes that must NOT trip
// it - the second half is the half worth having, because a check that refuses
// every build is indistinguishable from one that works until you try to ship.
var cases = []tree{
	{
		name:  "a clean bundle",
		dirs:  []string{"bin", "templates", "static/css", "map_zones", "tools"},
		files: []string{"CS2Viewer.exe", "bin/parser.exe", "templates/_shell.html", "static/css/a.css", "map_zones/de_dust2.json", "tools/extract_ui_assets.ps1"},
		want:  nil,
	},
	{
		name:  "the extracted Valve asset tree",
		dirs:  []string{"static/assets/premier"},
		files: []string{"static/assets/manifest.json"},
		want:  []string{"static/assets/"},
	},
	{
		name: "the retired radar folder",
		dirs: []string{"static/map"},
		want: []string{"static/map/"},
	},
	{
		name:  "a radar PNG anywhere",
		dirs:  []string{"static/img"},
		files: []string{"static/img/de_nuke_radar_psd.png", "static/img/DE_TRAIN_RADAR.PNG"},
		want:  []string{"static/img/DE_TRAIN_RADAR.PNG", "static/img/de_nuke_radar_psd.png"},
	},
	{
		name: "developer data directories",
		dirs: []string{"processed_matches", "demos", "chunks", "overwatch_raw", "clips"},
		want: []string{"./chunks/", "./clips/", "./demos/", "./overwatch_raw/", "./processed_matches/"},
	},
	{
		name:  "Valve file types",
		dirs:  []string{"payload"},
		files: []string{"payload/pak01_dir.vpk", "payload/icon.vtex_c", "payload/match.dem"},
		want:  []string{"payload/icon.vtex_c", "payload/match.dem", "payload/pak01_dir.vpk"},
	},
	{
		name: "names that only look dangerous",
		dirs: []string{"static/js", "assets", "static/sub/assets"},
		// "assets" only counts directly under static/; a radar name that is
		// not a PNG, and a .png that is not a radar, are both fine; and
		// "demos" as a FILE is not the demos directory.
		files: []string{"static/js/maplayers.js", "static/js/radar.png", "static/js/de_dust2_radar.svg", "demos", "static/js/vpk.txt"},
		want:  nil,
	},
}

func writeTree(t *testing.T, tc tree) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range tc.dirs {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range tc.files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestPayloadProblems(t *testing.T) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PayloadProblems(writeTree(t, tc))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
