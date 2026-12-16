package webserver

// Ban-status labels (internal/steambans), on the Overwatch dashboard's
// "Ban status" card:
//
//	GET  /overwatch/bans        - key set?, how many accounts checked/banned
//	POST /overwatch/bans/key    - {key}: save the Steam Web API key ("" removes it)
//	POST /overwatch/bans/check  - ask Valve about every player in an Overwatch cache
//
// The key is the user's own and stays in analysis_data/steam_api.json; it is
// never sent anywhere but api.steampowered.com, and GET reports only whether
// one is set. A check changes labels, so the pools every match was scored
// against change with it: the answer says to rebuild the baseline rather than
// silently leaving every cache scored against the old pool.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/steambans"
)

func (s *Server) banStatusPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, steambans.FileName)
}

func (s *Server) steamKeyPath() string { return filepath.Join(s.cfg.AnalysisDataDir, "steam_api.json") }

func (s *Server) loadSteamKey() string {
	b, err := os.ReadFile(s.steamKeyPath())
	if err != nil {
		return ""
	}
	var d struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(b, &d) != nil {
		return ""
	}
	return strings.TrimSpace(d.Key)
}

// overwatchSteamIDs is every SteamID in an Overwatch cache - the players the
// analysis has an opinion about, and so the only ones worth asking about.
func (s *Server) overwatchSteamIDs() []string {
	names, _ := readDirNames(s.cfg.ProcessedDir)
	seen := map[string]bool{}
	var ids []string
	for _, n := range names {
		if !strings.HasSuffix(n, ".overwatch.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.cfg.ProcessedDir, n))
		if err != nil {
			continue
		}
		var doc struct {
			Players []struct {
				SteamID string `json:"steam_id"`
			} `json:"players"`
		}
		if json.Unmarshal(b, &doc) != nil {
			continue
		}
		for _, p := range doc.Players {
			if p.SteamID != "" && !seen[p.SteamID] {
				seen[p.SteamID] = true
				ids = append(ids, p.SteamID)
			}
		}
	}
	return ids
}

func (s *Server) banSummary() *pyval.Dict {
	bans, _ := steambans.Load(s.banStatusPath())
	var banned int64
	var last int64
	for _, b := range bans {
		if b.Banned() {
			banned++
		}
		last = max(last, b.Checked)
	}
	var lastOut any
	if last > 0 {
		lastOut = last
	}
	return pyval.NewDict("key_set", s.loadSteamKey() != "", "checked", int64(len(bans)),
		"banned", banned, "last_checked", lastOut)
}

func (s *Server) handleBanStatus(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	s.writeJSON(w, http.StatusOK, s.banSummary())
}

func (s *Server) handleBanKey(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	key := strings.TrimSpace(pyval.Str(body.GetOr("key", "")))
	if key == "" {
		if err := os.Remove(s.steamKeyPath()); err != nil && !os.IsNotExist(err) {
			s.fail(w, r, err)
			return
		}
		s.writeJSON(w, http.StatusOK, s.banSummary())
		return
	}
	// A Steam Web API key is 32 hex digits; refuse anything else rather than
	// store a pasted URL or a stray word.
	if len(key) != 32 || strings.Trim(strings.ToUpper(key), "0123456789ABCDEF") != "" {
		s.jsonError(w, http.StatusBadRequest, "a Steam Web API key is 32 hexadecimal characters")
		return
	}
	b, _ := json.Marshal(map[string]string{"key": key})
	if err := os.MkdirAll(s.cfg.AnalysisDataDir, 0o755); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := os.WriteFile(s.steamKeyPath(), b, 0o600); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.banSummary())
}

func (s *Server) handleBanCheck(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	key := s.loadSteamKey()
	if key == "" {
		s.jsonError(w, http.StatusBadRequest, "set a Steam Web API key first")
		return
	}
	ids := s.overwatchSteamIDs()
	if len(ids) == 0 {
		s.jsonError(w, http.StatusBadRequest, "no analyzed players yet - open a match's Overwatch tab first")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	got, fetchErr := (&steambans.Client{Key: key}).Fetch(ctx, ids)

	s.labelsLock.Lock()
	store, err := steambans.Load(s.banStatusPath())
	if err == nil {
		for id, info := range got {
			store[id] = info
		}
		if len(got) > 0 {
			err = steambans.Save(s.banStatusPath(), store)
		}
	}
	s.labelsLock.Unlock()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if fetchErr != nil && len(got) == 0 {
		s.jsonError(w, http.StatusBadGateway, fetchErr.Error())
		return
	}
	s.owDashMu.Lock()
	s.owDash.valid = false
	s.owDashMu.Unlock()

	out := s.banSummary()
	out.Set("asked", int64(len(ids)))
	out.Set("answered", int64(len(got)))
	if fetchErr != nil {
		out.Set("warning", "stopped early: "+fetchErr.Error())
	}
	out.Set("message", "Banned accounts are now kept out of the clean baseline. "+
		"Clear & rebuild the baseline to re-score every match without them.")
	s.writeJSON(w, http.StatusOK, out)
}
