package main

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// dataDirNames are the runtime data directories from CLAUDE.md's folder
// layout. None of them is ever part of the payload; one of them appearing in
// dist/ means the assembler copied a whole tree it should not have.
var dataDirNames = map[string]bool{
	"processed_matches": true, "demos": true, "chunks": true,
	"overwatch_raw": true, "clips": true,
}

// PayloadProblems is tools/build_desktop.py's payload_problems(), reimplemented
// per GO_MIGRATION.md's Phase 7: "a policy invariant, not a PyInstaller
// feature. It must be reimplemented as a build-time check regardless of what
// packages the Go binary, with the same hard fail, print every offending path
// behavior."
//
// It answers with the paths in the bundle that must never ship:
//
//   - Valve content - the extracted asset tree (static/assets), the retired
//     radar folder (static/map), any radar PNG, any .vpk or .vtex_c;
//   - developer data - the demos and everything parsed out of them.
//
// It is a check on the OUTPUT, not on the recipe, which is the point: the
// assembler lists what it copies, and this catches the careless glob that put
// something else there anyway. Paths come back relative to appDir, slash-
// separated, sorted, exactly as Python printed them (a directory keeps its
// trailing "/", and a path at the root keeps the "./" that os.path.relpath's
// "." produces) so a diff against the Python tool's output is a diff about
// content rather than about spelling.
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
				dataDirNames[name] {
				bad = append(bad, rel+"/"+name+"/")
			}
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
