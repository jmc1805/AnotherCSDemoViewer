package webserver

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// errAfter reads n bytes from s and then fails, standing in for a browser that
// stops sending part-way through an upload.
type errAfter struct {
	s   string
	n   int
	err error
}

func (r *errAfter) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, r.err
	}
	n := copy(p, r.s[:min(r.n, len(r.s))])
	if n > r.n {
		n = r.n
	}
	r.n -= n
	r.s = r.s[n:]
	return n, nil
}

// fastRenameRetries shrinks the rename backoff for the duration of a test.
// The real schedule spends ~1.4 s before giving up, which is right in
// production and pure dead time in a unit test.
func fastRenameRetries(t *testing.T) {
	t.Helper()
	saved := renameRetryWaits
	renameRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { renameRetryWaits = saved })
}

// partFiles lists the temporary files saveStream may have left behind.
func partFiles(t *testing.T, dir string) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(dir, "*.part-*"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	return got
}

func TestSaveStreamWritesTheWholeBody(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")
	if err := saveStream(dst, strings.NewReader("PBDEMS2 body")); err != nil {
		t.Fatalf("saveStream: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if string(got) != "PBDEMS2 body" {
		t.Errorf("content: got %q", got)
	}
	if left := partFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// THE regression. A re-upload that dies part-way used to truncate the demo
// already on disk, because saveStream streamed into os.Create(path). On
// 2026-09-18 that emptied all 24 demos in one go. The existing bytes must
// survive untouched.
func TestSaveStreamFailureLeavesTheExistingFileIntact(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")
	const original = "the original 250 MB demo, in spirit"
	if err := os.WriteFile(dst, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	err := saveStream(dst, &errAfter{s: "new upload that dies", n: 6, err: io.ErrUnexpectedEOF})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected the reader's error back, got %v", err)
	}

	got, readErr := os.ReadFile(dst)
	if readErr != nil {
		t.Fatalf("the original file is gone: %v", readErr)
	}
	if string(got) != original {
		t.Errorf("the original was modified: got %q want %q", got, original)
	}
	if left := partFiles(t, dir); len(left) != 0 {
		t.Errorf("partial upload left behind: %v", left)
	}
}

func TestSaveStreamFailureCreatesNothingWhenThereWasNoFile(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")

	if err := saveStream(dst, &errAfter{s: "partial", n: 3, err: io.ErrUnexpectedEOF}); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed upload must not create the destination (stat err = %v)", err)
	}
	if left := partFiles(t, dir); len(left) != 0 {
		t.Errorf("partial upload left behind: %v", left)
	}
}

func TestSaveStreamOverwritesOnSuccess(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// os.Rename has to replace an existing destination, and does on Windows
	// too - but only while nothing holds that destination open. See
	// TestSaveStreamNeverLeavesAPartialFileWhenTheDestinationIsOpen for the
	// case where it cannot.
	if err := saveStream(dst, strings.NewReader("new")); err != nil {
		t.Fatalf("saveStream over an existing file: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "new" {
		t.Errorf("content: got %q want %q", got, "new")
	}
}

// Uploading a demo while something else is reading it - its own parse, the
// Overwatch 2nd pass, a virus scanner. Windows cannot rename over an open file
// at all (measured: both REPLACE_EXISTING and the rename-aside dance fail),
// while POSIX can, so the two platforms legitimately disagree on the OUTCOME.
//
// What must hold everywhere is the invariant: the destination ends up either
// entirely the old bytes or entirely the new ones, never a fragment, and no
// temporary file survives. That is the property worth pinning, so the test
// asserts it instead of branching on runtime.GOOS.
func TestSaveStreamNeverLeavesAPartialFileWhenTheDestinationIsOpen(t *testing.T) {
	fastRenameRetries(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")
	const original = "the original demo"
	const replacement = "a complete replacement"
	if err := os.WriteFile(dst, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	held, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	err = saveStream(dst, strings.NewReader(replacement))

	got, readErr := os.ReadFile(dst)
	if readErr != nil {
		t.Fatalf("destination disappeared: %v", readErr)
	}
	switch {
	case err == nil:
		if string(got) != replacement {
			t.Errorf("saveStream reported success but the content is %q", got)
		}
	case errors.Is(err, errDestinationBusy):
		if string(got) != original {
			t.Errorf("a busy destination must be left alone, got %q", got)
		}
	default:
		t.Fatalf("unexpected error: %v", err)
	}
	if left := partFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary file survived: %v", left)
	}
}

// Re-uploading a demo picked from data/demos/ itself: the browser holds the
// destination open for reading for the whole upload, and the bytes are the
// same. That must succeed - there is nothing to replace - on every platform:
// POSIX renames over the open file, Windows falls back to the content check.
// Before the check it was a 409 on Windows for every such re-upload.
func TestSaveStreamAcceptsAnIdenticalReuploadOfAnOpenFile(t *testing.T) {
	fastRenameRetries(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "demo.dem")
	body := strings.Repeat("PBDEMS2 demo bytes ", 200000) // > the 1 MiB compare buffer
	if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	if err := saveStream(dst, strings.NewReader(body)); err != nil {
		t.Fatalf("identical re-upload of an open file: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != body {
		t.Error("the demo on disk changed")
	}
	if left := partFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary file survived: %v", left)
	}
}

func TestSameContent(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	big := strings.Repeat("x", 3<<20)
	a, b := write("a", big), write("b", big)
	c := write("c", big[:len(big)-1]+"y") // same size, last byte differs
	d := write("d", big+"z")
	e, f := write("e", ""), write("f", "")
	for _, tc := range []struct {
		x, y string
		want bool
	}{{a, b, true}, {a, c, false}, {a, d, false}, {e, f, true}} {
		if got, err := sameContent(tc.x, tc.y); err != nil || got != tc.want {
			t.Errorf("sameContent(%s, %s) = %v, %v; want %v", filepath.Base(tc.x), filepath.Base(tc.y), got, err, tc.want)
		}
	}
	if _, err := sameContent(a, filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file is an error, not a verdict")
	}
}

// A rename that fails for a reason other than a held destination must keep its
// own error, or the 409 message sends people looking for a phantom process.
func TestRenameOntoKeepsUnrelatedErrors(t *testing.T) {
	fastRenameRetries(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope", "deeper", "demo.dem")
	err := renameOnto(filepath.Join(dir, "also-missing.part"), missing)
	if err == nil {
		t.Fatal("expected an error renaming a nonexistent file")
	}
	if errors.Is(err, errDestinationBusy) {
		t.Errorf("a missing destination is not a busy one: %v", err)
	}
}

func TestIsClientDisconnect(t *testing.T) {
	// A truncated multipart body and a closed connection are the client's
	// doing; anything else is ours and must still reach the 500 path.
	for _, err := range []error{io.ErrUnexpectedEOF, io.EOF, context.Canceled} {
		if !isClientDisconnect(err) {
			t.Errorf("%v should count as a client disconnect", err)
		}
	}
	for _, err := range []error{os.ErrPermission, os.ErrNotExist, errors.New("disk full")} {
		if isClientDisconnect(err) {
			t.Errorf("%v is a server-side failure and must not be swallowed", err)
		}
	}
	// Wrapped, since io.Copy and multipart both wrap.
	if !isClientDisconnect(errors.Join(errors.New("copying part"), io.ErrUnexpectedEOF)) {
		t.Error("a wrapped ErrUnexpectedEOF should still be recognised")
	}
}
