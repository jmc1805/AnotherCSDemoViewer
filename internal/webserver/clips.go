package webserver

// Clip recording and watch mode - app.py's /clip/record, /clip/status and
// /demo/watch over internal/cliprecord (GO_MIGRATION.md Phase 6). Both are
// local-machine-only: they launch CS2 on the computer the server runs on.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// clipJob is one _CLIP_JOBS entry: state 'pending'|'processing'|'done'|'error'.
type clipJob struct {
	state                              string
	clipURL, message, warning, errText any // str or None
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

// clipTickArg is int(body.get(key)) as the clip routes use it: ok=false for
// the TypeError/ValueError they turn into a 400, and an error for the
// OverflowError they don't catch.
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

// focusPlayerArg is `(body.get("focus_player") or "").strip()`; ok=false
// where Python raises (a truthy non-string has no .strip).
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

	id := newJobID()
	s.clipJobs.mu.Lock()
	s.clipJobs.jobs[id] = &clipJob{state: "pending"}
	s.clipJobs.mu.Unlock()
	go s.clipWorker(id, matchID, demoPath, startTick, endTick, focusPlayer)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

// clipWorker is _clip_worker(): run the recording and file its outcome.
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
	message, jobID, err := cliprecord.LaunchDemoAt(s.cfg, demoPath, tick, focusPlayer)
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
