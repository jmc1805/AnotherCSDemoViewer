package webserver

// Custom clips - windows the user picks themselves (a viewer in/out mark, or
// the match page's form), saved by name so they can be found again. The
// recording itself is the unchanged /clip/record; this file only keeps the
// list.

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/matchsummary"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// customClipNameMax caps a clip's name in runes - it is a list label and a
// burned-in caption, not a description.
const customClipNameMax = 80

// customClip is one saved entry. ID is random, NOT the recording's content
// hash: two named clips may share a window, and each must be deletable alone.
type customClip struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	StartTick   int    `json:"start_tick"`
	EndTick     int    `json:"end_tick"`
	FocusPlayer string `json:"focus_player"`
	Created     int64  `json:"created"`
}

func (s *Server) loadCustomClips(matchID string) ([]customClip, error) {
	raw, err := os.ReadFile(cliprecord.CustomClipsPath(s.cfg, matchID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []customClip
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// saveCustomClips writes the list atomically (tmp + rename), like every other
// app-state file: a torn write would lose every clip's name at once.
func (s *Server) saveCustomClips(matchID string, clips []customClip) error {
	path := cliprecord.CustomClipsPath(s.cfg, matchID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if clips == nil {
		clips = []customClip{}
	}
	body, err := json.MarshalIndent(clips, "", "  ")
	if err != nil {
		return err
	}
	tmp := jsonio.TempPath(path)
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return jsonio.Rename(tmp, path)
}

func newCustomClipID() string {
	var b [6]byte
	if _, err := io.ReadFull(randReader, b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// customClipMatch is what validation and row-building need from the match:
// its rounds and its roster.
type customClipMatch struct {
	rounds []matchsummary.Round
	roster map[string]bool
	names  []string // the roster in matchsummary's order, for the form
}

func (s *Server) customClipMatchData(match string) (*customClipMatch, error) {
	raw, err := s.readMatchBytes(match)
	if err != nil {
		return nil, err
	}
	var data matchsummary.MatchData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	m := &customClipMatch{rounds: data.Rounds, roster: map[string]bool{}}
	for _, row := range matchsummary.ComputePlayerProfileRows(data) {
		if !m.roster[row.Name] {
			m.names = append(m.names, row.Name)
		}
		m.roster[row.Name] = true
	}
	return m, nil
}

// roundAt is the round number whose [start, end] holds tick, or nil. A round
// with no recorded end runs to the next round's start.
func (m *customClipMatch) roundAt(tick int) *int {
	t := float64(tick)
	for i, r := range m.rounds {
		if r.RoundNum == nil || r.Start == nil || t < *r.Start {
			continue
		}
		end := math.Inf(1)
		if r.End != nil {
			end = *r.End
		} else if i+1 < len(m.rounds) && m.rounds[i+1].Start != nil {
			end = *m.rounds[i+1].Start
		}
		if t <= end {
			n := *r.RoundNum
			return &n
		}
	}
	return nil
}

// span is the first round's start and the last round's end; hasEnd is false
// when the last round has none recorded (an old parse, or a demo that stops
// mid-round), and then there is no upper bound to check against.
func (m *customClipMatch) span() (first, last float64, ok, hasEnd bool) {
	for _, r := range m.rounds {
		if r.Start != nil {
			first, ok = *r.Start, true
			break
		}
	}
	if n := len(m.rounds); n > 0 && m.rounds[n-1].End != nil {
		last, hasEnd = *m.rounds[n-1].End, true
	}
	return
}

// validate is the server's word on a window; static/clipmark.logic.js mirrors
// the length rule so the form can say so before asking.
func (m *customClipMatch) validate(start, end int, focus string) string {
	switch {
	case end <= start:
		return "The clip must end after it starts."
	case end-start < cliprecord.MinCustomClipTicks:
		return "A clip must be at least 1 second long."
	case end-start > cliprecord.MaxCustomClipTicks:
		return "A clip can be at most 120 seconds long - recording runs at about real time with CS2 open."
	}
	if first, last, ok, hasEnd := m.span(); ok {
		if float64(start) < first || (hasEnd && float64(end) > last) {
			return "The clip must lie inside the match's rounds."
		}
	}
	// The recorder spectates by NAME, and a name CS2 cannot resolve records
	// whatever POV it defaulted to, silently.
	if !m.roster[focus] {
		return "Unknown player " + focus + " - pick the POV from this match's roster."
	}
	return ""
}

func customClipRow(c customClip, match string, m *customClipMatch) *pyval.Dict {
	secs := float64(c.EndTick-c.StartTick) / 64
	round := m.roundAt(c.StartTick)
	detail := pyval.Str(pyval.Round(secs, 1)) + " s · POV " + c.FocusPlayer
	var roundV any
	if round != nil {
		roundV = *round
	}
	return pyval.NewDict(
		"type", "custom", "id", c.ID, "label", c.Name, "detail", detail,
		"round", roundV, "tick", c.StartTick, "start_tick", c.StartTick, "end_tick", c.EndTick,
		"player", c.FocusPlayer, "match", match, "created", c.Created,
	)
}

func (s *Server) customClipRows(match, matchID string, clips []customClip, m *customClipMatch) []any {
	rows := make([]*pyval.Dict, len(clips))
	for i, c := range clips {
		rows[i] = customClipRow(c, match, m)
	}
	return s.withClipURLs(rows, "")
}

// GET /clips/custom?match=<file> - {ok, clips: [moment-row-shaped rows],
// roster: [names]}. The roster is the one save validates the POV against.
func (s *Server) handleCustomClips(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	match, matchID, ok := s.matchArg(w, r)
	if !ok {
		return
	}
	m, err := s.customClipMatchData(match)
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not read match: "+err.Error())
		return
	}
	s.customClipsMu.Lock()
	clips, err := s.loadCustomClips(matchID)
	s.customClipsMu.Unlock()
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not read saved clips: "+err.Error())
		return
	}
	roster := make([]any, len(m.names))
	for i, n := range m.names {
		roster[i] = n
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true,
		"clips", s.customClipRows(match, matchID, clips, m), "roster", roster))
}

// POST /clips/custom - {match, name, start_tick, end_tick, focus_player};
// saves the window and answers {ok, clip: row}. Recording is a separate
// /clip/record call, so saving never launches CS2 by itself.
func (s *Server) handleCustomClipSave(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	match, matchID, ok := s.clipMatchArg(w, body)
	if !ok {
		return
	}
	start, ok1, err := clipTickArg(body, "start_tick")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	end, ok2, err := clipTickArg(body, "end_tick")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok1 || !ok2 {
		s.jsonError(w, http.StatusBadRequest, "start_tick/end_tick must be integers")
		return
	}
	focus, ok := focusPlayerArg(body)
	if !ok || focus == "" {
		s.jsonError(w, http.StatusBadRequest, "missing focus_player")
		return
	}
	name := ""
	if v, isStr := body.GetOr("name", "").(string); isStr {
		name = strings.TrimFunc(v, isPySpace)
	}
	if utf8.RuneCountInString(name) > customClipNameMax {
		name = string([]rune(name)[:customClipNameMax])
	}

	m, err := s.customClipMatchData(match)
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not read match: "+err.Error())
		return
	}
	if msg := m.validate(start, end, focus); msg != "" {
		s.jsonError(w, http.StatusBadRequest, msg)
		return
	}
	if name == "" {
		name = "Clip"
		if rn := m.roundAt(start); rn != nil {
			name = "R" + strconv.Itoa(*rn) + " · " + focus
		}
	}

	c := customClip{ID: newCustomClipID(), Name: name, StartTick: start, EndTick: end,
		FocusPlayer: focus, Created: time.Now().Unix()}
	s.customClipsMu.Lock()
	clips, err := s.loadCustomClips(matchID)
	if err == nil {
		err = s.saveCustomClips(matchID, append(clips, c))
	}
	s.customClipsMu.Unlock()
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not save the clip: "+err.Error())
		return
	}
	row := s.customClipRows(match, matchID, []customClip{c}, m)[0]
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "clip", row))
}

