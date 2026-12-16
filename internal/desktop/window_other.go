//go:build !windows

package desktop

import (
	"log"

	"github.com/cs2viewer/demoinfocs/internal/paths"
)

// GUIBackendAvailable reports whether this build can try a native window. Only
// Windows can: this build binds WebView2 and nothing else, deliberately.
//
// On Linux a bundled WebKitGTK would be bound to the build distro's glib, so
// the Linux tarball opens the browser instead. Answering false here is what
// turns that into one log line instead of a failure to explain.
func GUIBackendAvailable() bool { return false }

// OpenWindow always fails off Windows; Run falls back to the browser.
func OpenWindow(url string, cfg *paths.Config, logger *log.Logger) error { return ErrNoWindow }
