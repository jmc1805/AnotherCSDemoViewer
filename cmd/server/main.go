// Command server is the app for a browser tab: internal/webserver on a
// loopback port. run.sh / run.bat start it; cmd/desktop is the same server in
// its own window.
//
//	server                 serve on 127.0.0.1:8000
//	server --open          ... and open it in the default browser
//	server --root <dir>    use <dir> as the checkout (templates/, static/, bin/)
//
// CS2VIEWER_HOST / CS2VIEWER_PORT override the address and CS2VIEWER_DATA_DIR
// the data directory.
//
// The default port is 8000 because that is what the Python app's serve.py used
// (GO_MIGRATION.md): localStorage is keyed by origin, port included, so a
// browser user's saved preferences live under :8000. The Go server spent the
// migration on 8001 only so the two could run side by side.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/webserver"
)

func main() {
	root := flag.String("root", "", "checkout root holding templates/ and static/ (default: auto-detect)")
	open := flag.Bool("open", false, "open the app in the default browser once listening")
	flag.Parse()

	dir := *root
	if dir == "" {
		dir = findRoot()
	}
	if dir == "" {
		log.Fatal("could not find the app's templates/ directory - pass --root <checkout>")
	}
	cfg := paths.New(paths.DefaultOptions(dir))
	// CS2VIEWER_ALLOWED_HOSTS: extra names the app is reached by (comma
	// separated), e.g. a LAN hostname when CS2VIEWER_HOST is 0.0.0.0.
	srv, err := webserver.New(cfg, webserver.Options{
		AllowedHosts: strings.Split(os.Getenv("CS2VIEWER_ALLOWED_HOSTS"), ","),
	})
	if err != nil {
		log.Fatal(err)
	}

	host := envOr("CS2VIEWER_HOST", "127.0.0.1")
	port := envOr("CS2VIEWER_PORT", "8000")
	// Bind before announcing, so --open can never beat the listener.
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CS2 Demo Viewer - data dir: %s\n", cfg.DataDir)
	fmt.Printf("Serving on http://%s  (Ctrl+C to stop)\n", net.JoinHostPort(host, port))
	if *open {
		browseHost := host
		if host == "0.0.0.0" || host == "::" || host == "" {
			browseHost = "127.0.0.1"
		}
		openBrowser("http://" + net.JoinHostPort(browseHost, port) + "/")
	}

	server := &http.Server{
		Handler: srv,
		// Risk #11: only the header read is bounded. A body timeout would
		// cut off a multi-hundred-MB demo upload, and a write timeout a
		// tick chunk on a slow LAN link - waitress bounds neither.
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Fatal(server.Serve(ln))
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// findRoot looks for templates/ in the working directory, then beside the
// executable and one level up (a binary built into bin/).
func findRoot() string {
	var cands []string
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, wd)
	}
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		cands = append(cands, d, filepath.Dir(d))
	}
	for _, c := range cands {
		if info, err := os.Stat(filepath.Join(c, "templates", "_shell.html")); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
