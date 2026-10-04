// Package desktop is the Go destination for desktop.py, per GO_MIGRATION.md's
// Phase 7: the same web app cmd/server serves, in a native window instead of a
// browser tab.
//
// cmd/server stays the browser path (development, LAN, tools/linuxtest); this
// is what the packaged build (tools/builddesktop) runs, and `go run
// ./cmd/desktop` runs it from a checkout too. The order in Run below is
// load-bearing and is desktop.py's, step for step:
//
//  1. Logging first. A -H windowsgui binary has no console: os.Stdout and
//     os.Stderr are invalid handles, so anything printed to them is lost.
//     Everything lands in DataDir/logs/app.log instead, internal/cliprecord's
//     netcon diagnostics included (SetWatchLog, below).
//  2. One instance per data dir, by an OS file lock. Two servers would fight
//     over cliprecord's watch session, the in-process job registries and
//     demo_map.json. A second launch just shows the running instance.
//  3. Bind the socket BEFORE the window exists. WebView2 renders its own error
//     page for a refused connection and never retries - a race here is a
//     permanently blank app.
//  4. The window owns the main thread (its message loop blocks, and Win32
//     requires the thread that created the window to pump it). net/http runs
//     on a goroutine and dies with the process.
//
// If no window can be made - no WebView2 runtime, or any platform that is not
// Windows - the app opens the default browser and keeps serving, and says how
// to stop it.
//
// DEPARTURES FROM desktop.py, stated rather than buried:
//
//   - There is no _LogStream. Python needed one because print() to a None
//     sys.stdout no-ops and .flush() raises; Go's os.Stdout on a console-less
//     build is merely a dead handle, and every writer this app has is either
//     the *log.Logger below or an explicitly captured subprocess pipe.
//   - There is no waitress thread count. Python raised waitress's default 4 to
//     8 because a page load opens up to six connections at once; net/http
//     serves each connection on its own goroutine, so there is no pool to
//     size.
//   - GUIBackendAvailable is true only on Windows. Python answered true for
//     macOS too because pywebview has a WKWebView backend; this port has a
//     WebView2 binding and nothing else, and the frozen Linux build already
//     never tried a native window (GO_MIGRATION.md Phase 7). macOS is not a
//     shipped target either way (CLAUDE.md's desktop-build table).
package desktop

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/webserver"
)

// Title is the window title and the name used in the no-window message.
const Title = "CS2 Demo Viewer"

// DefaultPort is a FIXED port, not an ephemeral one: localStorage is per
// origin and the origin includes the port, so a new port per launch would
// forget the HUD scale and every other per-viewer preference each run. 8765
// rather than cmd/server's 8000 so the desktop app and a browser-tab server can
// run side by side.
const DefaultPort = 8765

// ErrNoWindow is what OpenWindow returns when this build cannot make a native
// window at all; Run answers it with the browser fallback.
var ErrNoWindow = errors.New("no native window is available")

// LockPath and PortPath are desktop.py's LOCK_PATH and PORT_PATH.
func LockPath(dataDir string) string { return filepath.Join(dataDir, "desktop.lock") }
func PortPath(dataDir string) string { return filepath.Join(dataDir, "desktop.port") }

// ReadPort is read_port(): the running instance's port, or 0 for "none".
// Garbage in the file reads as none, not as an error - desktop.py catches
// ValueError for the same reason.
func ReadPort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	// Python's int() on the stripped text: anything else is "no port".
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return n
}

// WritePort is write_port(): atomic, so a kill between open and write cannot
// leave a half-written port behind for the next launch to parse.
func WritePort(port int, path string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(port)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// BindSocket is bind_socket(): a listening loopback socket on `port`, or on a
// free one if that is taken (logged - this session's localStorage then lives
// under another origin).
//
// SO_REUSEADDR is deliberately not set here. Go's net package already sets it
// for TCP listeners on Unix and not on Windows, which is exactly the split
// desktop.py spells out by hand: off Windows it keeps a quick relaunch off
// TIME_WAIT's new port, and on Windows the flag would let another process take
// a port already in use.
func BindSocket(port int, logger *log.Logger) (net.Listener, error) {
	for _, p := range []int{port, 0} {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			return ln, nil
		}
		if logger != nil {
			logger.Printf("port %d is in use - falling back to a free port", p)
		}
	}
	return nil, errors.New("could not bind a loopback port")
}

