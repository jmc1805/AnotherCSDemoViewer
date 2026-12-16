// Package demofile stores original .dem files compressed at rest.
//
// A demo keeps its LOGICAL name everywhere ("x.dem": demo_map.json, upload
// names, match metadata), but on disk it is either "x.dem" or "x.dem.zst" -
// the same idea as jsonio's ".br" variants. Demos are by far the largest thing
// the app keeps (typically over 90% of the data folder), and zstd's best
// level takes ~39% off a CS2 demo while unpacking one in ~0.2 s.
//
// Readers that stream (the parser, the Overwatch extractor) use Open and never
// see the difference. CS2 cannot read zstd, so clip recording and watch mode
// hand it a plain copy from Materialize, kept in a small cache folder.
package demofile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Ext is the suffix of a compressed demo: "x.dem" is stored as "x.dem.zst".
const Ext = ".zst"

// CacheKeep is how many plain demos Materialize keeps in its cache folder.
// One is the demo CS2 is playing right now; a couple more make going back
// and forth between two matches free.
const CacheKeep = 3

// Resolve returns the file on disk for a logical demo path: the plain file,
// the ".zst" variant, or "" when neither exists. Plain wins - it is what is
// left when compressing could not remove the original (Windows: held open).
func Resolve(path string) string {
	path = Logical(path)
	if isFile(path) {
		return path
	}
	if isFile(path + Ext) {
		return path + Ext
	}
	return ""
}

// Logical strips the ".zst" suffix: the name the rest of the app uses.
func Logical(path string) string { return strings.TrimSuffix(path, Ext) }

// IsCompressed reports whether path names a compressed demo file.
func IsCompressed(path string) bool { return strings.HasSuffix(path, Ext) }

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

type readCloser struct {
	io.Reader
	close func() error
}

func (r readCloser) Close() error { return r.close() }

