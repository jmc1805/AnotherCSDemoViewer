package webserver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/analysis/baselines"
	"github.com/cs2viewer/demoinfocs/internal/analysis/overwatch"
	"github.com/cs2viewer/demoinfocs/internal/analysis/utilityrating"
	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/demofile"
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
	"github.com/cs2viewer/demoinfocs/internal/stats"
	"github.com/cs2viewer/demoinfocs/internal/steambans"
)

// overwatchLabels converts labels.json into the analysis package's shape,
// plus "banned" for every player ban_status.json records a VAC or game ban
// for who has no manual label (internal/steambans) - a manual label always
// wins, so the user can still mark a banned account "clean".
func (s *Server) overwatchLabels(labels *pyval.Dict) map[string]overwatch.LabelInfo {
	out := map[string]overwatch.LabelInfo{}
	for _, sid := range labels.Keys() {
		v, _ := labels.Get(sid)
		if d, ok := v.(*pyval.Dict); ok {
			l, _ := d.GetOr("label", nil).(string)
			out[sid] = overwatch.LabelInfo{Label: l}
		}
	}
	if bans, err := steambans.Load(s.banStatusPath()); err == nil {
		for sid, info := range bans {
			if _, manual := out[sid]; !manual && info.Banned() {
				out[sid] = overwatch.LabelInfo{Label: steambans.Label}
			}
		}
	}
	return out
}

// matchArg is the shared `?match=` validation of /overwatch and
// /utility-rating: (match file, match id, ok).
func (s *Server) matchArg(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	q, _ := arg(r, "match")
	match := pyBasename(q)
	if !strings.HasSuffix(match, ".json") {
		s.jsonError(w, http.StatusBadRequest, "missing or invalid ?match=")
		return "", "", false
	}
	id := strings.TrimSuffix(match, ".json")
	if s.matchPath(match) == "" {
		s.jsonError(w, http.StatusNotFound, "unknown match "+id)
		return "", "", false
	}
	return match, id, true
}

// demoPathFor is the match's demo_map entry joined into demos/ and resolved to
// the file on disk - "x.dem" or, once compressed, "x.dem.zst" (see
// internal/demofile) - or "" when unknown or missing. The parser and the
// Overwatch extractor read either; CS2 needs demofile.Materialize first.
func (s *Server) demoPathFor(match string) string {
	v, _ := s.loadDemoMap().Get(match)
	if !pyval.Truthy(v) {
		return ""
	}
	return demofile.Resolve(filepath.Join(s.cfg.DemosDir, pyval.Str(v)))
}

// runOverwatchExtractor runs the 2nd-pass extractor into overwatch_raw/ and
// compresses its output - the shared body of /overwatch and the post-upload
// background hook.
func (s *Server) runOverwatchExtractor(matchID, demoPath string) error {
	s.owRunsMu.Lock()
	if run, ok := s.owRuns[matchID]; ok {
		s.owRunsMu.Unlock()
		<-run.done
		return run.err
	}
	if s.owRuns == nil {
		s.owRuns = map[string]*owRun{}
	}
	run := &owRun{done: make(chan struct{})}
	s.owRuns[matchID] = run
	s.owRunsMu.Unlock()

	owSlots <- struct{}{}
	run.err = s.extractOverwatch(matchID, demoPath)
	<-owSlots

	s.owRunsMu.Lock()
	delete(s.owRuns, matchID)
	s.owRunsMu.Unlock()
	close(run.done)
	return run.err
}

// owRun is one Overwatch extraction; done closes when err is set.
type owRun struct {
	done chan struct{}
	err  error
}

// owSlots bounds concurrent extractions: each holds a whole demo's entity
// state, and GET /overwatch?refresh=1 can be asked for any number of matches.
var owSlots = make(chan struct{}, 2)

func (s *Server) extractOverwatch(matchID, demoPath string) error {
	rawPath := filepath.Join(s.cfg.OverwatchRawDir, matchID+".json")
	if err := os.MkdirAll(s.cfg.OverwatchRawDir, 0o755); err != nil {
		return err
	}
	tmpRaw := rawPath + "." + newJobID() + ".tmp"
	ctx, cancel := context.WithTimeout(s.baseCtx, 600*time.Second)
	defer cancel()
	// The map and zone dirs turn a teammate's cue into the callout zone it
	// would be called as (cmd/overwatch/teaminfo.go); without them the
	// extractor still runs, with callouts as points.
	args := []string{"-demo", demoPath, "-out", tmpRaw}
	if m := s.matchMeta(matchID+".json", nil, nil); m != nil && m.Map != "" {
		args = append(args, "-map", m.Map, "-zones-dir", s.cfg.AnalysisDataDir, "-zones-seed", s.cfg.MapZonesSeedDir)
	}
	cmd := exec.CommandContext(ctx, s.cfg.OverwatchBin, args...)
	cmd.SysProcAttr = procutil.SysProcAttr()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	cleanup := func() { _ = os.Remove(tmpRaw) }
	if ctx.Err() != nil {
		cleanup()
		return fmt.Errorf("Command '%s' timed out after 600 seconds", s.cfg.OverwatchBin)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			cleanup()
			msg := strings.TrimSpace(stderr.String())
			if r := []rune(msg); len(r) > 400 {
				msg = string(r[:400])
			}
			return fmt.Errorf("extractor exit %d: %s", ee.ExitCode(), msg)
		}
		cleanup()
		return err
	}
	if err := jsonio.CompressFile(tmpRaw, rawPath+".br", true); err != nil {
		cleanup()
		return err
	}
	if isRegularFile(rawPath) { // a stale pre-compression twin would win Resolve
		_ = os.Remove(rawPath)
	}
	return nil
}

