package webserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/cs2viewer/demoinfocs/internal/analysis/overwatch"
	"github.com/cs2viewer/demoinfocs/internal/analysis/utilityrating"
	"github.com/cs2viewer/demoinfocs/internal/demofile"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"golang.org/x/text/unicode/norm"
)

// ── Parse progress ───────────────────────────────────────────────────────
//
// The weights are measured, not picked: three demos split the parser's wall
// time 68/30/2 across parse/chunks/encode, plus ~4% of the app's own save
// work.

type stageWeight struct {
	name   string
	weight float64
}

var parseStageWeights = []stageWeight{
	{"parse", 0.66},
	{"chunks", 0.28},
	{"encode", 0.02},
	{"save", 0.04},
}

const (
	etaMinFraction = 0.04
	etaSmoothing   = 0.3
	parseTimeout   = 300 * time.Second
)

// pyMin/pyMax: the first argument wins unless the second compares strictly
// smaller/larger, which is what
// decides the result for a NaN (math.Min would propagate it).
func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// overallProgress is the weighted 0..1 across the
// pipeline, ok=false for a stage the table does not know (so a parser that
// grows a stage leaves the bar where it is instead of jumping to zero).
func overallProgress(stage string, frac float64) (float64, bool) {
	done := 0.0
	for _, sw := range parseStageWeights {
		if sw.name == stage {
			return done + sw.weight*pyMax(0.0, pyMin(1.0, frac)), true
		}
		done += sw.weight
	}
	return 0, false
}

// parseJob is one /process job. The wire shape is wire(); started is the
// job's own bookkeeping and never leaves the server.
type parseJob struct {
	state    string
	match    any
	err      any
	stage    string
	progress float64
	eta      *float64
	started  time.Time
}

func (j *parseJob) wire() *pyval.Dict {
	var eta any
	if j.eta != nil {
		if *j.eta == 0 && j.state == "done" {
			eta = int64(0)
		} else {
			eta = *j.eta
		}
	}
	return pyval.NewDict("state", j.state, "match", j.match, "error", j.err,
		"stage", j.stage, "progress", j.progress, "eta", eta)
}

type jobRegistry struct {
	mu   sync.Mutex
	jobs map[string]*parseJob
}

func newJobRegistry() *jobRegistry { return &jobRegistry{jobs: map[string]*parseJob{}} }

