package desktop

import (
	"log"
	"path/filepath"
	"runtime"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	webview "github.com/jchv/go-webview2"
)

// Window geometry, matching desktop.py's create_window(width=1440,
// height=900, min_size=(640, 520)). 640x520 is not decoration: it is the
// window the responsive layout is verified at (CLAUDE.md, "Layout is
// responsive down to a quarter-window (~640px)"), so it is the smallest size
// the app is known to be usable at rather than the smallest it will draw.
const (
	windowWidth  = 1440
	windowHeight = 900
	windowMinW   = 640
	windowMinH   = 520
)

// pywebviewShim is the whole of settings.html's contract with the desktop
// build, restated for this binding.
//
// pywebview injects window.pywebview.api.{pick_file,pick_folder} and fires
// 'pywebviewready'; go-webview2's Bind() puts a bound function at a global
// name of its own instead. Rather than edit templates/settings.html - which
// would make the page's behaviour depend on which server delivered it, exactly
// what GO_MIGRATION.md §2 rules out - the two bindings are given private names
// and wrapped here into the shape the page already probes for. Both Bind's
// generated function and pywebview's api method return a Promise, so
// enablePathPickers' `.then(p => ...)` is unchanged.
//
// This runs as an Init() script, i.e. before any page script on every
// navigation, so settings.html's synchronous `if (window.pywebview && ...)`
// check is already true and the event is only the belt to that braces.
const pywebviewShim = `(function () {
  window.pywebview = {api: {
    pick_file:   function (c) { return window.__cs2PickFile(c || ''); },
    pick_folder: function (c) { return window.__cs2PickFolder(c || ''); }
  }};
  document.addEventListener('DOMContentLoaded', function () {
    window.dispatchEvent(new Event('pywebviewready'));
  });
})()`

// GUIBackendAvailable reports whether this build can try a native window.
// Windows always can - WebView2 is present on essentially every Windows 10/11,
// and the installer carries Microsoft's bootstrapper for the rest; if it turns
// out to be missing anyway, OpenWindow fails and Run falls back to the browser.
func GUIBackendAvailable() bool { return true }

// OpenWindow is open_window(): show `url` in a WebView2 window and block until
// it closes. It returns an error when no window could be made, for Run to fall
// back on.
func OpenWindow(url string, cfg *paths.Config, logger *log.Logger) (err error) {
	// The window's message loop must run on the thread that created it, and
	// the modal file dialogs below run nested inside it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	defer func() {
		// The binding calls into COM through a callback; a panic there would
		// otherwise take the process down with the server still listening.
		if r := recover(); r != nil {
			err = ErrNoWindow
			if logger != nil {
				logger.Printf("webview panicked: %v", r)
			}
		}
	}()

	// KNOWN GAP, stated rather than papered over: go-webview2's
	// NewWithOptions calls log.Fatal if ICoreWebView2Settings cannot be read
	// AFTER the browser has embedded successfully. That path would exit the
	// process instead of reaching Run's browser fallback, and no recover()
	// catches an os.Exit. The common failure - no WebView2 runtime at all -
	// does not go through it: Embed() fails first and NewWithOptions returns
	// nil, which is handled below. Redirecting the standard logger in
	// SetupLogging is what makes the rare case explain itself in app.log
	// rather than vanishing.

	w := webview.NewWithOptions(webview.WebViewOptions{
		Debug: false,
		// pywebview's private_mode=False + storage_path. WebView2 keeps
		// localStorage under this folder, so the HUD scale and every other
		// per-viewer preference survive an exit. Verified across two runs of
		// the same binary during Phase 7; note that it only holds because the
		// port is fixed, since localStorage is keyed by origin.
		DataPath:  filepath.Join(cfg.DataDir, "webview"),
		AutoFocus: true,
		WindowOptions: webview.WindowOptions{
			Title:  Title,
			Width:  windowWidth,
			Height: windowHeight,
			Center: true,
		},
	})
	if w == nil {
		return ErrNoWindow
	}
	defer w.Destroy()
	w.SetSize(windowMinW, windowMinH, webview.HintMin)

	// Downloads need no equivalent of pywebview's ALLOW_DOWNLOADS: pywebview
	// defaults that to False and cancels the download, where WebView2's own
	// default is to download. Verified in Phase 7 against a
	// Content-Disposition: attachment response - the file landed in the user's
	// Downloads folder with nothing set here.
	hwnd := uintptr(0)
	if p := w.Window(); p != nil {
		hwnd = uintptr(p)
	}
	pick := func(folder bool, title string) func(string) (any, error) {
		return func(current string) (any, error) {
			p, err := showOpenDialog(folder, title, StartDir(current), hwnd)
			if err != nil {
				return nil, err
			}
			if p == "" {
				return nil, nil // cancelled - DesktopApi._pick's "return None"
			}
			return p, nil
		}
	}
	if err := w.Bind("__cs2PickFile", pick(false, "Select a program")); err != nil {
		return err
	}
	if err := w.Bind("__cs2PickFolder", pick(true, "Select a folder")); err != nil {
		return err
	}
	w.Init(pywebviewShim)

	w.Navigate(url)
	w.Run()
	return nil
}
