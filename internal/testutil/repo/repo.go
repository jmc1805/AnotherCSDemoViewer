// Package repo finds the checkout from inside a test. Test-support only;
// nothing in the app imports it.
package repo

import (
	"os"
	"path/filepath"
	"testing"
)

// Root walks up from the working directory (go test's is the package
// directory) to the directory holding go.mod.
func Root(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod above %s", dir)
		}
		dir = parent
	}
}