// GET /overwatch?match=<file>[&refresh=1]
func (s *Server) handleOverwatch(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	match, matchID, ok := s.matchArg(w, r)
	if !ok {
		return
	}
	refresh, _ := arg(r, "refresh")
	force := refresh == "1"
	rawPath := filepath.Join(s.cfg.OverwatchRawDir, matchID+".json")
	if force || jsonio.Resolve(rawPath) == "" {
		demo := s.demoPathFor(match)
		if demo == "" {
			s.jsonError(w, http.StatusConflict, "Original demo file not found - it is needed for the "+
				"Overwatch extraction. Re-upload the demo and re-process.")
			return
		}
		if !isRegularFile(s.cfg.OverwatchBin) {
			s.jsonError(w, http.StatusConflict, "Overwatch extractor binary not found. "+
				s.cfg.BinaryMissingHint()+" Then reload this tab.")
			return
		}
		release := s.holdDemo(demo)
		err := s.runOverwatchExtractor(matchID, demo)
		release()
		if err != nil {
			s.jsonError(w, http.StatusInternalServerError, "Extraction failed: "+err.Error())
			return
		}
	}
	labels := s.loadLabels()
	proMatches := s.loadProMatches()
	isPro := proMatches[matchID]
	result, err := overwatch.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.OverwatchRawDir,
		s.cfg.AnalysisDataDir, force, s.overwatchLabels(labels), proMatches)
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "Analysis failed: "+err.Error())
		return
	}
	// Re-rank by the user's moment verdicts. Display only: the cached result
	// on disk is untouched, and so is every number the level is read from.
	verdicts := s.loadMomentVerdicts()
	applyMomentVerdicts(result, matchID, verdicts)
	out, ok := toGeneric(result).(*pyval.Dict)
	if !ok {
		s.jsonError(w, http.StatusInternalServerError, "Analysis failed: result did not encode")
		return
	}
	players, _ := out.GetOr("players", []any{}).([]any)
	for _, pv := range players {
		p, ok := pv.(*pyval.Dict)
		if !ok {
			continue
		}
		entry, _ := labels.Get(pyval.Str(p.GetOr("steam_id", "")))
		if ed, ok := entry.(*pyval.Dict); ok && ed.Len() > 0 {
			p.Set("player_label", ed.GetOr("label", nil))
		} else {
			p.Set("player_label", nil)
		}
		p.Delete("moment_pool")
		moments, _ := p.GetOr("moments", []any{}).([]any)
		for _, mv := range moments {
			m, ok := mv.(*pyval.Dict)
			if !ok {
				continue
			}
			m.Set("verdict", nil)
			if tk, ok := pyval.AsInt(m.GetOr("tick", nil)); ok {
				key := momentVerdictKey(matchID, pyval.Str(p.GetOr("steam_id", "")), pyval.Str(m.GetOr("kind", "")), int(tk))
				if v, ok := verdicts[key]; ok {
					m.Set("verdict", v.Verdict)
				}
			}
			m.Set("clip_url", nil)
			m.Set("clip_short", nil)
			st, hasSt := m.Get("start_tick")
			et, hasEt := m.Get("end_tick")
			if !hasSt || st == nil || !hasEt || et == nil {
				continue
			}
			start, end := int(intOf(st)), int(intOf(et))
			clipFile := cliprecord.ExistingClipFile(s.cfg, matchID, start, end, pyval.Str(p.GetOr("name", "")))
			if clipFile == "" {
				continue
			}
			m.Set("clip_url", "/clips/"+matchID+"/"+clipFile)
			path := cliprecord.ClipFilePath(s.cfg, matchID, strings.TrimSuffix(clipFile, ".mp4"))
			if actual, expected, short := cliprecord.ClipLengthMismatch(path, start, end); short {
				m.Set("clip_short", pyval.NewDict("actual", pyval.Round(actual, 2), "expected", pyval.Round(expected, 2)))
			}
		}
	}
	out.Set("is_pro_match", isPro)
	s.writeJSON(w, http.StatusOK, out)
}