// StartDir is _start_dir(): where a picker opens - the folder of whatever the
// field already holds, or "" for the platform default.
func StartDir(current string) string {
	current = strings.Trim(strings.TrimSpace(current), `"`)
	if current == "" {
		return ""
	}
	if info, err := os.Stat(current); err == nil && info.IsDir() {
		return current
	}
	parent := filepath.Dir(current)
	if info, err := os.Stat(parent); err == nil && info.IsDir() {
		return parent
	}
	return ""
}

// Options are Run's inputs. Zero values are the packaged build's.
type Options struct {
	// Root is the payload root: the checkout in a source run, the install
	// folder in a packaged one.
	Root string
	// Packaged is paths.Options.Frozen - it moves DataDir and AssetsDir off
	// the (read-only) install folder.
	Packaged bool
	// Port overrides DefaultPort; CS2VIEWER_PORT overrides both.
	Port int
}

// Run is main(): the whole startup sequence, in the order the package comment
// fixes. It returns only once the window (or the browser fallback) is done.
func Run(opt Options) error {
	if opt.Port == 0 {
		opt.Port = DefaultPort
	}
	if v := os.Getenv("CS2VIEWER_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			opt.Port = n
		}
	}

	po := paths.DefaultOptions(opt.Root)
	po.Frozen = opt.Packaged
	po.BundleRoot = opt.Root
	cfg := paths.New(po)

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}

	// 1. logging
	logger, closeLog, err := SetupLogging(cfg.LogsDir)
	if err != nil {
		return err
	}
	defer closeLog()
	// cliprecord's jump thread prints its netcon diagnostics to os.Stderr,
	// which a console-less build does not have. desktop.py's _LogStream
	// catches these; this is the same catch, by the one hook that needs it.
	cliprecord.SetWatchLog(func(msg string) { logger.Printf("[demo watch] %s", msg) })
	logger.Printf("%s starting - data dir %s, packaged=%v", Title, cfg.DataDir, cfg.Frozen)

	// 2. single instance
	lock, err := AcquireInstanceLock(LockPath(cfg.DataDir))
	if err != nil {
		return err
	}
	if lock == nil {
		showRunningInstance(cfg, logger)
		return nil
	}
	defer lock.Close()

	// 3. bind, then serve
	srv, err := webserver.New(cfg, webserver.Options{Logger: logger})
	if err != nil {
		return err
	}
	ln, err := BindSocket(opt.Port, logger)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	httpSrv := &http.Server{Handler: srv}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("server stopped: %v", err)
		}
	}()
	if err := WritePort(port, PortPath(cfg.DataDir)); err != nil {
		logger.Printf("could not write the port file: %v", err)
	}
	defer os.Remove(PortPath(cfg.DataDir))
	logger.Printf("serving on %s", url)

	// 4. window, else browser
	opened := false
	if GUIBackendAvailable() {
		if err := OpenWindow(url, cfg, logger); err != nil {
			logger.Printf("no native window - falling back to the default browser: %v", err)
		} else {
			opened = true
		}
	} else {
		logger.Printf("no native window backend on %s - using the default browser", runtime.GOOS)
	}
	if !opened {
		serveInBrowser(url, logger)
	}
	logger.Printf("%s stopped", Title)
	return nil
}

// showRunningInstance is show_running_instance(): another process holds the
// lock, so this launch is only a request to look at it.
func showRunningInstance(cfg *paths.Config, logger *log.Logger) {
	port := ReadPort(PortPath(cfg.DataDir))
	if port == 0 {
		logger.Printf("another instance holds the lock but left no port file")
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	logger.Printf("already running at %s - showing it", url)
	if GUIBackendAvailable() {
		if err := OpenWindow(url, cfg, logger); err == nil {
			return
		}
		logger.Printf("no native window - using the default browser")
	}
	OpenBrowser(url)
}

// serveInBrowser is serve_in_browser(): the no-window fallback - a browser tab,
// and a way to stop that the user can see. A packaged Windows build has no
// console here, so a message box is the app's lifetime.
func serveInBrowser(url string, logger *log.Logger) {
	OpenBrowser(url)
	msg := fmt.Sprintf("%s opened in your web browser at %s\n\n"+
		"It could not open its own window - this usually means the "+
		"Microsoft Edge WebView2 Runtime is missing.\n\n"+
		"The app keeps running until you close this message.", Title, url)
	if ShowMessageBox(Title, msg) {
		return
	}
	fmt.Printf("\n%s is running at %s and has opened in your web browser.\n"+
		"Keep this terminal open - closing it or pressing Ctrl+C stops the app.\n\n", Title, url)
	logger.Printf("serving in the browser at %s until this process is stopped", url)
	select {} // the server goroutine is the app; Ctrl+C ends it
}
