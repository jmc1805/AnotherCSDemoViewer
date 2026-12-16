package webserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/assets"
	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// UI asset extraction, map zone extraction and the manual icon import - the
// Settings-page jobs, backed by internal/assets.

const assetLogLines = 400 // tail kept per job; the extractor is chatty per file

// logJob is one asset or zone extraction job. resultKey is "assets" or
// "zones" - the inventory the job reports when it finishes.
type logJob struct {
	state     string
	message   any
	err       any
	log       []string
	result    any
	resultKey string
}

func (j *logJob) wire() *pyval.Dict {
	tail := j.log
	if len(tail) > 25 {
		tail = tail[len(tail)-25:]
	}
	return pyval.NewDict("ok", true, "state", j.state, "message", j.message, "error", j.err,
		"log", stringsToAny(tail), j.resultKey, j.result)
}

type logJobRegistry struct {
	mu   sync.Mutex
	jobs map[string]*logJob
}

func newLogJobRegistry() *logJobRegistry { return &logJobRegistry{jobs: map[string]*logJob{}} }

func (reg *logJobRegistry) logLine(id, line string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	j := reg.jobs[id]
	j.log = append(j.log, line)
	if len(j.log) > assetLogLines {
		j.log = append([]string(nil), j.log[len(j.log)-assetLogLines:]...)
	}
	j.message = line
}

func (reg *logJobRegistry) update(id string, f func(j *logJob)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	f(reg.jobs[id])
}

// start registers a pending job unless one is already running (only state
// "running" blocks).
func (reg *logJobRegistry) start(resultKey string) (string, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	for _, j := range reg.jobs {
		if j.state == "running" || j.state == "pending" {
			return "", false
		}
	}
	id := newJobID()
	reg.jobs[id] = &logJob{state: "pending", log: []string{}, resultKey: resultKey}
	return id, true
}

func (s *Server) handleJobStatus(reg *logJobRegistry) func(http.ResponseWriter, *http.Request, map[string]string) {
	return func(w http.ResponseWriter, r *http.Request, p map[string]string) {
		reg.mu.Lock()
		j := reg.jobs[p["job_id"]]
		var wire *pyval.Dict
		if j != nil {
			wire = j.wire()
		}
		reg.mu.Unlock()
		if j == nil {
			s.jsonError(w, http.StatusNotFound, "unknown job")
			return
		}
		s.writeJSON(w, http.StatusOK, wire)
	}
}

// ── UI asset extraction ──────────────────────────────────────────────────

// assetScriptArgv is the extractor for this platform
// (the .bat is only a wrapper around the .ps1), with kinds filtered against
// the known set here too so caller text never reaches a command line.
func (s *Server) assetScriptArgv(kinds []string) []string {
	root := s.cfg.BundleRoot
	var argv []string
	if isWindows {
		argv = []string{"powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File",
			filepath.Join(root, "tools", "assets", "extract_ui_assets.ps1")}
	} else {
		argv = []string{"bash", filepath.Join(root, "tools", "assets", "extract_ui_assets.sh")}
	}
	for _, k := range kinds {
		if isKnownKind(k) {
			argv = append(argv, k)
		}
	}
	return argv
}

func isKnownKind(k string) bool {
	for _, kind := range paths.AssetKinds {
		if kind == k {
			return true
		}
	}
	return false
}

