// Package webserver is the app's HTTP server: every route, the job
// registries behind the long-running ones, and the caches that sit beside
// each match file. The frontend (templates/, static/) is a fixed contract
// this package satisfies, so many comments here say where a Go default
// would have answered differently from what the pages expect, and which
// choice was made.
//
// Delegation:
//
//	parsing        cmd/parser (subprocess)           demo -> match JSON + tick chunks
//	analytics      internal/analysis/*               moments, query, highlights,
//	                                                 utility rating, Overwatch
//	CS2 control    internal/cliprecord               watch mode + clip recording
//	paths          internal/paths                    never build a data path here
//	map names      internal/maps                     canonicalise before grouping
//	JSON I/O       internal/jsonio                   brotli-at-rest, .br-transparent
//	templates      internal/jinja                    the unmodified Jinja templates
//
// Every derived per-match cache is registered in cachekind.go, checked
// against the disk at startup.
//
// ROUTING. A small router of its own rather than http.ServeMux, for three
// things the mux does differently: the mux 301-redirects any path containing
// "." / ".." segments or "//" (here the literal path is matched, so
// /assets/../x is a 404 from safeJoin, not a redirect); a method mismatch
// must answer the HTML 405 page with an Allow header; and every unmatched
// URL must get the same HTML 404 page.
package webserver

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/analysis/mapzones"
	"github.com/cs2viewer/demoinfocs/internal/jinja"
	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Version is the app version shown on Settings.
const Version = "1.1.0"

// Server is the whole web layer: configuration, templates, job registries
// and in-memory caches. One per process.
type Server struct {
	cfg    *paths.Config
	tmpl   *jinja.Environment
	zones  *mapzones.Store
	logger *log.Logger
	routes []route

	// One lock per mutable file or registry.
	demoMapLock    sync.Mutex
	labelsLock     sync.Mutex
	proMatchesLock sync.Mutex
	matchIndexLock sync.Mutex
	matchMetaLock  sync.Mutex
	// momentVerdictsLock guards analysis_data/moment_verdicts.json.
	momentVerdictsLock sync.Mutex

	// parseSem bounds concurrent demo parses and bgSem the post-parse
	// background passes. See parseWorker for why these exist.
	parseSem chan struct{}
	bgSem    chan struct{}

	parseJobs *jobRegistry
	assetJobs *logJobRegistry
	zoneJobs  *logJobRegistry
	// baselineJobs runs the clear/rebuild of the population pools.
	baselineJobs *logJobRegistry
	clipJobs     *clipJobRegistry
	// demoComp compresses stored demos in the background (demostore.go).
	demoComp *demoCompressor
	// keepPlainMu guards analysis_data/demo_keep_plain.json - the demos the
	// user chose to keep uncompressed (Media page).
	keepPlainMu sync.Mutex

	// allowedHosts / trustAnyHost: the Host check in guard.go. trustAnyHost
	// is for tests, whose requests carry httptest's "example.com".
	allowedHosts map[string]bool
	trustAnyHost bool
	// customClipsMu serialises read-modify-write of clips/<match>/custom.json.
	customClipsMu sync.Mutex

	// owRuns is the Overwatch extraction in flight per match id (owRunsMu):
	// a second caller - the tab opened while the post-upload pass still runs
	// - waits for it instead of starting another multi-GB extractor.
	owRunsMu sync.Mutex
	owRuns   map[string]*owRun

	// baseCtx parents every subprocess (parser, extractor, asset script);
	// Close cancels it so none outlives the app.
	baseCtx context.Context
	stop    context.CancelFunc

	playersAggMu sync.Mutex
	playersAgg   playersAggCache

	highlightsMu         sync.Mutex
	playerHighlights     map[string]playerHighlightsEntry
	matchHighlightsCache map[string]matchHighlightsEntry

	momentsMu    sync.Mutex
	momentsCache momentsCorpusCache

	owDashMu sync.Mutex
	owDash   owDashCache

	timingMu     sync.Mutex
	timingCorpus timingCorpusCache
	rankedTiming rankedTimingCache

	// runBackground runs post-parse work (Overwatch extraction, utility
	// rating). A field so tests can make it synchronous.
	runBackground func(func())

	// parseAndStoreFn is parseAndStore, as a field for the same reason
	// runBackground is one: it shells out to the parser binary, so a test
	// that wants to exercise the surrounding worker - the concurrency bound,
	// the job state machine - substitutes it instead of needing a real demo.
	parseAndStoreFn func(jobID, demoPath, demoFilename string) (string, error)

	// quit is Options.Quit: nil unless the desktop shell serves in a browser.
	quit func()
}

