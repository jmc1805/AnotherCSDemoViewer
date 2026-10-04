package webserver

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guardedServer is a test server with the Host check ON (newTestServer turns
// it off, since httptest requests carry Host "example.com").
func guardedServer(t *testing.T) *Server {
	s := newTestServer(t)
	s.trustAnyHost = false
	return s
}

func send(s *Server, method, target, host string, headers map[string]string) int {
	req := httptest.NewRequest(method, target, strings.NewReader(""))
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code
}

// A plain HTML form on any website can POST here without a CORS preflight.
// The match must survive it.
func TestCrossSiteFormCannotDeleteAMatch(t *testing.T) {
	s := guardedServer(t)
	if err := os.WriteFile(filepath.Join(s.cfg.ProcessedDir, "m1.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]map[string]string{
		"Origin of another site":   {"Origin": "https://evil.example"},
		"sandboxed page":           {"Origin": "null"},
		"no Origin, cross-site":    {"Sec-Fetch-Site": "cross-site"},
		"another port on loopback": {"Origin": "http://127.0.0.1:9999"},
	} {
		if code := send(s, "POST", "/delete/m1.json", "127.0.0.1:8000", h); code != 403 {
			t.Errorf("%s: %d, want 403", name, code)
		}
	}
	if _, err := os.Stat(filepath.Join(s.cfg.ProcessedDir, "m1.json")); err != nil {
		t.Fatalf("the match was deleted by a cross-site request: %v", err)
	}
	// The app's own page, and a tool with no browser headers, may delete it.
	if code := send(s, "POST", "/delete/m1.json", "127.0.0.1:8000",
		map[string]string{"Origin": "http://127.0.0.1:8000", "Sec-Fetch-Site": "same-origin"}); code != 200 {
		t.Fatalf("same-origin delete: %d, want 200", code)
	}
}

func TestToolsWithoutBrowserHeadersAreAllowed(t *testing.T) {
	s := guardedServer(t)
	if code := send(s, "POST", "/delete/nope.json", "localhost:8000", nil); code != 404 {
		t.Errorf("curl-style POST: %d, want 404 (reached the handler)", code)
	}
}

// DNS rebinding: a hostile domain re-pointed at 127.0.0.1 makes the browser
// treat this server as same-origin with that domain. The Host gives it away.
func TestRebindingHostIsRefused(t *testing.T) {
	s := guardedServer(t)
	cases := map[string]int{
		"attacker.example:8000": 403,
		"127.0.0.1:8000":        200,
		"localhost:8000":        200,
		"[::1]:8000":            200,
		"192.168.1.20:8000":     200, // LAN access by IP when bound to 0.0.0.0
		"app.localhost":         200,
	}
	for host, want := range cases {
		if code := send(s, "GET", "/static/fmt.logic.js", host, nil); code != want {
			t.Errorf("Host %s: %d, want %d", host, code, want)
		}
	}
	s.allowedHosts["mybox.lan"] = true // CS2VIEWER_ALLOWED_HOSTS
	if code := send(s, "GET", "/static/fmt.logic.js", "mybox.lan:8000", nil); code != 200 {
		t.Errorf("a configured host: %d, want 200", code)
	}
}

// filepath.Join(root, "..") is root's parent - the data folder - so a ".."
// match segment must not reach sendFromDirectory.
func TestMatchFolderSegmentCannotClimbOut(t *testing.T) {
	s := newTestServer(t)
	secret := filepath.Join(s.cfg.DataDir, "demo_map.json")
	if err := os.WriteFile(secret, []byte(`{"secret": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"/clips/../demo_map.json", "/clips/%2E%2E/demo_map.json",
		"/chunks/%2E%2E/demo_map.json", "/clips/./x.mp4"} {
		rec := get(t, s, "GET", u)
		if rec.Code != 404 || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: %d %q, want 404", u, rec.Code, rec.Body.String())
		}
	}
}

func TestUploadWithNoUsableNameIs400(t *testing.T) {
	s := newTestServer(t)
	body := "--B\r\nContent-Disposition: form-data; name=\"demo_file\"; filename=\"..\"\r\n\r\nPBDEMS2\r\n--B--\r\n"
	req := httptest.NewRequest("POST", "/process", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=B")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("got %d %s, want 400", rec.Code, rec.Body.String())
	}
}

// A panic in background work fails that job instead of ending the process.
func TestBackgroundPanicFailsTheJobNotTheApp(t *testing.T) {
	s := newTestServer(t)
	var got string
	func() {
		defer s.recoverTo("test work", func(msg string) { got = msg })
		var m map[string]int
		m["boom"]++ // nil map write: a runtime panic
	}()
	if !strings.Contains(got, "test work") {
		t.Fatalf("onPanic message = %q", got)
	}
}
