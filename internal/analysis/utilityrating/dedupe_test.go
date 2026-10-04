package utilityrating

import (
	"os"
	"path/filepath"
	"testing"
)

// Parses before 2026-09-27 carry every flash twice; Quantity must count it
// once. Two flashes over two rounds rate the same with or without the copies.
func TestADoubledFlashIsCountedOnce(t *testing.T) {
	clean := sampleMatch()
	doubled := sampleMatch()
	doubled.Flashes = append(doubled.Flashes, doubled.Flashes...)

	dir := t.TempDir()
	writeMatchJSON(t, filepath.Join(dir, "clean.json"), clean)
	writeMatchJSON(t, filepath.Join(dir, "doubled.json"), doubled)
	a, err := Analyze("clean", dir, dir, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Analyze("doubled", dir, dir, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Players[0].Quantity != b.Players[0].Quantity {
		t.Errorf("quantity %v with doubled flashes, want %v", b.Players[0].Quantity, a.Players[0].Quantity)
	}
}

// A cache written before Schema existed (or under another one) is rebuilt
// even though it is newer than the match file.
func TestACacheFromAnotherSchemaIsRecomputed(t *testing.T) {
	dir := t.TempDir()
	writeMatchJSON(t, filepath.Join(dir, "m1.json"), sampleMatch())
	if err := os.WriteFile(filepath.Join(dir, "m1.utility.json"),
		[]byte(`{"ok": true, "match": "old", "players": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Analyze("m1", dir, dir, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Match != "m1" || res.Schema != Schema {
		t.Errorf("a schema-less cache was served: %+v", res)
	}
}
