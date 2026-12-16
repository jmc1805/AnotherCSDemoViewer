package webserver

// Background compression of stored demos (internal/demofile): every original
// .dem is kept as .dem.zst once nothing needs the plain file any more. One
// demo at a time, on its own goroutine - zstd's best level is CPU-heavy
// (~14 s per 250 MB demo) and nothing waits on it.
//
// A demo is "in use" from upload until its parse and Overwatch pass are done;
// it is compressed only after that, so the parser and extractor never have
// the file swapped under them. Startup queues every plain .dem still on disk
// (CompressStoredDemos), which is how demos uploaded before this existed get
// migrated.

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/demofile"
)

type demoCompressor struct {
	mu      sync.Mutex
	queue   []string        // logical demo paths, in order
	queued  map[string]bool // logical path -> in queue or running
	inUse   map[string]int  // logical path -> holders
	running bool
	current string // logical path being compressed, "" when idle
	done    int    // finished this session (compressed or skipped)
	total   int    // ever queued this session
	errText string // the last failure, for the Settings card
}

func newDemoCompressor() *demoCompressor {
	return &demoCompressor{queued: map[string]bool{}, inUse: map[string]int{}}
}

// demoCompressStatus is what the Demo Files card shows.
type demoCompressStatus struct {
	Done, Total int
	Current     string
	Err         string
}

func (s *Server) demoCompressStatus() demoCompressStatus {
	c := s.demoComp
	c.mu.Lock()
	defer c.mu.Unlock()
	return demoCompressStatus{Done: c.done, Total: c.total, Current: filepath.Base(c.current), Err: c.errText}
}

// holdDemo marks a demo as in use and returns its release. The last release
// queues the demo for compression.
func (s *Server) holdDemo(path string) (release func()) {
	logical := demofile.Logical(path)
	c := s.demoComp
	c.mu.Lock()
	c.inUse[logical]++
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.inUse[logical]--
			last := c.inUse[logical] <= 0
			if last {
				delete(c.inUse, logical)
			}
			c.mu.Unlock()
			if last {
				s.queueDemoCompress(logical)
			}
		})
	}
}

// ── Demos kept uncompressed (Media page) ─────────────────────────────────
//
// analysis_data/demo_keep_plain.json lists logical demo names the user chose
// to keep as plain .dem files: the compressor never touches them, so CS2 is
// handed the file itself with no unpack and no cache copy. A choice, so it
// persists - unlike everything else here, which is derived from the files.

func (s *Server) keepPlainPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "demo_keep_plain.json")
}

// loadKeepPlain is the keep set (logical base names). Callers that modify
// it hold keepPlainMu across load and save.
func (s *Server) loadKeepPlain() map[string]bool {
	out := map[string]bool{}
	v, ok := loadJSONFile(s.keepPlainPath())
	if !ok {
		return out
	}
	items, err := pyIterStrings(v)
	if err != nil {
		return out
	}
	for _, it := range items {
		out[it] = true
	}
	return out
}

func (s *Server) saveKeepPlain(set map[string]bool) error {
	return saveJSONFile(s.keepPlainPath(), sortedKeys(set), 2)
}

// isKeptPlain reports whether the user chose to keep this demo uncompressed.
func (s *Server) isKeptPlain(path string) bool {
	s.keepPlainMu.Lock()
	defer s.keepPlainMu.Unlock()
	return s.loadKeepPlain()[filepath.Base(demofile.Logical(path))]
}

// queueDemoCompress queues one demo (logical or on-disk path) if it is still
// stored plain and not kept plain, and starts the worker when it is idle.
func (s *Server) queueDemoCompress(path string) {
	logical := demofile.Logical(path)
	if demofile.Resolve(logical) != logical { // already compressed, or gone
		return
	}
	if s.isKeptPlain(logical) {
		return
	}
	c := s.demoComp
	c.mu.Lock()
	if c.queued[logical] {
		c.mu.Unlock()
		return
	}
	c.queued[logical] = true
	c.queue = append(c.queue, logical)
	c.total++
	start := !c.running
	c.running = true
	c.mu.Unlock()
	if start {
		s.runBackground(s.demoCompressWorker)
	}
}

func (s *Server) demoCompressWorker() {
	c := s.demoComp
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.running, c.current = false, ""
			c.mu.Unlock()
			return
		}
		logical := c.queue[0]
		c.queue = c.queue[1:]
		busy := c.inUse[logical] > 0
		c.current = logical
		c.mu.Unlock()

		var err error
		// A held demo is skipped, not waited for: its release queues it again.
		// The keep set is checked again here: it may have been set after the
		// demo was queued.
		if !busy && demofile.Resolve(logical) == logical && !s.isKeptPlain(logical) {
			err = s.compressDemoSafely(logical)
		}

		c.mu.Lock()
		delete(c.queued, logical)
		c.done++
		if err != nil {
			c.errText = filepath.Base(logical) + ": " + err.Error()
		}
		c.mu.Unlock()
		if err != nil {
			s.logger.Printf("compressing demo %s failed (kept as is): %v", filepath.Base(logical), err)
		}
	}
}

func (s *Server) compressDemoSafely(logical string) (err error) {
	defer s.recoverTo("compressing "+filepath.Base(logical), nil)
	removed, err := demofile.Compress(logical)
	if err == nil && !removed {
		// Held open elsewhere (CS2 playing it, a browser picking it for
		// upload). Both copies stay; plain wins until the next startup.
		s.logger.Printf("compressed %s, but the original is in use - it will be removed on a later start",
			filepath.Base(logical))
	}
	return err
}

// CompressStoredDemos queues every demo still stored plain. Called once by
// the app's entry points after New - not by New itself, so tests that build
// a server over hand-placed demos don't see them change underneath.
func (s *Server) CompressStoredDemos() {
	for _, name := range readDirNamesOrNil(s.cfg.DemosDir) {
		if strings.HasSuffix(strings.ToLower(name), ".dem") {
			s.queueDemoCompress(filepath.Join(s.cfg.DemosDir, name))
		}
	}
}
