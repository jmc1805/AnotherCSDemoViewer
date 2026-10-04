package desktop

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// The size and backup count desktop.py's RotatingFileHandler uses. Keeping
// both means an upgrade from the Python build finds the same files with the
// same names and the same ceiling on what the log costs on disk.
const (
	logMaxBytes   = 2_000_000
	logBackups    = 3
	logFileName   = "app.log"
	logPermission = 0o644
)

// rotatingWriter is logging.handlers.RotatingFileHandler's rotation, and
// nothing else: append until the file would pass logMaxBytes, then shift
// app.log -> app.log.1 -> ... -> app.log.<logBackups> and start again.
//
// A record is never split across two files (Python's handler rolls before
// writing, not mid-record), so a line that is on its own longer than the limit
// simply makes one oversized file rather than being cut in half.
type rotatingWriter struct {
	mu   sync.Mutex
	dir  string
	f    *os.File
	size int64
}

func newRotatingWriter(dir string) (*rotatingWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	w := &rotatingWriter{dir: dir}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotatingWriter) path(n int) string {
	if n == 0 {
		return filepath.Join(w.dir, logFileName)
	}
	return filepath.Join(w.dir, fmt.Sprintf("%s.%d", logFileName, n))
}

func (w *rotatingWriter) open() error {
	f, err := os.OpenFile(w.path(0), os.O_CREATE|os.O_WRONLY|os.O_APPEND, logPermission)
	if err != nil {
		return err
	}
	size := int64(0)
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	w.f, w.size = f, size
	return nil
}

func (w *rotatingWriter) rotate() {
	w.f.Close()
	// Oldest first, so nothing is overwritten before it has been shifted.
	os.Remove(w.path(logBackups))
	for n := logBackups - 1; n >= 0; n-- {
		os.Rename(w.path(n), w.path(n+1))
	}
	if err := w.open(); err != nil {
		// Nothing useful to say and nowhere to say it; drop to a discarding
		// state rather than panicking inside a log call.
		w.f, w.size = nil, 0
	}
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	if w.size > 0 && w.size+int64(len(p)) > logMaxBytes {
		w.rotate()
		if w.f == nil {
			return len(p), nil
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// SetupLogging is setup_logging(): everything the app says goes to
// <logsDir>/app.log, and also to stderr when there is one (a terminal run
// shows it live; a -H windowsgui build has no stderr and gets the file alone).
//
// The returned logger is handed to webserver.New as well, so a route's
// exception and the desktop shell's own lines land in one file in one order -
// which is the whole point of the file existing: "every stranger's bug report
// arrives with nothing attached" is what it prevents.
func SetupLogging(logsDir string) (*log.Logger, func(), error) {
	w, err := newRotatingWriter(logsDir)
	if err != nil {
		return nil, func() {}, err
	}
	var sink io.Writer = w
	if hasStderr() {
		sink = io.MultiWriter(w, os.Stderr)
	}
	logger := log.New(sink, "", log.LstdFlags|log.Lmicroseconds)
	// The standard logger too: anything in the tree that reaches for log.Printf
	// rather than an injected logger still lands in the file.
	log.SetOutput(sink)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	return logger, func() { w.Close() }, nil
}

// hasStderr reports whether writing to os.Stderr goes anywhere. A packaged
// Windows build is linked -H windowsgui and has no standard handles at all, so
// Stat fails; a terminal run has one.
func hasStderr() bool {
	if os.Stderr == nil {
		return false
	}
	_, err := os.Stderr.Stat()
	return err == nil
}
