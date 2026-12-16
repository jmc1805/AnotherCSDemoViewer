//go:build !windows

// Package procutil holds the process attributes for launching helper
// subprocesses without a console window.
package procutil

import "syscall"

// SysProcAttr is nil off Windows: there is no console window to suppress.
func SysProcAttr() *syscall.SysProcAttr {
	return nil
}
