//go:build !windows

package desktop

import (
	"log"

	"github.com/cs2viewer/demoinfocs/internal/paths"
)

// GUIBackendAvailable reports whether this build can try a native window. Only
// Windows can: this port binds WebView2 and nothing else, deliberately.
//
// GO_MIGRATION.md's Phase 7 settles the Linux half - "a frozen WebKitGTK is
// bound to the build distro's glib, so the desktop build deliberately never
// tries a native window there regardless of what Spike A picks for Windows" -
// and the Python build already shipped that way (CLAUDE.md's desktop table:
// the Linux tarball opens the browser). Answering false here is what turns
// that into one log line instead of a failure to explain.
func GUIBackendAvailable() bool { return false }

// OpenWindow always fails off Windows; Run falls back to the browser.
func OpenWindow(url string, cfg *paths.Config, logger *log.Logger) error { return ErrNoWindow }
