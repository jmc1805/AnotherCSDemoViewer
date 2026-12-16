//go:build windows

// Package procutil holds the process attributes for launching helper
// subprocesses without a console window.
package procutil

import "syscall"

// createNoWindow is windows.CREATE_NO_WINDOW, spelled out so this package
// needs nothing beyond the standard library.
const createNoWindow = 0x08000000

// SysProcAttr is set on every helper subprocess (the parser, the overwatch
// extractor, Source2Viewer-CLI, ffmpeg, powershell, tasklist, taskkill) so
// it doesn't flash its own console window in a --noconsole build.
//
// NEVER use this for a CS2 or HLAE launch: those must stay visible, both so
// a launch failure is diagnosable and because HLAE's -console flag needs a
// real console for the game to open.
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
