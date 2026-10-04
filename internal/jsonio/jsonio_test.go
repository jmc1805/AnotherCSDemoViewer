package jsonio

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDumpBrThenLoadRoundTrips(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "match.json")
	in := map[string]any{"mapName": "de_dust2", "kills": []any{1.0, 2.0, 3.0}}

	if err := DumpBr(in, path+".br"); err != nil {
		t.Fatalf("DumpBr: %v", err)
	}
	var out map[string]any
	if err := Load(path, &out); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round-trip mismatch: in=%v out=%v", in, out)
	}
}

func TestResolvePlainWinsOverBr(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "match.json")
	if err := os.WriteFile(path, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := DumpBr(map[string]any{"a": 2}, path+".br"); err != nil {
		t.Fatal(err)
	}
	if got := Resolve(path); got != path {
		t.Errorf("expected the plain file to win, got %q", got)
	}
	var out map[string]any
	if err := Load(path, &out); err != nil {
		t.Fatal(err)
	}
	if out["a"].(float64) != 1 {
		t.Errorf("expected the plain file's content, got %v", out)
	}
}

func TestLoadMissingReturnsNotExist(t *testing.T) {
	dir := t.TempDir()
	var out map[string]any
	err := Load(filepath.Join(dir, "nope.json"), &out)
	if !os.IsNotExist(err) {
		t.Errorf("expected an os.ErrNotExist-shaped error, got %v", err)
	}
}

func TestCompressFileDeletesSourceWhenAsked(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "raw.json")
	dst := filepath.Join(dir, "raw.json.br")
	if err := os.WriteFile(src, []byte(`{"x": [1,2,3]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CompressFile(src, dst, true); err != nil {
		t.Fatalf("CompressFile: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("expected the source to be removed, stat err = %v", err)
	}
	var out map[string]any
	if err := Load(filepath.Join(dir, "raw.json"), &out); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(out["x"].([]any)) != 3 {
		t.Errorf("expected the compressed content to round-trip, got %v", out)
	}
}

// ── Spike C: cross-language parity ──────────────────────────────────────
//
// GO_MIGRATION.md's Phase 0 Spike C proved both directions against the real
// jsonio.py. One direction still matters now that the Python app is gone:
// every processed_matches/*.json.br already on a user's disk was written by
// it, so Go must keep reading them. testdata/python_written.json.br is a file
// jsonio.dump_br wrote (Cyrillic, a float list and a null included), kept as
// the fixture for exactly that. The other direction - Python reading Go's
// files - has no reader left to be compatible with.

func TestCrossLanguage_PythonWrittenFileStillReads(t *testing.T) {
	want := map[string]any{
		"mapName": "de_inferno",
		"rounds":  []any{1.0, 2.0},
		"name":    "МасяК",
		"nested":  map[string]any{"k": nil},
	}
	var got map[string]any
	if err := Load(filepath.Join("testdata", "python_written.json"), &got); err != nil {
		t.Fatalf("Go Load of a Python-written .json.br: %v", err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("python wrote %v, go read %v", want, got)
	}
}
