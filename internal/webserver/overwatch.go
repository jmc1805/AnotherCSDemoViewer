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
	"github.com/cs2viewer/demoinfocs/internal/jsonio"
	"github.com/cs2viewer/demoinfocs/internal/procutil"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// overwatchLabels converts labels.json into the analysis package's shape.
func (s *Server) overwatchLabels(labels *pyval.Dict) map[string]overwatch.LabelInfo {
	out := map[string]overwatch.LabelInfo{}
	for _, sid := range labels.Keys() {
		v, _ := labels.Get(sid)
		if d, ok := v.(*pyval.Dict); ok {
			l, _ := d.GetOr("label", nil).(string)
			out[sid] = overwatch.LabelInfo{Label: l}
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

// demoPathFor is `demo_map.get(match)` joined into demos/, "" when unknown
// or missing on disk.
func (s *Server) demoPathFor(match string) string {
	v, _ := s.loadDemoMap().Get(match)
	if !pyval.Truthy(v) {
		return ""
	}
	p := filepath.Join(s.cfg.DemosDir, pyval.Str(v))
	if !isRegularFile(p) {
		return ""
	}
	return p
}

// runOverwatchExtractor runs the 2nd-pass extractor into overwatch_raw/ and
// compresses its output - the shared body of /overwatch and the post-upload
// background hook.
func (s *Server) runOverwatchExtractor(matchID, demoPath string) error {
	rawPath := filepath.Join(s.cfg.OverwatchRawDir, matchID+".json")
	if err := os.MkdirAll(s.cfg.OverwatchRawDir, 0o755); err != nil {
		return err
	}
	tmpRaw := rawPath + ".tmp"
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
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
		if err := s.runOverwatchExtractor(matchID, demo); err != nil {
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
		moments, _ := p.GetOr("moments", []any{}).([]any)
		for _, mv := range moments {
			m, ok := mv.(*pyval.Dict)
			if !ok {
				continue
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
		cache := filepath.Join(s.cfg.ProcessedDir, strings.TrimSuffix(match, ".json")+".overwatch.json")
		if isRegularFile(cache) {
			_ = os.Remove(cache)
		}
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
	if cache := filepath.Join(s.cfg.ProcessedDir, matchID+".overwatch.json"); isRegularFile(cache) {
		_ = os.Remove(cache)
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "match", matchID, "is_pro_match", isPro))
}

// ── Overwatch dashboard ──────────────────────────────────────────────────
//
// A pure reader of the per-match .overwatch.json caches: it never runs an
// analysis. Everything here works on the caches as JSON values (pyval), the
// way app.py reads them, so a cache written by either server reads the
// same.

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
				parts = append(parts, name+"\x00"+itoa64(info.ModTime().Unix()))
			}
		}
	}
	for _, p := range []string{s.labelsPath(), s.proMatchesPath(),
		filepath.Join(s.cfg.AnalysisDataDir, "baselines.json"),
		filepath.Join(s.cfg.AnalysisDataDir, "cheater_baselines.json")} {
		mt := int64(0)
		if info, err := os.Stat(p); err == nil {
			mt = info.ModTime().Unix()
		}
		parts = append(parts, filepath.Base(p)+"\x00"+itoa64(mt))
	}
	parts = append(parts, "__total__\x00"+itoa64(int64(len(s.listMatchFiles()))))
	sort.Strings(parts)
	return strings.Join(parts, "\x01")
}

// pyRound2 is Python's round(v, 2) that keeps an int an int.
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
	// featSeen counts, per feature, the matches where it was scorable at all -
	// the denominator persistence is judged against.
	featSeen map[string]int64
}

// owFlagP is overwatch.FlagP: a feature is "flagged" in a match when its
// p-value is at or below it (a cache written before Schema 6 has no p, and
// falls back to the old >=99th-percentile test).
const owFlagP = overwatch.FlagP

// owPersistP is the false-positive rate the persistence rule is held to:
// the chance that a clean player shows SOME feature flagged this often.
const owPersistP = 0.05

// binomTail is P(X >= k) for X ~ Binomial(n, p).
func binomTail(k, n int64, p float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n {
		return 0
	}
	// Sum the lower part and subtract: n is a match count, so tiny.
	lower := 0.0
	logC := 0.0 // log C(n, i)
	for i := int64(0); i < k; i++ {
		if i > 0 {
			logC += math.Log(float64(n-i+1)) - math.Log(float64(i))
		}
		lower += math.Exp(logC + float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
	}
	return math.Max(0, 1-lower)
}

func (s *Server) owDashboardBuild() (*pyval.Dict, map[string]*pyval.Dict) {
	labels := s.loadLabels()
	proMatches := s.loadProMatches()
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
						}
						a.featSeen[pyval.Str(feat.GetOr("key", ""))]++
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
		type pers struct {
			d *pyval.Dict
			n int64
		}
		var persistent []pers
		onceCount := int64(0)
		// Persistence is judged, not counted. A feature flagged at FlagP in k
		// of the m matches where it was measured has binomial tail
		// P(X >= k | m, FlagP), and the player was eligible to persist on
		// len(featSeen) features, so that tail is Sidak-corrected before it is
		// compared with owPersistP. The old rule ("the same feature >=99th in
		// >=2 matches") fired for about a third of regular clean players
		// over 20 matches purely by chance.
		//
		// Still an assumption, stated: a clean player's matches are treated as
		// independent draws. A stable STYLE (an AWPer's flicks) is not, and
		// persists legitimately - which is why this ranks review, not guilt.
		nFeat := len(a.featSeen)
		for _, k := range a.feat99.keys {
			v := a.feat99.m[k]
			nn := intOf(v.GetOr("n", nil))
			seen := a.featSeen[k]
			if seen < nn {
				seen = nn
			}
			pPers := 1 - math.Pow(1-binomTail(nn, seen, owFlagP), float64(max(nFeat, 1)))
			if nn >= 2 && pPers <= owPersistP {
				persistent = append(persistent, pers{pyval.NewDict("key", k, "label", v.GetOr("label", nil), "n", nn,
					"of", seen, "p", pyval.Round(pPers, 4),
					"pooled", v.GetOr("pooled", nil)), nn})
			}
			if nn == 1 {
				onceCount++
			}
		}
		sort.SliceStable(persistent, func(i, j int) bool { return persistent[i].n > persistent[j].n })
		persOut := make([]any, len(persistent))
		persSum := int64(0)
		for i, p := range persistent {
			persOut[i] = p.d
			persSum += p.n
		}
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
			base := persSum*100 + nHigh*25 + nElev*5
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
			"flags99_once", onceCount,
			"label", label,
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