// GET /utility-rating?match=<file>[&refresh=1]
func (s *Server) handleUtilityRating(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	_, matchID, ok := s.matchArg(w, r)
	if !ok {
		return
	}
	refresh, _ := arg(r, "refresh")
	result, err := utilityrating.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.AnalysisDataDir,
		refresh == "1", s.utilityLabels(), s.loadProMatches()[matchID])
	if err != nil {
		s.jsonError(w, http.StatusInternalServerError, "Analysis failed: "+err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

// POST /overwatch/label - a human verdict for one SteamID.
func (s *Server) handleOverwatchLabel(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	steamID := strings.TrimSpace(pyval.Str(body.GetOr("steam_id", "")))
	label := body.GetOr("label", nil)
	name := strings.TrimSpace(pyval.Str(body.GetOr("name", "")))
	match := pyBasename(pyval.Str(body.GetOr("match", "")))
	if steamID == "" {
		s.jsonError(w, http.StatusBadRequest, "missing steam_id")
		return
	}
	switch label {
	case "cheater", "clean", "suspicious", "professional", nil:
	default:
		s.jsonError(w, http.StatusBadRequest, "invalid label")
		return
	}
	s.labelsLock.Lock()
	labels := s.loadLabels()
	if label == nil {
		labels.Delete(steamID)
	} else {
		labels.Set(steamID, pyval.NewDict("label", label, "name", name, "updated", time.Now().Unix()))
	}
	err := s.saveLabels(labels)
	s.labelsLock.Unlock()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if match != "" && strings.HasSuffix(match, ".json") {
		s.rescoreOverwatch(strings.TrimSuffix(match, ".json"))
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "steam_id", steamID, "label", label))
}

// POST /overwatch/match-label - toggle a match as professional.
func (s *Server) handleOverwatchMatchLabel(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	match := pyBasename(pyval.Str(body.GetOr("match", "")))
	if match == "" || !strings.HasSuffix(match, ".json") {
		s.jsonError(w, http.StatusBadRequest, "missing or invalid match")
		return
	}
	matchID := strings.TrimSuffix(match, ".json")
	s.proMatchesLock.Lock()
	pro := s.loadProMatches()
	isPro := !pro[matchID]
	if isPro {
		pro[matchID] = true
	} else {
		delete(pro, matchID)
	}
	err := s.saveProMatches(pro)
	s.proMatchesLock.Unlock()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.rescoreOverwatch(matchID)
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "match", matchID, "is_pro_match", isPro))
}

// rescoreOverwatch re-runs one match's analysis against the current labels and
// pro flags, rewriting its .overwatch.json in place (~1 s, no demo read).
// Deleting the cache instead would drop the match out of the Overwatch
// dashboard and the match list, which read only the caches, until its
// Overwatch tab was opened again. With no raw extract to re-score from, the
// old cache is kept - deleting it would hide the match for good when the demo
// is gone too. Re-analysis is safe for the pools: UpdateMatch is idempotent
// per match.
func (s *Server) rescoreOverwatch(matchID string) {
	if jsonio.Resolve(filepath.Join(s.cfg.OverwatchRawDir, matchID+".json")) == "" {
		return
	}
	if _, err := overwatch.Analyze(matchID, s.cfg.ProcessedDir, s.cfg.OverwatchRawDir,
		s.cfg.AnalysisDataDir, true, s.overwatchLabels(s.loadLabels()), s.loadProMatches()); err != nil {
		return
	}
	s.updateMatchIndex(matchID + ".json")
}

// ── Overwatch dashboard ──────────────────────────────────────────────────
//
// A pure reader of the per-match .overwatch.json caches: it never runs an
// analysis. Everything here works on the caches as JSON values (pyval), so
// fields a reader does not know about pass through untouched.

const (
	owMinKillsDefault = 15 // mirrors overwatch.MinKillsForFlags
	owMinBaseline     = 20 // mirrors overwatch.MinBaselineForFlags
)

var owLevelOrder = map[string]int{"high": 0, "elevated": 1, "low": 2, "insufficient": 3, "verified_pro": 4}

var owPremierTierClass = map[string]string{
	"premier_0k_5k":    "p-gray",
	"premier_5k_10k":   "p-lblue",
	"premier_10k_15k":  "p-blue",
	"premier_15k_20k":  "p-purple",
	"premier_20k_25k":  "p-pink",
	"premier_25k_plus": "p-red",
}

func owBandTier(band string) string { return owPremierTierClass[band] }

func owBandLabel(band string) string {
	switch {
	case band == "":
		return "-"
	case strings.HasPrefix(band, "premier_"):
		parts := strings.Split(band, "_")[1:]
		if parts[len(parts)-1] == "plus" {
			return "Premier " + parts[0] + "+"
		}
		return "Premier " + strings.Join(parts, "–")
	case strings.HasPrefix(band, "mm_"):
		return owSkillBandLabel("Comp ", band[3:])
	case strings.HasPrefix(band, "wingman_"):
		return owSkillBandLabel("Wingman ", band[8:])
	case band == "unbanded":
		return "Unbanded"
	case band == "faceit":
		return "FACEIT"
	case band == "other_server":
		return "Other server"
	case band == "all":
		return "All"
	}
	return band
}

