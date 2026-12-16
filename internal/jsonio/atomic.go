package jsonio

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"time"
)

// TempPath is a temp file name next to path that no other writer of path
// shares, so two builders of the same cache cannot truncate each other's
// half-written output. It ends in ".tmp" so nothing treats it as data.
func TempPath(path string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return path + "." + hex.EncodeToString(b[:]) + ".tmp"
}

// renameWaits are the pauses between rename attempts, ~1.4 s in total: on
// Windows a rename over a file another process holds open (an antivirus
// scan, a reader mid-request) fails with "Access is denied" until it lets go.
var renameWaits = []time.Duration{
	10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
	80 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond,
	400 * time.Millisecond, 400 * time.Millisecond,
}

// Rename is os.Rename retried briefly, for replacing a file a reader may
// momentarily hold open.
func Rename(from, to string) error {
	err := os.Rename(from, to)
	for _, wait := range renameWaits {
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		err = os.Rename(from, to)
	}
	return err
}
