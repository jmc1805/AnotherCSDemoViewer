package paths

// Ported from test/paths_test.py. Where the Python original reloads the
// module under a monkey-patched sys.frozen/sys._MEIPASS and mutated
// process env vars, this constructs a fresh *Config via New(Options{...})
// instead - see the package doc comment in paths.go for why. There is no
// Go equivalent needed for test_reload_restores_checkout_mode: it exists
// in Python only to prove the module-reload trick cleans up after itself,
// and New() has no shared state to leave dirty in the first place.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutModeKeepsEverythingInTheRepo(t *testing.T) {
	root := filepath.FromSlash("/repo")
	c := New(Options{Root: root, Getenv: func(string) string { return "" }})

	if c.Frozen {
		t.Error("a plain New() is not frozen")
	}
	if c.BundleRoot != c.Root {
		t.Errorf("expected bundle root to be the repo, got %q vs root %q", c.BundleRoot, c.Root)
	}
	if want := filepath.Join(root, "data"); c.DataDir != want {
		t.Errorf("expected data under the repo: got %q want %q", c.DataDir, want)
	}
	if want := filepath.Join(root, "static"); c.StaticDir != want {
		t.Errorf("expected static under the repo: got %q want %q", c.StaticDir, want)
	}
	if want := filepath.Join(root, "static", "assets"); c.AssetsDir != want {
		t.Errorf("expected assets to stay in static/: got %q want %q", c.AssetsDir, want)
	}
	if want := filepath.Join(c.AssetsDir, "overheadmaps"); c.MapImgDir != want {
		t.Errorf("expected radars to follow assets: got %q want %q", c.MapImgDir, want)
	}
}

func TestEnvOverridesWinInACheckout(t *testing.T) {
	dataDir := t.TempDir()
	assetsDir := filepath.Join(t.TempDir(), "icons")
	env := map[string]string{
		"CS2VIEWER_DATA_DIR":   dataDir,
		"CS2VIEWER_ASSETS_DIR": assetsDir,
	}
	c := New(Options{
		Root:   filepath.FromSlash("/repo"),
		Getenv: func(k string) string { return env[k] },
	})

	if c.DataDir != dataDir {
		t.Errorf("expected CS2VIEWER_DATA_DIR to win: got %q want %q", c.DataDir, dataDir)
	}
	if want := filepath.Join(dataDir, "demo_map.json"); c.DemoMapPath != want {
		t.Errorf("expected data children to follow: got %q want %q", c.DemoMapPath, want)
	}
	if c.AssetsDir != assetsDir {
		t.Errorf("expected CS2VIEWER_ASSETS_DIR to win: got %q want %q", c.AssetsDir, assetsDir)
	}
	if want := filepath.Join(assetsDir, "manifest.json"); c.AssetsManifest != want {
		t.Errorf("expected manifest to follow assets: got %q want %q", c.AssetsManifest, want)
	}
}

func testFrozenModeReadsTheBundleAndWritesTheUserFolder(t *testing.T, windows bool) {
	bundle := t.TempDir()
	home := t.TempDir()
	env := map[string]string{"LOCALAPPDATA": home, "XDG_DATA_HOME": home}
	c := New(Options{
		Root:       filepath.FromSlash("/repo"),
		Frozen:     true,
		BundleRoot: bundle,
		Windows:    windows,
		Getenv:     func(k string) string { return env[k] },
	})

	wantDataLeaf := "cs2viewer"
	if windows {
		wantDataLeaf = "CS2Viewer"
	}
	wantData := filepath.Join(home, wantDataLeaf)

	if !c.Frozen {
		t.Error("expected Frozen to be read")
	}
	if c.BundleRoot != bundle {
		t.Errorf("expected bundle root to be the injected bundle: got %q want %q", c.BundleRoot, bundle)
	}
	if want := filepath.Join(bundle, "static"); c.StaticDir != want {
		t.Errorf("expected static to come from the bundle: got %q want %q", c.StaticDir, want)
	}
	if want := filepath.Join(bundle, "templates"); c.TemplateDir != want {
		t.Errorf("expected templates to come from the bundle: got %q want %q", c.TemplateDir, want)
	}
	if c.DataDir != wantData {
		t.Errorf("expected data to go to the per-user folder: got %q want %q", c.DataDir, wantData)
	}
	if want := filepath.Join(wantData, "assets"); c.AssetsDir != want {
		t.Errorf("expected assets to leave the read-only bundle: got %q want %q", c.AssetsDir, want)
	}
	if want := filepath.Join(wantData, "assets", "overheadmaps"); c.MapImgDir != want {
		t.Errorf("expected radars to follow: got %q want %q", c.MapImgDir, want)
	}
	if want := filepath.Join(wantData, "logs"); c.LogsDir != want {
		t.Errorf("expected logs under data: got %q want %q", c.LogsDir, want)
	}
	if !strings.HasPrefix(c.ParserBin, filepath.Join(bundle, "bin")) {
		t.Errorf("expected the parser to be looked for in the bundle, got %q", c.ParserBin)
	}
	if hint := c.BinaryMissingHint(); !strings.Contains(hint, "reinstall") {
		t.Errorf("expected the frozen hint to say reinstall, not build.bat, got %q", hint)
	}
}

func TestFrozenModeReadsTheBundleAndWritesTheUserFolder(t *testing.T) {
	t.Run("windows", func(t *testing.T) { testFrozenModeReadsTheBundleAndWritesTheUserFolder(t, true) })
	t.Run("posix", func(t *testing.T) { testFrozenModeReadsTheBundleAndWritesTheUserFolder(t, false) })
}

func TestFrozenModeStillHonoursTheDataOverride(t *testing.T) {
	bundle := t.TempDir()
	dataDir := t.TempDir()
	env := map[string]string{"CS2VIEWER_DATA_DIR": dataDir}
	c := New(Options{
		Root:       filepath.FromSlash("/repo"),
		Frozen:     true,
		BundleRoot: bundle,
		Getenv:     func(k string) string { return env[k] },
	})

	if c.DataDir != dataDir {
		t.Errorf("expected CS2VIEWER_DATA_DIR to win when frozen: got %q want %q", c.DataDir, dataDir)
	}
	if want := filepath.Join(dataDir, "assets"); c.AssetsDir != want {
		t.Errorf("expected assets to follow the overridden data dir: got %q want %q", c.AssetsDir, want)
	}
}

func TestFindBinaryPrefersBinDirAndPlatformExtension(t *testing.T) {
	bundle := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "parser"), []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := findBinary(bundle, "parser", false)
	if want := filepath.Join(bundle, "parser"); got != want {
		t.Errorf("got %q want %q", got, want)
	}

	// Not built yet -> the canonical bin/ target, not an error.
	got = findBinary(bundle, "overwatch", false)
	if want := filepath.Join(bundle, "bin", "overwatch"); got != want {
		t.Errorf("expected the canonical not-yet-built target, got %q want %q", got, want)
	}
}