// owSkillBandLabel names a Competitive/Wingman band: a tier ("mm_mg" ->
// "Comp Master Guardian"), or a per-skill-group key from a cache written
// before tier banding ("mm_12" -> "Comp SG 12").
func owSkillBandLabel(mode, rest string) string {
	if name, ok := baselines.SkillTierLabels[rest]; ok {
		return mode + name
	}
	return mode + "SG " + rest
}

type owDashCache struct {
	key   string
	valid bool
	data  *pyval.Dict
	byID  map[string]*pyval.Dict
}

func (s *Server) owDashboardFingerprint() string {
	var parts []string
	for _, name := range readDirNamesOrNil(s.cfg.ProcessedDir) {
		if strings.HasSuffix(name, ".overwatch.json") {
			if info, err := os.Stat(filepath.Join(s.cfg.ProcessedDir, name)); err == nil {
				parts = append(parts, name+"\x00"+itoa64(info.ModTime().UnixNano()))
			}
		}
	}
	for _, p := range []string{s.labelsPath(), s.proMatchesPath(),
		filepath.Join(s.cfg.AnalysisDataDir, "baselines.json"),
		filepath.Join(s.cfg.AnalysisDataDir, "cheater_baselines.json")} {
		mt := int64(0)
		if info, err := os.Stat(p); err == nil {
			mt = info.ModTime().UnixNano()
		}
		parts = append(parts, filepath.Base(p)+"\x00"+itoa64(mt))
	}
	parts = append(parts, "__total__\x00"+itoa64(int64(len(s.listMatchFiles()))))
	sort.Strings(parts)
	return strings.Join(parts, "\x01")
}

// pyRound rounds a JSON number to n places (ties to even); an int stays an
// int.
func pyRound(v any, n int) any {
	if f, ok := v.(float64); ok {
		return pyval.Round(f, n)
	}
	return v
}

// pyGE is `a >= b` for two JSON numbers.
func pyNum(v any) float64 {
	f, _ := pyval.AsFloat(v)
	return f
}

type owBandPool struct {
	samples int
	players map[string]bool
	matches map[string]bool
}

func owBaselinePool(path string) (keys []string, pools map[string]*owBandPool) {
	pools = map[string]*owBandPool{}
	v, ok := loadJSONFile(path)
	d, isDict := v.(*pyval.Dict)
	if !ok || !isDict {
		return nil, pools
	}
	samples, _ := d.GetOr("samples", pyval.NewDict()).(*pyval.Dict)
	for _, feat := range samples.Keys() {
		byBandV, _ := samples.Get(feat)
		byBand, ok := byBandV.(*pyval.Dict)
		if !ok {
			continue
		}
		for _, band := range byBand.Keys() {
			rowsV, _ := byBand.Get(band)
			rows, _ := rowsV.([]any)
			b := pools[band]
			if b == nil {
				b = &owBandPool{players: map[string]bool{}, matches: map[string]bool{}}
				pools[band] = b
				keys = append(keys, band)
			}
			b.samples = max(b.samples, len(rows))
			for _, sv := range rows {
				sd, _ := sv.(*pyval.Dict)
				b.players[pyval.Repr(sd.GetOr("p", nil))] = true
				b.matches[pyval.Repr(sd.GetOr("m", nil))] = true
			}
		}
	}
	return keys, pools
}

type owPlayerAgg struct {
	sid                  string
	name                 any
	nameEpoch, bandEpoch int64
	band                 string
	matches              []*pyval.Dict
	matchEpochs          []int64
	kills                any
	levels               orderedCounts[*int64]
	zSum                 float64
	zMax                 any
	feat99               orderedCounts[*pyval.Dict]
	// featSeen counts, per feature, the matches where it was scorable at all;
	// featZ holds the suspicion z of each of those matches (pro matches
	// aside) - what the random-effects persistence test reads.
	featSeen map[string]int64
	featZ    map[string][]float64
	featLbl  map[string]string
	// compZ holds composite_z_shrunk (the Stouffer half of p_null) of every
	// non-pro match where the player had a level - what the cross-match
	// level (overwatch.CrossModels.Judge) reads.
	compZ []float64
}

// owFlagP is overwatch.FlagP: a feature is "flagged" in a match when its
// p-value is at or below it (a cache with no p falls back to a
// >=99th-percentile test).
const owFlagP = overwatch.FlagP

// owPersistP is the false-positive rate the persistence rule is held to:
// the chance that a clean player shows SOME feature this persistently.
const owPersistP = 0.05

