package webserver

// guard.go - who may talk to this server.
//
// The app listens on the user's own machine, and every browser tab the user
// has open can send requests to it. Two kinds of request must be refused:
//
//   - Cross-site writes. A page on any website can submit a plain HTML form
//     to http://127.0.0.1:8000/... - a "simple" request, sent without a CORS
//     preflight. Routes that take no body (POST /delete/<match>) or treat a
//     missing JSON body as defaults (clear-baselines, the settings routes)
//     would act on it: delete a match, wipe the Overwatch baseline, reset the
//     clip settings. So a state-changing request must come from this app's
//     own origin.
//   - DNS rebinding. A hostile domain can re-point its DNS at 127.0.0.1 after
//     the page loads; the browser then treats this server as same-origin with
//     that page, and the check above passes. Such a request carries the
//     hostile domain in its Host header, so the Host must be one this server
//     is actually reached by.
//
// Requests from tools (curl, scripts, tests) carry neither an Origin nor a
// Sec-Fetch-Site header and are allowed: they are not driven by a web page.

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// hostAllowed reports whether the Host header names this server: localhost
// (or *.localhost), an IP address, this machine's own name, or a name listed
// in Options.AllowedHosts / CS2VIEWER_ALLOWED_HOSTS. An IP literal is safe -
// DNS rebinding needs a domain name the attacker controls.
func (s *Server) hostAllowed(hostHeader string) bool {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	switch {
	case host == "":
		return true // HTTP/1.0 without a Host header: no domain to have rebound
	case host == "localhost" || strings.HasSuffix(host, ".localhost"):
		return true
	case net.ParseIP(host) != nil:
		return true
	}
	return s.allowedHosts[host]
}

// sameOrigin reports whether a state-changing request came from a page this
// server served. Origin is sent by every current browser on a cross-origin
// POST; Sec-Fetch-Site covers the rest.
func sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || origin == "null" {
			return false // a sandboxed frame or a file:// page
		}
		return strings.EqualFold(u.Host, r.Host)
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return false
	}
	return true
}

// guardRequest is the check ServeHTTP runs before routing; "" means allowed,
// anything else is the reason for a 403.
func (s *Server) guardRequest(r *http.Request) string {
	if !s.trustAnyHost && !s.hostAllowed(r.Host) {
		return "Host " + r.Host + " is not an address of this server. If you reach the app by " +
			"a name on your network, add it to CS2VIEWER_ALLOWED_HOSTS."
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return ""
	}
	if !sameOrigin(r) {
		return "Cross-site request refused: only pages served by this app may change its data."
	}
	if localOnlyPaths[r.URL.Path] && !fromLoopback(r) {
		return "This setting names a program or install folder on this computer and can only be " +
			"changed from this computer."
	}
	return ""
}

// localOnlyPaths are the routes that point the app at executables or install
// folders it later runs or reads. Over the LAN they would let another device
// make this machine run a file it uploaded (a demo upload is stored as-is), so
// they are accepted from the loopback interface only.
var localOnlyPaths = map[string]bool{
	"/settings/cs2-game-dir":       true,
	"/settings/clip-paths":         true,
	"/settings/source2viewer-path": true,
	"/app/quit":                    true,
}

func fromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// allowedHostSet is the extra Host names: the machine's own name (and its
// mDNS .local form) plus the configured list.
func allowedHostSet(extra []string) map[string]bool {
	set := map[string]bool{}
	add := func(h string) {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			set[h] = true
		}
	}
	if name, err := os.Hostname(); err == nil {
		add(name)
		add(name + ".local")
	}
	for _, h := range extra {
		add(h)
	}
	return set
}
