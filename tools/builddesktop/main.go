// Command builddesktop builds the desktop app for this platform, per
// GO_MIGRATION.md's Phase 7. It is the Go destination for
// tools/build_desktop.py, and the difference between them is the whole point
// of the phase: there is no Python runtime in what this produces.
//
//	go run ./tools/builddesktop               binaries, bundle, package
//	go run ./tools/builddesktop -no-go        reuse dist/CS2Viewer/'s binaries
//	go run ./tools/builddesktop -no-package   stop at dist/CS2Viewer/
//	go run ./tools/builddesktop -check-only   only re-run the payload check
//
// It runs four steps:
//
//  1. go build -ldflags "-s -w" (stripped: ~25-30% smaller, measured on this
//     repo's own parser and overwatch binaries) for parser, overwatch and the
//     desktop shell itself. On Windows the shell also gets -H windowsgui: no
//     console window behind the app. It is linked with -X main.packaged=true,
//     which is how internal/paths learns to keep its data out of the
//     install folder.
//  2. assemble dist/CS2Viewer/ - the payload listed explicitly, never globbed
//     from the repo root.
//  3. refuse to go on if the bundle holds Valve content or developer data.
//  4. package. Windows: an Inno Setup installer (installer/cs2viewer.iss),
//     which is unchanged from the Python build - it only ever knew about a
//     folder of files. Linux: a .tar.gz plus a script that adds a menu entry.
//
// Go cross-compiles, unlike PyInstaller, so this could in principle build every
// platform from one machine. It deliberately does not: the payload check, the
// Inno Setup step and the file-mode fixups are all per-target, and a release
// nobody has run on the OS it targets is not a release. GOOS/GOARCH are left
// alone.
//
// The WebView2 bootstrapper is downloaded once into build/ - a build-time
// fetch; the app itself still makes no outbound calls.
package main

import (
	"archive/tar"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	appName       = "CS2Viewer"
	webview2URL   = "https://go.microsoft.com/fwlink/p/?LinkId=2124703"
	webview2Name  = "MicrosoftEdgeWebview2Setup.exe" // installer/cs2viewer.iss runs this name
	fetchTimeout  = 2 * time.Minute
	windowsTarget = "windows"
)

var (
	root string
	dist string
	work string
	app  string
	win  = runtime.GOOS == windowsTarget
)

func main() {
	noGo := flag.Bool("no-go", false, "reuse the binaries already in dist/CS2Viewer/")
	noPackage := flag.Bool("no-package", false, "stop at dist/CS2Viewer/")
	checkOnly := flag.Bool("check-only", false, "only run the payload check over dist/CS2Viewer/")
	flag.Parse()

	var err error
	if root, err = repoRoot(); err != nil {
		fail(err)
	}
	dist = filepath.Join(root, "dist")
	work = filepath.Join(root, "build")
	app = filepath.Join(dist, appName)

	if *checkOnly {
		checkPayload()
		return
	}

	// Clearing first is what makes the bundle a build product rather than a
	// directory that accumulates: a file dropped from the payload list must
	// disappear from dist/ too, or a release ships whatever the last recipe
	// happened to include. It therefore has to happen BEFORE the binaries are
	// built into place, not after.
	if err := clearBundle(*noGo); err != nil {
		fail(err)
	}
	if !*noGo {
		if err := buildBinaries(); err != nil {
			fail(err)
		}
	}
	if err := assemble(); err != nil {
		fail(err)
	}
	checkPayload()
	if *noPackage {
		fmt.Printf("\nStopped at %s\n", app)
		return
	}
	ver := version()
	if win {
		err = packageWindows(ver)
	} else {
		err = packageLinux(ver)
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// repoRoot finds the checkout from the working directory - `go run
// ./tools/builddesktop` runs with the module root as the working directory,
// but a built binary may not.
func repoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := wd; ; {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("no go.mod above %s - run this from the checkout", wd)
		}
		d = parent
	}
}

func version() string {
	out, err := exec.Command("git", "-C", root, "describe", "--tags", "--always", "--dirty").Output()
	v := strings.TrimSpace(string(out))
	if err != nil || v == "" {
		return "dev"
	}
	return v
}

