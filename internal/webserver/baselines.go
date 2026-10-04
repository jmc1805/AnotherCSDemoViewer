// Baseline maintenance: clearing the rank-banded population pools and
// rebuilding them from the extracts already on disk.
//
// WHY THIS EXISTS AS A ROUTE. baselines.json accumulates one sample per
// (match, player, feature) and is only ever written as a side effect of
// analyzing a match, so there was no way to reset it short of deleting files
// by hand - and deleting it by hand leaves the app worse off, because
// overwatch.Analyze's cache gate returns early for every match whose
// .overwatch.json is still valid. Nothing re-contributes, so every percentile
// reports "no opinion" until each match's tab is visited one by one.
//
// WHAT A REBUILD COSTS. Nothing here re-reads a .dem: the demo parse
// (cmd/parser) and the Overwatch 2nd pass (cmd/overwatch) are both untouched,
// and this works from overwatch_raw/ plus processed_matches/. Measured
// 2026-09-19 on this machine: ~1.2 s per match for overwatch.Analyze and
// ~0.3 s for utilityrating.Analyze against a full 3.7 MB store, most of it the
// store's own load and save, which each Analyze call does once.
//
// WHY TWO PASSES. The store is built by the same calls that read it, so in a
// single pass the first match is scored against a store holding one match and
// the last against a store holding all of them - the inconsistency that makes
// a rebuild worth asking for in the first place. Pass 1 fills the store, pass 2
// re-scores every match against the complete store. Pass 2 is stable because
// UpdateMatch is idempotent per match: it rewrites identical samples, so every
// match in pass 2 sees the same population.
package webserver

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/analysis/overwatch"
	"github.com/cs2viewer/demoinfocs/internal/analysis/utilityrating"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// baselinePoolFiles are the population stores this action clears. Both are
// derived - every sample in them can be recomputed from overwatch_raw/ - so
// deleting them is safe in the same sense as deleting a cache. Labels
// (labels.json) and the pro-match flag are deliberately NOT touched: they are
// human input, not derived data, and they are what decides who is excluded
// from the clean pool on the way back in.
var baselinePoolFiles = []string{"baselines.json", "cheater_baselines.json"}

// baselineCacheSuffixes are the per-match caches that must go with the pools.
// Both producers write into baselines.json, so a cache left in place is both a
// match that never re-contributes (the cache gate returns early) and a set of
// scores measured against a population that no longer exists.
var baselineCacheSuffixes = []string{".overwatch.json", ".utility.json"}

// clearBaselineFiles deletes the pools and the per-match caches that feed
// them, returning what it removed. A missing file is not an error - the point
// of the action is that afterwards they are gone.
func (s *Server) clearBaselineFiles() (pools, caches int, err error) {
	for _, name := range baselinePoolFiles {
		path := filepath.Join(s.cfg.AnalysisDataDir, name)
		if resolved := jsonio.Resolve(path); resolved != "" {
			if rmErr := os.Remove(resolved); rmErr != nil && !os.IsNotExist(rmErr) {
				return pools, caches, rmErr
			}
			pools++
		}
	}
	for _, name := range readDirNamesOrNil(s.cfg.ProcessedDir) {
		for _, suffix := range baselineCacheSuffixes {
			if strings.HasSuffix(name, suffix) || strings.HasSuffix(name, suffix+".br") {
				if rmErr := os.Remove(filepath.Join(s.cfg.ProcessedDir, name)); rmErr != nil && !os.IsNotExist(rmErr) {
					return pools, caches, rmErr
				}
				caches++
				break
			}
		}
	}
	s.owDashMu.Lock()
	s.owDash.valid = false
	s.owDashMu.Unlock()
	return pools, caches, nil
}

// rebuildableMatches lists the match ids a rebuild can contribute, newest
// first so the log reads the way the dashboard does. A match with no raw
// extract can still carry a utility rating, so membership is the union of
// both sources and withRaw says which half applies.
func (s *Server) rebuildableMatches() (all []string, withRaw map[string]bool) {
	withRaw = map[string]bool{}
	seen := map[string]bool{}
	for _, name := range readDirNamesOrNil(s.cfg.OverwatchRawDir) {
		id := strings.TrimSuffix(strings.TrimSuffix(name, ".br"), ".json")
		if id != name && id != "" {
			withRaw[id] = true
			if !seen[id] {
				seen[id] = true
				all = append(all, id)
			}
		}
	}
	for _, name := range s.listMatchFiles() {
		id := strings.TrimSuffix(name, ".json")
		if id != "" && !seen[id] {
			seen[id] = true
			all = append(all, id)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(all)))
	return all, withRaw
}

