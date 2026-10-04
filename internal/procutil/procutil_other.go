//go:build !windows

// Package procutil is the Go destination for procutil.py, per
// GO_MIGRATION.md's Phase 1.
package procutil

import "syscall"

// SysProcAttr matches procutil.py's NO_WINDOW off Windows: no flags at
// all, since CREATE_NO_WINDOW is a Windows-only concept.
func SysProcAttr() *syscall.SysProcAttr {
	return nil
}
