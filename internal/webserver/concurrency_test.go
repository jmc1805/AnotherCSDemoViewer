package webserver

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestParseConcurrencyIsBounded is the regression test for the upload queue's
// behaviour: preprocessor.html fires every selected demo at once, so before the
// semaphore an upload of 24 demos asked for 24 simultaneous parses. One parse
// of a 263 MB demo peaks at ~2.4 GB working set (measured 2026-09-19), so that
// is ~58 GB on a 31 GB machine - and the resulting slowdown is what pushes a
// healthy parse past the 300 s parseTimeout.
func TestParseConcurrencyIsBounded(t *testing.T) {
	s := newTestServer(t)
	limit := cap(s.parseSem)
	if limit < 2 {
		t.Fatalf("parse semaphore capacity %d, want at least 2", limit)
	}

	var inFlight, peak int64
	var mu sync.Mutex
	release := make(chan struct{})

	s.parseAndStoreFn = func(jobID, demoPath, demoFilename string) (string, error) {
		n := atomic.AddInt64(&inFlight, 1)
		mu.Lock()
		if n > peak {
			peak = n
		}
		mu.Unlock()
		<-release
		atomic.AddInt64(&inFlight, -1)
		return "", fmt.Errorf("stub")
	}

	const jobs = 24
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		id := fmt.Sprintf("job-%02d", i)
		s.parseJobs.mu.Lock()
		s.parseJobs.jobs[id] = &parseJob{state: "pending", stage: "queued"}
		s.parseJobs.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.parseWorker(id, "demo.dem", "demo.dem")
		}()
	}

	// Let the runnable ones pile up against the bound.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt64(&inFlight) >= int64(limit) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)

	mu.Lock()
	got := peak
	mu.Unlock()
	if got > int64(limit) {
		t.Errorf("%d parses ran at once, semaphore capacity is %d", got, limit)
	}
	if got < 2 {
		t.Errorf("peak concurrency %d - the bound is serialising everything", got)
	}

	// Everything not running must still be queued, not silently dropped.
	queued := 0
	s.parseJobs.mu.Lock()
	for _, j := range s.parseJobs.jobs {
		if j.state == "pending" && j.stage == "queued" {
			queued++
		}
	}
	s.parseJobs.mu.Unlock()
	if queued == 0 {
		t.Error("no job reported itself as queued while waiting for a slot")
	}

	close(release)
	wg.Wait()
}

// TestQueuedJobsDoNotAccrueETA - j.started is stamped after the semaphore, so
// a job that waited does not report the wait as part of its own runtime. An
// ETA that counts queue time reads as the parse having stalled.
func TestQueuedJobsDoNotAccrueETA(t *testing.T) {
	s := newTestServer(t)

	gate := make(chan struct{})
	started := make(chan time.Time, cap(s.parseSem)+1)
	s.parseAndStoreFn = func(jobID, demoPath, demoFilename string) (string, error) {
		s.parseJobs.mu.Lock()
		st := s.parseJobs.jobs[jobID].started
		s.parseJobs.mu.Unlock()
		started <- st
		<-gate
		return "", fmt.Errorf("stub")
	}

	// Fill every slot, then queue one more behind them.
	n := cap(s.parseSem) + 1
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("job-%02d", i)
		s.parseJobs.mu.Lock()
		s.parseJobs.jobs[id] = &parseJob{state: "pending", stage: "queued"}
		s.parseJobs.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.parseWorker(id, "demo.dem", "demo.dem")
		}()
	}

	for i := 0; i < cap(s.parseSem); i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for the first batch to start")
		}
	}

	// The queued one must not have started yet...
	select {
	case <-started:
		t.Fatal("a job past the bound started anyway")
	case <-time.After(200 * time.Millisecond):
	}

	waited := time.Now()
	close(gate)
	select {
	case st := <-started:
		if st.Before(waited) {
			t.Errorf("queued job stamped started=%v, before it was released at %v - "+
				"the ETA would include the wait", st, waited)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued job never started after release")
	}
	wg.Wait()
}

// TestConcurrencySizing pins the sizing rules against the machine's cores.
func TestConcurrencySizing(t *testing.T) {
	if got := parseConcurrency(); got < 2 {
		t.Errorf("parseConcurrency() = %d, want >= 2 (never serialise entirely)", got)
	}
	if got, cpus := parseConcurrency(), runtime.NumCPU(); cpus >= 8 && got > cpus/2 {
		t.Errorf("parseConcurrency() = %d on %d CPUs - too many for ~2.4 GB per parse",
			got, cpus)
	}
	if got := backgroundConcurrency(); got < 1 {
		t.Errorf("backgroundConcurrency() = %d, want >= 1", got)
	}
}