// baselineWorker clears the pools and, when asked, rebuilds them. An error on
// one match is logged and skipped rather than failing the run: a single
// unreadable extract must not cost every other match its baseline.
func (s *Server) baselineWorker(id string, rebuild bool) {
	reg := s.baselineJobs
	defer s.recoverTo("baseline rebuild", func(msg string) {
		reg.update(id, func(j *logJob) { j.state, j.err = "error", msg })
	})
	reg.update(id, func(j *logJob) { j.state, j.message = "running", "Clearing baselines…" })

	pools, caches, err := s.clearBaselineFiles()
	if err != nil {
		reg.update(id, func(j *logJob) { j.state, j.err = "error", "Could not clear: "+err.Error() })
		return
	}
	reg.logLine(id, pyval.Str(pools)+" baseline file(s) and "+pyval.Str(caches)+" per-match cache(s) removed.")

	if !rebuild {
		inv := s.baselineInventory()
		reg.update(id, func(j *logJob) { j.state, j.message, j.result = "done", "Cleared.", inv })
		return
	}

	matches, withRaw := s.rebuildableMatches()
	if len(matches) == 0 {
		inv := s.baselineInventory()
		reg.update(id, func(j *logJob) {
			j.state, j.message, j.result = "done", "Cleared - no matches to rebuild from.", inv
		})
		return
	}
	reg.logLine(id, "Rebuilding from "+pyval.Str(len(matches))+" match(es), two passes.")

	labels := s.overwatchLabels(s.loadLabels())
	utilLabels := s.utilityLabels()
	pro := s.loadProMatches()

	for pass := 1; pass <= 2; pass++ {
		why := "filling the population"
		if pass == 2 {
			why = "re-scoring against the complete population"
		}
		reg.logLine(id, "Pass "+pyval.Str(pass)+"/2 - "+why+".")
		for i, matchID := range matches {
			progress := "Pass " + pyval.Str(pass) + "/2 · " + pyval.Str(i+1) + " of " +
				pyval.Str(len(matches)) + " · " + matchID
			reg.update(id, func(j *logJob) { j.message = progress })
			if withRaw[matchID] {
				if _, err := overwatch.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.OverwatchRawDir,
					s.cfg.AnalysisDataDir, true, labels, pro); err != nil {
					reg.logLine(id, "skip (overwatch) "+matchID+": "+err.Error())
				}
			}
			if _, err := utilityrating.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.AnalysisDataDir,
				true, utilLabels, pro[matchID]); err != nil {
				reg.logLine(id, "skip (utility) "+matchID+": "+err.Error())
			}
		}
	}

	s.owDashMu.Lock()
	s.owDash.valid = false
	s.owDashMu.Unlock()

	inv := s.baselineInventory()
	reg.logLine(id, "Rebuild complete.")
	reg.update(id, func(j *logJob) { j.state, j.message, j.result = "done", "Rebuilt.", inv })
}

// baselineInventory reports what the pools hold now, so the card can repaint
// itself from the job result instead of guessing.
func (s *Server) baselineInventory() *pyval.Dict {
	out := pyval.NewDict()
	for _, name := range baselinePoolFiles {
		path := filepath.Join(s.cfg.AnalysisDataDir, name)
		entry := pyval.NewDict("present", false, "samples", 0, "features", 0, "matches", 0)
		if v, ok := loadJSONFile(path); ok {
			if d, isDict := v.(*pyval.Dict); isDict {
				samples, _ := d.GetOr("samples", pyval.NewDict()).(*pyval.Dict)
				total, matches := 0, map[string]bool{}
				for _, feat := range samples.Keys() {
					byBandV, _ := samples.Get(feat)
					byBand, isB := byBandV.(*pyval.Dict)
					if !isB {
						continue
					}
					for _, band := range byBand.Keys() {
						rowsV, _ := byBand.Get(band)
						rows, _ := rowsV.([]any)
						total += len(rows)
						for _, row := range rows {
							if rd, isRD := row.(*pyval.Dict); isRD {
								matches[pyval.Str(rd.GetOr("m", ""))] = true
							}
						}
					}
				}
				entry = pyval.NewDict("present", true, "samples", total,
					"features", len(samples.Keys()), "matches", len(matches))
			}
		}
		out.Set(name, entry)
	}
	return out
}

// POST /overwatch/clear-baselines - {rebuild: bool}.
//
// rebuild=false answers synchronously: it is a handful of file deletions and
// the caller gets the counts straight back. rebuild=true is minutes of work,
// so it follows the same fire-and-poll shape as asset and zone extraction.
func (s *Server) handleClearBaselines(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	rebuild := pyval.Truthy(body.GetOr("rebuild", false))

	id, started := s.baselineJobs.start("baselines")
	if !started {
		s.jsonError(w, http.StatusConflict, "A baseline rebuild is already running.")
		return
	}
	if !rebuild {
		s.baselineWorker(id, false)
		s.baselineJobs.mu.Lock()
		j := s.baselineJobs.jobs[id]
		wire := j.wire()
		failed := j.state == "error"
		s.baselineJobs.mu.Unlock()
		if failed {
			s.writeJSON(w, http.StatusInternalServerError, wire)
			return
		}
		s.writeJSON(w, http.StatusOK, wire)
		return
	}
	go s.baselineWorker(id, true)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "job_id", id))
}

// GET /overwatch/baselines - what the pools hold, for the dashboard card.
func (s *Server) handleBaselineInventory(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "baselines", s.baselineInventory()))
}
