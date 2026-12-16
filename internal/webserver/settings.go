package webserver

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/assets"
	"github.com/cs2viewer/demoinfocs/internal/cliprecord"
	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

func (s *Server) source2ViewerCLIPath() string {
	return filepath.Join(s.cfg.AnalysisDataDir, "source2viewer_cli")
}

// assetsInventory is the image count per kind on disk.
func (s *Server) assetsInventory() *pyval.Dict {
	kinds := pyval.NewDict()
	total := int64(0)
	for _, kind := range paths.AssetKinds {
		dir := filepath.Join(s.cfg.AssetsDir, kind)
		n := int64(0)
		for _, f := range readDirNamesOrNil(dir) {
			if !strings.HasPrefix(f, ".") && isRegularFileOrLink(filepath.Join(dir, f)) {
				n++
			}
		}
		kinds.Set(kind, n)
		total += n
	}
	return pyval.NewDict("present", s.cfg.AssetsPresent(), "kinds", kinds, "total", total)
}

func isRegularFileOrLink(p string) bool {
	info, err := os.Stat(p) // os.path.isfile follows symlinks
	return err == nil && info.Mode().IsRegular()
}

// zonesInventory is the map-zone status for Settings: which maps have zone
// data, which are calibrated, and which calibrated maps are missing zones.
func (s *Server) zonesInventory() *pyval.Dict {
	calibrated := assets.CalibratedMaps(s.cfg)
	extracted := assets.ExtractedMaps(s.cfg)
	have := map[string]bool{}
	for _, e := range extracted {
		have[e] = true
	}
	missing := []string{}
	for _, c := range calibrated {
		if !have[c] {
			missing = append(missing, c)
		}
	}
	return pyval.NewDict("present", len(extracted) > 0, "extracted", stringsToAny(extracted),
		"calibrated", stringsToAny(nilToEmpty(calibrated)), "missing", stringsToAny(missing))
}

func nilToEmpty(ss []string) []string {
	if ss == nil {
		return []string{}
	}
	return ss
}

func optString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optIntAny(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// GET /settings
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	files := s.listMatchFiles()
	total := int64(0)
	for _, f := range files {
		if real := s.matchPath(f); real != "" {
			if info, err := os.Stat(real); err == nil {
				total += info.Size()
			}
		}
	}
	info := pyval.NewDict(
		"version", Version,
		"data_dir", s.cfg.DataDir,
		"match_count", len(files),
		"total_bytes", total,
		"overwatch_bin", isRegularFile(s.cfg.OverwatchBin),
		"parser_bin", isRegularFile(s.cfg.ParserBin),
		"can_quit", s.quit != nil,
	)
	cs, err := cliprecord.LoadSettings(s.cfg)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	presets := []any{}
	custom := cs.ClipWidth != nil && *cs.ClipWidth != 0
	for _, p := range cliprecord.ClipResolutionPresets {
		var wv, hv, mb any
		if p.Width != 0 {
			wv, hv = p.Width, p.Height
			mb = int64(pyval.RoundInt(float64(cliprecord.FrameBytesPerSecond(p.Width, p.Height)) / 1e6))
		}
		presets = append(presets, pyval.NewDict("label", p.Label, "width", wv, "height", hv, "mb_per_second", mb))
		if custom && cs.ClipHeight != nil && p.Width == *cs.ClipWidth && p.Height == *cs.ClipHeight {
			custom = false
		}
	}
	clip := pyval.NewDict(
		"cs2_game_dir", optString(cs.CS2GameDir),
		"hlae_path", cs.HLAEPath,
		"ffmpeg_path", cs.FFmpegPath,
		"vac_risk_ack", cs.VACRiskAck,
		"clip_width", optIntAny(cs.ClipWidth),
		"clip_height", optIntAny(cs.ClipHeight),
		"clip_hud", cs.ClipHUD,
		"clip_crosshair", cs.ClipCrosshair,
		"ready", cliprecord.SettingsReady(cs),
		"resolution_presets", presets,
		"resolution_is_custom", custom,
	)
	var s2v any
	if v := loadTextSetting(s.source2ViewerCLIPath()); v != "" {
		s2v = v
	}
	kinds := make([]any, len(paths.AssetKinds))
	for i, k := range paths.AssetKinds {
		kinds[i] = k
	}
	s.render(w, r, "settings.html", map[string]any{
		"info":              info,
		"clip_settings":     clip,
		"assets":            s.assetsInventory(),
		"zones":             s.zonesInventory(),
		"clip_risk_notice":  cliprecord.RiskNotice,
		"source2viewer_cli": s2v,
		"cs2_game_dir":      optString(cs.CS2GameDir),
		"asset_kinds":       kinds,
		"nav_active":        "settings",
	})
}

