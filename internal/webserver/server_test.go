package webserver

import (
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
	"github.com/cs2viewer/demoinfocs/internal/testutil/repo"
)

// newTestServer builds a server over the repo's real templates/ and static/
// with an empty data dir and assets dir of its own - the data dir is
// redirected before anything is created, as test/parse_progress_test.py
// does, so a run never touches a checkout's data/.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	root := repo.Root(t)
	dataDir := t.TempDir()
	env := map[string]string{
		"CS2VIEWER_DATA_DIR":   dataDir,
		"CS2VIEWER_ASSETS_DIR": filepath.Join(dataDir, "assets"),
	}
	opts := paths.DefaultOptions(root)
	opts.Getenv = func(k string) string { return env[k] }
	s, err := New(paths.New(opts), Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s.runBackground = func(func()) {}
	s.trustAnyHost = true // httptest requests carry Host "example.com"
	return s
}

func get(t *testing.T, s *Server, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body is not JSON (%v): %s", err, rec.Body.String())
	}
	return out
}

// ── parse progress: test/parse_progress_test.py, ported ──────────────────

func (s *Server) testJob(id string, mutate func(j *parseJob)) {
	s.parseJobs.mu.Lock()
	defer s.parseJobs.mu.Unlock()
	j := &parseJob{state: "processing", stage: "parse", progress: 0.0, started: time.Now()}
	if mutate != nil {
		mutate(j)
	}
	s.parseJobs.jobs[id] = j
}

func (s *Server) job(id string) parseJob {
	s.parseJobs.mu.Lock()
	defer s.parseJobs.mu.Unlock()
	return *s.parseJobs.jobs[id]
}

func TestWeightsCoverTheWholeBar(t *testing.T) {
	total := 0.0
	for _, sw := range parseStageWeights {
		total += sw.weight
		if sw.weight <= 0 {
			t.Errorf("stage %s is worth nothing", sw.name)
		}
	}
	if math.Abs(total-1) > 1e-6 {
		t.Errorf("the stage weights sum to %v, not one bar", total)
	}
}

func TestOverallProgressIsOrderedAndBounded(t *testing.T) {
	first, _ := overallProgress(parseStageWeights[0].name, 0)
	if first != 0 {
		t.Errorf("the first stage starts the bar at %v, not zero", first)
	}
	last, _ := overallProgress(parseStageWeights[len(parseStageWeights)-1].name, 1)
	if math.Abs(last-1) > 1e-6 {
		t.Errorf("the last stage ends it at %v, not one", last)
	}
	prev := -1.0
	for _, sw := range parseStageWeights {
		start, _ := overallProgress(sw.name, 0)
		if start < prev {
			t.Errorf("stage %s starts before the previous one ended", sw.name)
		}
		prev = start
		for _, f := range []float64{5, -5, math.NaN()} {
			if v, _ := overallProgress(sw.name, f); !(v >= 0 && v <= 1) {
				t.Errorf("%s does not clamp %v (got %v)", sw.name, f, v)
			}
		}
	}
}

func TestAnUnknownStageIsNotProgress(t *testing.T) {
	if _, ok := overallProgress("teleport", 0.5); ok {
		t.Error("a stage this table has not learned must not become progress")
	}
}

func TestProgressNeverWalksBackwards(t *testing.T) {
	s := newTestServer(t)
	s.testJob("mono", nil)
	s.parseJobs.setProgress("mono", "chunks", 1.0)
	high := s.job("mono").progress
	s.parseJobs.setProgress("mono", "parse", 0.1)
	if s.job("mono").progress != high {
		t.Error("a lower fraction moved the bar back - that reads as a restart")
	}
	if s.job("mono").stage != "parse" {
		t.Error("the stage should still follow the parser")
	}
}

func TestAnUnknownStageChangesNothing(t *testing.T) {
	s := newTestServer(t)
	s.testJob("unknown-stage", nil)
	s.parseJobs.setProgress("unknown-stage", "chunks", 0.5)
	before := s.job("unknown-stage")
	s.parseJobs.setProgress("unknown-stage", "teleport", 0.9)
	after := s.job("unknown-stage")
	if after.progress != before.progress || after.stage != before.stage {
		t.Error("an unknown stage moved the bar or renamed the stage")
	}
}

func TestAMissingJobIsNotAnError(t *testing.T) {
	s := newTestServer(t)
	s.parseJobs.setProgress("no-such-job", "parse", 0.5)
	if _, ok := s.parseJobs.jobs["no-such-job"]; ok {
		t.Error("a finished or deleted job was resurrected")
	}
}

func TestNoETABeforeThereIsEnoughRun(t *testing.T) {
	s := newTestServer(t)
	s.testJob("early", nil)
	s.parseJobs.setProgress("early", "parse", 0.0)
	if s.job("early").eta != nil {
		t.Error("0% should give no ETA rather than an infinite one")
	}
}