// splitUniversalLines is a bufio.SplitFunc with universal newlines: "\n",
// "\r\n" and a lone "\r" all end a line.
func splitUniversalLines(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		switch b {
		case '\n':
			return i + 1, data[:i], nil
		case '\r':
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if atEOF {
				return i + 1, data[:i], nil
			}
			return 0, nil, nil // need the next byte to tell \r from \r\n
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// assetScriptTimeout bounds the UI-asset extraction script.
const assetScriptTimeout = time.Hour

// assetWorker runs the extractor (argv nil = index only), streaming its
// output into the log tail, then tints + indexes in-process.
func (s *Server) assetWorker(id string, argv []string) {
	reg := s.assetJobs
	defer s.recoverTo("asset extraction", func(msg string) {
		reg.update(id, func(j *logJob) { j.state, j.err = "error", msg })
	})
	reg.update(id, func(j *logJob) { j.state, j.message = "running", "Starting…" })
	if argv != nil {
		ctx, cancel := context.WithTimeout(s.baseCtx, assetScriptTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		// The script's children (the CLI) can keep the pipe open after it is
		// killed; WaitDelay stops Wait from waiting on them.
		cmd.WaitDelay = 10 * time.Second
		cmd.Dir = s.cfg.BundleRoot
		// The scripts find their settings and output dir through these, not
		// through their own position - the read-only bundle when frozen - and
		// leave the tint + manifest step to us.
		cmd.Env = append(os.Environ(), "CS2VIEWER_DATA_DIR="+s.cfg.DataDir,
			"CS2VIEWER_ASSETS_DIR="+s.cfg.AssetsDir, "CS2VIEWER_SKIP_INDEX=1")
		cmd.SysProcAttr = procutil.SysProcAttr()
		pr, pw := io.Pipe()
		cmd.Stdout, cmd.Stderr = pw, pw
		if err := cmd.Start(); err != nil {
			reg.update(id, func(j *logJob) { j.state, j.err = "error", "Could not start the script: "+err.Error() })
			return
		}
		go func() { _ = cmd.Wait(); pw.Close() }()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		sc.Split(splitUniversalLines)
		for sc.Scan() {
			line := strings.TrimRightFunc(strings.ToValidUTF8(sc.Text(), "�"), isPySpace)
			if line != "" {
				reg.logLine(id, line)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
		if ctx.Err() != nil {
			reg.update(id, func(j *logJob) {
				j.state, j.err = "error", "Extraction timed out after "+assetScriptTimeout.String()
			})
			return
		}
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			reg.update(id, func(j *logJob) {
				tail := j.log
				if len(tail) > 3 {
					tail = tail[len(tail)-3:]
				}
				msg := strings.Join(tail, " / ")
				if msg == "" {
					msg = "exit code " + itoa64(int64(code))
				}
				j.state, j.err = "error", "Extraction failed: "+msg
			})
			return
		}
	}
	reg.logLine(id, "==> tinting + rebuilding manifest…")
	ok, msg, lines := assets.Finish(s.cfg.AssetsDir)
	for _, l := range lines {
		reg.logLine(id, l)
	}
	inventory := s.assetsInventory()
	reg.update(id, func(j *logJob) {
		if ok {
			j.state, j.message, j.result = "done", "Done.", inventory
		} else {
			j.state, j.err = "error", "Indexing failed: "+msg
		}
	})
}

// isPySpace is the set str.rstrip() strips.
func isPySpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// POST /settings/extract-assets - {kinds: [...]} or {manifest_only: true}.
func (s *Server) handleExtractAssets(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	manifestOnly := pyval.Truthy(body.GetOr("manifest_only", nil))
	var kinds []string
	if v := body.GetOr("kinds", nil); pyval.Truthy(v) {
		items, _ := v.([]any)
		for _, k := range items {
			if ks, ok := k.(string); ok && isKnownKind(ks) {
				kinds = append(kinds, ks)
			}
		}
	}
	if !manifestOnly && cliprecord.LoadCS2GameDir(s.cfg) == "" {
		s.jsonError(w, http.StatusConflict, "Set the CS2 game directory first (CS2 Installation card) - "+
			"the icons are extracted from its .vpk files.")
		return
	}
	id, started := s.assetJobs.start("assets")
	if !started {
		s.jsonError(w, http.StatusConflict, "An extraction is already running.")
		return
	}
	var argv []string
	if !manifestOnly {
		argv = s.assetScriptArgv(kinds)
	}
	go s.assetWorker(id, argv)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

// ── Map zone extraction ──────────────────────────────────────────────────

func (s *Server) zoneWorker(id string, mapNames []string) {
	reg := s.zoneJobs
	defer s.recoverTo("zone extraction", func(msg string) {
		reg.update(id, func(j *logJob) { j.state, j.err = "error", msg })
	})
	reg.update(id, func(j *logJob) { j.state, j.message = "running", "Starting…" })
	ok, msg, _ := assets.RunZones(s.cfg, mapNames, func(line string) { reg.logLine(id, line) })
	// New zone files change callouts and zone visits: reload them and let the
	// moments corpus rebuild (per-match caches compare against zone mtimes).
	s.zones.Reset()
	s.momentsMu.Lock()
	s.momentsCache.valid = false
	s.momentsMu.Unlock()
	inventory := s.zonesInventory()
	reg.update(id, func(j *logJob) {
		if ok {
			j.state, j.message, j.result = "done", "Done.", inventory
		} else {
			j.state, j.err = "error", msg
		}
	})
}

// POST /settings/extract-zones - {maps: [...]}, default every calibrated map.
func (s *Server) handleExtractZones(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	var mapNames []string
	if v := body.GetOr("maps", nil); pyval.Truthy(v) {
		items, _ := v.([]any)
		for _, m := range items {
			if pyval.Truthy(m) {
				mapNames = append(mapNames, pyval.Str(m))
			}
		}
	}
	if cliprecord.LoadCS2GameDir(s.cfg) == "" {
		s.jsonError(w, http.StatusConflict, "Set the CS2 game directory first (CS2 Installation card) - "+
			"zones are extracted from its .vpk files.")
		return
	}
	id, started := s.zoneJobs.start("zones")
	if !started {
		s.jsonError(w, http.StatusConflict, "A zone extraction is already running.")
		return
	}
	go s.zoneWorker(id, mapNames)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

// ── Manual import ────────────────────────────────────────────────────────

type uploadedFile struct {
	name string
	data []byte
}

// readImportForm reads the "files" parts and the "kind" field. A part is a
// file when its Content-Disposition carries a filename parameter at all,
// and the filename is
// kept whole: multipart.Part.FileName() would strip the directories, and a
// loose upload's name is routed by them.
func readImportForm(r *http.Request) ([]uploadedFile, string, bool, error) {
	mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "multipart/form-data" || params["boundary"] == "" {
		return nil, "", false, nil
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, "", false, err
	}
	var files []uploadedFile
	kind, haveKind := "", false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", false, err
		}
		_, dparams, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		filename, isFile := dparams["filename"]
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, "", false, err
		}
		switch {
		case isFile && part.FormName() == "files":
			files = append(files, uploadedFile{filename, data})
		case !isFile && part.FormName() == "kind" && !haveKind:
			kind, haveKind = string(data), true
		}
	}
	return files, kind, true, nil
}

// POST /settings/import-assets - a .zip of an extracted assets tree or loose
// images, copied in and indexed synchronously.
func (s *Server) handleImportAssets(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	// Every part is read into memory, so bound the whole form: the import
	// limit itself plus a little room for the multipart framing.
	r.Body = http.MaxBytesReader(w, r.Body, assets.MaxTotalBytes+1<<20)
	uploads, kind, _, err := readImportForm(r)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.jsonError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("The upload is larger than the %d MB import limit.", assets.MaxTotalBytes/(1024*1024)))
			return
		}
		writeHTMLError(w, http.StatusBadRequest, badRequestBody)
		return
	}
	if len(uploads) == 0 {
		s.jsonError(w, http.StatusBadRequest, "No files were uploaded.")
		return
	}
	if kind == "" {
		kind = "auto"
	}
	if kind != "auto" && !isKnownKind(kind) {
		s.jsonError(w, http.StatusBadRequest, "Unknown asset kind: "+kind)
		return
	}
	explicit := ""
	if kind != "auto" {
		explicit = kind
	}
	report := assets.NewReport()
	for _, up := range uploads {
		switch {
		case assets.IsZipfile(up.data):
			err = assets.IngestZip(up.data, s.cfg.AssetsDir, explicit, report)
		case strings.HasSuffix(pyval.Lower(up.name), ".zip"):
			s.jsonError(w, http.StatusBadRequest, up.name+" could not be read as a .zip - "+
				"it looks corrupt or was only partly uploaded.")
			return
		default:
			data := up.data
			if len(data) > assets.MaxFileBytes+1 {
				data = data[:assets.MaxFileBytes+1] // stream.read(MAX_FILE_BYTES + 1)
			}
			err = assets.IngestFile(up.name, data, s.cfg.AssetsDir, explicit, report)
		}
		if err != nil {
			var limit *assets.LimitError
			switch {
			case errors.Is(err, assets.ErrBadZip):
				s.jsonError(w, http.StatusBadRequest, "That .zip could not be read - it looks corrupt.")
			case errors.As(err, &limit):
				s.jsonError(w, http.StatusBadRequest, limit.Msg)
			default:
				s.jsonError(w, http.StatusInternalServerError, "Could not write into "+s.cfg.AssetsDir+": "+err.Error())
			}
			return
		}
	}
	message := assets.Summarize(report)
	manifestOK, manifestMsg := true, "index not rebuilt (nothing imported)"
	if report.Total > 0 {
		manifestOK, manifestMsg, _ = assets.Finish(s.cfg.AssetsDir)
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict(
		"ok", true,
		"imported", report.ImportedDict(),
		"total", report.Total,
		"unrouted", stringsToAny(report.Unrouted),
		"skipped", stringsToAny(report.Skipped),
		"truncated", report.Truncated,
		"message", message,
		"manifest_ok", manifestOK,
		"manifest_message", manifestMsg,
		"assets", s.assetsInventory(),
	))
}
