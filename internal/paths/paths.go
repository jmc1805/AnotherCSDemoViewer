// Package paths is the single source of truth for on-disk locations.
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
// New(Options) is a pure function: the root, packaging mode, OS and
// environment lookup are inputs, never read from the process directly, so
// every combination (checkout, packaged, env overrides) can be tested side
// by side without touching real environment variables. The callers
// (cmd/server, internal/desktop) work out those inputs for the running
// binary.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// AssetKinds is the fixed, ordered set of UI asset kinds the
// extractor/importer/indexer all key on.
var AssetKinds = []string{
	"skillgroups", "map_icons", "overheadmaps", "equipment", "deathnotice", "premier",
}

// Options are New()'s inputs: everything about the running process and
// its environment that the paths depend on, made explicit (see the
// package doc).
type Options struct {
	// Root is the source tree, or the install directory of a packaged build.
	Root string
	// Frozen marks a packaged (installed or portable) build, whose payload
	// is read-only: DataDir and AssetsDir move to writable locations.
	Frozen bool
	// BundleRoot holds the read-only payload (templates, static, bin/).
	// Leave empty to default to Root.
	BundleRoot string
	// Windows selects the Windows branches of defaultDataDir and
	// findBinary.
	Windows bool
	// Getenv resolves an environment variable; defaults to os.Getenv.
	// Injectable so a test never has to mutate real process environment
	// variables.
	Getenv func(string) string
	// DataDir, when set, replaces the default data directory. It ranks below
	// CS2VIEWER_DATA_DIR. The desktop shell fills it from a packaged build's
	// datadir.txt (ReadDataLocation): the portable archives ship "data", and
	// the Windows installer writes the folder the user picked.
	DataDir string
}

// DataLocationFile is the optional one-line file beside a packaged build's
// executable that names its data directory - see ReadDataLocation.
const DataLocationFile = "datadir.txt"

// ReadDataLocation reads <root>/datadir.txt: one path, relative to root (the
// portable archives ship "data") or absolute (the installer writes the folder
// the user chose). A UTF-8 BOM, surrounding whitespace and quotes are
// stripped - Inno Setup and Notepad both write a BOM. It returns "" when the
// file is missing or names nothing, which leaves the default in force.
func ReadDataLocation(root string) string {
	b, err := os.ReadFile(filepath.Join(root, DataLocationFile))
	if err != nil {
		return ""
	}
	s := strings.TrimPrefix(string(b), string(rune(0xFEFF)))
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.Trim(strings.TrimSpace(s), `"`)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !filepath.IsAbs(s) {
		s = filepath.Join(root, s)
	}
	return filepath.Clean(s)
}

// DefaultOptions is New()'s production wiring for a checkout: Root as
// given, not frozen, Windows from runtime.GOOS, and the real environment.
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
	DemoCacheDir    string // plain copies of zstd-stored demos, for CS2 (internal/demofile)
	ChunksDir       string // per-match tick chunks served to the viewer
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

// New computes every path in Config. CS2VIEWER_DATA_DIR and
// CS2VIEWER_ASSETS_DIR win in both checkout and frozen mode; AssetsDir
// moves under DataDir only when frozen and not explicitly overridden.
func New(o Options) *Config {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.BundleRoot == "" {
		o.BundleRoot = o.Root
	}

	dataDir := o.Getenv("CS2VIEWER_DATA_DIR")
	if dataDir == "" {
		dataDir = o.DataDir
	}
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
		DemoCacheDir:    filepath.Join(dataDir, "demo_cache"),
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

// defaultDataDir is "<Root>/data" in a checkout, and the per-user data
// folder when frozen (an installed app's own directory is not writable).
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

// findBinary looks in <bundleRoot>/bin, then <bundleRoot>. The
// platform-appropriate extension comes first, so a stray cross-built
// "parser.exe" isn't picked over a native "parser" (a Windows binary can't
// run elsewhere). Never returns "": with nothing built yet it returns the
// canonical target path, so callers can always stat the result.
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

// AssetsPresent reports whether the extracted asset manifest exists (the
// feature-gate probe every asset lookup is built on).
func (c *Config) AssetsPresent() bool {
	info, err := os.Stat(c.AssetsManifest)
	return err == nil && !info.IsDir()
}

// BinaryMissingHint is what to tell a user whose parser/overwatch binary
// isn't there. A checkout can build it; an installed app has no Go
// toolchain, so "run build.bat" would be no help.
func (c *Config) BinaryMissingHint() string {
	if c.Frozen {
		return "The installation looks incomplete - reinstall CS2 Demo Viewer."
	}
	return "Run build.bat / build.sh to produce it."
}

// EnsureDirs creates every writable data dir (idempotent). Called once at
// startup so a fresh/empty DataDir comes up clean instead of erroring on
// first write.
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