func TestETAIsExtrapolatedFromElapsedTime(t *testing.T) {
	s := newTestServer(t)
	s.testJob("eta", func(j *parseJob) { j.started = time.Now().Add(-10 * time.Second) })
	stage := parseStageWeights[0].name
	s.parseJobs.setProgress("eta", stage, 1.0)
	overall, _ := overallProgress(stage, 1.0)
	eta := s.job("eta").eta
	if eta == nil || math.Abs(*eta-10*(1-overall)/overall) > 0.5 || *eta <= 0 {
		t.Errorf("the first ETA is not the plain extrapolation: %v", eta)
	}
}

func TestETAIsSmoothedRatherThanJumping(t *testing.T) {
	s := newTestServer(t)
	hundred := 100.0
	s.testJob("smooth", func(j *parseJob) { j.started = time.Now().Add(-10 * time.Second); j.eta = &hundred })
	s.parseJobs.setProgress("smooth", "chunks", 0.5)
	eta := *s.job("smooth").eta
	if !(eta < 100 && eta > 50) {
		t.Errorf("one reading should move but not replace the ETA (got %v)", eta)
	}
}

func TestStatusReportsTheProgressKeysAndNothingPrivate(t *testing.T) {
	s := newTestServer(t)
	s.testJob("wire", nil)
	s.parseJobs.setProgress("wire", "chunks", 0.5)
	body := decodeJSON(t, get(t, s, "GET", "/process/status/wire"))
	if body["ok"] != true {
		t.Error("a known job is ok")
	}
	for _, k := range []string{"state", "match", "error", "stage", "progress", "eta"} {
		if _, ok := body[k]; !ok {
			t.Errorf("the client is not given %s", k)
		}
	}
	for k := range body {
		if strings.HasPrefix(k, "_") || k == "started" {
			t.Errorf("private bookkeeping %q leaked onto the wire", k)
		}
	}
	if body["stage"] != "chunks" {
		t.Errorf("stage = %v", body["stage"])
	}
}

func TestUnknownJobIs404(t *testing.T) {
	s := newTestServer(t)
	if rec := get(t, s, "GET", "/process/status/not-a-job"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown job id answered %d, not 404", rec.Code)
	}
}

// ── the app half of test/desktop_test.py, ported ─────────────────────────

func TestAssetsRouteServesAssetsDir(t *testing.T) {
	s := newTestServer(t)
	if err := os.MkdirAll(s.cfg.AssetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.cfg.AssetsManifest, []byte(`{"premier": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := get(t, s, "GET", "/assets/manifest.json")
	if rec.Code != 200 || rec.Body.String() != `{"premier": {}}` {
		t.Errorf("manifest not served from AssetsDir: %d %q", rec.Code, rec.Body.String())
	}
	_ = os.WriteFile(s.cfg.DemoMapPath, []byte(`{}`), 0o644)
	for _, target := range []string{"/assets/../demo_map.json", "/assets/%2e%2e/demo_map.json", "/assets//etc/passwd"} {
		if rec := get(t, s, "GET", target); rec.Code != 404 && rec.Code != 400 {
			t.Errorf("%s escaped AssetsDir (got %d)", target, rec.Code)
		}
	}
}

func TestSaveDemoMapIsAtomic(t *testing.T) {
	s := newTestServer(t)
	if err := s.saveDemoMap(pyval.NewDict("m1", "a.dem")); err != nil {
		t.Fatal(err)
	}
	if got := pyval.Str(s.loadDemoMap().GetOr("m1", nil)); got != "a.dem" {
		t.Errorf("round-trip gave %q", got)
	}
	if _, err := os.Stat(s.cfg.DemoMapPath + ".tmp"); err == nil {
		t.Error("a .tmp was left behind")
	}
	if err := s.saveDemoMap(pyval.NewDict("m1", make(chan int))); err == nil {
		t.Error("an unserialisable map should fail to save")
	}
	if got := pyval.Str(s.loadDemoMap().GetOr("m1", nil)); got != "a.dem" {
		t.Error("a failed write truncated the previous map instead of leaving it intact")
	}
}

// ── routing ──────────────────────────────────────────────────────────────

func TestUnmatchedAndWrongMethodAnswerWerkzeugPages(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "GET", "/no/such/route")
	if rec.Code != 404 || rec.Body.String() != notFoundBody {
		t.Errorf("404 page differs: %d %q", rec.Code, rec.Body.String())
	}
	rec = get(t, s, "GET", "/process")
	if rec.Code != 405 || rec.Body.String() != methodNotAllowedBody || !strings.Contains(rec.Header().Get("Allow"), "POST") {
		t.Errorf("405 differs: %d %q allow=%q", rec.Code, rec.Body.String(), rec.Header().Get("Allow"))
	}
	if rec := get(t, s, "HEAD", "/players"); rec.Code != 200 {
		t.Errorf("HEAD on a GET route answered %d", rec.Code)
	}
	rec = get(t, s, "GET", "/multi")
	if rec.Code != 302 || rec.Header().Get("Location") != "/multi?scope=all" {
		t.Errorf("bare /multi should redirect to the general analyser, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRouteMatching(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          map[string]string
	}{
		{"/players/{name...}", "/players/a/b c", map[string]string{"name": "a/b c"}},
		{"/players/{name...}", "/players/", nil},
		{"/radar/{name}.png", "/radar/de_dust2.png", map[string]string{"name": "de_dust2"}},
		{"/radar/{name}.png", "/radar/.png", nil},
		{"/radar/{name}.png", "/radar/x.jpg", nil},
		{"/data/{filename}", "/data/a/b", nil},
		{"/", "/", map[string]string{}},
		{"/", "/x", nil},
	}
	for _, c := range cases {
		s := &Server{}
		s.handle("GET", c.pattern, nil)
		got, ok := s.routes[0].match(c.path)
		if (c.want == nil) != !ok || (ok && !equalParams(got, c.want)) {
			t.Errorf("%s on %s = %v,%v want %v", c.pattern, c.path, got, ok, c.want)
		}
	}
}

func equalParams(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// ── cache-kind registry (GO_MIGRATION.md §3.5) ───────────────────────────

func TestListMatchFilesExcludesEveryRegisteredCacheKind(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) { _ = os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644) }
	touch("de_a_20260101_0000_mm.json.br")
	touch("de_b_20260101_0000_mm.json")
	touch("de_b_20260101_0000_mm.json.br") // both variants: listed once
	for _, k := range CacheKinds {
		touch("de_a_20260101_0000_mm" + k.Suffix)
		touch("de_b_20260101_0000_mm" + k.Suffix + ".br")
	}
	touch("de_a_20260101_0000_mm.json.tmp")
	got := listMatchFiles(dir)
	want := []string{"de_a_20260101_0000_mm.json", "de_b_20260101_0000_mm.json"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("listMatchFiles = %v, want %v", got, want)
	}
	if extra := unregisteredCacheFiles(dir); len(extra) != 0 {
		t.Errorf("registered kinds reported as unregistered: %v", extra)
	}
	touch("de_a_20260101_0000_mm.heatmap.json")
	if extra := unregisteredCacheFiles(dir); len(extra) != 1 || extra[0] != "de_a_20260101_0000_mm.heatmap.json" {
		t.Errorf("a new cache kind was not flagged: %v", extra)
	}
}

// Every cache kind this package writes must be registered: the suffixes the
// code builds by hand are checked against the table here.
func TestEveryWrittenCacheSuffixIsRegistered(t *testing.T) {
	src, err := os.ReadFile("analyser.go")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile("data.go")
	for _, suffix := range []string{".moments.json", ".slim.json"} {
		if !strings.Contains(string(src)+string(data), `"`+suffix) {
			t.Fatalf("test is stale: %s no longer appears in the writers", suffix)
		}
		if !isCacheName("x" + suffix) {
			t.Errorf("%s is written but not registered", suffix)
		}
	}
}

