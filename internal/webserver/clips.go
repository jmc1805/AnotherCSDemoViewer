package webserver

// Clip recording and watch mode - /clip/record, /clip/status and
// /demo/watch over internal/cliprecord. Both are local-machine-only: they
// launch CS2 on the computer the server runs on.

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/demofile"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// clipJob is one _CLIP_JOBS entry: state 'pending'|'processing'|'done'|'error'.
type clipJob struct {
	state                              string
	clipURL, message, warning, errText any // string or nil
}

type clipJobRegistry struct {
	mu   sync.Mutex
	jobs map[string]*clipJob
}

func newClipJobRegistry() *clipJobRegistry { return &clipJobRegistry{jobs: map[string]*clipJob{}} }

func (reg *clipJobRegistry) update(id string, f func(j *clipJob)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	f(reg.jobs[id])
}

// clipTickArg reads body[key] as an integer tick: ok=false for a missing or
// non-integer value (the routes answer 400), and an error for an infinite
// one (a 500).
func clipTickArg(body *pyval.Dict, key string) (int, bool, error) {
	i, err := pyval.Int(body.GetOr(key, nil))
	switch {
	case errors.Is(err, pyval.ErrIntOverflow):
		return 0, false, errors.New("OverflowError: cannot convert float infinity to integer")
	case err != nil:
		return 0, false, nil
	}
	return int(i), true, nil
}

// focusPlayerArg is the trimmed focus_player ("" when absent or falsy);
// ok=false for any other non-string value.
func focusPlayerArg(body *pyval.Dict) (string, bool) {
	v := body.GetOr("focus_player", nil)
	if !pyval.Truthy(v) {
		return "", true
	}
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	return strings.TrimFunc(s, isPySpace), true
}

// clipMatchArg is the shared head of both POST routes: the match file from
// the JSON body, 400 when malformed and 404 when unknown.
func (s *Server) clipMatchArg(w http.ResponseWriter, body *pyval.Dict) (string, string, bool) {
	match := pyBasename(pyval.Str(body.GetOr("match", "")))
	if !strings.HasSuffix(match, ".json") {
		s.jsonError(w, http.StatusBadRequest, "missing or invalid match")
		return "", "", false
	}
	matchID := strings.TrimSuffix(match, ".json")
	if s.matchPath(match) == "" {
		s.jsonError(w, http.StatusNotFound, "unknown match "+matchID)
		return "", "", false
	}
	return match, matchID, true
}

// POST /clip/record - {match, start_tick, end_tick, focus_player}; starts a
// recording job and answers {ok, job_id} at once.
func (s *Server) handleClipRecord(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	match, matchID, ok := s.clipMatchArg(w, body)
	if !ok {
		return
	}
	startTick, ok, err := clipTickArg(body, "start_tick")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	endTick, ok2, err := 0, false, error(nil)
	if ok {
		endTick, ok2, err = clipTickArg(body, "end_tick")
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if !ok || !ok2 {
		s.jsonError(w, http.StatusBadRequest, "start_tick/end_tick must be integers")
		return
	}
	focusPlayer, ok := focusPlayerArg(body)
	if !ok {
		s.fail(w, r, errors.New("focus_player has no strip()"))
		return
	}
	if focusPlayer == "" {
		s.jsonError(w, http.StatusBadRequest, "missing focus_player")
		return
	}

	settings, err := cliprecord.LoadSettings(s.cfg)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !settings.VACRiskAck {
		s.jsonError(w, http.StatusConflict, "Clip recording requires acknowledging the VAC-risk notice in "+
			"Settings first (HLAE injects into the running CS2 process - "+
			"see the Clip Recording card).")
		return
	}
	if !cliprecord.SettingsReady(settings) {
		s.jsonError(w, http.StatusConflict, "Clip recording is not configured - set CS2, HLAE, and ffmpeg "+
			"paths in Settings first.")
		return
	}
	demoPath := s.demoPathFor(match)
	if demoPath == "" {
		s.jsonError(w, http.StatusConflict, "Original demo file not found - it is needed to record a real "+
			"clip. Re-upload the demo and re-process.")
		return
	}
	// Held until the recording ends, so the compressor can't replace the
	// plain demo between here and CS2 opening it.
	release := s.holdDemo(demoPath)
	if demoPath, ok = s.playableDemo(w, demoPath); !ok {
		release()
		return
	}
	if !s.demoCoversTick(w, demoPath, startTick) {
		release()
		return
	}

	id := newJobID()
	s.clipJobs.mu.Lock()
	s.clipJobs.jobs[id] = &clipJob{state: "pending"}
	s.clipJobs.mu.Unlock()
	go func() {
		defer release()
		s.clipWorker(id, matchID, demoPath, startTick, endTick, focusPlayer)
	}()
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

// playableDemo is a plain .dem path CS2 can be handed: the demo itself, or -
// when it is stored compressed - an unpacked copy in DemoCacheDir.
func (s *Server) playableDemo(w http.ResponseWriter, demoPath string) (string, bool) {
	plain, err := demofile.Materialize(demoPath, s.cfg.DemoCacheDir)
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "Could not unpack the stored demo for CS2: "+err.Error())
		return "", false
	}
	return plain, true
}

