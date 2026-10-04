//go:build !windows

package desktop

import (
	"os"

	"golang.org/x/sys/unix"
)

// AcquireInstanceLock is acquire_instance_lock(): an open file with an
// exclusive OS lock held, or (nil, nil) when another process holds it. See the
// Windows sibling for why this is a lock and not a PID file.
func AcquireInstanceLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, nil
	}
	return f, nil
}
