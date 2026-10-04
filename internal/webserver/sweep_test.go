package webserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSweepRemovesAbandonedPartsButNotLiveOnes. saveStream unlinks its temp on
// every failure path, so a leftover .part-* is always the residue of a KILLED
// process - 1.02 GB of it on this machine before the sweep existed. The age
// guard is the whole safety argument: an upload in flight has a fresh mtime.
func TestSweepRemovesAbandonedPartsButNotLiveOnes(t *testing.T) {
	s := newTestServer(t)
	dir := s.cfg.DemosDir

	write := func(name string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("xxxxx"), 0o644); err != nil {
			t.Fatal(err)
		}
		if age > 0 {
			old := time.Now().Add(-age)
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	stale := write("match1.dem.part-123456", 3*time.Hour)
	stale2 := write("match2.dem.part-999", 25*time.Hour)
	live := write("match3.dem.part-abc", 0)
	realDemo := write("match4.dem", 5*time.Hour)
	// A .dem whose name merely contains the word part must survive.
	looksLike := write("departure.dem", 5*time.Hour)

	n, freed := s.sweepStaleUploads()
	if n != 2 {
		t.Errorf("swept %d files, want 2", n)
	}
	if freed != 10 {
		t.Errorf("reclaimed %d bytes, want 10", freed)
	}
	for _, p := range []string{stale, stale2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep", filepath.Base(p))
		}
	}
	for _, p := range []string{live, realDemo, looksLike} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(p), err)
		}
	}
}

// TestSweepIsSafeOnAnEmptyDemosDir - it runs on every server start.
func TestSweepIsSafeOnAnEmptyDemosDir(t *testing.T) {
	s := newTestServer(t)
	if n, freed := s.sweepStaleUploads(); n != 0 || freed != 0 {
		t.Errorf("swept %d/%d on an empty dir", n, freed)
	}
}
