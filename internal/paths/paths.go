// Package paths is the Go destination for paths.py, per GO_MIGRATION.md's
// Phase 1: the single source of truth for on-disk locations.
//
// Three roots:
//   - the source tree (a checkout)                    -> Root
//   - the read-only payload (templates, static, bin/)  -> BundleRoot
//   - all mutable/generated runtime data                -> DataDir
//
// In a checkout BundleRoot is Root. In a packaged desktop build the
// installed payload is read-only, so DataDir defaults to a per-user data
// folder instead of "<Root>/data", and AssetsDir (written at runtime by the
// extractor and the manual import) moves under DataDir with it.
//
// DESIGN DEPARTURE FROM paths.py, stated explicitly per GO_MIGRATION.md's
// convention of calling out departures rather than burying them: Python's
// test suite (test/paths_test.py) exercises "checkout vs. frozen vs.
// env-override" by re-importing the module under a monkey-patched
// sys.frozen/sys._MEIPASS and mutated process environment variables - Go
// has no module-reload equivalent, and mutating real process env vars
// would make every test in this package unsafe to run in parallel. So the
// decision logic here is a pure constructor, New(Options), taking
// Root/Frozen/BundleRoot/Windows/Getenv as explicit inputs instead of
// reading sys.frozen/__file__/os.environ directly. Every combination
// test/paths_test.py exercises by reloading is exercised here by
// constructing a different Options value - same coverage, no shared
// mutable state.
//
// Working out Root/Frozen/BundleRoot for a REAL running cmd/server binary
// (which has no PyInstaller-style unpacked unpack step) is a Phase 4/7
// concern, not this file's - see GO_MIGRATION.md §3.7 and Phase 7. New()
// takes them as inputs so this package's job stays scoped to the decision
// logic itself, exactly like the other Phase 1 "pure leaf module" ports.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// AssetKinds matches paths.py's ASSET_KINDS: the fixed, ordered set of UI
// asset kinds the extractor/importer/indexer all key on.
var AssetKinds = []string{
	"skillgroups", "map_icons", "overheadmaps", "equipment", "deathnotice", "premier",
}

// Options are New()'s inputs - everything paths.py either reads from the
// process (sys.frozen, __file__) or the environment, made explicit. See
// the package doc comment for why.
type Options struct {
	// Root is the source tree - paths.py's ROOT
	// (os.path.dirname(os.path.abspath(__file__))).
	Root string
	// Frozen matches paths.py's FROZEN
	// (bool(getattr(sys, 'frozen', False))).
	Frozen bool
	// BundleRoot matches paths.py's BUNDLE_ROOT (sys._MEIPASS when frozen,
	// else ROOT). Leave empty to default to Root.
	BundleRoot string
	// Windows selects the Windows-only branches of paths.py's
	// _default_data_dir and _find_binary (its os.name == 'nt' checks).
	Windows bool
	// Getenv resolves an environment variable; defaults to os.Getenv.
	// Injectable so a test never has to mutate real process environment
	// variables.
	Getenv func(string) string
}

// DefaultOptions is New()'s production wiring for a checkout: Root as
// given, not frozen, Windows detected from the running binary's own
// target OS (a Go binary is compiled per-platform, so this is simply
// runtime.GOOS - there is no cross-platform ambiguity to resolve here the
// way there was nothing platform-specific to decide in Python at import
// time either).
func DefaultOptions(root string) Options {
	return Options{
		Root:    root,
		Frozen:  false,
		Windows: runtime.GOOS == "windows",
		Getenv:  os.Getenv,
	}
}

// Config is every on-disk location the app depends on, resolved once by
// New().
type Config struct {
	Root       string
	Frozen     bool
	BundleRoot string

	DataDir         string
	ProcessedDir    string
	DemosDir        string
	ChunksDir       string // was static/chunks/
	OverwatchRawDir string
	AnalysisDataDir string
	DemoMapPath     string
	ClipsDir        string
	LogsDir         string
	CS2GameDirFile  string

	StaticDir   string
	TemplateDir string

	AssetsDir      string
	AssetsManifest string
	MapImgDir      string

	MapZonesSeedDir string

	ParserBin    string
	OverwatchBin string
}

