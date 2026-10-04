package assets

// test/assetimport_test.py, ported literally.

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/paths"
)

func zipOf(t *testing.T, names []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("x"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBasenameAndIsImage(t *testing.T) {
	cases := [][2]string{
		{"equipment/ak47.svg", "ak47.svg"},
		{`equipment\ak47.svg`, "ak47.svg"},
		{"assets/equipment/", ""},
		{"", ""},
		{"../../../app.py", "app.py"},
		{"../../../evil.png", "evil.png"},
		{"..", ""},
		{".hidden.png", ""},
		{"C:evil.png", ""},
	}
	for _, c := range cases {
		if got := BasenameOf(c[0]); got != c[1] {
			t.Errorf("BasenameOf(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	for name, want := range map[string]bool{"a.PNG": true, "a.svg": true, "manifest.json": false, "run.bat": false} {
		if IsImage(name) != want {
			t.Errorf("IsImage(%q) != %v", name, want)
		}
	}
}

func TestDetectKind(t *testing.T) {
	cases := []struct{ name, explicit, want string }{
		{"equipment/ak47.svg", "", "equipment"},
		{"assets/equipment/ak47.svg", "", "equipment"},
		{"static/assets/map_icons/anything.svg", "", "map_icons"},
		{"EQUIPMENT/ak47.svg", "", "equipment"},
		{"skillgroup7.svg", "", "skillgroups"},
		{"skillgroup.svg", "", ""},
		{"map_icon_de_dust2.svg", "", "map_icons"},
		{"de_nuke_radar_psd.png", "", "overheadmaps"},
		{"de_nuke_radar.png", "", "overheadmaps"},
		{"icon_headshot.svg", "", "deathnotice"},
		{"premier_tier6.svg", "", "premier"},
		{"premier_none.svg", "", "premier"},
		{"assets/premier/premier_tier0.svg", "", "premier"},
		{"premier_rating_bg_large.svg", "", "premier"},
		{"premier_rating_bg_large_none.svg", "", "premier"},
		{"premier_tierX.svg", "", ""},
		{"penetrate.svg", "", "deathnotice"},
		{"ak47.svg", "", ""},
		{"ak47.svg", "equipment", "equipment"},
		{"equipment/ak47.svg", "map_icons", "map_icons"},
		{"ak47.svg", "not_a_kind", ""},
	}
	for _, c := range cases {
		if got := DetectKind(c.name, c.explicit); got != c.want {
			t.Errorf("DetectKind(%q, %q) = %q, want %q", c.name, c.explicit, got, c.want)
		}
	}
}

func TestIngestZipHappyPathAndFlattening(t *testing.T) {
	dest := t.TempDir()
	rep := NewReport()
	err := IngestZip(zipOf(t, []string{"assets/equipment/ak47.svg", "assets/equipment/awp.svg",
		"assets/map_icons/map_icon_de_train.svg", "assets/manifest.json",
		"assets/skillgroups/skillgroup1.svg"}), dest, "", rep)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 4 || rep.Imported["equipment"] != 2 || rep.Imported["map_icons"] != 1 || rep.Imported["skillgroups"] != 1 {
		t.Errorf("four images imported, manifest.json ignored: %+v", rep)
	}
	if !isFile(filepath.Join(dest, "equipment", "ak47.svg")) || !isFile(filepath.Join(dest, "map_icons", "map_icon_de_train.svg")) {
		t.Error("files landed in their kind dirs")
	}
	if len(rep.Unrouted) != 0 {
		t.Error("a zipped assets tree routes entirely by itself")
	}
	if err := IngestZip(zipOf(t, []string{"equipment/sub/dir/deagle.svg"}), dest, "", NewReport()); err != nil {
		t.Fatal(err)
	}
	if !isFile(filepath.Join(dest, "equipment", "deagle.svg")) {
		t.Error("a nested member is flattened into the kind dir")
	}
	if _, err := os.Stat(filepath.Join(dest, "equipment", "sub")); err == nil {
		t.Error("no subdirectory is created")
	}
}

func TestIngestZipNothingEscapes(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	outside := filepath.Join(root, "outside")
	_ = os.MkdirAll(dest, 0o755)
	_ = os.MkdirAll(outside, 0o755)
	rep := NewReport()
	err := IngestZip(zipOf(t, []string{"../../../evil.png", "../../app.py", "equipment/../../../evil2.png",
		"/abs/evil3.png", "equipment/../../evil4.png"}), dest, "equipment", rep)
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Error("nothing was written to an unrelated directory")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 2 {
		t.Errorf("nothing was written beside dest: %v", entries)
	}
	_ = filepath.Walk(dest, func(p string, info os.FileInfo, err error) error {
		rel, _ := filepath.Rel(dest, p)
		if strings.HasPrefix(rel, "..") {
			t.Errorf("wrote outside dest: %s", p)
		}
		return nil
	})
	if isFile(filepath.Join(dest, "equipment", "app.py")) {
		t.Error("a .py member is skipped")
	}
	if rep.Total > 4 {
		t.Error("at most the four image-named members could land")
	}
}

func TestIngestZipUnroutedIsReportedNotGuessed(t *testing.T) {
	dest := t.TempDir()
	rep := NewReport()
	_ = IngestZip(zipOf(t, []string{"ak47.svg", "awp.svg"}), dest, "", rep)
	sort.Strings(rep.Unrouted)
	if rep.Total != 0 || strings.Join(rep.Unrouted, ",") != "ak47.svg,awp.svg" {
		t.Errorf("bare weapon names import nothing and are named: %+v", rep)
	}
	if !strings.Contains(Summarize(rep), "Pick a specific kind") {
		t.Error("the summary says what to do")
	}
	rep = NewReport()
	_ = IngestZip(zipOf(t, []string{"ak47.svg", "awp.svg"}), dest, "equipment", rep)
	if rep.Total != 2 || !strings.HasPrefix(Summarize(rep), "Imported 2 image(s)") {
		t.Errorf("with a kind chosen both import: %+v %q", rep, Summarize(rep))
	}
}

func TestIngestZipLimits(t *testing.T) {
	dest := t.TempDir()
	names := make([]string, MaxFiles+1)
	for i := range names {
		names[i] = fmt.Sprintf("equipment/w%d.svg", i)
	}
	err := IngestZip(zipOf(t, names), dest, "", NewReport())
	var le *LimitError
	if !errors.As(err, &le) || !strings.Contains(le.Msg, "limit") {
		t.Errorf("a zip over MaxFiles should fail with the limit explained: %v", err)
	}
	if err := IngestZip([]byte("not a zip at all"), dest, "", NewReport()); !errors.Is(err, ErrBadZip) {
		t.Errorf("a corrupt archive is ErrBadZip: %v", err)
	}
}

func TestIngestFile(t *testing.T) {
	dest := t.TempDir()
	rep := NewReport()
	_ = IngestFile("map_icon_de_train.svg", []byte("<svg/>"), dest, "", rep)
	if rep.Imported["map_icons"] != 1 {
		t.Error("a loose file routes by its name")
	}
	rep = NewReport()
	_ = IngestFile("ak47.svg", []byte("<svg/>"), dest, "", rep)
	if len(rep.Unrouted) != 1 {
		t.Error("a loose file with no marker is unrouted")
	}
	rep = NewReport()
	_ = IngestFile("notes.txt", []byte("hello"), dest, "", rep)
	if len(rep.Skipped) != 1 || rep.Total != 0 {
		t.Error("a non-image is skipped")
	}
	rep = NewReport()
	_ = IngestFile("big.png", bytes.Repeat([]byte("x"), MaxFileBytes+1), dest, "", rep)
	if rep.Total != 0 || len(rep.Skipped) != 1 {
		t.Error("an oversized file is refused and reported")
	}
	_ = IngestFile("map_icon_de_train.svg", []byte(`<svg id="new"/>`), dest, "", NewReport())
	if raw, _ := os.ReadFile(filepath.Join(dest, "map_icons", "map_icon_de_train.svg")); string(raw) != `<svg id="new"/>` {
		t.Error("a repeat import overwrites")
	}
}

func TestEveryKindIsReachable(t *testing.T) {
	dest := t.TempDir()
	for _, kind := range paths.AssetKinds {
		rep := NewReport()
		_ = IngestFile("whatever.png", []byte("x"), dest, kind, rep)
		if rep.Imported[kind] != 1 || len(rep.Imported) != 1 {
			t.Errorf("%s accepts an explicit import", kind)
		}
		if DetectKind(kind+"/whatever.png", "") != kind {
			t.Errorf("%s routes by folder", kind)
		}
	}
}

func TestIsZipfile(t *testing.T) {
	good := zipOf(t, []string{"a.png"})
	if !IsZipfile(good) {
		t.Error("a zip is a zip")
	}
	if IsZipfile([]byte("definitely not")) {
		t.Error("text is not a zip")
	}
	withComment := append(append([]byte{}, good[:len(good)-2]...), 5, 0)
	withComment = append(withComment, []byte("hello")...)
	if !IsZipfile(withComment) {
		t.Error("an archive comment does not hide the record")
	}
}