// POST /clips/custom/delete - {match, id}: forget a saved clip. Its .mp4 is
// deleted too unless another saved clip names the same window and POV (the
// file is content-addressed, so they share it). {ok, file_deleted}.
func (s *Server) handleCustomClipDelete(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	_, matchID, ok := s.clipMatchArg(w, body)
	if !ok {
		return
	}
	id, _ := body.GetOr("id", "").(string)
	s.customClipsMu.Lock()
	defer s.customClipsMu.Unlock()
	clips, err := s.loadCustomClips(matchID)
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not read saved clips: "+err.Error())
		return
	}
	idx := -1
	for i, c := range clips {
		if c.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.jsonError(w, http.StatusNotFound, "unknown clip "+id)
		return
	}
	gone := clips[idx]
	rest := append(clips[:idx:idx], clips[idx+1:]...)
	if err := s.saveCustomClips(matchID, rest); err != nil {
		s.jsonError(w, http.StatusInternalServerError, "could not save the clip list: "+err.Error())
		return
	}
	shared := false
	for _, c := range rest {
		if c.StartTick == gone.StartTick && c.EndTick == gone.EndTick && c.FocusPlayer == gone.FocusPlayer {
			shared = true
			break
		}
	}
	deleted := false
	if !shared {
		clipID := cliprecord.ClipIDFor(matchID, gone.StartTick, gone.EndTick, gone.FocusPlayer)
		if err := os.Remove(cliprecord.ClipFilePath(s.cfg, matchID, clipID)); err == nil {
			deleted = true
		}
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "file_deleted", deleted))
}