// Options configure New.
type Options struct {
	Logger *log.Logger
	// AllowedHosts are extra Host names the server answers to, beyond
	// localhost, IP addresses and this machine's name (see guard.go).
	AllowedHosts []string
	// Quit, when set, adds POST /app/quit and a "Stop the app" button in
	// Settings. The desktop shell sets it only on its browser fallback, where
	// no window or message box exists to close (an AppImage started from a
	// file manager has no terminal either).
	Quit func()
}

// New builds the server. It creates the data directories
// (paths.EnsureDirs), parses every template once so one outside the
// supported Jinja subset fails here rather than on its first request, and
// warns about missing radar images and unregistered cache kinds.
func New(cfg *paths.Config, opts Options) (*Server, error) {
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}
	if err := cfg.EnsureDirs(); err != nil {
		return nil, err
	}
	s := &Server{
		cfg:                  cfg,
		logger:               logger,
		zones:                mapzones.NewStore(cfg.AnalysisDataDir, cfg.MapZonesSeedDir),
		parseSem:             make(chan struct{}, parseConcurrency()),
		bgSem:                make(chan struct{}, backgroundConcurrency()),
		parseJobs:            newJobRegistry(),
		assetJobs:            newLogJobRegistry(),
		zoneJobs:             newLogJobRegistry(),
		baselineJobs:         newLogJobRegistry(),
		clipJobs:             newClipJobRegistry(),
		demoComp:             newDemoCompressor(),
		playerHighlights:     map[string]playerHighlightsEntry{},
		matchHighlightsCache: map[string]matchHighlightsEntry{},
		runBackground:        func(f func()) { go f() },
		allowedHosts:         allowedHostSet(opts.AllowedHosts),
		quit:                 opts.Quit,
	}
	s.baseCtx, s.stop = context.WithCancel(context.Background())
	s.parseAndStoreFn = s.parseAndStore
	if n, freed := s.sweepStaleUploads(); n > 0 {
		logger.Printf("removed %d abandoned upload part-file(s), %.1f MB reclaimed",
			n, float64(freed)/(1<<20))
	}
	s.sweepStaleTemps()
	s.tmpl = jinja.New(cfg.TemplateDir)
	s.tmpl.Filters["map_label"] = func(v any, _ []any, _ *pyval.Dict) (any, error) {
		return maps.Label(pyval.Str(v)), nil
	}
	s.tmpl.Globals["url_for"] = jinja.URLFor(map[string]jinja.Route{
		"static":         {Rule: "/static/<path:filename>"},
		"player_page":    {Rule: "/players/<path:name>"},
		"multi_round":    {Rule: "/multi"},
		"index":          {Rule: "/"},
		"players":        {Rule: "/players"},
		"settings":       {Rule: "/settings"},
		"viewer":         {Rule: "/viewer"},
		"match_stats":    {Rule: "/match"},
		"serve_asset":    {Rule: "/assets/<path:filename>"},
		"serve_radar":    {Rule: "/radar/<name>.png"},
		"serve_chunk":    {Rule: "/chunks/<match_id>/<filename>"},
		"serve_clip":     {Rule: "/clips/<match_id>/<filename>"},
		"get_match_json": {Rule: "/data/<filename>"},
	})
	if err := s.tmpl.Check("_shell.html", "index.html", "match.html", "multi.html",
		"overwatch.html", "player.html", "players.html", "preprocessor.html", "settings.html",
		"media.html"); err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}
	if entries, err := readDirNames(cfg.MapImgDir); err != nil || len(entries) == 0 {
		logger.Printf("WARNING: no radar images found in %s - the 2D viewer needs "+
			"<map>_radar_psd.png per map. Extract them from CS2 or import them on the "+
			"Settings page (see README \"Map images\").", cfg.MapImgDir)
	}
	for _, name := range unregisteredCacheFiles(cfg.ProcessedDir) {
		logger.Printf("WARNING: %s in processed_matches/ looks like a derived cache of an "+
			"unregistered kind - add its suffix to cachekind.go or it will be listed as a match", name)
	}
	s.registerRoutes()
	return s, nil
}