// owFeatureZ is a scored feature row's per-match suspicion z: the cached "z"
// (Schema 8), else the z of its p (Schema 6-7 caches carry only p).
func owFeatureZ(feat *pyval.Dict) (float64, bool) {
	if z := feat.GetOr("z", nil); z != nil {
		return pyNum(z), true
	}
	if p := feat.GetOr("p", nil); p != nil {
		pp := math.Min(1-1e-15, math.Max(1e-15, pyNum(p)))
		return math.Sqrt2 * math.Erfcinv(2*pp), true
	}
	return 0, false
}

// owBanCell is a dashboard row's ban status: nil for no recorded ban, else
// the counts and the day the last ban was issued (unix seconds).
func owBanCell(b steambans.Info) any {
	if !b.Banned() {
		return nil
	}
	return pyval.NewDict("vac", int64(b.VACBans), "game", int64(b.GameBans), "last_ban", b.LastBanEpoch())
}

// owPersistence is one feature's cross-match evidence for one player.
type owPersistence struct {
	key, label string
	m          int     // matches it was scored in
	z, p, icc  float64 // player-level z, Sidak-corrected p, style share
}

// owPersistenceFor judges every feature the player was scored on in two or
// more matches against the random-effects fits (see owDashboardBuild): the
// player's mean z over m matches against Between + Within/m, one-sided,
// Sidak-corrected for how many features were eligible. Returns those at or
// under owPersistP, strongest first.
func owPersistenceFor(featZ map[string][]float64, labels map[string]string, models map[string]stats.RandomEffects) []owPersistence {
	var out []owPersistence
	for _, p := range (overwatch.CrossModels{Feature: models}).Persistence(featZ) {
		if p.P <= owPersistP {
			out = append(out, owPersistence{key: p.Key, label: labels[p.Key], m: p.M, z: p.Z, p: p.P, icc: p.ICC})
		}
	}
	return out
}

// owCrossCell is the suspect row's "cross" object: the cross-match level
// and what it was read from. nil below overwatch.CrossMinMatches.
func owCrossCell(v overwatch.CrossVerdict) any {
	if v.Level == "insufficient" {
		return nil
	}
	return pyval.NewDict("level", v.Level, "p", pyval.Round(v.P, 4),
		"p_family", pyval.Round(v.PFamily, 4), "p_composite", pyval.Round(v.PComposite, 4),
		"z", pyval.Round(v.Z, 2), "m", int64(v.M), "icc", pyval.Round(v.ICC, 2),
		"families", int64(v.Families))
}

