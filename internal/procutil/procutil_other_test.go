//go:build !windows

package procutil

// The other half of test/paths_test.py's test_no_window_is_windows_only: off
// Windows there are no flags to set, and passing a non-nil SysProcAttr would
// mean every helper subprocess carried settings nobody asked for.

import "testing"

func TestSysProcAttrIsNilOffWindows(t *testing.T) {
	if attr := SysProcAttr(); attr != nil {
		t.Errorf("expected no flags off Windows, got %+v", attr)
	}
}