// ── Router ───────────────────────────────────────────────────────────────

type route struct {
	methods  []string
	segments []string // literal, "{name}" (one segment) or "{name...}" (rest)
	suffix   string   // required suffix of the last segment's value (".png")
	handler  func(w http.ResponseWriter, r *http.Request, p map[string]string)
}

func (s *Server) handle(methods, pattern string, h func(w http.ResponseWriter, r *http.Request, p map[string]string)) {
	rt := route{methods: strings.Fields(methods), handler: h}
	pattern = strings.TrimPrefix(pattern, "/")
	if pattern != "" {
		rt.segments = strings.Split(pattern, "/")
	}
	if n := len(rt.segments); n > 0 {
		last := rt.segments[n-1]
		if i := strings.Index(last, "}"); i >= 0 && i < len(last)-1 {
			rt.suffix = last[i+1:]
			rt.segments[n-1] = last[:i+1]
		}
	}
	s.routes = append(s.routes, rt)
}

func (rt *route) match(path string) (map[string]string, bool) {
	path = strings.TrimPrefix(path, "/")
	var parts []string
	if path != "" {
		parts = strings.Split(path, "/")
	}
	params := map[string]string{}
	for i, seg := range rt.segments {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "...}") {
			rest := strings.Join(parts[min(i, len(parts)):], "/")
			if i >= len(parts) || rest == "" || strings.HasPrefix(rest, "/") {
				return nil, false
			}
			params[seg[1:len(seg)-4]] = rest
			return params, true
		}
		if i >= len(parts) {
			return nil, false
		}
		if strings.HasPrefix(seg, "{") {
			val := parts[i]
			if i == len(rt.segments)-1 && rt.suffix != "" {
				if !strings.HasSuffix(val, rt.suffix) || len(val) == len(rt.suffix) {
					return nil, false
				}
				val = strings.TrimSuffix(val, rt.suffix)
			}
			if val == "" {
				return nil, false
			}
			params[seg[1:len(seg)-1]] = val
			continue
		}
		if parts[i] != seg {
			return nil, false
		}
	}
	if len(parts) != len(rt.segments) {
		return nil, false
	}
	return params, true
}

// ServeHTTP dispatches in registration order (most specific routes are
// registered first, so a static segment beats a variable).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Printf("panic serving %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
			writeInternalError(w)
		}
	}()
	if reason := s.guardRequest(r); reason != "" {
		s.logger.Printf("refused %s %s (Host %q, Origin %q): %s", r.Method, r.URL.Path,
			r.Host, r.Header.Get("Origin"), reason)
		s.jsonError(w, http.StatusForbidden, reason)
		return
	}
	allowed := map[string]bool{}
	for i := range s.routes {
		rt := &s.routes[i]
		params, ok := rt.match(r.URL.Path)
		if !ok {
			continue
		}
		for _, m := range rt.methods {
			allowed[m] = true
			if m == "GET" {
				allowed["HEAD"] = true
			}
		}
		allowed["OPTIONS"] = true
		method := r.Method
		if method == http.MethodHead {
			method = http.MethodGet
		}
		for _, m := range rt.methods {
			if m == method {
				rt.handler(w, r, params)
				return
			}
		}
	}
	if len(allowed) == 0 {
		writeNotFound(w)
		return
	}
	var allow []string
	for m := range allowed {
		allow = append(allow, m)
	}
	sort.Strings(allow)
	w.Header().Set("Allow", strings.Join(allow, ", "))
	if r.Method == http.MethodOptions {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeHTMLError(w, http.StatusMethodNotAllowed, methodNotAllowedBody)
}