func (s *Server) owDashboardBuild() (*pyval.Dict, map[string]*pyval.Dict) {
	labels := s.loadLabels()
	proMatches := s.loadProMatches()
	bans, _ := steambans.Load(s.banStatusPath())
	var order []string
	players := map[string]*owPlayerAgg{}
	var analyzed []string
	names, _ := readDirNames(s.cfg.ProcessedDir)
	sort.Strings(names)
	for _, fname := range names {
		if !strings.HasSuffix(fname, ".overwatch.json") {
			continue
		}
		stem := strings.TrimSuffix(fname, ".overwatch.json")
		v, ok := loadJSONFile(filepath.Join(s.cfg.ProcessedDir, fname))
		data, isDict := v.(*pyval.Dict)
		if !ok || !isDict || !pyval.Truthy(data.GetOr("ok", nil)) {
			continue
		}
		analyzed = append(analyzed, stem)
		meta := s.matchMeta(stem+".json", nil, nil)
		minKills := data.GetOr("min_kills", int64(owMinKillsDefault))
		plist, _ := data.GetOr("players", []any{}).([]any)
		for _, pv := range plist {
			p, ok := pv.(*pyval.Dict)
			if !ok {
				continue
			}
			sidV := p.GetOr("steam_id", nil)
			sid := ""
			if pyval.Truthy(sidV) {
				sid = pyval.Str(sidV)
			}
			if sid == "" {
				continue
			}
			a := players[sid]
			if a == nil {
				nm := p.GetOr("name", nil)
				if !pyval.Truthy(nm) {
					nm = sid
				}
				a = &owPlayerAgg{sid: sid, name: nm, nameEpoch: -1, bandEpoch: -1, kills: int64(0), zMax: 0.0}
				players[sid] = a
				order = append(order, sid)
			}
			kills := p.GetOr("kills", int64(0))
			level := pyval.Str(p.GetOr("level", "low"))
			z := p.GetOr("composite_z", nil)
			if !pyval.Truthy(z) {
				z = 0.0
			}
			type flag struct {
				key, label string
				pooled     any
			}
			var flags99 []flag
			if pyNum(kills) >= pyNum(minKills) {
				feats, _ := p.GetOr("features", []any{}).([]any)
				for _, fv := range feats {
					feat, ok := fv.(*pyval.Dict)
					if !ok {
						continue
					}
					var measured, flagged bool
					if sc, ok := feat.Get("scored"); ok {
						// Schema 6+: only scored features count, by their p.
						pv := feat.GetOr("p", nil)
						measured = pyval.Truthy(sc) && pv != nil
						flagged = measured && pyNum(pv) <= owFlagP
					} else {
						pct := feat.GetOr("percentile", nil)
						measured = pct != nil && pyNum(feat.GetOr("n_baseline", int64(0))) >= owMinBaseline
						flagged = measured && pyNum(pct) >= 99
					}
					if measured {
						if a.featSeen == nil {
							a.featSeen = map[string]int64{}
							a.featZ = map[string][]float64{}
							a.featLbl = map[string]string{}
						}
						fk := pyval.Str(feat.GetOr("key", ""))
						a.featSeen[fk]++
						if z, ok := owFeatureZ(feat); ok && !proMatches[stem] {
							a.featZ[fk] = append(a.featZ[fk], z)
							lbl := feat.GetOr("label", nil)
							if !pyval.Truthy(lbl) {
								lbl = fk
							}
							a.featLbl[fk] = pyval.Str(lbl)
						}
					}
					if flagged {
						label := feat.GetOr("label", nil)
						if !pyval.Truthy(label) {
							label = feat.GetOr("key", "")
						}
						flags99 = append(flags99, flag{pyval.Str(feat.GetOr("key", "")), pyval.Str(label), feat.GetOr("pooled", nil)})
					}
				}
			}
			// The composite only means something where the match produced a
			// level from it: not under min kills, not without a baseline,
			// not a pro match. A cache written before the field existed is
			// skipped, never read as 0.
			if (level == "low" || level == "elevated" || level == "high") && !proMatches[stem] {
				if cz := p.GetOr("composite_z_shrunk", nil); cz != nil {
					a.compZ = append(a.compZ, pyNum(cz))
				}
			}
			flagLabels := make([]any, len(flags99))
			for i, f := range flags99 {
				flagLabels[i] = f.label
			}
			band := p.GetOr("band", nil)
			bandOut := any("unbanded")
			if pyval.Truthy(band) {
				bandOut = band
			}
			momentsList, _ := p.GetOr("moments", []any{}).([]any)
			epoch := meta.PlayedEpoch
			a.matches = append(a.matches, pyval.NewDict(
				"file", stem+".json", "stem", stem, "map", meta.Map,
				"played_epoch", epoch, "played_label", meta.PlayedLabel,
				"level", level, "z", pyRound(z, 2), "kills", kills,
				"band", bandOut, "flags99", flagLabels,
				"moments", len(momentsList),
				"is_pro_match", proMatches[stem],
			))
			a.matchEpochs = append(a.matchEpochs, epoch)
			if epoch >= a.nameEpoch {
				a.nameEpoch = epoch
				if nm := p.GetOr("name", nil); pyval.Truthy(nm) {
					a.name = nm
				}
			}
			if epoch >= a.bandEpoch && pyval.Truthy(band) {
				a.bandEpoch = epoch
				a.band = pyval.Str(band)
			}
			a.kills = pyAddNum(a.kills, kills)
			*a.levels.get(level, func() *int64 { return new(int64) })++
			a.zSum += pyNum(z)
			if pyNum(z) > pyNum(a.zMax) {
				a.zMax = z
			}
			for _, f := range flags99 {
				e := a.feat99.get(f.key, func() *pyval.Dict {
					return pyval.NewDict("label", f.label, "n", int64(0), "pooled", nil, "pooled_epoch", int64(-1))
				})
				e.Set("n", intOf(e.GetOr("n", nil))+1)
				if f.pooled != nil && epoch >= intOf(e.GetOr("pooled_epoch", nil)) {
					e.Set("pooled_epoch", epoch)
					e.Set("pooled", f.pooled)
				}
			}
		}
	}

	// Persistence is a random-effects question (stats.FitRandomEffects): over
	// every player not labelled cheater/suspicious/professional/banned, how
	// much of each feature's per-match z is the player (Between) rather than
	// the match (Within)? A player's mean z over m matches is then judged
	// against Between + Within/m - what a typical player's m-match mean
	// spreads by (owPersistenceFor).
	//
	// Not counting flags: "flagged at p <= 0.01 in k of m matches" takes a
	// binomial tail that assumes a clean player's matches are independent
	// draws. A stable style is not - an AWPer's flicks are high every match -
	// so the evidence would grow with m for a style. Here a
	// feature with a large Between is expected to persist, and only a mean
	// beyond what styles reach counts.
	excluded := map[string]bool{}
	for sid, info := range s.overwatchLabels(labels) {
		if info.Label != "" && info.Label != "clean" {
			excluded[sid] = true
		}
	}
	var ref []overwatch.CrossHistory
	for _, sid := range order {
		if excluded[sid] {
			continue
		}
		ref = append(ref, overwatch.CrossHistory{FeatZ: players[sid].featZ, CompZ: players[sid].compZ})
	}
	crossModels := overwatch.FitCrossModels(ref)
	persistModels := crossModels.Feature

	var suspects []*pyval.Dict
	byID := map[string]*pyval.Dict{}
	for _, sid := range order {
		a := players[sid]
		n := len(a.matches)
		idx := make([]int, n)
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(i, j int) bool { return a.matchEpochs[idx[i]] > a.matchEpochs[idx[j]] })
		matchRows := make([]any, n)
		for i, k := range idx {
			matchRows[i] = a.matches[k]
		}
		onceCount := int64(0)
		for _, k := range a.feat99.keys {
			if intOf(a.feat99.m[k].GetOr("n", nil)) == 1 {
				onceCount++
			}
		}
		persistent := owPersistenceFor(a.featZ, a.featLbl, persistModels)
		cross := crossModels.Judge(overwatch.CrossHistory{FeatZ: a.featZ, CompZ: a.compZ})
		persOut := make([]any, len(persistent))
		for i, p := range persistent {
			var flagged int64
			var pooled any
			if v, ok := a.feat99.m[p.key]; ok {
				flagged = intOf(v.GetOr("n", nil))
				pooled = v.GetOr("pooled", nil)
			}
			persOut[i] = pyval.NewDict("key", p.key, "label", p.label, "n", flagged, "of", int64(p.m),
				"p", pyval.Round(p.p, 4), "z", pyval.Round(p.z, 2), "icc", pyval.Round(p.icc, 2),
				"pooled", pooled)
		}
		// Priority weighs each persistent feature x100.
		persSum := int64(len(persistent))
		peak := "low"
		best := -1
		for _, l := range a.levels.keys {
			o, ok := owLevelOrder[l]
			if !ok {
				o = 9
			}
			if best < 0 || o < best {
				best, peak = o, l
			}
		}
		levelCount := func(l string) int64 {
			if c, ok := a.levels.m[l]; ok {
				return *c
			}
			return 0
		}
		band := a.band
		if band == "" {
			band = "unbanded"
		}
		var label any
		if entry, ok := labels.Get(sid); ok {
			if ed, ok := entry.(*pyval.Dict); ok && ed.Len() > 0 {
				label = ed.GetOr("label", nil)
			}
		}
		zMean := any(0.0)
		if n > 0 {
			zMean = pyval.Round(a.zSum/float64(n), 2)
		}
		zMax := pyRound(a.zMax, 2)
		nHigh, nElev := levelCount("high"), levelCount("elevated")
		var priority any = 0.0
		if !(label == "professional" || peak == "verified_pro") {
			// A cross-match level weighs like two or one persistent features:
			// it is the calibrated verdict over the whole history.
			var crossBonus int64
			switch cross.Level {
			case "high":
				crossBonus = 200
			case "elevated":
				crossBonus = 100
			}
			base := crossBonus + persSum*100 + nHigh*25 + nElev*5
			if zi, isInt := pyval.AsInt(zMax); isInt {
				priority = base + zi
			} else {
				priority = pyval.Round(float64(base)+pyNum(zMax), 2)
			}
		}
		row := pyval.NewDict(
			"steam_id", sid, "name", a.name,
			"band", band, "band_label", owBandLabel(band), "band_tier", owBandTier(band),
			"matches", n, "kills", a.kills,
			"n_high", nHigh, "n_elevated", nElev,
			"peak_level", peak,
			"z_mean", zMean, "z_max", zMax,
			"persistent", persOut,
			"cross", owCrossCell(cross),
			"flags99_once", onceCount,
			"label", label,
			"ban", owBanCell(bans[sid]),
			"priority", priority,
		)
		suspects = append(suspects, row)
		full := row.Copy()
		full.Set("match_rows", matchRows)
		byID[sid] = full
	}
	sort.SliceStable(suspects, func(i, j int) bool {
		pi, pj := pyNum(suspects[i].GetOr("priority", nil)), pyNum(suspects[j].GetOr("priority", nil))
		if pi != pj {
			return pi > pj
		}
		zi, zj := pyNum(suspects[i].GetOr("z_max", nil)), pyNum(suspects[j].GetOr("z_max", nil))
		if zi != zj {
			return zi > zj
		}
		return intOf(suspects[i].GetOr("matches", nil)) > intOf(suspects[j].GetOr("matches", nil))
	})

	type labelRow struct {
		d       *pyval.Dict
		sortKey string
		updated float64
	}
	var labelRows []labelRow
	labelCounts := pyval.NewDict()
	for _, sid := range labels.Keys() {
		infoV, _ := labels.Get(sid)
		info, _ := infoV.(*pyval.Dict)
		if info == nil {
			info = pyval.NewDict()
		}
		agg := players[sid]
		var name any
		if agg != nil && pyval.Truthy(agg.name) {
			name = agg.name
		} else if nm := info.GetOr("name", nil); pyval.Truthy(nm) {
			name = nm
		} else {
			name = sid
		}
		lbl := info.GetOr("label", nil)
		updated := info.GetOr("updated", int64(0))
		matches := 0
		if agg != nil {
			matches = len(agg.matches)
		}
		key := "~"
		if pyval.Truthy(lbl) {
			key = pyval.Str(lbl)
		}
		up := 0.0
		if pyval.Truthy(updated) {
			up = pyNum(updated)
		}
		labelRows = append(labelRows, labelRow{pyval.NewDict("steam_id", sid, "name", name, "label", lbl,
			"updated", updated, "matches", matches), key, up})
	}
	sort.SliceStable(labelRows, func(i, j int) bool {
		if labelRows[i].sortKey != labelRows[j].sortKey {
			return labelRows[i].sortKey < labelRows[j].sortKey
		}
		return labelRows[i].updated > labelRows[j].updated
	})
	labelsOut := make([]any, len(labelRows))
	for i, lr := range labelRows {
		labelsOut[i] = lr.d
		k := pyval.Str(lr.d.GetOr("label", nil))
		labelCounts.Set(k, intOf(labelCounts.GetOr(k, int64(0)))+1)
	}

	cleanKeys, clean := owBaselinePool(filepath.Join(s.cfg.AnalysisDataDir, "baselines.json"))
	_, cheat := owBaselinePool(filepath.Join(s.cfg.AnalysisDataDir, "cheater_baselines.json"))
	type bandRow struct {
		d       *pyval.Dict
		samples int
	}
	var bands []bandRow
	for _, b := range cleanKeys {
		v := clean[b]
		bands = append(bands, bandRow{pyval.NewDict("band", b, "label", owBandLabel(b), "tier", owBandTier(b),
			"samples", v.samples, "players", len(v.players), "matches", len(v.matches),
			"thin", v.samples < owMinBaseline), v.samples})
	}
	sort.SliceStable(bands, func(i, j int) bool { return bands[i].samples > bands[j].samples })
	bandsOut := make([]any, len(bands))
	for i, b := range bands {
		bandsOut[i] = b.d
	}
	cheatPlayers := map[string]bool{}
	cheatSamples := 0
	for _, v := range cheat {
		for p := range v.players {
			cheatPlayers[p] = true
		}
		cheatSamples = max(cheatSamples, v.samples)
	}
	total := len(s.listMatchFiles())
	rawStems := map[string]bool{}
	for _, f := range readDirNamesOrNil(s.cfg.OverwatchRawDir) {
		switch {
		case strings.HasSuffix(f, ".json.br"):
			rawStems[strings.TrimSuffix(f, ".json.br")] = true
		case strings.HasSuffix(f, ".json"):
			rawStems[strings.TrimSuffix(f, ".json")] = true
		}
	}
	suspectsOut := make([]any, len(suspects))
	for i, sp := range suspects {
		suspectsOut[i] = sp
	}
	proList := sortedKeys(proMatches)
	suspiciousN := labelCounts.GetOr("suspicious", int64(0))
	cleanN := labelCounts.GetOr("clean", int64(0))
	byIDDict := pyval.NewDict()
	for _, sid := range order {
		byIDDict.Set(sid, byID[sid])
	}
	return pyval.NewDict(
		"suspects", suspectsOut,
		"by_id", byIDDict,
		"labels", labelsOut,
		"label_counts", labelCounts,
		"pro_matches", proList,
		"baseline", pyval.NewDict(
			"bands", bandsOut,
			"min_baseline", owMinBaseline,
			"cheat_players", len(cheatPlayers),
			"cheat_samples", cheatSamples,
			"suspicious_labeled", suspiciousN,
			"clean_labeled", cleanN,
		),
		"coverage", pyval.NewDict(
			"total", total,
			"analyzed", len(analyzed),
			"raw_only", max(0, len(rawStems)-len(analyzed)),
			"unanalyzed", max(0, total-len(analyzed)),
		),
	), byID
}