// setProgress records a job's progress: monotonic, with a smoothed ETA.
func (reg *jobRegistry) setProgress(id, stage string, frac float64) {
	overall, ok := overallProgress(stage, frac)
	if !ok {
		return
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	job := reg.jobs[id]
	if job == nil {
		return
	}
	job.progress = pyMax(job.progress, overall)
	job.stage = stage
	elapsed := 0.0
	if !job.started.IsZero() {
		elapsed = time.Since(job.started).Seconds()
	}
	if overall >= etaMinFraction && elapsed > 0 {
		eta := elapsed * (1.0 - overall) / overall
		if job.eta != nil {
			eta = *job.eta + etaSmoothing*(eta-*job.eta)
		}
		job.eta = &eta
	}
}

func newJobID() string {
	var b [16]byte
	if _, err := io.ReadFull(randReader, b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ── secure_filename ──────────────────────────────────────────────────────

// secureFilename reduces an uploaded name to a safe plain filename: ASCII
// only (accents decomposed first), separators and whitespace runs become
// "_", only [A-Za-z0-9_.-] survive, leading/trailing "._" are trimmed, and a
// Windows device name gets a "_" prefix. May return "".
func secureFilename(name string) string {
	name = norm.NFKD.String(name)
	var ascii strings.Builder
	for _, r := range name {
		if r < utf8.RuneSelf {
			ascii.WriteRune(r)
		}
	}
	name = ascii.String()
	for _, sep := range pathSeparators {
		name = strings.ReplaceAll(name, string(sep), " ")
	}
	// "_".join(name.split()) - str.split() also splits on \x1c-\x1f.
	fields := strings.FieldsFunc(name, func(r rune) bool {
		return r == ' ' || (r >= '\t' && r <= '\r') || (r >= 0x1c && r <= 0x1f)
	})
	name = strings.Join(fields, "_")
	var kept strings.Builder
	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-' {
			kept.WriteRune(r)
		}
	}
	name = strings.Trim(kept.String(), "._")
	if isWindows && name != "" {
		stem, _, _ := strings.Cut(name, ".")
		if windowsDeviceNames[strings.ToUpper(stem)] {
			name = "_" + name
		}
	}
	return name
}

// ── /process ─────────────────────────────────────────────────────────────

// POST /process - save an uploaded demo and start a background parse.
func (s *Server) handleProcess(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "multipart/form-data" || params["boundary"] == "" {
		s.jsonError(w, http.StatusBadRequest, "no file")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		s.jsonError(w, http.StatusBadRequest, "no file")
		return
	}
	var demoFilename, demoPath, demoMtime string
	haveMtime, saved := false, false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeHTMLError(w, http.StatusBadRequest, badRequestBody)
			return
		}
		switch {
		case part.FormName() == "demo_file" && part.FileName() != "" && !saved:
			demoFilename = secureFilename(part.FileName())
			if demoFilename == "" {
				// Nothing survived sanitising (a name of only dots, slashes or
				// underscores): the target would be the demos folder itself.
				s.jsonError(w, http.StatusBadRequest, "The file name has no usable characters - "+
					"rename the demo (letters, digits, - _ .) and upload it again.")
				return
			}
			if !strings.HasSuffix(strings.ToLower(demoFilename), ".dem") {
				// Only demos are stored. Anything else would sit in the data
				// folder under its own name, ready to be pointed at.
				s.jsonError(w, http.StatusBadRequest, "Only CS2 demo files (.dem) can be uploaded.")
				return
			}
			savedAs, err := saveUpload(s.cfg.DemosDir, demoFilename, part)
			if err != nil {
				// A reload, a closed tab or a dropped connection lands here.
				// It is not an exception and the socket is already gone, so
				// log a notice and stop rather than dressing it up as a 500.
				// Before saveStream became atomic this was also where the
				// existing demo had already been destroyed.
				if isClientDisconnect(err) {
					s.logger.Printf("upload of %s aborted by the client: %v", demoFilename, err)
					return
				}
				s.fail(w, r, err)
				return
			}
			if savedAs != demoFilename {
				s.logger.Printf("upload of %s: a different demo already has that name - saved as %s",
					demoFilename, savedAs)
			}
			demoFilename, demoPath = savedAs, filepath.Join(s.cfg.DemosDir, savedAs)
			// An identical re-upload of a demo already stored compressed
			// writes nothing: parse the stored "x.dem.zst".
			if real := demofile.Resolve(demoPath); real != "" {
				demoPath = real
			}
			saved = true
		case part.FormName() == "demo_mtime" && part.FileName() == "" && !haveMtime:
			raw, _ := io.ReadAll(io.LimitReader(part, 1<<16))
			demoMtime, haveMtime = string(raw), true
		default:
			_, _ = io.Copy(io.Discard, part)
		}
	}
	if !saved {
		s.jsonError(w, http.StatusBadRequest, "no file")
		return
	}
	if isASCIIDigits(demoMtime) {
		if ms, err := strconv.ParseFloat(demoMtime, 64); err == nil {
			ts := time.UnixMilli(0).Add(time.Duration(ms * float64(time.Millisecond)))
			_ = os.Chtimes(demoPath, ts, ts)
		}
	}
	id := newJobID()
	s.parseJobs.mu.Lock()
	s.parseJobs.jobs[id] = &parseJob{state: "pending", stage: "queued", progress: 0.0}
	s.parseJobs.mu.Unlock()
	go s.parseWorker(id, demoPath, demoFilename)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

