package webserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/cs2viewer/demoinfocs/internal/maps"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// windowsDeviceNames is werkzeug's _windows_device_files.
var windowsDeviceNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"COM¹": true, "COM²": true, "COM³": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	"LPT¹": true, "LPT²": true, "LPT³": true,
}

// safeJoin is werkzeug.security.safe_join(directory, untrusted): "" when
// the untrusted part could escape the directory. It is the whole
// path-traversal defence of /assets/ and /static/.
func safeJoin(directory, untrusted string) string {
	if untrusted == "" {
		return directory
	}
	part := path.Clean(untrusted)
	if strings.HasPrefix(untrusted, "//") && !strings.HasPrefix(untrusted, "///") {
		part = "/" + part // posixpath.normpath keeps exactly two leading slashes
	}
	if filepath.IsAbs(part) || strings.HasPrefix(part, "/") || part == ".." || strings.HasPrefix(part, "../") {
		return ""
	}
	if isWindows {
		if strings.Contains(part, `\`) {
			return ""
		}
		for _, p := range strings.Split(part, "/") {
			stem, _, _ := strings.Cut(p, ".")
			if windowsDeviceNames[strings.ToUpper(strings.TrimSpace(stem))] {
				return ""
			}
		}
	}
	return filepath.Join(directory, filepath.FromSlash(part))
}

func contentTypeFor(name string) string {
	if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// sendFromDirectory is flask.send_from_directory: 404 for anything that is
// not a regular file inside directory, else the file with conditional and
// range support.
func sendFromDirectory(w http.ResponseWriter, r *http.Request, directory, name string) {
	p := safeJoin(directory, name)
	if p == "" {
		writeNotFound(w)
		return
	}
	sendFile(w, r, p, contentTypeFor(p))
}

func sendFile(w http.ResponseWriter, r *http.Request, p, contentType string) {
	f, err := os.Open(p)
	if err != nil {
		writeNotFound(w)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeNotFound(w)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// acceptsBrotli is `'br' in request.accept_encodings`. Werkzeug's Accept
// containment ignores the quality value (so "br;q=0" counts) and "*"
// matches anything; both are reproduced rather than "fixed".
func acceptsBrotli(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, item := range strings.Split(header, ",") {
			tok := strings.ToLower(strings.TrimSpace(strings.SplitN(item, ";", 2)[0]))
			if tok == "br" || tok == "*" {
				return true
			}
		}
	}
	return false
}

// serveBr is _serve_br(): the stored brotli bytes with Content-Encoding: br
// when the client advertises brotli (browsers only do on secure origins -
// localhost qualifies, plain-HTTP LAN does not), otherwise decompressed.
func (s *Server) serveBr(w http.ResponseWriter, r *http.Request, directory, brName, mimetype string) {
	full := filepath.Join(directory, brName)
	if acceptsBrotli(r) {
		p := safeJoin(directory, brName)
		info, err := os.Stat(p)
		if p == "" || err != nil || !info.Mode().IsRegular() {
			writeNotFound(w)
			return
		}
		w.Header().Set("Content-Encoding", "br")
		w.Header().Set("Vary", "Accept-Encoding")
		sendFile(w, r, p, mimetype)
		return
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		// open() raising outside send_from_directory is an uncaught 500 in
		// app.py, not a 404 - kept.
		s.fail(w, r, err)
		return
	}
	payload, err := io.ReadAll(brotli.NewReader(bytes.NewReader(raw)))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", mimetype)
	w.Header().Set("Vary", "Accept-Encoding")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// GET /data/<filename> - a match document by its logical <id>.json name.
func (s *Server) handleData(w http.ResponseWriter, r *http.Request, p map[string]string) {
	filename := pyBasename(p["filename"])
	if isRegularFile(filepath.Join(s.cfg.ProcessedDir, filename)) {
		sendFromDirectory(w, r, s.cfg.ProcessedDir, filename)
		return
	}
	if strings.HasSuffix(filename, ".json") && isRegularFile(filepath.Join(s.cfg.ProcessedDir, filename+".br")) {
		s.serveBr(w, r, s.cfg.ProcessedDir, filename+".br", "application/json")
		return
	}
	writeNotFound(w)
}

// slimMatchPath is _slim_match_path(): build (once) and return the
// .slim.json.br for a match - the document without grenades[], ~95% of it -
// or "" when the match does not exist.
func (s *Server) slimMatchPath(filename string) (string, error) {
	src := s.matchPath(filename)
	if src == "" {
		return "", nil
	}
	dst := filepath.Join(s.cfg.ProcessedDir, strings.TrimSuffix(filename, ".json")+".slim.json.br")
	if di, err := os.Stat(dst); err == nil {
		if si, err := os.Stat(src); err == nil && !di.ModTime().Before(si.ModTime()) {
			return dst, nil
		}
	}
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var r io.Reader = bufio.NewReaderSize(f, 1<<20)
	if strings.HasSuffix(src, ".br") {
		r = brotli.NewReader(r)
	}
	// SLIM_OMIT_KEYS, dropped while streaming, and written the way
	// jsonio.dump_br's json.dumps writes the rest.
	err = writeBrotliAtomic(dst, func(w *bufio.Writer) error {
		dec := json.NewDecoder(r)
		dec.UseNumber()
		return pyval.ReencodeObject(dec, w, map[string]bool{"grenades": true}, nil)
	})
	if err != nil {
		return "", err
	}
	return dst, nil
}

// GET /data/slim/<filename>
func (s *Server) handleDataSlim(w http.ResponseWriter, r *http.Request, p map[string]string) {
	filename := pyBasename(p["filename"])
	if !strings.HasSuffix(filename, ".json") {
		writeNotFound(w)
		return
	}
	dst, err := s.slimMatchPath(filename)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if dst == "" {
		writeNotFound(w)
		return
	}
	s.serveBr(w, r, s.cfg.ProcessedDir, filepath.Base(dst), "application/json")
}

// GET /chunks/<match_id>/<filename> - one v2 tick chunk, from data/chunks
// through its own route (never /static/), which is what let the chunks move
// out of the source tree with no frontend change.
func (s *Server) handleChunk(w http.ResponseWriter, r *http.Request, p map[string]string) {
	dir, ok := subdirOf(s.cfg.ChunksDir, p["match_id"])
	if !ok {
		writeNotFound(w)
		return
	}
	filename := pyBasename(p["filename"])
	if strings.HasSuffix(filename, ".br") {
		s.serveBr(w, r, dir, filename, "application/octet-stream")
		return
	}
	sendFromDirectory(w, r, dir, filename)
}

// GET /radar/<name>.png - Valve's <map>_radar_psd.png under the canonical
// name every caller asks for.
func (s *Server) handleRadar(w http.ResponseWriter, r *http.Request, p map[string]string) {
	for _, filename := range maps.RadarFilenames(pyBasename(p["name"])) {
		if isRegularFile(filepath.Join(s.cfg.MapImgDir, filename)) {
			sendFromDirectory(w, r, s.cfg.MapImgDir, filename)
			return
		}
	}
	writeNotFound(w)
}

// GET /assets/<path:filename> - its own route, not /static/: the frozen
// build writes assets under the user's data dir.
func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request, p map[string]string) {
	sendFromDirectory(w, r, s.cfg.AssetsDir, p["filename"])
}

// GET /static/<path:filename> - Flask's built-in static route.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request, p map[string]string) {
	sendFromDirectory(w, r, s.cfg.StaticDir, p["filename"])
}

// GET /clips/<match_id>/<filename>
func (s *Server) handleClip(w http.ResponseWriter, r *http.Request, p map[string]string) {
	dir, ok := subdirOf(s.cfg.ClipsDir, p["match_id"])
	if !ok {
		writeNotFound(w)
		return
	}
	sendFromDirectory(w, r, dir, pyBasename(p["filename"]))
}

// subdirOf is the per-match folder a URL segment names under root. The
// segment is reduced to its last path component, and "." / ".." are refused:
// filepath.Join(root, "..") is root's PARENT - the data folder itself - and
// sendFromDirectory only guards the file name, so /clips/../demo_map.json
// would otherwise serve any file sitting directly in the data folder.
func subdirOf(root, segment string) (string, bool) {
	seg := pyBasename(segment)
	if seg == "" || seg == "." || seg == ".." {
		return "", false
	}
	return filepath.Join(root, seg), true
}