func pyAddNum(a, b any) any {
	ai, aInt := pyval.AsInt(a)
	bi, bInt := pyval.AsInt(b)
	if aInt && bInt {
		return ai + bi
	}
	return pyNum(a) + pyNum(b)
}

func (s *Server) owDashboardCached() (*pyval.Dict, map[string]*pyval.Dict) {
	key := s.owDashboardFingerprint()
	s.owDashMu.Lock()
	defer s.owDashMu.Unlock()
	if !s.owDash.valid || s.owDash.key != key {
		data, byID := s.owDashboardBuild()
		s.owDash = owDashCache{key: key, valid: true, data: data, byID: byID}
	}
	return s.owDash.data, s.owDash.byID
}

// GET /overwatch/dashboard
func (s *Server) handleOverwatchDashboard(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	dash, _ := s.owDashboardCached()
	s.render(w, r, "overwatch.html", map[string]any{"dash": dash, "nav_active": "overwatch"})
}

// GET /overwatch/dashboard/player?steam_id=
func (s *Server) handleOverwatchDashboardPlayer(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sid, _ := arg(r, "steam_id")
	_, byID := s.owDashboardCached()
	row, ok := byID[sid]
	if !ok || !pyval.Truthy(row) {
		s.jsonError(w, http.StatusNotFound, "not found")
		return
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "player", row))
}