const badRequestBody = "<!doctype html>\n<html lang=en>\n<title>400 Bad Request</title>\n<h1>Bad Request</h1>\n" +
	"<p>The browser (or proxy) sent a request that this server could not understand.</p>\n"

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// saveStream writes src to path ALL-OR-NOTHING: into a temporary file beside
// the destination, renamed over it only once the whole body has arrived.
//
// This is not tidiness, it is the difference between a failed upload and lost
// data. os.Create truncates its target on the spot, so streaming straight
// into the destination lets an upload that dies part-way destroy whatever
// was already there: a parallel queue of 24 re-uploads interrupted about a
// megabyte in would leave all 24 demos truncated before a byte of the
// replacement landed.
//
// A demo is the one artifact this app cannot regenerate - every match JSON,
// chunk and cache derives FROM it - so the write has to be atomic, for the same
// reason demo_map.json is. An aborted upload must be a no-op.
//
// The temporary file goes in the destination's own directory, not TEMP: a
// rename is only atomic within a filesystem (the parse worker's chunks-dir
// move needs a copy-and-delete fallback across devices for the same
// reason). os.Rename replaces an existing
// destination on Windows too (Go passes MOVEFILE_REPLACE_EXISTING).
//
// A process killed mid-upload leaves its `.part-*` behind, since no deferred
// cleanup runs. Those are inert - nothing here globs for anything but `.dem` -
// and the next successful upload of the same demo does not collide with them.
// uploadBufPool holds the copy buffers saveStream streams demos through.
var uploadBufPool = sync.Pool{New: func() any {
	b := make([]byte, 1<<20)
	return &b
}}

// stalePartAge is how old a leftover .part-* must be before the startup sweep
// removes it. saveStream unlinks its temp on every failure path, so anything
// left behind came from the process being KILLED mid-upload - but a generous
// age guard is what keeps the sweep from racing an upload that is still
// streaming, since os.CreateTemp names never collide with an older one.
const stalePartAge = time.Hour

// sweepStaleUploads removes .part-* files abandoned by a killed process;
// nothing else would ever clean them up, and they can be gigabytes.
func (s *Server) sweepStaleUploads() (n int, bytes int64) {
	cutoff := time.Now().Add(-stalePartAge)
	for _, name := range readDirNamesOrNil(s.cfg.DemosDir) {
		if !strings.Contains(strings.ToLower(name), ".dem.part-") {
			continue
		}
		p := filepath.Join(s.cfg.DemosDir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.ModTime().After(cutoff) {
			continue
		}
		size := info.Size()
		if err := os.Remove(p); err == nil {
			n++
			bytes += size
		}
	}
	return n, bytes
}

// parseTempPrefix names the parser's output in the OS temp dir (the JSON,
// and its "_chunks" dir beside it), so the startup sweep can tell ours from
// anything else there.
const parseTempPrefix = "cs2viewer-parse-"

// Close cancels every running subprocess. The server stays usable for
// requests already in flight, but anything they start fails at once.
func (s *Server) Close() { s.stop() }

// sweepStaleTemps removes temp output a killed process left behind: parser
// output in the OS temp dir, and half-written "<file>.<hex>.tmp" files from
// jsonio.TempPath in the data dirs. Only files older than stalePartAge go,
// so a second instance's work in progress is safe.
func (s *Server) sweepStaleTemps() {
	cutoff := time.Now().Add(-stalePartAge)
	old := func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && info.ModTime().Before(cutoff)
	}
	tmpDir := os.TempDir()
	for _, name := range readDirNamesOrNil(tmpDir) {
		if strings.HasPrefix(name, parseTempPrefix) {
			if p := filepath.Join(tmpDir, name); old(p) {
				_ = os.RemoveAll(p)
			}
		}
	}
	for _, dir := range []string{s.cfg.ProcessedDir, s.cfg.OverwatchRawDir, s.cfg.AnalysisDataDir} {
		for _, name := range readDirNamesOrNil(dir) {
			if tempNameRe.MatchString(name) {
				if p := filepath.Join(dir, name); old(p) {
					_ = os.Remove(p)
				}
			}
		}
	}
}

