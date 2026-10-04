package assets

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Limits, matching assetimport.py. The whole real asset set is ~1200 small
// files well under 30 MB.
const (
	MaxFiles      = 5000
	MaxFileBytes  = 16 * 1024 * 1024
	MaxTotalBytes = 256 * 1024 * 1024
)

// ErrBadZip is zipfile.BadZipFile: the upload is not a readable zip.
var ErrBadZip = errors.New("bad zip file")

// LimitError is the ValueError the Python module raises for an upload over a
// limit; its message is shown to the user as-is.
type LimitError struct{ Msg string }

func (e *LimitError) Error() string { return e.Msg }

// IsImage matches is_image().
func IsImage(name string) bool {
	_, ext := splitext(name)
	return ImageExts[pyval.Lower(ext)]
}

// BasenameOf matches basename_of(): the bare filename of an archive member,
// or "" for "skip this entry". Both separators split; a directory entry, a
// hidden file, a traversal token or a drive-relative name has no usable
// basename.
//
// ZIP-SLIP: Go's archive/zip does nothing to stop a member named
// "../../app.py" (Risk #4). The defence is the same as Python's - only this
// basename is ever joined to a path; the directory part of a member name is
// read for routing and never written.
func BasenameOf(name string) string {
	raw := strings.ReplaceAll(name, `\`, "/")
	if raw == "" || strings.HasSuffix(raw, "/") {
		return ""
	}
	leaf := raw[strings.LastIndex(raw, "/")+1:]
	if leaf == "" || strings.HasPrefix(leaf, ".") || leaf == "." || leaf == ".." {
		return ""
	}
	if strings.Contains(leaf, ":") {
		return ""
	}
	return leaf
}

func isAssetKind(kind string) bool {
	for _, k := range paths.AssetKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// isDigits is Python's str.isdigit() (see util.go).
func isDigits(s string) bool { return pyIsDigit(s) }

// DetectKind matches detect_kind(): which kind a (possibly archive-pathed)
// name belongs in, or "" when it cannot be told. explicit overrides detection
// when it names a kind.
func DetectKind(name, explicit string) string {
	if isAssetKind(explicit) {
		return explicit
	}
	var parts []string
	for _, p := range strings.Split(strings.ReplaceAll(name, `\`, "/"), "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	for i := 0; i < len(parts)-1; i++ {
		if k := pyval.Lower(parts[i]); isAssetKind(k) {
			return k
		}
	}
	stem, _ := splitext(BasenameOf(name))
	stem = pyval.Lower(stem)
	switch {
	case stem == "":
		return ""
	case strings.HasPrefix(stem, "skillgroup") && isDigits(stem[len("skillgroup"):]):
		return "skillgroups"
	case strings.HasPrefix(stem, "map_icon_"):
		return "map_icons"
	case strings.HasSuffix(stem, "_radar") || strings.HasSuffix(stem, "_radar_psd"):
		return "overheadmaps"
	}
	if _, ok := DeathnoticeKeys[stem]; ok {
		return "deathnotice"
	}
	if stem == "premier_none" || stem == strings.TrimSuffix(PremierSource, ".svg") ||
		stem == strings.TrimSuffix(PremierSourceNone, ".svg") {
		return "premier"
	}
	if strings.HasPrefix(stem, "premier_tier") && isDigits(stem[len("premier_tier"):]) {
		return "premier"
	}
	return ""
}

// Report matches new_report()'s accumulator.
type Report struct {
	Imported  map[string]int
	Total     int
	Bytes     int
	Unrouted  []string
	Skipped   []string
	Truncated bool
}

// NewReport matches new_report().
func NewReport() *Report {
	return &Report{Imported: map[string]int{}, Unrouted: []string{}, Skipped: []string{}}
}

func (r *Report) note(bucket *[]string, name string) {
	if len(*bucket) < 25 {
		*bucket = append(*bucket, name)
	} else {
		r.Truncated = true
	}
}

func (r *Report) write(destRoot, kind, leaf string, data []byte) error {
	d := filepath.Join(destRoot, kind)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(d, leaf), data, 0o644); err != nil {
		return err
	}
	r.Imported[kind]++
	r.Total++
	r.Bytes += len(data)
	return nil
}

// IsZipfile is zipfile.is_zipfile(): true when the data carries an
// end-of-central-directory record where the format puts it. A truthy answer
// does not mean the archive is readable - IngestZip then reports ErrBadZip,
// which is what makes a corrupt .zip a 400 rather than "nothing found".
func IsZipfile(data []byte) bool {
	const sig = "PK\x05\x06"
	const eocdLen = 22
	if len(data) < eocdLen {
		return false
	}
	// No comment: the record is the last 22 bytes.
	if string(data[len(data)-eocdLen:len(data)-eocdLen+4]) == sig {
		return true
	}
	// With a comment: search the last 64 KiB, and require the recorded
	// comment length to fit the file, as _EndRecData does.
	start := max(0, len(data)-(1<<16)-eocdLen)
	i := bytes.LastIndex(data[start:], []byte(sig))
	if i < 0 {
		return false
	}
	pos := start + i
	if pos+eocdLen > len(data) {
		return false
	}
	commentLen := int(binary.LittleEndian.Uint16(data[pos+20 : pos+22]))
	return pos+eocdLen+commentLen <= len(data)
}

// IngestZip matches ingest_zip(): import every routable image in a zip.
// Returns ErrBadZip for an unreadable archive and *LimitError past a limit.
// Declared sizes are only a first filter; the bytes actually read are
// counted too, so a lying header cannot get a file past MaxFileBytes.
func IngestZip(data []byte, destRoot, explicit string, report *Report) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadZip, err)
	}
	var members []*zip.File
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, "/") { // ZipInfo.is_dir()
			members = append(members, f)
		}
	}
	if len(members) > MaxFiles {
		return &LimitError{fmt.Sprintf("archive has %d files; the limit is %d", len(members), MaxFiles)}
	}
	for _, m := range members {
		leaf := BasenameOf(m.Name)
		if leaf == "" || !IsImage(leaf) {
			report.note(&report.Skipped, m.Name)
			continue
		}
		kind := DetectKind(m.Name, explicit)
		if kind == "" {
			report.note(&report.Unrouted, m.Name)
			continue
		}
		if m.UncompressedSize64 > MaxFileBytes {
			report.note(&report.Skipped, m.Name)
			continue
		}
		if uint64(report.Bytes)+m.UncompressedSize64 > MaxTotalBytes {
			return &LimitError{fmt.Sprintf("archive expands past the %d MB import limit", MaxTotalBytes/(1024*1024))}
		}
		rc, err := m.Open()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadZip, err)
		}
		body, err := io.ReadAll(io.LimitReader(rc, MaxFileBytes+1))
		rc.Close()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadZip, err)
		}
		if len(body) > MaxFileBytes {
			report.note(&report.Skipped, m.Name)
			continue
		}
		if err := report.write(destRoot, kind, leaf, body); err != nil {
			return err
		}
	}
	return nil
}

// IngestFile matches ingest_file(): import one loose image.
func IngestFile(name string, data []byte, destRoot, explicit string, report *Report) error {
	leaf := BasenameOf(name)
	if leaf == "" || !IsImage(leaf) {
		report.note(&report.Skipped, name)
		return nil
	}
	if len(data) > MaxFileBytes {
		report.note(&report.Skipped, name)
		return nil
	}
	kind := DetectKind(name, explicit)
	if kind == "" {
		report.note(&report.Unrouted, name)
		return nil
	}
	return report.write(destRoot, kind, leaf, data)
}

// Summarize matches summarize(): one sentence for the Settings status line.
func Summarize(r *Report) string {
	if r.Total == 0 {
		if len(r.Unrouted) > 0 {
			return "Nothing imported - no folder or filename said which kind these " +
				"belong to. Pick a specific kind above and try again."
		}
		return "Nothing imported - no images found in that upload."
	}
	kinds := make([]string, 0, len(r.Imported))
	for k := range r.Imported {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	per := make([]string, len(kinds))
	for i, k := range kinds {
		per[i] = fmt.Sprintf("%s %d", k, r.Imported[k])
	}
	msg := fmt.Sprintf("Imported %d image(s) · %s", r.Total, strings.Join(per, ", "))
	var extra []string
	if len(r.Unrouted) > 0 {
		extra = append(extra, fmt.Sprintf("%d unrouted", len(r.Unrouted)))
	}
	if len(r.Skipped) > 0 {
		extra = append(extra, fmt.Sprintf("%d skipped", len(r.Skipped)))
	}
	if len(extra) > 0 {
		msg += " (" + strings.Join(extra, ", ") + ")"
	}
	return msg
}

// Dict renders the report fields app.py returns from the import route.
func (r *Report) ImportedDict() *pyval.Dict {
	d := pyval.NewDict()
	for k, n := range r.Imported {
		d.Set(k, n)
	}
	return d
}
