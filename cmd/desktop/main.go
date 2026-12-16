// Command desktop is the same app cmd/server serves, in a native WebView2
// window.
//
//	desktop                 run from a checkout (data/ beside the source)
//	desktop --root <dir>    use <dir> as the payload root
//
// The packaged build (tools/release/builddesktop) links this with -H windowsgui and
// -X main.packaged=true, which moves the data directory off the read-only
// install folder - see internal/paths. CS2VIEWER_DATA_DIR and CS2VIEWER_PORT
// override as they do everywhere else.
//
// Everything this file does beyond argument handling is internal/desktop's;
// the ordering that matters is documented there.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"github.com/cs2viewer/demoinfocs/internal/desktop"
)

// packaged is set at link time by tools/release/builddesktop (-X main.packaged=true).
// A checkout run leaves it empty, so `go run ./cmd/desktop` keeps data/ beside
// the source tree.
var packaged string

func main() {
	root := flag.String("root", "", "payload root holding templates/, static/ and bin/ (default: auto-detect)")
	flag.Parse()

	dir := *root
	if dir == "" {
		dir = findRoot()
	}
	if dir == "" {
		log.Fatal("could not find the app's templates/ directory - pass --root <dir>")
	}
	on, _ := strconv.ParseBool(packaged)
	if err := desktop.Run(desktop.Options{Root: dir, Packaged: on}); err != nil {
		// A -H windowsgui build has no console, so log.Fatal alone would be a
		// silent exit; off Windows ShowMessageBox is a no-op and the terminal
		// gets it.
		desktop.ShowMessageBox(desktop.Title, err.Error())
		log.Fatal(err)
	}
}

// findRoot looks for templates/ beside the executable first and only then in
// the working directory - the reverse of cmd/server's order, because this
// binary is normally double-clicked from an install folder rather than run
// from a shell sitting in a checkout.
func findRoot() string {
	var cands []string
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		cands = append(cands, d, filepath.Dir(d))
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, wd)
	}
	for _, c := range cands {
		if info, err := os.Stat(filepath.Join(c, "templates", "_shell.html")); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}