// bodyText is body[key] as text, trimmed; "" when absent or falsy.
func bodyText(body *pyval.Dict, key string) string {
	v := body.GetOr(key, nil)
	if !pyval.Truthy(v) {
		return ""
	}
	return strings.TrimSpace(pyval.Str(v))
}

// POST /settings/cs2-game-dir
func (s *Server) handleSettingsCS2GameDir(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	var value string
	if pyval.Truthy(body.GetOr("autodetect", nil)) {
		value = cliprecord.LoadCS2GameDir(s.cfg)
		if value == "" {
			value = cliprecord.AutodetectCS2GameDir()
		}
	} else {
		value = bodyText(body, "cs2_game_dir")
	}
	if err := cliprecord.SaveCS2GameDir(s.cfg, value); err != nil {
		s.fail(w, r, err)
		return
	}
	var v any
	if value != "" {
		v = value
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "cs2_game_dir", v,
		"cs2_found", value != "" && cliprecord.CS2Installed(value)))
}

// POST /settings/clip-paths
func (s *Server) handleSettingsClipPaths(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	width, height := cliprecord.NormalizeResolution(body.GetOr("clip_width", nil), body.GetOr("clip_height", nil))
	hlae, ffmpeg := bodyText(body, "hlae_path"), bodyText(body, "ffmpeg_path")
	ack := pyval.Truthy(body.GetOr("vac_risk_ack", nil))
	hud := pyval.Truthy(body.GetOr("clip_hud", nil))
	crosshair := pyval.Truthy(body.GetOr("clip_crosshair", true))
	if err := cliprecord.SaveSettings(s.cfg, hlae, ffmpeg, ack, optIntAny(width), optIntAny(height), hud, crosshair); err != nil {
		s.fail(w, r, err)
		return
	}
	gameDir := cliprecord.LoadCS2GameDir(s.cfg)
	merged := &cliprecord.Settings{VACRiskAck: ack, ClipWidth: width, ClipHeight: height, ClipHUD: hud, ClipCrosshair: crosshair}
	var hlaeV, ffV, gameV any
	if hlae != "" {
		hlaeV, merged.HLAEPath = hlae, hlae
	}
	if ffmpeg != "" {
		ffV, merged.FFmpegPath = ffmpeg, ffmpeg
	}
	if gameDir != "" {
		gameV, merged.CS2GameDir = gameDir, &gameDir
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict(
		"ok", true,
		"hlae_path", hlaeV, "ffmpeg_path", ffV, "vac_risk_ack", ack,
		"clip_width", optIntAny(width), "clip_height", optIntAny(height),
		"clip_hud", hud, "clip_crosshair", crosshair,
		"cs2_game_dir", gameV, "ready", cliprecord.SettingsReady(merged),
	))
}

// POST /settings/source2viewer-path
func (s *Server) handleSettingsSource2Viewer(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	body, ok := jsonBody(r)
	if !ok {
		s.fail(w, r, errNotAnObject)
		return
	}
	value := bodyText(body, "source2viewer_cli")
	if value != "" && !assets.IsSource2ViewerCLIName(value) {
		s.jsonError(w, http.StatusBadRequest, "That is not Source2Viewer-CLI: pick the Source2Viewer-CLI executable itself.")
		return
	}
	if err := s.saveTextSetting(s.source2ViewerCLIPath(), value); err != nil {
		s.fail(w, r, err)
		return
	}
	var v any
	if value != "" {
		v = value
	}
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true, "source2viewer_cli", v))
}

