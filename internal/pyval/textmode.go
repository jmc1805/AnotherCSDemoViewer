package pyval

import (
	"runtime"
	"strings"
)

// TextMode converts s to the platform's text-file line endings: every "\n"
// becomes "\r\n" on Windows and stays "\n" elsewhere. The indented JSON
// files and one-line settings the app writes (demo_map.json, labels.json,
// clip_settings.json, map_zones/*.json, ...) go through it; files that must
// keep "\n" on every platform must not.
func TextMode(s string) []byte {
	if runtime.GOOS == "windows" {
		return []byte(strings.ReplaceAll(s, "\n", "\r\n"))
	}
	return []byte(s)
}
