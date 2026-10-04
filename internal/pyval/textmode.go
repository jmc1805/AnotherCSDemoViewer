package pyval

import (
	"runtime"
	"strings"
)

// TextMode is what Python's open(path, 'w') writes for s: every "\n" becomes
// os.linesep, so "\r\n" on Windows. Found in Phase 4/5 of GO_MIGRATION.md:
// the indented JSON files and one-line settings the app writes in text mode
// (demo_map.json, labels.json, clip_settings.json, map_zones/*.json, ...)
// are CRLF when the Python server writes them on Windows, and a Go writer
// replacing it must write the same bytes. Files Python opens with
// newline=” or newline='\n' keep "\n" and must not go through this.
func TextMode(s string) []byte {
	if runtime.GOOS == "windows" {
		return []byte(strings.ReplaceAll(s, "\n", "\r\n"))
	}
	return []byte(s)
}