var tempNameRe = regexp.MustCompile(`\.[0-9a-f]{12}\.tmp$`)

func saveStream(path string, src io.Reader) error {
	name, err := streamToTemp(path, src)
	if err != nil {
		return err
	}
	// Every failure path below must leave nothing behind; after a successful
	// rename there is nothing left to remove and the error is moot.
	defer func() { _ = os.Remove(name) }()
	err = renameOnto(name, path)
	// A blocked rename onto a file with IDENTICAL bytes is not a failure:
	// there is nothing to replace. This is the ordinary case, not a corner -
	// picking a demo from data/demos/ itself to re-process it makes the
	// browser hold the destination open for reading for the whole upload, so
	// on Windows the rename can never land (reproduced: 409 from inside
	// demos/, 200 for the same bytes from any other folder). Reading
	// the destination to compare is allowed while it is open for reading.
	if errors.Is(err, errDestinationBusy) {
		if same, cmpErr := sameContent(name, path); cmpErr == nil && same {
			return nil
		}
	}
	return err
}

// streamToTemp copies src into a new temporary file beside path and returns
// its name; on an error nothing is left behind. The caller owns the file.
func streamToTemp(path string, src io.Reader) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".part-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	// A demo is hundreds of MB and io.Copy's default buffer is 32 KB, which
	// costs ~9,000 multipart.Part reads (each re-running boundary scanning)
	// and as many writes for a 280 MB upload. 1 MB is the same work in ~1/32
	// the calls; the buffer is pooled because the upload queue is concurrent.
	buf := uploadBufPool.Get().(*[]byte)
	_, err = io.CopyBuffer(tmp, src, *buf)
	uploadBufPool.Put(buf)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// uploadNameMu serialises saveUpload's choice of name: the upload queue is
// concurrent, and two same-named demos arriving together is exactly the case
// it has to get right.
var uploadNameMu sync.Mutex

// maxUploadNameSuffix bounds saveUpload's search for a free name.
const maxUploadNameSuffix = 1000

// saveUpload saves an uploaded demo into dir under name or - when a DIFFERENT
// demo already has that name - under the first free "<stem>-N<ext>", and
// returns the name it used. It never replaces a demo on disk.
//
// Replacing would silently break matches: pro demos are named after the
// series ("faze-vs-navi-junior-m2-nuke.dem"), so two series between the
// same teams collide. The first match's 2D replay would still work from its
// parsed data, but recording and watch-in-CS2 would open the other match's
// demo, seek past its end and come back with an empty clip.
//
// An identical demo under the same name is the same demo - re-processing one
// is ordinary - so it keeps that name and the file on disk stays as it is.
// Comparing rather than renaming over it also means a re-upload picked from
// data/demos itself, which the browser holds open, needs no rename Windows
// would refuse (see saveStream and renameOnto).
func saveUpload(dir, name string, src io.Reader) (string, error) {
	tmp, err := streamToTemp(filepath.Join(dir, name), src)
	if err != nil {
		return "", err
	}
	// After a successful rename there is nothing left to remove.
	defer func() { _ = os.Remove(tmp) }()

	uploadNameMu.Lock()
	defer uploadNameMu.Unlock()
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i <= maxUploadNameSuffix; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		dst := filepath.Join(dir, candidate)
		// The name is taken by the demo stored plain OR compressed.
		existing := demofile.Resolve(dst)
		if existing == "" {
			if _, err := os.Stat(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if err := renameOnto(tmp, dst); err != nil {
				return "", err
			}
			return candidate, nil
		}
		same, err := demofile.SameContent(tmp, existing)
		if err != nil {
			return "", err
		}
		if same {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no free name for %s: %s-2%s to %s-%d%s are all other demos",
		name, stem, ext, stem, maxUploadNameSuffix, ext)
}

// sameContent reports whether two files hold exactly the same bytes: sizes
// first (free), then a streamed comparison, so a 300 MB demo costs one read of
// each file and no hashing.
func sameContent(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if ia.Size() != ib.Size() {
		return false, nil
	}
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		doneA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		doneB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if doneA || doneB {
			return doneA && doneB, nil
		}
		if errA != nil {
			return false, errA
		}
		if errB != nil {
			return false, errB
		}
	}
}

