// Package oracle replays what the retired Python implementation answered.
//
// Through GO_MIGRATION.md's Phases 1-7 the Python app was the oracle: many Go
// tests ran it live and required identical output. The Python app has since
// been deleted, but the answers it gave are still the specification - they are
// what every cache already on disk, and every page in templates/ and static/,
// was built against. So each of those live comparisons was run one final time
// and its answer recorded under the calling package's
// testdata/python-oracle/, keyed by a hash of the exact request (the script
// plus its input). A test now compares against that recording.
//
// A request whose hash has no recording FAILS rather than skips. That is the
// point: it means the test's input changed, and there is no longer an
// implementation that can say what the right answer is. Either restore the
// input, or replace the check with a Go-native assertion whose expected value
// is argued for in the test itself.
package oracle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Dir is where recordings live, relative to the package under test (go test
// runs with the package directory as the working directory).
const Dir = "testdata/python-oracle"

type recording struct {
	Test    string `json:"test"`
	Request string `json:"request"`
	Output  string `json:"output"`
}

// Key is the recording's file stem for a request.
func Key(request string) string {
	sum := sha256.Sum256([]byte(request))
	return hex.EncodeToString(sum[:8])
}

// Output returns the recorded Python answer for request.
//
// subst names machine-specific strings (temp directories) that appear in the
// request or the answer. They were replaced by stable placeholders before the
// request was hashed and the answer stored, and are put back on replay, so a
// recording made in one temp directory replays in another. Each value is
// matched both as written and as it appears inside a JSON string (backslashes
// doubled), because most answers are JSON.
//
// The recordings were made in one pass on Windows (CPython 3.13) and one on
// Linux (CPython 3.12, in tools/linuxtest's image); a request recorded on both
// had to give the same answer on both, or its caller keys it with ForOS.
func Output(t testing.TB, request string, subst ...string) []byte {
	t.Helper()
	norm := normalizer(subst)
	req := norm.to(request)
	path := filepath.Join(Dir, Key(req)+".json")

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no recorded Python answer for this request (%s): %v\n"+
			"The input to %s changed after the Python implementation was removed, so nothing can "+
			"say what the answer should be. Restore the input, or replace this check with a "+
			"Go-native assertion.", path, err, t.Name())
	}
	var rec recording
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if rec.Request != req {
		t.Fatalf("%s: recorded request does not match (hash collision or hand-edited file)", path)
	}
	return []byte(norm.from(rec.Output))
}

// ForOS makes a request key specific to the running OS, for the oracles whose
// answer genuinely differed between Windows and Linux: OS error text
// (GO_MIGRATION.md Phase 6, finding 4) and os.path-based path handling.
func ForOS(request string) string { return runtime.GOOS + "\x00" + request }

// A substituted value gets two placeholders: one for where it appears as
// written, one for where it appears JSON-escaped (backslashes doubled). They
// must stay distinct, or replay would put a single-backslash Windows path back
// inside JSON text and make it invalid.
type subst struct{ raw, escaped, phRaw, phEsc string }

type norm []subst

func normalizer(values []string) norm {
	var n norm
	for i, s := range values {
		if s == "" {
			continue
		}
		esc, _ := json.Marshal(s)
		n = append(n, subst{
			raw:     s,
			escaped: strings.TrimSuffix(strings.TrimPrefix(string(esc), `"`), `"`),
			phRaw:   "<SUBST" + string(rune('0'+i)) + ">",
			phEsc:   "<SUBST" + string(rune('0'+i)) + "J>",
		})
	}
	return n
}

func (n norm) to(s string) string {
	for _, p := range n {
		// Escaped first: with a backslash in the value, the escaped form is the
		// longer string and would otherwise be half-matched by the raw one.
		if p.escaped != p.raw {
			s = strings.ReplaceAll(s, p.escaped, p.phEsc)
		}
		s = strings.ReplaceAll(s, p.raw, p.phRaw)
	}
	return s
}

func (n norm) from(s string) string {
	for _, p := range n {
		s = strings.ReplaceAll(s, p.phEsc, p.escaped)
		s = strings.ReplaceAll(s, p.phRaw, p.raw)
	}
	return s
}
