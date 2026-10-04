// Go port of test/desktop_test.py's plumbing tests, per GO_MIGRATION.md's
// Phase 7. The window itself needs a display and is not exercised here; what
// is, is everything that decides whether it comes up right - the
// single-instance lock, the port hand-off, the port fallback, where a file
// picker opens, and the log file a console-less build reports bugs through.
//
// Python's two app-level cases (the /assets/ route and _save_demo_map's
// atomicity) are not repeated: internal/webserver's own tests cover both
// against the Go server, which is what Phase 4 was for.
package desktop

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstanceLockIsExclusiveAndReleasedOnClose(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.lock")

	first, err := AcquireInstanceLock(p)
	if err != nil || first == nil {
		t.Fatalf("the first launch gets the lock: %v", err)
	}
	second, err := AcquireInstanceLock(p)
	if err != nil {
		t.Fatalf("a refused lock is not an error: %v", err)
	}
	if second != nil {
		second.Close()
		t.Fatal("a second launch must be refused while the lock is held")
	}
	first.Close()

	third, err := AcquireInstanceLock(p)
	if err != nil || third == nil {
		t.Fatalf("closing the holder releases it (as the OS does on a crash): %v", err)
	}
	third.Close()
}

func TestPortFileRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.port")

	if got := ReadPort(p); got != 0 {
		t.Errorf("no file -> no port, got %d", got)
	}
	if err := WritePort(4321, p); err != nil {
		t.Fatal(err)
	}
	if got := ReadPort(p); got != 4321 {
		t.Errorf("the written port reads back: got %d", got)
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Error("written atomically, no .tmp left behind")
	}
	if err := os.WriteFile(p, []byte("not a port"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReadPort(p); got != 0 {
		t.Errorf("garbage -> no port, not a crash: got %d", got)
	}
	// Python's int() tolerates surrounding whitespace, and write_port's own
	// output has none; a file written by a text editor can.
	if err := os.WriteFile(p, []byte(" 8765\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReadPort(p); got != 8765 {
		t.Errorf("a trailing newline still reads back: got %d", got)
	}
}

func TestBindKeepsThePortWhenFreeAndFallsBackWhenTaken(t *testing.T) {
	holder, err := BindSocket(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	taken := holder.Addr().(*net.TCPAddr).Port

	fallback, err := BindSocket(taken, nil)
	if err != nil {
		holder.Close()
		t.Fatal(err)
	}
	if got := fallback.Addr().(*net.TCPAddr).Port; got == taken {
		t.Errorf("a taken port must fall back to a free one, got %d", got)
	}
	fallback.Close()
	holder.Close()

	// A port that was just released is free again, which is the case that
	// matters: localStorage is per origin, so keeping the port is keeping the
	// user's preferences.
	ln, err := BindSocket(taken, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	if addr.Port != taken {
		t.Errorf("a free port is kept: got %d, want %d", addr.Port, taken)
	}
	if !addr.IP.IsLoopback() {
		t.Errorf("loopback only: got %s", addr.IP)
	}
}

func TestPickerOpensWhereTheFieldPoints(t *testing.T) {
	tmp := t.TempDir()
	d := filepath.Join(tmp, "sub")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(d, "HLAE.exe")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ in, want, why string }{
		{d, d, "a folder opens on itself"},
		{f, d, "a file opens on its folder"},
		{`"` + f + `"`, d, "quotes pasted from Explorer are ignored"},
		{filepath.Join(tmp, "nope", "x.exe"), "", "a dead path opens the default"},
		{"", "", "empty opens the default"},
		{"   ", "", "whitespace opens the default"},
	} {
		if got := StartDir(tc.in); got != tc.want {
			t.Errorf("%s: StartDir(%q) = %q, want %q", tc.why, tc.in, got, tc.want)
		}
	}
}

func TestOnlyWindowsTriesANativeWindow(t *testing.T) {
	want := runtime.GOOS == "windows"
	if got := GUIBackendAvailable(); got != want {
		t.Errorf("GUIBackendAvailable() on %s = %v, want %v", runtime.GOOS, got, want)
	}
	if !want {
		// The fallback has to be reachable without a display, or the Linux
		// tarball has no way to start at all.
		if err := OpenWindow("http://127.0.0.1:1/", nil, nil); err == nil {
			t.Error("OpenWindow must fail off Windows so Run falls back to the browser")
		}
	}
}

func TestTheLogRotatesAndKeepsItsBackups(t *testing.T) {
	dir := t.TempDir()
	w, err := newRotatingWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	line := strings.Repeat("x", 100_000) + "\n"
	for i := 0; i < 90; i++ { // 9 MB over a 2 MB limit and 3 backups
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	for n := 0; n <= logBackups; n++ {
		info, err := os.Stat(w.path(n))
		if err != nil {
			t.Fatalf("app.log backup %d missing: %v", n, err)
		}
		if info.Size() > logMaxBytes {
			t.Errorf("backup %d is %d bytes, over the %d limit", n, info.Size(), logMaxBytes)
		}
	}
	if _, err := os.Stat(w.path(logBackups + 1)); err == nil {
		t.Errorf("kept more than %d backups", logBackups)
	}
}

func TestSetupLoggingWritesToAppLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	logger, closeLog, err := SetupLogging(dir)
	if err != nil {
		t.Fatal(err)
	}
	logger.Printf("hello %s", "world")
	closeLog()

	b, err := os.ReadFile(filepath.Join(dir, logFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "hello world") {
		t.Errorf("app.log does not hold the line: %q", b)
	}
}

// TestPortIsStable guards the one constant a user would notice silently
// changing: localStorage is keyed by origin, port included, so a different
// port is a different - empty - set of saved preferences. 8765 is what every
// desktop install has used, the Python build (desktop.py's DEFAULT_PORT)
// included, so changing it resets the HUD scale and every other per-viewer
// preference on every existing install at once.
func TestPortIsStable(t *testing.T) {
	if DefaultPort != 8765 {
		t.Errorf("DefaultPort = %d; changing it silently empties every install's localStorage", DefaultPort)
	}
}
