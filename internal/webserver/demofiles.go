package webserver

// Demo files - list the original demos in DemosDir and delete the ones the
// user is done with (the Demo Files card in Settings). Demos are by far the
// largest thing the app stores; once a match is parsed, its stats, 2D replay
// and highlights never read the .dem again. What does is clip recording,
// "open in CS2", an Overwatch refresh and re-processing - those then ask
// for the demo to be uploaded again, with the messages they already have.
//
// Deleting a demo keeps its demo_map.json entry: that is what lets those
// messages say "Original demo file not found" rather than "unknown match".

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/demofile"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// storedDemo is one logical demo and the file(s) holding it.
type storedDemo struct {
	name     string   // logical "x.dem"
	files    []string // on-disk names: "x.dem" and/or "x.dem.zst"
	bytes    int64    // on disk, all files
	original int64    // uncompressed size; 0 when unknown
	modTime  int64
}

// storedDemos lists DemosDir by logical name. Upload part-files and
// compression temp files are not demos and are skipped: their logical names
// do not end in ".dem".
func (s *Server) storedDemos() map[string]*storedDemo {
	out := map[string]*storedDemo{}
	entries, _ := os.ReadDir(s.cfg.DemosDir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := demofile.Logical(e.Name())
		if !strings.HasSuffix(strings.ToLower(name), ".dem") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		d := out[name]
		if d == nil {
			d = &storedDemo{name: name}
			out[name] = d
		}
		d.files = append(d.files, e.Name())
		d.bytes += info.Size()
		d.modTime = max(d.modTime, info.ModTime().Unix())
	}
	for _, d := range out {
		if real := demofile.Resolve(filepath.Join(s.cfg.DemosDir, d.name)); real != "" {
			if n, ok := demofile.OriginalSize(real); ok {
				d.original = n
			}
		}
	}
	return out
}

// GET /demos/files - {ok, total_bytes, original_bytes, compressing, demos:
// [{demo, bytes, original_bytes, compressed, matches: [{match, played_label,
// map_label}]}]}. compressing is {done, total, current, error} while the
// background compressor has work, else null. Newest match first; demos no
// match links to (left behind by deleting a match) sort last.
func (s *Server) handleDemoFiles(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	demos := s.storedDemos()
	demoMap := s.loadDemoMap()
	s.keepPlainMu.Lock()
	kept := s.loadKeepPlain()
	s.keepPlainMu.Unlock()
	byDemo := map[string][]string{}
	for _, k := range demoMap.Keys() {
		v, _ := demoMap.Get(k)
		if name := pyval.Str(v); pyval.Truthy(v) {
			byDemo[name] = append(byDemo[name], pyval.Str(k))
		}
	}

	type row struct {
		d      *pyval.Dict
		played int64
	}
	rows := make([]row, 0, len(demos))
	var total, original int64
	for _, d := range demos {
		total += d.bytes
		original += max(d.original, d.bytes)
		var played int64
		matches := []any{}
		for _, mf := range byDemo[d.name] {
			if s.matchPath(mf) == "" {
				continue
			}
			m := s.matchMeta(mf, nil, nil)
			played = max(played, m.PlayedEpoch)
			matches = append(matches, pyval.NewDict("match", mf, "played_label", m.PlayedLabel,
				"map_label", m.MapLabel))
		}
		if len(matches) == 0 {
			played = -1
		} else if played == 0 {
			played = d.modTime
		}
		var orig any
		if d.original > 0 {
			orig = d.original
		}
		compressed := len(d.files) == 1 && demofile.IsCompressed(d.files[0])
		rows = append(rows, row{played: played, d: pyval.NewDict("demo", d.name, "bytes", d.bytes,
			"original_bytes", orig, "compressed", compressed, "keep_plain", kept[d.name], "matches", matches)})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].played != rows[j].played {
			return rows[i].played > rows[j].played
		}
		return pyval.Str(rows[i].d.GetOr("demo", "")) < pyval.Str(rows[j].d.GetOr("demo", ""))
	})
	list := make([]any, len(rows))
	for i, r := range rows {
		list[i] = r.d
	}

	var compressing any
	if st := s.demoCompressStatus(); st.Done < st.Total {
		compressing = pyval.NewDict("done", st.Done, "total", st.Total, "current", st.Current, "error", st.Err)
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "total_bytes", total, "original_bytes", original,
		"compressing", compressing, "demos", list))
}

