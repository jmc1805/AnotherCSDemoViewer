package main

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// dataDirNames are the runtime data directories (see internal/paths). None
// of them is ever part of the payload; one of them appearing in
// dist/ means the assembler copied a whole tree it should not have.
var dataDirNames = map[string]bool{
	"processed_matches": true, "demos": true, "chunks": true,
	"overwatch_raw": true, "clips": true,
}

// PayloadProblems is a policy invariant enforced at build time: a hard fail
// that prints every offending path, whatever packaged the binaries.
//
// It answers with the paths in the bundle that must never ship:
//
//   - Valve content - the extracted asset tree (static/assets), the retired
//     radar folder (static/map), any radar PNG, any .vpk or .vtex_c;
//   - developer data - the demos and everything parsed out of them, and a
//     data/ folder in the bundle root;
//   - a datadir.txt in the bundle root, which only the portable archives may
//     carry (see packageArchive).
//
// It is a check on the OUTPUT, not on the recipe, which is the point: the
// assembler lists what it copies, and this catches the careless glob that put
// something else there anyway. Paths come back relative to appDir, slash-
// separated and sorted, each spelled as its parent directory plus its name:
// a directory keeps a trailing "/", and a path at the root reads "./name".
func PayloadProblems(appDir string) ([]string, error) {
	var bad []string
	err := filepath.WalkDir(appDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == appDir {
			return nil
		}
		rel, rerr := filepath.Rel(appDir, filepath.Dir(p))
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if (path.Base(rel) == "static" && (name == "assets" || name == "map")) ||
				dataDirNames[name] || (rel == "." && name == "data") {
				bad = append(bad, rel+"/"+name+"/")
			}
			return nil
		}
		// datadir.txt belongs in the portable archives only (written into the
		// archive stream, never the bundle): Inno Setup installs the bundle as
		// is, and a "data" location there would keep an installed copy's
		// matches in its program folder.
		if rel == "." && strings.EqualFold(name, "datadir.txt") {
			bad = append(bad, rel+"/"+name)
			return nil
		}
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".vpk") || strings.HasSuffix(low, ".vtex_c") ||
			strings.HasSuffix(low, ".dem") ||
			(strings.Contains(low, "_radar") && strings.HasSuffix(low, ".png")) {
			bad = append(bad, rel+"/"+name)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	sort.Strings(bad)
	return bad, nil
}