// Open opens a demo for streaming, decompressing a ".zst" transparently.
// path may be logical or on-disk; a logical path is resolved first.
func Open(path string) (io.ReadCloser, error) {
	real := path
	if !isFile(real) {
		if real = Resolve(path); real == "" {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	if !IsCompressed(real) {
		return f, nil
	}
	return WrapReader(f, f.Close)
}

// WrapReader decodes zstd from r - for callers that need to see the
// compressed bytes go by (the parser counts them for its progress bar).
// closeFn runs after the decoder is released.
func WrapReader(r io.Reader, closeFn func() error) (io.ReadCloser, error) {
	dec, err := zstd.NewReader(bufio.NewReaderSize(r, 1<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		if closeFn != nil {
			_ = closeFn()
		}
		return nil, err
	}
	return readCloser{Reader: dec, close: func() error {
		dec.Close()
		if closeFn != nil {
			return closeFn()
		}
		return nil
	}}, nil
}

// Compress turns plainPath ("x.dem") into "x.dem.zst" and removes the
// original - but only after decompressing the new file and comparing it
// byte for byte with the original, so a bad write can never cost a demo.
// The compressed file keeps the original's mtime (match metadata links a
// match to its demo by it). removed is false when the original could not be
// deleted (held open); both then exist, plain wins in Resolve, and a later
// Compress call finishes the job.
func Compress(plainPath string) (removed bool, err error) {
	if IsCompressed(plainPath) {
		return false, fmt.Errorf("%s is already compressed", filepath.Base(plainPath))
	}
	info, err := os.Stat(plainPath)
	if err != nil {
		return false, err
	}
	dst := plainPath + Ext
	// A finished .zst from an earlier run whose original could not be
	// removed: verify it and just retry the remove.
	if isFile(dst) {
		if same, err := SameContent(plainPath, dst); err == nil && same {
			return os.Remove(plainPath) == nil, nil
		}
	}
	// Named "*.tmp.zst" so it reads as compressed (IsCompressed) but never
	// as a demo: its logical name does not end in ".dem".
	tmp := plainPath + ".tmp" + Ext
	defer func() { _ = os.Remove(tmp) }()
	if err := writeCompressed(plainPath, tmp, info.Size()); err != nil {
		return false, err
	}
	same, err := SameContent(plainPath, tmp)
	if err != nil {
		return false, fmt.Errorf("verifying %s: %w", filepath.Base(dst), err)
	}
	if !same {
		return false, fmt.Errorf("verifying %s: decompressed bytes differ from the original", filepath.Base(dst))
	}
	if err := os.Chtimes(tmp, info.ModTime(), info.ModTime()); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return false, err
	}
	return os.Remove(plainPath) == nil, nil
}

// Decompress is Compress in reverse, for a demo the user wants kept plain
// (the Media page's "Keep uncompressed"): "x.dem.zst" becomes "x.dem". The
// unpacked file is compared byte for byte with the compressed one before the
// .zst is deleted, and keeps its mtime. A demo already stored plain is left
// as it is (removed true, nothing to do). removed is false when the .zst
// could not be deleted (held open); plain wins in Resolve regardless.
func Decompress(path string) (removed bool, err error) {
	logical := Logical(path)
	zst := logical + Ext
	if !isFile(zst) {
		if isFile(logical) {
			return true, nil
		}
		return false, &os.PathError{Op: "open", Path: logical, Err: os.ErrNotExist}
	}
	info, err := os.Stat(zst)
	if err != nil {
		return false, err
	}
	if !isFile(logical) {
		tmp := logical + ".tmp"
		defer func() { _ = os.Remove(tmp) }()
		if err := unpack(zst, tmp); err != nil {
			return false, err
		}
		same, err := SameContent(tmp, zst)
		if err != nil {
			return false, fmt.Errorf("verifying %s: %w", filepath.Base(logical), err)
		}
		if !same {
			return false, fmt.Errorf("verifying %s: unpacked bytes differ from the stored demo", filepath.Base(logical))
		}
		if err := os.Chtimes(tmp, info.ModTime(), info.ModTime()); err != nil {
			return false, err
		}
		if err := os.Rename(tmp, logical); err != nil {
			return false, err
		}
	}
	return os.Remove(zst) == nil, nil
}

// writeCompressed records size in the frame header, so OriginalSize can
// report what a stored demo unpacks to without unpacking it.
func writeCompressed(src, dst string, size int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
	if err == nil {
		enc.ResetContentSize(bw, size)
		_, err = io.Copy(enc, bufio.NewReaderSize(in, 1<<20))
		if cerr := enc.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		err = bw.Flush()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// OriginalSize is the uncompressed size of the demo at path (on-disk name):
// the file size for a plain demo, the frame header's content size for a
// ".zst". ok is false when a ".zst" does not record it.
func OriginalSize(path string) (int64, bool) {
	if !IsCompressed(path) {
		info, err := os.Stat(path)
		if err != nil {
			return 0, false
		}
		return info.Size(), true
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	head := make([]byte, zstd.HeaderMaxSize)
	n, _ := io.ReadFull(f, head)
	var h zstd.Header
	if err := h.Decode(head[:n]); err != nil || !h.HasFCS {
		return 0, false
	}
	return int64(h.FrameContentSize), true
}

// SameContent reports whether two demo files hold the same demo bytes,
// decompressing either side that is a ".zst". Both are streamed, so a 300 MB
// demo costs one read of each and no hashing.
func SameContent(a, b string) (bool, error) {
	// Two plain files: a size mismatch answers it for free.
	if !IsCompressed(a) && !IsCompressed(b) {
		ia, err := os.Stat(a)
		if err != nil {
			return false, err
		}
		ib, err := os.Stat(b)
		if err != nil {
			return false, err
		}
		if ia.Size() != ib.Size() {
			return false, nil
		}
	}
	ra, err := openExact(a)
	if err != nil {
		return false, err
	}
	defer ra.Close()
	rb, err := openExact(b)
	if err != nil {
		return false, err
	}
	defer rb.Close()
	return sameStream(ra, rb)
}

// openExact opens exactly the named file (no logical resolution), decoding
// it when its name says it is compressed.
func openExact(p string) (io.ReadCloser, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if !IsCompressed(p) {
		return f, nil
	}
	return WrapReader(f, f.Close)
}

func sameStream(a, b io.Reader) (bool, error) {
	bufA, bufB := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		na, errA := io.ReadFull(a, bufA)
		nb, errB := io.ReadFull(b, bufB)
		if !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		endA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		endB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if errA != nil && !endA {
			return false, errA
		}
		if errB != nil && !endB {
			return false, errB
		}
		if endA || endB {
			return endA && endB, nil
		}
	}
}

var materializeMu sync.Mutex

// Materialize returns a plain .dem path CS2 can be handed. A plain demo is
// returned as it is; a compressed one is unpacked into cacheDir (once - a
// cached copy with the same mtime is reused) and the cache is trimmed to
// CacheKeep files, newest use first. A cached copy CS2 still holds open
// cannot be deleted on Windows; that is ignored and retried next time.
func Materialize(path, cacheDir string) (string, error) {
	real := Resolve(path)
	if real == "" {
		return "", &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	if !IsCompressed(real) {
		return real, nil
	}
	src, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	materializeMu.Lock()
	defer materializeMu.Unlock()
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(cacheDir, filepath.Base(Logical(real)))
	// The cached copy carries the source's mtime: a re-uploaded demo under
	// the same name has a different one and is unpacked afresh.
	if info, err := os.Stat(dst); err == nil && info.ModTime().Equal(src.ModTime()) {
		trimCache(cacheDir, dst)
		return dst, nil
	}
	tmp := dst + ".tmp"
	defer func() { _ = os.Remove(tmp) }()
	if err := unpack(real, tmp); err != nil {
		return "", err
	}
	if err := os.Chtimes(tmp, time.Now(), src.ModTime()); err != nil {
		return "", err
	}
	_ = os.Remove(dst)
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	trimCache(cacheDir, dst)
	return dst, nil
}

// usedAt remembers when each cached demo was last handed out, in-process.
// Its mtime cannot carry that - the mtime is the source's, which is what
// identifies the copy - and the order only has to be good enough to keep
// the demo in use. After a restart, files fall back to their mtime order.
var usedAt sync.Map

func unpack(src, dst string) error {
	r, err := Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	_, err = io.Copy(bw, r)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// trimCache deletes all but the CacheKeep most recently used .dem files in
// dir, never keep itself.
func trimCache(dir, keep string) {
	usedAt.Store(keep, time.Now())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		used time.Time
	}
	var items []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".dem") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		var used time.Time
		if v, ok := usedAt.Load(p); ok {
			used = v.(time.Time)
		} else if info, err := e.Info(); err == nil {
			used = info.ModTime()
		}
		items = append(items, item{p, used})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].used.After(items[j].used) })
	for i, it := range items {
		if i < CacheKeep || it.path == keep {
			continue
		}
		if os.Remove(it.path) == nil {
			usedAt.Delete(it.path)
		}
	}
}

// RemoveCached deletes the cached plain copy of a logical demo, if any.
func RemoveCached(logicalName, cacheDir string) {
	p := filepath.Join(cacheDir, filepath.Base(Logical(logicalName)))
	if os.Remove(p) == nil {
		usedAt.Delete(p)
	}
}
