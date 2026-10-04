package procutil

// Ported from test/paths_test.py's test_no_window_is_windows_only - the half
// of it that can only be written on Windows.
//
// This was ONE cross-platform file until Phase 7, whose comment claimed it
// "compiles the same way on every platform". It does not: syscall.SysProcAttr
// is a different struct per OS and has no CreationFlags field off Windows, so
// `go test ./internal/...` did not build on Linux at all. Nothing caught it
// because tools/linuxtest only runs `go test ./cmd/...`. Split rather than
// guarded at runtime, because the problem is compile-time.

import "testing"

// wantCreateNoWindow is windows.CREATE_NO_WINDOW, spelled out rather than
// referencing procutil_windows.go's constant so the test states the value it
// is asserting instead of comparing the code against itself.
const wantCreateNoWindow = 0x08000000

func TestSysProcAttrCarriesCreateNoWindow(t *testing.T) {
	attr := SysProcAttr()
	if attr == nil {
		t.Fatal("expected Windows to get a non-nil SysProcAttr with CreationFlags set")
	}
	if attr.CreationFlags != wantCreateNoWindow {
		t.Errorf("expected CREATE_NO_WINDOW (%#x), got %#x", wantCreateNoWindow, attr.CreationFlags)
	}
}