// POST /demos/files/delete - {items: [{demo}]}: delete the original demo
// files (plain and compressed) and their cached CS2 copy. {ok, deleted,
// freed_bytes, errors}; a name that is not a stored demo refuses the batch.
func (s *Server) handleDemoFilesDelete(w http.ResponseWriter, r *http.Request, _ map[string]string) {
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
	demos := s.storedDemos()
	targets := make([]*storedDemo, 0, len(rawItems))
	for _, it := range rawItems {
		d, _ := it.(*pyval.Dict)
		var name string
		if d != nil {
			name, _ = d.GetOr("demo", "").(string)
		}
		sd := demos[name]
		if sd == nil || pyBasename(name) != name {
			s.jsonError(w, http.StatusBadRequest, "not a stored demo: "+name)
			return
		}
		targets = append(targets, sd)
	}
	deleted := 0
	var freed int64
	errs := []any{}
	for _, sd := range targets {
		s.demoComp.mu.Lock()
		busy := s.demoComp.inUse[filepath.Join(s.cfg.DemosDir, sd.name)] > 0
		s.demoComp.mu.Unlock()
		if busy {
			errs = append(errs, sd.name+": it is being processed right now - try again when that is done")
			continue
		}
		var failed []string
		for _, f := range sd.files {
			p := filepath.Join(s.cfg.DemosDir, f)
			info, statErr := os.Stat(p)
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				msg := err.Error()
				if strings.Contains(strings.ToLower(msg), "used by another process") {
					msg = "the file is in use (CS2 or another program has it open)"
				}
				failed = append(failed, msg)
			} else if statErr == nil {
				freed += info.Size()
			}
		}
		demofile.RemoveCached(sd.name, s.cfg.DemoCacheDir)
		if len(failed) > 0 {
			errs = append(errs, sd.name+": "+strings.Join(failed, "; "))
			continue
		}
		deleted++
		_ = s.setKeepPlain(sd.name, false)
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "deleted", deleted, "freed_bytes", freed, "errors", errs))
}

// setKeepPlain adds or removes one logical demo name in the keep set.
func (s *Server) setKeepPlain(name string, keep bool) error {
	s.keepPlainMu.Lock()
	defer s.keepPlainMu.Unlock()
	set := s.loadKeepPlain()
	if set[name] == keep {
		return nil
	}
	if keep {
		set[name] = true
	} else {
		delete(set, name)
	}
	return s.saveKeepPlain(set)
}

// POST /demos/files/keep - {demo, keep}: keep a demo uncompressed (unpacking
// it now if it is stored as .dem.zst), or hand it back to the compressor.
// {ok, demo, compressed, keep_plain}. Unpacking is synchronous - about a
// second for a match demo - and refused while the compressor is working on
// that very demo, whose last step would otherwise delete the plain file
// just restored.
func (s *Server) handleDemoFilesKeep(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	name, _ := body.GetOr("demo", "").(string)
	sd := s.storedDemos()[name]
	if sd == nil || pyBasename(name) != name {
		s.jsonError(w, http.StatusBadRequest, "not a stored demo: "+name)
		return
	}
	keep := pyval.Truthy(body.GetOr("keep", nil))
	logical := filepath.Join(s.cfg.DemosDir, name)

	if keep {
		s.demoComp.mu.Lock()
		busy := s.demoComp.current == logical
		s.demoComp.mu.Unlock()
		if busy {
			s.jsonError(w, http.StatusConflict, name+" is being compressed right now - try again in a few seconds.")
			return
		}
		if err := s.setKeepPlain(name, true); err != nil {
			s.fail(w, r, err)
			return
		}
		if demofile.IsCompressed(demofile.Resolve(logical)) {
			if _, err := demofile.Decompress(logical); err != nil {
				s.jsonError(w, http.StatusInternalServerError, "Could not unpack "+name+": "+err.Error())
				return
			}
		}
		// CS2 now gets the demo itself; an unpacked cache copy is dead weight.
		demofile.RemoveCached(name, s.cfg.DemoCacheDir)
	} else {
		if err := s.setKeepPlain(name, false); err != nil {
			s.fail(w, r, err)
			return
		}
		s.queueDemoCompress(logical)
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "demo", name,
		"compressed", demofile.IsCompressed(demofile.Resolve(logical)), "keep_plain", keep))
}

// GET /media - recorded clips and original demos: the Media page.
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	s.render(w, r, "media.html", map[string]any{"nav_active": "media"})
}