func run(name string, args ...string) error {
	fmt.Println(">", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func exe(name string) string {
	if win {
		return name + ".exe"
	}
	return name
}

// buildBinaries builds straight into the bundle. The Python build put the Go
// binaries in bin/ and let PyInstaller copy them; there is no copy step here,
// so there is nothing to forget to re-run.
func buildBinaries() error {
	if err := os.MkdirAll(filepath.Join(app, "bin"), 0o755); err != nil {
		return err
	}
	for _, name := range []string{"parser", "overwatch"} {
		if err := run("go", "build", "-trimpath", "-ldflags=-s -w",
			"-o", filepath.Join(app, "bin", exe(name)), "./cmd/"+name); err != nil {
			return fmt.Errorf("building %s: %w", name, err)
		}
	}
	// -H windowsgui is what makes this a window app rather than one with a
	// console behind it; it is also why internal/desktop logs to a file
	// first and prints second.
	ldflags := "-s -w -X main.packaged=true"
	if win {
		ldflags += " -H windowsgui"
	}
	return run("go", "build", "-trimpath", "-ldflags="+ldflags,
		"-o", filepath.Join(app, exe(appName)), "./cmd/desktop")
}

// payload is every non-binary file the bundle carries, listed explicitly.
// static/assets and static/map are Valve content that must never reach a
// redistributed installer, and data/ is the developer's own matches - so the
// tree copies name a source directory and the top-level names to skip inside
// it, rather than the repo root and a list of exceptions.
type treeSpec struct {
	src     string
	dest    string
	skipTop []string
}

var payloadTrees = []treeSpec{
	{src: "templates", dest: "templates"},
	{src: "static", dest: "static", skipTop: []string{"assets", "map"}},
	// Committed zone-callout seed data (paths.MapZonesSeedDir) - small
	// measured numbers, not Valve art, so unlike static/assets this is meant
	// to ship. It gives an installed build zone data on first launch with no
	// extraction step; a fresher install-local extraction still wins over it.
	{src: "map_zones", dest: "map_zones"},
}

// payloadFiles are single files: the UI-asset extractors. They only extract -
// the tint and index step is internal/assets, in process, so the bundle needs
// no scripting runtime for them.
var payloadFiles = [][2]string{
	{"tools/extract_ui_assets.ps1", "tools/extract_ui_assets.ps1"},
	{"tools/extract_ui_assets.sh", "tools/extract_ui_assets.sh"},
	{"tools/extract_ui_assets.bat", "tools/extract_ui_assets.bat"},
}

func assemble() error {
	for _, t := range payloadTrees {
		if err := copyTree(filepath.Join(root, filepath.FromSlash(t.src)),
			filepath.Join(app, filepath.FromSlash(t.dest)), t.skipTop); err != nil {
			return err
		}
	}
	for _, f := range payloadFiles {
		if err := copyFile(filepath.Join(root, filepath.FromSlash(f[0])),
			filepath.Join(app, filepath.FromSlash(f[1]))); err != nil {
			return err
		}
	}
	fmt.Printf("\nAssembled %s\n", app)
	return nil
}

// clearBundle empties dist/CS2Viewer/, keeping the binaries when -no-go said
// to reuse them.
func clearBundle(keepBinaries bool) error {
	entries, err := os.ReadDir(app)
	if os.IsNotExist(err) {
		return os.MkdirAll(app, 0o755)
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if keepBinaries && (e.Name() == "bin" || e.Name() == exe(appName)) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(app, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func copyTree(src, dst string, skipTop []string) error {
	skip := map[string]bool{"__pycache__": true}
	for _, s := range skipTop {
		skip[s] = true
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Top-level skips are by name; __pycache__ is skipped at any depth.
			top := strings.Split(filepath.ToSlash(rel), "/")[0]
			if d.Name() == "__pycache__" || (rel != "." && skip[top]) {
				return fs.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func checkPayload() {
	bad, err := PayloadProblems(app)
	if err != nil {
		fail(err)
	}
	if len(bad) > 0 {
		fmt.Println("\nREFUSING TO PACKAGE - the bundle contains files that must not ship:")
		for _, b := range bad {
			fmt.Println("   ", b)
		}
		os.Exit(1)
	}
	fmt.Println("\nPayload check passed: no Valve content, no match data.")
}

// ── packaging ────────────────────────────────────────────────────────────────

func findISCC() string {
	if p, err := exec.LookPath("iscc"); err == nil {
		return p
	}
	for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs")} {
		if base == "" {
			continue
		}
		p := filepath.Join(base, "Inno Setup 6", "ISCC.exe")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func packageWindows(ver string) error {
	iscc := findISCC()
	if iscc == "" {
		fmt.Printf("\nInno Setup 6 not found, so no installer was built. %s runs as is "+
			"(%s).\nInstall Inno Setup from https://jrsoftware.org/isinfo.php and re-run "+
			"with -no-go to package.\n", app, exe(appName))
		return nil
	}
	boot := filepath.Join(work, webview2Name)
	if _, err := os.Stat(boot); err != nil {
		if err := os.MkdirAll(work, 0o755); err != nil {
			return err
		}
		fmt.Printf("Downloading the WebView2 bootstrapper -> %s\n", boot)
		if err := download(webview2URL, boot); err != nil {
			return err
		}
	}
	return run(iscc, "/DAppVersion="+ver, "/DSourceDir="+app,
		"/DWebView2Bootstrapper="+boot, "/O"+dist,
		filepath.Join(root, "installer", "cs2viewer.iss"))
}

func download(url, dst string) error {
	client := &http.Client{Timeout: fetchTimeout}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

const linuxMenuScript = `#!/bin/sh
# Adds CS2 Demo Viewer to your application menu. Run once from the extracted
# folder; run again if you move the folder.
set -e
HERE="$(cd "$(dirname "$0")" && pwd)"
APPS="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
mkdir -p "$APPS"
cat > "$APPS/cs2viewer.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=CS2 Demo Viewer
Comment=2D replays and stats for Counter-Strike 2 demos
Exec="$HERE/CS2Viewer"
Path=$HERE
Terminal=true
Categories=Game;Utility;
EOF
echo "Added: $APPS/cs2viewer.desktop"
`

func packageLinux(ver string) error {
	script := filepath.Join(app, "install-menu-entry.sh")
	if err := os.WriteFile(script, []byte(linuxMenuScript), 0o755); err != nil {
		return err
	}
	out := filepath.Join(dist, fmt.Sprintf("%s-%s-linux-x64.tar.gz", appName, ver))
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	err = filepath.WalkDir(app, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(app, p)
		if err != nil {
			return err
		}
		name := appName
		if rel != "." {
			name = appName + "/" + filepath.ToSlash(rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = name
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	fmt.Printf("\nWrote %s\n", out)
	return nil
}
