package webserver

// Recorded clip files - list and delete the .mp4s under ClipsDir, and the
// <id>_frames folders a failed recording leaves behind. Recording only ever
// adds files (a re-record overwrites its own), so without this the only way
// to get rid of a clip was the file explorer. Two front ends use it: the
// 🗑 clip button on every moment row (static/momentrow.js) and the Recorded
// Clips card in Settings.
//
// Deleting a clip's .mp4 never touches custom.json: a saved custom clip is a
// named window, and it stays saved, just unrecorded again.

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Clip file names are content hashes (cliprecord.ClipIDFor: 12 hex chars),
// so anything else in a match's clip folder is not ours to delete.
var (
	clipMP4Name    = regexp.MustCompile(`^[0-9a-f]{12}\.mp4$`)
	clipFramesName = regexp.MustCompile(`^[0-9a-f]{12}_frames$`)
)

// clipRecordingActive reports whether any recording job is still running -
// its _frames folder is being written to right now.
func (s *Server) clipRecordingActive() bool {
	s.clipJobs.mu.Lock()
	defer s.clipJobs.mu.Unlock()
	for _, j := range s.clipJobs.jobs {
		if j.state == "pending" || j.state == "processing" {
			return true
		}
	}
	return false
}

func dirSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// customClipNames maps a recording's file name to the saved custom clip(s)
// that name its window, so the Settings list can say more than a hash.
func (s *Server) customClipNames(matchID string) map[string]string {
	s.customClipsMu.Lock()
	clips, err := s.loadCustomClips(matchID)
	s.customClipsMu.Unlock()
	out := map[string]string{}
	if err != nil {
		return out
	}
	for _, c := range clips {
		f := cliprecord.ClipIDFor(matchID, c.StartTick, c.EndTick, c.FocusPlayer) + ".mp4"
		if out[f] == "" {
			out[f] = c.Name
		}
	}
	return out
}

// GET /clips/recorded - every recorded clip on disk, grouped by match:
// {ok, total_bytes, matches: [{match_id, match, clips: [{file, url, bytes,
// modified, duration, name}], leftovers: [{dir, bytes}]}]}. `match` is the
// processed match file, or null when the match itself has been deleted and
// its clips are orphans.
func (s *Server) handleRecordedClips(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	entries, err := os.ReadDir(s.cfg.ClipsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.jsonError(w, http.StatusInternalServerError, "could not read the clips folder: "+err.Error())
		return
	}
	type group struct {
		row    *pyval.Dict
		latest int64
	}
	var groups []group
	var total int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		matchID := e.Name()
		dir := filepath.Join(s.cfg.ClipsDir, matchID)
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var names map[string]string
		var clips, leftovers []any
		var latest int64
		for _, f := range files {
			name := f.Name()
			switch {
			case !f.IsDir() && clipMP4Name.MatchString(name):
				info, err := f.Info()
				if err != nil {
					continue
				}
				if names == nil {
					names = s.customClipNames(matchID)
				}
				var dur any
				if d, ok := cliprecord.MP4DurationSeconds(filepath.Join(dir, name)); ok {
					dur = pyval.Round(d, 1)
				}
				var label any
				if n := names[name]; n != "" {
					label = n
				}
				mod := info.ModTime().Unix()
				latest = max(latest, mod)
				total += info.Size()
				clips = append(clips, pyval.NewDict("file", name, "url", "/clips/"+matchID+"/"+name,
					"bytes", info.Size(), "modified", mod, "duration", dur, "name", label))
			case f.IsDir() && clipFramesName.MatchString(name):
				n := dirSize(filepath.Join(dir, name))
				total += n
				leftovers = append(leftovers, pyval.NewDict("dir", name, "bytes", n))
			}
		}
		if len(clips) == 0 && len(leftovers) == 0 {
			continue
		}
		// Newest first within a match.
		sort.SliceStable(clips, func(i, j int) bool {
			return clips[i].(*pyval.Dict).GetOr("modified", 0).(int64) > clips[j].(*pyval.Dict).GetOr("modified", 0).(int64)
		})
		var match any
		if s.matchPath(matchID+".json") != "" {
			match = matchID + ".json"
		}
		if clips == nil {
			clips = []any{}
		}
		if leftovers == nil {
			leftovers = []any{}
		}
		groups = append(groups, group{latest: latest, row: pyval.NewDict("match_id", matchID, "match", match,
			"clips", clips, "leftovers", leftovers)})
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].latest > groups[j].latest })
	out := make([]any, len(groups))
	for i, g := range groups {
		out[i] = g.row
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "total_bytes", total, "matches", out))
}

// POST /clips/recorded/delete - {items: [{match_id, file}]}, where file is a
// clip's "<id>.mp4" or a leftover "<id>_frames" folder. Answers {ok, deleted,
// freed_bytes, errors: [str]}; ok stays true when some items failed, so a
// batch reports what it did manage. A request naming anything that is not a
// clip file is refused whole.
func (s *Server) handleRecordedClipsDelete(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	rawItems, _ := body.GetOr("items", nil).([]any)
	if len(rawItems) == 0 {
		s.jsonError(w, http.StatusBadRequest, "missing items")
		return
	}
	type target struct {
		path, label string
		frames      bool
	}
	targets := make([]target, 0, len(rawItems))
	anyFrames := false
	for _, it := range rawItems {
		d, _ := it.(*pyval.Dict)
		if d == nil {
			s.jsonError(w, http.StatusBadRequest, "each item must be {match_id, file}")
			return
		}
		matchID, _ := d.GetOr("match_id", "").(string)
		file, _ := d.GetOr("file", "").(string)
		dir, ok := subdirOf(s.cfg.ClipsDir, matchID)
		isMP4, isFrames := clipMP4Name.MatchString(file), clipFramesName.MatchString(file)
		if !ok || pyBasename(matchID) != matchID || (!isMP4 && !isFrames) {
			s.jsonError(w, http.StatusBadRequest, "not a recorded clip: "+matchID+"/"+file)
			return
		}
		anyFrames = anyFrames || isFrames
		targets = append(targets, target{path: filepath.Join(dir, file), label: matchID + "/" + file, frames: isFrames})
	}
	// A running recording is writing its frames right now; deleting them
	// under it would turn into a baffling "no frames captured" failure.
	if anyFrames && s.clipRecordingActive() {
		s.jsonError(w, http.StatusConflict, "A clip is being recorded right now - wait for it to finish "+
			"before deleting leftover frames.")
		return
	}

	deleted := 0
	var freed int64
	errs := []any{}
	for _, t := range targets {
		var size int64
		var err error
		if t.frames {
			size = dirSize(t.path)
			if _, statErr := os.Stat(t.path); statErr != nil {
				err = statErr
			} else {
				err = os.RemoveAll(t.path)
			}
		} else {
			if info, statErr := os.Stat(t.path); statErr == nil {
				size = info.Size()
			}
			err = os.Remove(t.path)
		}
		switch {
		case err == nil:
			deleted++
			freed += size
			// Drop the match's folder once nothing is left in it; Remove
			// refuses a non-empty one (custom.json keeps it alive).
			_ = os.Remove(filepath.Dir(t.path))
		case errors.Is(err, os.ErrNotExist):
			// Already gone - the goal state, so not an error.
		default:
			msg := err.Error()
			if strings.Contains(strings.ToLower(msg), "used by another process") {
				msg = "the file is in use (a video player still has it open?)"
			}
			errs = append(errs, t.label+": "+msg)
		}
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "deleted", deleted, "freed_bytes", freed, "errors", errs))
}