// ── Responses ────────────────────────────────────────────────────────────

// The HTML error pages.
const (
	notFoundBody = "<!doctype html>\n<html lang=en>\n<title>404 Not Found</title>\n<h1>Not Found</h1>\n" +
		"<p>The requested URL was not found on the server. If you entered the URL manually please check your spelling and try again.</p>\n"
	methodNotAllowedBody = "<!doctype html>\n<html lang=en>\n<title>405 Method Not Allowed</title>\n<h1>Method Not Allowed</h1>\n" +
		"<p>The method is not allowed for the requested URL.</p>\n"
	internalErrorBody = "<!doctype html>\n<html lang=en>\n<title>500 Internal Server Error</title>\n<h1>Internal Server Error</h1>\n" +
		"<p>The server encountered an internal error and was unable to complete your request. Either the server is overloaded or there is an error in the application.</p>\n"
)

func writeHTMLError(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeNotFound(w http.ResponseWriter) { writeHTMLError(w, http.StatusNotFound, notFoundBody) }
func writeInternalError(w http.ResponseWriter) {
	writeHTMLError(w, http.StatusInternalServerError, internalErrorBody)
}

// fail logs an unexpected error and answers the HTML 500 page.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Printf("Exception on %s [%s]: %v", r.URL.Path, r.Method, err)
	writeInternalError(w)
}

// writeJSON answers application/json: sorted keys, ASCII-only (non-ASCII
// \u-escaped), compact separators and a trailing newline. v is a
// value-model tree or any Go value (converted
// through encoding/json).
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := pyval.Dumps(v, pyval.FlaskCompact)
	if err != nil {
		s.logger.Printf("encoding JSON response: %v", err)
		writeInternalError(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body+"\n")
}

// jsonError is the {'ok': False, 'error': msg}, status shape most routes use.
func (s *Server) jsonError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, pyval.NewDict("ok", false, "error", msg))
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, ctx map[string]any) {
	html, err := s.tmpl.Render(name, ctx)
	if err != nil {
		s.fail(w, r, fmt.Errorf("rendering %s: %w", name, err))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, html)
}

// redirect answers 302 with a small HTML body linking to location.
func redirect(w http.ResponseWriter, location string) {
	esc := jinja.Escape(location)
	body := "<!doctype html>\n<html lang=en>\n<title>Redirecting...</title>\n<h1>Redirecting...</h1>\n" +
		"<p>You should be redirected automatically to the target URL: <a href=\"" + esc + "\">" + esc +
		"</a>. If not, click the link.\n"
	w.Header().Set("Location", location)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusFound)
	_, _ = io.WriteString(w, body)
}

// ── Requests ─────────────────────────────────────────────────────────────

// arg is the query parameter's first value, and whether it was given.
func arg(r *http.Request, name string) (string, bool) {
	vals, ok := r.URL.Query()[name]
	if !ok || len(vals) == 0 {
		return "", false
	}
	return vals[0], true
}

// maxJSONBody caps a JSON request body. The largest the app's own pages send
// (an analyser query, a clip list) is a few KB.
const maxJSONBody = 4 << 20

// jsonBody is the request's JSON object: an empty dict when the request is
// not JSON, does not parse, or is falsy. ok is false for a truthy
// non-object body, which no handler can read fields from.
func jsonBody(r *http.Request) (*pyval.Dict, bool) {
	ct := r.Header.Get("Content-Type")
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	if mt != "application/json" && !(strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json")) {
		return pyval.NewDict(), true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil || len(raw) > maxJSONBody {
		return pyval.NewDict(), true
	}
	v, err := pyval.Loads(raw)
	if err != nil || !pyval.Truthy(v) {
		return pyval.NewDict(), true
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, false
	}
	return d, true
}