// POST /delete/<filename> - a match, its chunks, caches and demo-map entry.
// Answers the bare {'error': ...} shape (no 'ok' key), which the page reads.
func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request, p map[string]string) {
	filename := pyBasename(p["filename"])
	if !strings.HasSuffix(filename, ".json") {
		s.writeJSON(w, http.StatusBadRequest, pyval.NewDict("error", "invalid filename"))
		return
	}
	base := filepath.Join(s.cfg.ProcessedDir, filename)
	found := false
	for _, cand := range []string{base, base + ".br"} {
		if isRegularFile(cand) {
			if err := os.Remove(cand); err != nil {
				s.fail(w, r, err)
				return
			}
			found = true
		}
	}
	if !found {
		s.writeJSON(w, http.StatusNotFound, pyval.NewDict("error", "not found"))
		return
	}
	stem := strings.TrimSuffix(filename, ".json")
	if dir := filepath.Join(s.cfg.ChunksDir, stem); isDir(dir) {
		if err := os.RemoveAll(dir); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	cands := []string{
		filepath.Join(s.cfg.OverwatchRawDir, stem+".json"),
		filepath.Join(s.cfg.OverwatchRawDir, stem+".json.br"),
	}
	for _, k := range CacheKinds { // every derived cache, plain or compressed
		p := filepath.Join(s.cfg.ProcessedDir, stem+k.Suffix)
		cands = append(cands, p, p+".br")
	}
	for _, cand := range cands {
		if isRegularFile(cand) {
			_ = os.Remove(cand)
		}
	}
	s.demoMapLock.Lock()
	demoMap := s.loadDemoMap()
	if v, ok := demoMap.Get(filename); ok && v != nil {
		demoMap.Delete(filename)
		if err := s.saveDemoMap(demoMap); err != nil {
			s.demoMapLock.Unlock()
			s.fail(w, r, err)
			return
		}
	}
	s.demoMapLock.Unlock()
	s.matchMetaLock.Lock()
	meta := s.loadMatchMeta()
	if v, ok := meta.Get(filename); ok && v != nil {
		meta.Delete(filename)
		_ = s.saveMatchMeta(meta)
	}
	s.matchMetaLock.Unlock()
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true))
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// registerRoutes is the route table. Order matters where rules overlap:
// static segments are registered before variables, so they win.
func (s *Server) registerRoutes() {
	// Upload / process
	s.handle("POST", "/process", s.handleProcess)
	s.handle("GET", "/process/status/{job_id}", s.handleProcessStatus)
	// Match list / meta
	s.handle("GET", "/", s.handleIndex)
	s.handle("GET", "/matches/summary", s.handleMatchesSummary)
	s.handle("POST", "/matches/{match_id}/meta", s.handleMatchesMeta)
	// Players
	s.handle("GET", "/players", s.handlePlayers)
	s.handle("GET", "/players/{name...}", s.handlePlayerPage)
	// Highlights
	s.handle("GET", "/match/highlights", s.handleMatchHighlights)
	// Pages
	s.handle("GET", "/viewer", s.handleViewer)
	s.handle("GET", "/match", s.handleMatchPage)
	s.handle("GET", "/multi", s.handleMulti)
	// Analyser
	s.handle("GET", "/analyser/fields", s.handleAnalyserFields)
	s.handle("GET POST", "/analyser/query", s.handleAnalyserQuery)
	// Data / chunks
	s.handle("GET", "/data/slim/{filename}", s.handleDataSlim)
	s.handle("GET", "/data/{filename}", s.handleData)
	s.handle("GET", "/chunks/{match_id}/{filename}", s.handleChunk)
	// Radar / assets / static
	s.handle("GET", "/radar/{name}.png", s.handleRadar)
	s.handle("GET", "/assets/{filename...}", s.handleAsset)
	s.handle("GET", "/static/{filename...}", s.handleStatic)
	// Overwatch
	s.handle("GET", "/overwatch", s.handleOverwatch)
	s.handle("POST", "/overwatch/label", s.handleOverwatchLabel)
	s.handle("POST", "/overwatch/match-label", s.handleOverwatchMatchLabel)
	s.handle("POST", "/overwatch/moment-verdict", s.handleMomentVerdict)
	s.handle("GET", "/overwatch/moment-verdicts", s.handleMomentVerdictReport)
	s.handle("GET", "/overwatch/dashboard", s.handleOverwatchDashboard)
	s.handle("GET", "/overwatch/dashboard/player", s.handleOverwatchDashboardPlayer)
	s.handle("GET", "/overwatch/baselines", s.handleBaselineInventory)
	s.handle("POST", "/overwatch/clear-baselines", s.handleClearBaselines)
	s.handle("GET", "/overwatch/clear-baselines/status/{job_id}", s.handleJobStatus(s.baselineJobs))
	s.handle("GET", "/overwatch/bans", s.handleBanStatus)
	s.handle("POST", "/overwatch/bans/key", s.handleBanKey)
	s.handle("POST", "/overwatch/bans/check", s.handleBanCheck)
	// Utility rating
	s.handle("GET", "/utility-rating", s.handleUtilityRating)
	// Clips / watch
	s.handle("POST", "/clip/record", s.handleClipRecord)
	s.handle("GET", "/clip/status/{job_id}", s.handleClipStatus)
	s.handle("POST", "/demo/watch", s.handleDemoWatch)
	s.handle("GET", "/demo/watch/status/{job_id}", s.handleDemoWatchStatus)
	// Saved custom clips - registered before /clips/{match_id}/{filename}
	// (dispatch is in registration order), though the segment counts differ.
	s.handle("GET", "/clips/custom", s.handleCustomClips)
	s.handle("POST", "/clips/custom", s.handleCustomClipSave)
	s.handle("POST", "/clips/custom/delete", s.handleCustomClipDelete)
	// Recorded clip files (list + delete) - same ordering rule.
	s.handle("GET", "/clips/recorded", s.handleRecordedClips)
	s.handle("POST", "/clips/recorded/delete", s.handleRecordedClipsDelete)
	s.handle("GET", "/clips/{match_id}/{filename}", s.handleClip)
	// Callout regions for the browser (Multi Match Analyser).
	s.handle("GET", "/map-zones", s.handleMapZones)
	// Original demo files (Settings: Demo Files card).
	s.handle("GET", "/demos/files", s.handleDemoFiles)
	s.handle("POST", "/demos/files/delete", s.handleDemoFilesDelete)
	s.handle("POST", "/demos/files/keep", s.handleDemoFilesKeep)
	// The Media page (recorded clips + demo files).
	s.handle("GET", "/media", s.handleMedia)
	// Settings
	s.handle("GET", "/settings", s.handleSettings)
	s.handle("POST", "/settings/cs2-game-dir", s.handleSettingsCS2GameDir)
	if s.quit != nil {
		s.handle("POST", "/app/quit", s.handleQuit)
	}
	s.handle("POST", "/settings/clip-paths", s.handleSettingsClipPaths)
	s.handle("POST", "/settings/source2viewer-path", s.handleSettingsSource2Viewer)
	s.handle("POST", "/settings/extract-assets", s.handleExtractAssets)
	s.handle("GET", "/settings/extract-assets/status/{job_id}", s.handleJobStatus(s.assetJobs))
	s.handle("POST", "/settings/extract-zones", s.handleExtractZones)
	s.handle("GET", "/settings/extract-zones/status/{job_id}", s.handleJobStatus(s.zoneJobs))
	s.handle("POST", "/settings/import-assets", s.handleImportAssets)
	// Deletion
	s.handle("POST", "/delete/{filename}", s.handleDelete)
	// Player highlights last: /player/<path:name>/highlights has a variable
	// before a literal, so it cannot shadow anything registered above.
	s.handle("GET", "/player/{name}/highlights", s.handlePlayerHighlights)
	s.handle("GET", "/player/{name...}", s.playerHighlightsPath)
}