// demoCoversTick refuses, with a 409, a recording or jump at a tick the demo
// on disk does not reach. Launching anyway is the failure this exists for:
// CS2 seeks past the end, drops to the main menu, and a recording comes back
// as a clip with no frames and no explanation. The only way a match's own
// moment lies beyond its own demo is that the file is not that match's demo
// any more, so the message says that rather than "tick out of range".
func (s *Server) demoCoversTick(w http.ResponseWriter, demoPath string, tick int) bool {
	ticks, past := cliprecord.DemoEndsBefore(demoPath, tick)
	if !past {
		return true
	}
	s.jsonError(w, http.StatusConflict, fmt.Sprintf("The demo file %s ends at tick %d, but this moment "+
		"is at tick %d - so it is not the demo this match was parsed from (most likely another demo "+
		"with the same file name replaced it). Upload this match's original demo again and "+
		"re-process it.", filepath.Base(demoPath), ticks, tick))
	return false
}

// clipWorker runs the recording and files its outcome.
func (s *Server) clipWorker(id, matchID, demoPath string, startTick, endTick int, focusPlayer string) {
	reg := s.clipJobs
	reg.update(id, func(j *clipJob) { j.state = "processing" })
	defer func() {
		if p := recover(); p != nil {
			reg.update(id, func(j *clipJob) { j.state, j.errText = "error", fmt.Sprintf("Unexpected error: %v", p) })
		}
	}()
	result, err := cliprecord.RecordClip(s.cfg, matchID, demoPath, startTick, endTick, focusPlayer,
		func(msg string) { reg.update(id, func(j *clipJob) { j.message = msg }) })
	reg.update(id, func(j *clipJob) {
		switch {
		case err == nil:
			j.state, j.clipURL, j.warning = "done", "/clips/"+matchID+"/"+result.ClipFile, result.Warning
		case cliprecord.IsClipError(err):
			j.state, j.errText = "error", err.Error()
		default:
			j.state, j.errText = "error", "Unexpected error: "+err.Error()
		}
	})
}

// GET /clip/status/<job_id> - {ok, state, message, clip_url, warning, error}.
func (s *Server) handleClipStatus(w http.ResponseWriter, r *http.Request, p map[string]string) {
	s.clipJobs.mu.Lock()
	j := s.clipJobs.jobs[p["job_id"]]
	var wire *pyval.Dict
	if j != nil {
		wire = pyval.NewDict("ok", true, "state", j.state, "clip_url", j.clipURL, "message", j.message,
			"warning", j.warning, "error", j.errText)
	}
	s.clipJobs.mu.Unlock()
	if j == nil {
		s.jsonError(w, http.StatusNotFound, "unknown job")
		return
	}
	s.writeJSON(w, http.StatusOK, wire)
}

// POST /demo/watch - {match, tick, focus_player?}: open the original .dem
// in CS2 at the tick. Synchronous; the seek itself runs in the background.
func (s *Server) handleDemoWatch(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	match, _, ok := s.clipMatchArg(w, body)
	if !ok {
		return
	}
	tick, ok, err := clipTickArg(body, "tick")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		s.jsonError(w, http.StatusBadRequest, "tick must be an integer")
		return
	}
	// Optional: without a name CS2 opens in free-roam at that tick.
	focusPlayer, ok := focusPlayerArg(body)
	if !ok {
		s.fail(w, r, errors.New("focus_player has no strip()"))
		return
	}
	demoPath := s.demoPathFor(match)
	if demoPath == "" {
		s.jsonError(w, http.StatusConflict, "Original demo file not found - it is needed to open the demo "+
			"in CS2. Re-upload the demo and re-process.")
		return
	}
	release := s.holdDemo(demoPath)
	if demoPath, ok = s.playableDemo(w, demoPath); !ok {
		release()
		return
	}
	if !s.demoCoversTick(w, demoPath, tick) {
		release()
		return
	}
	message, jobID, err := cliprecord.LaunchDemoAt(s.cfg, demoPath, tick, focusPlayer)
	if err != nil {
		release()
	} else {
		go releaseWhenWatchSettles(jobID, release)
	}
	switch {
	case cliprecord.IsClipError(err):
		s.jsonError(w, http.StatusConflict, err.Error())
	case err != nil: // never let this take the app down
		s.jsonError(w, http.StatusInternalServerError, "Could not open the demo: "+err.Error())
	default:
		// message is only what is being attempted; job_id's status says how
		// it went, once CS2 itself has confirmed (or not).
		s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "message", message, "job_id", jobID))
	}
}

// GET /demo/watch/status/<job_id> - {ok, state, message}: starting |
// loading | jumping | done | failed | superseded.
func (s *Server) handleDemoWatchStatus(w http.ResponseWriter, r *http.Request, p map[string]string) {
	st, ok := cliprecord.WatchJobStatus(p["job_id"])
	if !ok {
		s.jsonError(w, http.StatusNotFound, "unknown job")
		return
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "state", st.State, "message", st.Message))
}

// releaseWhenWatchSettles keeps a Watch demo held until CS2 has loaded it
// (or the attempt ended), at most watchHoldMax.
func releaseWhenWatchSettles(jobID string, release func()) {
	defer release()
	deadline := time.Now().Add(watchHoldMax)
	for time.Now().Before(deadline) {
		st, ok := cliprecord.WatchJobStatus(jobID)
		if !ok {
			return
		}
		switch st.State {
		case "done", "failed", "superseded":
			return
		}
		time.Sleep(time.Second)
	}
}

const watchHoldMax = 3 * time.Minute