// errDestinationBusy is a rename that could not land because something else is
// holding the destination open. Distinguished from an ordinary failure so the
// route can answer a 409 with a useful sentence instead of a 500.
var errDestinationBusy = errors.New("another process is using the file")

// renameRetryWaits are the pauses between rename attempts, ~1.4 s in total.
// Enough for a scanner to let go, deliberately not enough to wait out a parse.
var renameRetryWaits = []time.Duration{
	10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
	80 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond,
	400 * time.Millisecond, 400 * time.Millisecond,
}

// renameOnto renames from over to, retrying briefly.
//
// WINDOWS CANNOT REPLACE OR MOVE A FILE THAT ANY PROCESS HOLDS OPEN, and both
// of the usual workarounds were measured to fail:
//
//   - os.Rename onto a destination another process has merely os.Open'd for
//     READING fails with "Access is denied" - MoveFileEx(REPLACE_EXISTING) has
//     to delete the destination and Windows refuses while a handle exists.
//     Go's FILE_SHARE_DELETE does not rescue this.
//   - Renaming the old file ASIDE first and then moving into the freed name -
//     the classic dance - fails one step earlier, with "The process cannot
//     access the file because it is being used by another process".
//
// So anything reading the demo blocks a re-upload of it: a parse still running
// (the watchdog allows 300 s, and a truncated demo can keep the parser busy for
// much of that), the Overwatch 2nd pass, a clip recording, or an antivirus
// scanning the file that was just written.
//
// A short-lived holder clears in milliseconds, so it is worth retrying. A live
// parse will not, and then the upload MUST fail: the only other way to land the
// bytes is to open the destination for writing and truncate it, which is
// precisely the data loss saveStream exists to prevent. A failed upload the
// user can repeat is a far better outcome than a demo quietly replaced by a
// fragment.
func renameOnto(from, to string) error {
	err := os.Rename(from, to)
	for _, wait := range renameRetryWaits {
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		err = os.Rename(from, to)
	}
	if err == nil {
		return nil
	}
	// Only call it "busy" when the destination is actually there to be held.
	// Any other rename failure (a full disk, a vanished directory) has to keep
	// its own error, or the message sends people hunting for the wrong thing.
	if _, statErr := os.Stat(to); statErr == nil {
		return fmt.Errorf("%w: %s", errDestinationBusy, filepath.Base(to))
	}
	return err
}

// isClientDisconnect reports whether err is the client having stopped sending
// its request body, rather than anything wrong on this side.
//
// A truncated multipart body surfaces as io.ErrUnexpectedEOF; a connection the
// client closed surfaces as context.Canceled once net/http notices. Neither is
// a server fault, so neither should be logged as an exception or answered with
// a 500 - there is no longer anybody on the socket to read it.
func isClientDisconnect(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, context.Canceled)
}

// GET /process/status/<job_id>
func (s *Server) handleProcessStatus(w http.ResponseWriter, r *http.Request, p map[string]string) {
	s.parseJobs.mu.Lock()
	job := s.parseJobs.jobs[p["job_id"]]
	var wire *pyval.Dict
	if job != nil {
		wire = job.wire()
	}
	s.parseJobs.mu.Unlock()
	if job == nil {
		s.jsonError(w, http.StatusNotFound, "unknown job")
		return
	}
	out := pyval.NewDict("ok", true)
	for _, k := range wire.Keys() {
		v, _ := wire.Get(k)
		out.Set(k, v)
	}
	s.writeJSON(w, http.StatusOK, out)
}