// playerHighlightsPath matches /player/<path:name>/highlights for names that
// themselves contain "/".
func (s *Server) playerHighlightsPath(w http.ResponseWriter, r *http.Request, p map[string]string) {
	rest := p["name"]
	if !strings.HasSuffix(rest, "/highlights") || rest == "/highlights" {
		writeNotFound(w)
		return
	}
	s.handlePlayerHighlights(w, r, map[string]string{"name": strings.TrimSuffix(rest, "/highlights")})
}

// GET /viewer
func (s *Server) handleViewer(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	s.render(w, r, "index.html", map[string]any{"match_file": argOrNone(r, "match"), "nav_active": "viewer"})
}

// GET /match
func (s *Server) handleMatchPage(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	s.render(w, r, "match.html", map[string]any{"match_file": argOrNone(r, "match"), "nav_active": "match"})
}

// argOrNone is the query parameter's first value, or nil when absent.
func argOrNone(r *http.Request, name string) any {
	if v, ok := arg(r, name); ok {
		return v
	}
	return nil
}

// handleQuit is POST /app/quit, registered only when Options.Quit is set. It
// answers first and stops after, so the page sees its "ok" rather than a
// dropped connection.
func (s *Server) handleQuit(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	s.writeJSON(w, http.StatusOK, pyval.NewDict("ok", true))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.logger.Printf("stop requested from the Settings page")
	go s.quit()
}
