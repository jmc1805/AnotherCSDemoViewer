// Package jsonio reads and writes the app's JSON files, compressed or not.
//
// Large write-once JSON artifacts (processed match JSON, overwatch raw
// extracts) are stored brotli-compressed as "<name>.json.br" (~17-25x
// smaller). Small mutable files (labels, baselines, .overwatch.json caches,
// demo_map) stay plain JSON - atomic rewrite of a small plain file beats
// recompressing, and they remain hand-inspectable.
//
// Callers keep referring to the logical plain path ("…/foo.json"); Resolve
// and Load resolve the on-disk variant transparently, so pre-compression
// files keep working unmigrated.
package jsonio

import (
	"bytes"
	"encoding/json"
	"io"
	"os"

	"github.com/andybalholm/brotli"
)

// BRQuality is the brotli level for write-once artifacts: maximum quality
// (11) is not worth the CPU on 20-30 MB inputs - 9 is within a few percent
// of 11 at a fraction of the time.
const BRQuality = 9

// Resolve returns the on-disk file for a logical "….json" path - the plain
// file, the ".br" variant, or "" when neither exists. Plain wins over ".br"
// when both exist.
func Resolve(path string) string {
	if _, err := os.Stat(path); err == nil {
		return path
	}
	br := path + ".br"
	if _, err := os.Stat(br); err == nil {
		return br
	}
	return ""
}

// Load reads JSON from a logical path into v, decompressing transparently.
// It returns os.ErrNotExist (wrapped with the logical path, via
// *os.PathError) when neither variant exists.
func Load(path string, v any) error {
	real := Resolve(path)
	if real == "" {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	if hasSuffix(real, ".br") {
		data, err = decompress(data)
		if err != nil {
			return err
		}
	}
	return json.Unmarshal(data, v)
}

// DumpBr serializes v to a brotli-compressed JSON file, atomically
// (tmp+rename).
func DumpBr(v any, pathBr string) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return err
	}
	payload, err := compress(encoded)
	if err != nil {
		return err
	}
	return atomicWrite(payload, pathBr)
}

// CompressFile compresses an existing plain JSON file to dstBr atomically,
// deleting the source afterwards when deleteSrc is set.
func CompressFile(srcPlain, dstBr string, deleteSrc bool) error {
	data, err := os.ReadFile(srcPlain)
	if err != nil {
		return err
	}
	payload, err := compress(data)
	if err != nil {
		return err
	}
	if err := atomicWrite(payload, dstBr); err != nil {
		return err
	}
	if deleteSrc {
		return os.Remove(srcPlain)
	}
	return nil
}

func atomicWrite(payload []byte, path string) error {
	tmp := TempPath(path)
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func compress(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := brotli.NewWriterLevel(&buf, BRQuality)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decompress(data []byte) ([]byte, error) {
	r := brotli.NewReader(bytes.NewReader(data))
	return io.ReadAll(r)
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}
