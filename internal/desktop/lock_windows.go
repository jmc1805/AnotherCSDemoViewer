package desktop

import (
	"os"

	"golang.org/x/sys/windows"
)

// AcquireInstanceLock is acquire_instance_lock(): an open file with an
// exclusive OS lock held on its first byte, or (nil, nil) when another process
// holds it. The OS drops the lock when its holder dies, so a crash never
// leaves a stale lock behind - which is the whole reason this is a file lock
// and not a PID file.
//
// desktop.py uses msvcrt.locking(LK_NBLCK); this is the same thing one layer
// down - LockFileEx with LOCKFILE_FAIL_IMMEDIATELY, which is what the CRT
// calls. Closing the handle releases it, as in Python.
func AcquireInstanceLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	ol := new(windows.Overlapped)
	err = windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol)
	if err != nil {
		f.Close()
		return nil, nil
	}
	return f, nil
}