// runParser streams the parser's PROGRESS lines into the job and kills it at
// the parseTimeout limit. Stderr goes to a buffer exec drains on its own
// goroutine and finishes before Wait returns, so reading it is race-free;
// WaitDelay keeps a stuck pipe from blocking Wait.
func (s *Server) runParser(argv []string, jobID string) (int, string, error) {
	ctx, cancel := context.WithTimeout(s.baseCtx, parseTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = procutil.SysProcAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, "", err
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return 0, "", err
	}
	reader := bufio.NewReader(stdout)
	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, "PROGRESS ") {
			if parts := strings.Fields(line); len(parts) == 3 {
				if frac, perr := parsePyFloat(parts[2]); perr == nil {
					s.parseJobs.setProgress(jobID, parts[1], frac)
				}
			}
		}
		if err != nil {
			break
		}
	}
	werr := cmd.Wait()
	if errors.Is(werr, exec.ErrWaitDelay) {
		werr = nil // exited cleanly; only a grandchild still held stderr
	}
	if ctx.Err() != nil {
		return 0, "", fmt.Errorf("Parser timed out after %ds", int(parseTimeout.Seconds()))
	}
	code := 0
	if werr != nil {
		var ee *exec.ExitError
		if !errors.As(werr, &ee) {
			return 0, "", werr
		}
		code = ee.ExitCode()
	}
	return code, stderrBuf.String(), nil
}

// parsePyFloat is float(str) for the forms a PROGRESS line can carry.
func parsePyFloat(s string) (float64, error) {
	return strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), "_", ""), 64)
}

// parseWorker runs the parser, then moves its output into place under a
// collision-free match id and kicks off the post-parse work.
// parseConcurrency is how many demos may be parsed at once, and
// backgroundConcurrency how many post-parse passes may run beside them.
//
// Measured on a 6-core / 12-thread machine with 31 GB RAM: one parse of a
// 263 MB demo peaks at ~2.4 GB working set, and c.tickData - ~150k ticks x 10
// PlayerTick, each with its own Inventory slice - is what dominates it. The
// browser bounds uploads, not parses, so unbounded, an upload of 24 demos
// asks for 24 simultaneous parses: ~58 GB against 31 GB of RAM, plus 24 cmd/overwatch
// subprocesses each re-reading its own demo. That does not merely thrash -
// it makes every parse's wall clock several times longer, which is how a
// healthy parse gets killed by the 300 s parseTimeout.
//
// NumCPU/4 is 3 there: ~7 GB of parses against 6 physical cores, leaving
// room for the background passes, the browser and the OS. It is deliberately
// not NumCPU - a parse is single-threaded for ~70% of its life but its chunk
// stage fans out across every core, so three parses already saturate six
// cores.
func parseConcurrency() int {
	if n := runtime.NumCPU() / 4; n > 2 {
		return n
	}
	return 2
}

func backgroundConcurrency() int {
	if runtime.NumCPU() >= 8 {
		return 2
	}
	return 1
}