// New computes every path in Config, matching paths.py's module-level
// assignments exactly (env-var overrides win in both checkout and frozen
// mode; ASSETS_DIR moves under DataDir only when frozen and not
// explicitly overridden).
func New(o Options) *Config {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.BundleRoot == "" {
		o.BundleRoot = o.Root
	}

	dataDir := o.Getenv("CS2VIEWER_DATA_DIR")
	if dataDir == "" {
		dataDir = defaultDataDir(o)
	}

	analysisDataDir := filepath.Join(dataDir, "analysis_data")
	staticDir := filepath.Join(o.BundleRoot, "static")

	assetsDir := o.Getenv("CS2VIEWER_ASSETS_DIR")
	if assetsDir == "" {
		if o.Frozen {
			assetsDir = filepath.Join(dataDir, "assets")
		} else {
			assetsDir = filepath.Join(staticDir, "assets")
		}
	}

	return &Config{
		Root:       o.Root,
		Frozen:     o.Frozen,
		BundleRoot: o.BundleRoot,

		DataDir:         dataDir,
		ProcessedDir:    filepath.Join(dataDir, "processed_matches"),
		DemosDir:        filepath.Join(dataDir, "demos"),
		ChunksDir:       filepath.Join(dataDir, "chunks"),
		OverwatchRawDir: filepath.Join(dataDir, "overwatch_raw"),
		AnalysisDataDir: analysisDataDir,
		DemoMapPath:     filepath.Join(dataDir, "demo_map.json"),
		ClipsDir:        filepath.Join(dataDir, "clips"),
		LogsDir:         filepath.Join(dataDir, "logs"),
		CS2GameDirFile:  filepath.Join(analysisDataDir, "cs2_game_dir"),

		StaticDir:   staticDir,
		TemplateDir: filepath.Join(o.BundleRoot, "templates"),

		AssetsDir:      assetsDir,
		AssetsManifest: filepath.Join(assetsDir, "manifest.json"),
		MapImgDir:      filepath.Join(assetsDir, "overheadmaps"),

		MapZonesSeedDir: filepath.Join(o.BundleRoot, "map_zones"),

		ParserBin:    findBinary(o.BundleRoot, "parser", o.Windows),
		OverwatchBin: findBinary(o.BundleRoot, "overwatch", o.Windows),
	}
}

// defaultDataDir matches paths.py's _default_data_dir(): "<Root>/data" in a
// checkout; the per-user data folder when frozen (an installed app's own
// directory is not writable).
func defaultDataDir(o Options) string {
	if !o.Frozen {
		return filepath.Join(o.Root, "data")
	}
	if o.Windows {
		base := o.Getenv("LOCALAPPDATA")
		if base == "" {
			base = userHomeDir()
		}
		return filepath.Join(base, "CS2Viewer")
	}
	base := o.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(userHomeDir(), ".local", "share")
	}
	return filepath.Join(base, "cs2viewer")
}

func userHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// findBinary matches paths.py's _find_binary(): prefer <bundleRoot>/bin,
// fall back to <bundleRoot>. Platform-appropriate extension first, so a
// stray cross-built "parser.exe" isn't picked over a native "parser" (a
// real Windows binary can't run elsewhere). Never returns "" - with
// nothing built yet, it returns the canonical target path, matching
// paths.py's documented contract that callers can safely os.path.isfile()
// the result.
func findBinary(bundleRoot, name string, windows bool) string {
	var exts []string
	if windows {
		exts = []string{name + ".exe", name}
	} else {
		exts = []string{name, name + ".exe"}
	}
	for _, dir := range []string{filepath.Join(bundleRoot, "bin"), bundleRoot} {
		for _, exe := range exts {
			p := filepath.Join(dir, exe)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return filepath.Join(bundleRoot, "bin", name)
}

// AssetsPresent matches paths.py's assets_present(): true when the
// extracted asset manifest exists (the feature-gate probe every asset
// lookup is built on).
func (c *Config) AssetsPresent() bool {
	info, err := os.Stat(c.AssetsManifest)
	return err == nil && !info.IsDir()
}

// BinaryMissingHint matches paths.py's binary_missing_hint(): what to tell
// a user whose Go binary isn't there. A checkout can build it; an
// installed app has no Go toolchain, so "run build.bat" would be
// nonsense.
func (c *Config) BinaryMissingHint() string {
	if c.Frozen {
		return "The installation looks incomplete - reinstall CS2 Demo Viewer."
	}
	return "Run build.bat / build.sh to produce it."
}

// EnsureDirs matches paths.py's ensure_dirs(): create every writable data
// dir (idempotent) - called once at startup so a fresh/empty DataDir comes
// up clean instead of erroring on first write.
func (c *Config) EnsureDirs() error {
	for _, d := range []string{
		c.ProcessedDir, c.DemosDir, c.ChunksDir,
		c.OverwatchRawDir, c.AnalysisDataDir, c.ClipsDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}
