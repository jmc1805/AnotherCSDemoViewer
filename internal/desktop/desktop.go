// Package desktop runs the same web app cmd/server serves, in a native
// window instead of a browser tab.
//
// cmd/server stays the browser path (development, LAN); this is what the
// packaged build (tools/release/builddesktop) runs, and `go run
// ./cmd/desktop` runs it from a checkout too. The order in Run below is
// load-bearing:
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
// Also by design:
//
//   - stdout is not redirected: on a console-less build it is merely a dead
//     handle, and every writer this app has is either the *log.Logger below
//     or an explicitly captured subprocess pipe.
//   - There is no worker pool to size: a page load opens up to six
//     connections at once, and net/http serves each on its own goroutine.
//   - GUIBackendAvailable is true only on Windows: this build has a WebView2
//     binding and nothing else, the Linux build never tries a native window,
//     and macOS is not a shipped target.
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
	"sync"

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

// LockPath and PortPath are the instance lock and the running instance's
// port file, both in the data dir.
func LockPath(dataDir string) string { return filepath.Join(dataDir, "desktop.lock") }
func PortPath(dataDir string) string { return filepath.Join(dataDir, "desktop.port") }

// ReadPort returns the running instance's port, or 0 for "none". Garbage in
// the file reads as none, not as an error.
func ReadPort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	// An integer after trimming; anything else is "no port".
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return n
}

// WritePort writes atomically, so a kill between open and write cannot
// leave a half-written port behind for the next launch to parse.
func WritePort(port int, path string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(port)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// BindSocket returns a listening loopback socket on `port`, or on a
// free one if that is taken (logged - this session's localStorage then lives
// under another origin).
//
// SO_REUSEADDR is deliberately not set here. Go's net package already sets it
// for TCP listeners on Unix and not on Windows, which is exactly the split
// wanted: off Windows it keeps a quick relaunch off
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

// StartDir is where a picker opens - the folder of whatever the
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

// DataDirError is Run's answer when the data directory cannot be created or
// written - a portable copy unzipped into Program Files, or an installer
// choice on a drive that is gone. cmd/desktop shows Error() in a message box,
// because a -H windowsgui build has nowhere else to say it.
type DataDirError struct {
	Dir string
	Err error
}

func (e *DataDirError) Error() string {
	return fmt.Sprintf("%s cannot store its data in\n\n%s\n\n(%v)\n\n"+
		"Move the app to a folder you can write to, plug in the drive that "+
		"folder is on, or use the installer.", Title, e.Dir, e.Err)
}

func (e *DataDirError) Unwrap() error { return e.Err }

// checkWritable proves dir takes a file: MkdirAll succeeds on a read-only
// folder that already exists, and the first write would fail much later.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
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
	if opt.Packaged {
		// A portable archive ships datadir.txt = "data"; the Windows installer
		// writes the folder the user picked. A checkout keeps data/.
		po.DataDir = paths.ReadDataLocation(opt.Root)
	}
	cfg := paths.New(po)

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return &DataDirError{Dir: cfg.DataDir, Err: err}
	}
	if err := checkWritable(cfg.DataDir); err != nil {
		return &DataDirError{Dir: cfg.DataDir, Err: err}
	}

	// 1. logging
	logger, closeLog, err := SetupLogging(cfg.LogsDir)
	if err != nil {
		return err
	}
	defer closeLog()
	// cliprecord's jump thread prints its netcon diagnostics to os.Stderr,
	// which a console-less build does not have; this hook sends them to the
	// log instead.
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
	// A build with no window backend (Linux) serves in the browser, where an
	// AppImage started from a file manager has no terminal to close either:
	// Settings gets a Stop button that ends serveInBrowser's wait.
	quit := make(chan struct{})
	wopts := webserver.Options{Logger: logger}
	if !GUIBackendAvailable() {
		var once sync.Once
		wopts.Quit = func() { once.Do(func() { close(quit) }) }
	}
	srv, err := webserver.New(cfg, wopts)
	if err != nil {
		return err
	}
	// Store any demo still kept as a plain .dem compressed (background).
	srv.CompressStoredDemos()
	ln, err := BindSocket(opt.Port, logger)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	defer srv.Close() // ends a parse or extraction still running when the window closes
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
		serveInBrowser(url, logger, quit)
	}
	logger.Printf("%s stopped", Title)
	return nil
}

// showRunningInstance handles a launch while another process holds the
// lock: this launch is only a request to look at it.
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

// serveInBrowser is the no-window fallback - a browser tab,
// and a way to stop that the user can see. A packaged Windows build has no
// console here, so a message box is the app's lifetime.
func serveInBrowser(url string, logger *log.Logger, quit <-chan struct{}) {
	OpenBrowser(url)
	msg := fmt.Sprintf("%s opened in your web browser at %s\n\n"+
		"It could not open its own window - this usually means the "+
		"Microsoft Edge WebView2 Runtime is missing.\n\n"+
		"The app keeps running until you close this message.", Title, url)
	if ShowMessageBox(Title, msg) {
		return
	}
	fmt.Printf("\n%s is running at %s and has opened in your web browser.\n"+
		"Closing this terminal, pressing Ctrl+C or Settings > Stop the app stops it.\n\n", Title, url)
	logger.Printf("serving in the browser at %s until this process is stopped", url)
	<-quit // the server goroutine is the app; Ctrl+C or Settings' Stop ends it
}