func (s *Server) parseWorker(jobID, demoPath, demoFilename string) {
	// Wait for a slot BEFORE the job leaves "queued". Two things depend on
	// this being the first thing the worker does: runParser builds its own
	// context.WithTimeout when it is finally called, so queue time is not on
	// the watchdog's clock; and j.started below is what the ETA is measured
	// from, so a job that waited ten minutes still reports its own duration.
	s.parseSem <- struct{}{}
	defer func() { <-s.parseSem }()
	defer s.recoverTo("parse of "+demoFilename, func(msg string) {
		s.parseJobs.mu.Lock()
		if j := s.parseJobs.jobs[jobID]; j != nil {
			j.state, j.err = "error", msg
		}
		s.parseJobs.mu.Unlock()
	})

	s.parseJobs.mu.Lock()
	if j := s.parseJobs.jobs[jobID]; j != nil {
		j.state, j.stage, j.progress, j.started = "processing", "parse", 0.0, time.Now()
	}
	s.parseJobs.mu.Unlock()

	// Held until the parse and the Overwatch pass are done; the release
	// queues the demo for compression (demostore.go).
	release := s.holdDemo(demoPath)
	matchID, err := s.parseAndStoreFn(jobID, demoPath, demoFilename)

	s.parseJobs.mu.Lock()
	if j := s.parseJobs.jobs[jobID]; j != nil {
		if err != nil {
			j.state, j.err = "error", err.Error()
		} else {
			zero := 0.0
			j.state, j.match, j.stage, j.progress, j.eta = "done", matchID+".json", "done", 1.0, &zero
		}
	}
	s.parseJobs.mu.Unlock()
	if err != nil {
		release()
		return
	}
	s.updateMatchIndex(matchID + ".json")
	// Both of these are CPU-heavy and the Overwatch one is a second full pass
	// over the same .dem, so they take a slot of their own rather than riding
	// on the parse bound that has just been released.
	if isRegularFile(s.cfg.OverwatchBin) {
		s.runBackground(func() {
			s.bgSem <- struct{}{}
			defer func() { <-s.bgSem }()
			defer release()
			defer s.recoverTo("Overwatch pass for "+matchID, nil)
			s.overwatchBackground(matchID, demoPath)
		})
	} else {
		release()
	}
	s.runBackground(func() {
		s.bgSem <- struct{}{}
		defer func() { <-s.bgSem }()
		defer s.recoverTo("utility rating for "+matchID, nil)
		s.utilityBackground(matchID)
	})
}

