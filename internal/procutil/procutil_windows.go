//go:build windows

// Package procutil is the Go destination for procutil.py, per
// GO_MIGRATION.md's Phase 1.
package procutil

import "syscall"

// createNoWindow is windows.CREATE_NO_WINDOW. Spelled out as a literal
// rather than imported from golang.org/x/sys/windows so this tiny package
// pulls in no dependency beyond the standard library, matching
// procutil.py's own one-constant scope.
const createNoWindow = 0x08000000

// SysProcAttr matches procutil.py's NO_WINDOW on Windows: spread into
// every helper subprocess (the parser, the overwatch extractor,
// Source2Viewer-CLI, ffmpeg, powershell, tasklist, taskkill) so it doesn't
// flash its own console window in a --noconsole build.
//
// NEVER use this for a CS2 or HLAE launch - clip_record.py's own import
// comment says so for a reason: those must be visible, both so a launch
// failure is diagnosable and because HLAE's -console flag depends on a
// real console existing for the game to open.
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
