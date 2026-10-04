//go:build !windows

package desktop

// ShowMessageBox reports whether it showed anything. Off Windows there is
// always a terminal behind a run of this build (CLAUDE.md's desktop table:
// Linux ships as a tarball launched from one), so the caller prints instead.
func ShowMessageBox(title, msg string) bool { return false }