func (s *Server) parseAndStore(jobID, demoPath, demoFilename string) (matchID string, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("%v", rec)
		}
	}()
	tmp, err := os.CreateTemp("", parseTempPrefix+"*.json")
	if err != nil {
		return "", err
	}
	tmpJSON := tmp.Name()
	tmp.Close()
	tmpChunks := tmpJSON + "_chunks"
	defer func() {
		_ = os.Remove(tmpJSON)
		if tmpChunks != "" {
			_ = os.RemoveAll(tmpChunks)
		}
	}()
	if err := os.MkdirAll(tmpChunks, 0o755); err != nil {
		return "", err
	}
	code, stderr, err := s.runParser([]string{s.cfg.ParserBin,
		"-demo", demoPath, "-out", tmpJSON, "-chunks", tmpChunks,
		"-chunks-v2", "-no-json-chunks"}, jobID)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("Parser failed (exit %d):\n%s", code, stderr)
	}
	s.parseJobs.setProgress(jobID, "save", 0.0)
	raw, err := os.ReadFile(tmpJSON)
	if err != nil {
		return "", err
	}
	var head struct {
		MapName   json.RawMessage `json:"mapName"`
		Mode      json.RawMessage `json:"mode"`
		Timestamp json.RawMessage `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return "", err
	}
	strField := func(v json.RawMessage, def string) string {
		if v == nil {
			return def
		}
		val, err := pyval.Loads(v)
		if err != nil {
			return def
		}
		return pyval.Str(val)
	}
	mapName := strField(head.MapName, "unknown")
	mode := strField(head.Mode, "mm")
	timestamp := strField(head.Timestamp, "00000000_0000")

	s.demoMapLock.Lock()
	defer s.demoMapLock.Unlock()
	demoMap := s.loadDemoMap()
	matchID = mapName + "_" + timestamp + "_" + mode
	for jsonio.Resolve(filepath.Join(s.cfg.ProcessedDir, matchID+".json")) != "" &&
		!pyEqualStr(demoMap.GetOr(matchID+".json", nil), demoFilename) {
		ts, perr := time.Parse("20060102_1504", timestamp)
		if perr != nil {
			return "", fmt.Errorf("time data %q does not match format '%%Y%%m%%d_%%H%%M'", timestamp)
		}
		timestamp = ts.Add(time.Minute).Format("20060102_1504")
		matchID = mapName + "_" + timestamp + "_" + mode
	}
	chunksDir := filepath.Join(s.cfg.ChunksDir, matchID)
	matchBr := filepath.Join(s.cfg.ProcessedDir, matchID+".json.br")
	// A new match that fails to save leaves nothing behind: no chunk dir
	// without a match document. A re-process keeps the old document.
	isNew := jsonio.Resolve(filepath.Join(s.cfg.ProcessedDir, matchID+".json")) == ""
	saved := false
	defer func() {
		if !saved && isNew {
			_ = os.RemoveAll(chunksDir)
		}
	}()
	if _, err := os.Stat(chunksDir); err == nil {
		if err := os.RemoveAll(chunksDir); err != nil {
			return "", err
		}
	}
	if err := moveDir(tmpChunks, chunksDir); err != nil {
		return "", err
	}
	tmpChunks = ""
	rewriteChunkIndex := func(v any) (any, error) {
		entries, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("chunk index is not a list")
		}
		for _, e := range entries {
			d, ok := e.(*pyval.Dict)
			if !ok {
				return nil, fmt.Errorf("chunk index entry is not an object")
			}
			d.Set("file", "/chunks/"+matchID+"/"+pyBasename(pyval.Str(d.GetOr("file", nil))))
		}
		return entries, nil
	}
	s.parseJobs.setProgress(jobID, "save", 0.4)
	// The demo map is saved before the match document appears, so a listed
	// match always knows its demo (Overwatch, clips and Watch need it).
	demoMap.Set(matchID+".json", demoFilename)
	if err := s.saveDemoMap(demoMap); err != nil {
		return "", err
	}
	// Re-encoded in the canonical stored form (key order, separators, number
	// literals), so the stored document - and the dashboard's size column
	// read from it - is the same whatever produced it.
	err = writeBrotliAtomic(matchBr, func(w *bufio.Writer) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		return pyval.ReencodeObject(dec, w, map[string]bool{"mode": true, "timestamp": true},
			map[string]func(any) (any, error){"chunkIndex": rewriteChunkIndex, "chunkIndexV2": rewriteChunkIndex})
	})
	if err != nil {
		return "", err
	}
	saved = true
	s.parseJobs.setProgress(jobID, "save", 0.9)
	return matchID, nil
}

// writeBrotliAtomic writes a brotli-compressed file through tmp + rename, at
// jsonio's quality, with fill producing the uncompressed bytes.
func writeBrotliAtomic(path string, fill func(w *bufio.Writer) error) error {
	tmp := jsonio.TempPath(path)
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bw := brotli.NewWriterLevel(f, jsonio.BRQuality)
	w := bufio.NewWriterSize(bw, 1<<20)
	err = fill(w)
	if err == nil {
		err = w.Flush()
	}
	if cerr := bw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return jsonio.Rename(tmp, path)
}

func pyEqualStr(v any, s string) bool {
	vs, ok := v.(string)
	return ok && vs == s
}

// moveDir moves a directory: a rename, or copy + delete when the rename
// fails (e.g. the temp dir is on another filesystem).
func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyTree(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		return saveStream(target, in)
	})
}

// overwatchBackground runs the Overwatch extract + analyze
// after an upload. Errors are swallowed - this must never affect the app.
func (s *Server) overwatchBackground(matchID, demoPath string) {
	defer func() { _ = recover() }()
	if err := s.runOverwatchExtractor(matchID, demoPath); err != nil {
		return
	}
	// Labels and pro flags as the tab passes them: with nil/false here a
	// labelled cheater's samples were written into the clean pool on upload.
	if _, err := overwatch.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.OverwatchRawDir,
		s.cfg.AnalysisDataDir, false, s.overwatchLabels(s.loadLabels()), s.loadProMatches()); err != nil {
		return
	}
	s.updateMatchIndex(matchID + ".json")
}

// utilityBackground computes the utility rating after an upload. Errors are
// swallowed, as for overwatchBackground.
func (s *Server) utilityBackground(matchID string) {
	defer func() { _ = recover() }()
	_, _ = utilityrating.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.AnalysisDataDir, false,
		s.utilityLabels(), s.loadProMatches()[matchID])
}