// ── werkzeug helpers, against werkzeug itself ────────────────────────────

// werkzeug's answers are recorded (internal/testutil/oracle), per OS:
// safe_join is built on os.path, so a drive letter, a reserved device name or
// a backslash is a different answer on Windows - and so is this package's
// safeJoin, which follows it.
func TestSecureFilenameAndSafeJoinMatchWerkzeug(t *testing.T) {
	names := []string{"My cool movie.mov", "../../../etc/passwd", "i contain cool ümläuts.txt", "ÉÀ демо.dem",
		"con.dem", "NUL", "a/b\\c.dem", "...dem", "ﬁle.dem", "  spaced\tout\x1c.dem ", "match730_0038.dem", "", "._."}
	joins := []string{"manifest.json", "a/b.png", "../x", "/abs", "..", "a/../../x", "a\\b", "con.png", "x/nul/y",
		"C:x", "a//b", "./a", "a/./b/..", "//x"}
	script := `
import json, sys
from werkzeug.utils import secure_filename
from werkzeug.security import safe_join
inp = json.loads(sys.stdin.buffer.read().decode('utf-8'))
out = {"names": [secure_filename(n) for n in inp["names"]],
       "joins": [safe_join("BASE", j) for j in inp["joins"]]}
sys.stdout.buffer.write(json.dumps(out).encode())
`
	payload, _ := json.Marshal(map[string]any{"names": names, "joins": joins})
	out := oracle.Output(t, oracle.ForOS(script+"\x00"+string(payload)))
	var want struct {
		Names []string  `json:"names"`
		Joins []*string `json:"joins"`
	}
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		if got := secureFilename(n); got != want.Names[i] {
			t.Errorf("secureFilename(%q) = %q, werkzeug %q", n, got, want.Names[i])
		}
	}
	for i, j := range joins {
		got := safeJoin("BASE", j)
		if (got == "") != (want.Joins[i] == nil) {
			t.Errorf("safeJoin(%q) = %q, werkzeug %v", j, got, deref(want.Joins[i]))
		} else if got != "" && filepath.ToSlash(got) != *want.Joins[i] {
			t.Errorf("safeJoin(%q) = %q, werkzeug %q", j, filepath.ToSlash(got), *want.Joins[i])
		}
	}
}

func deref(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
