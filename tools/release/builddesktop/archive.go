package main

// archive.go - the portable archives and the Linux AppImage.
//
// Four downloads come out of a release:
//
//	Windows  CS2Viewer-Setup-<v>.exe                 (tools/release/installer/cs2viewer.iss)
//	         CS2Viewer-<v>-windows-x64-portable.zip  data\ beside the exe
//	Linux    CS2Viewer-<v>-x86_64.AppImage           data in ~/.local/share/cs2viewer
//	         CS2Viewer-<v>-linux-x64.tar.gz          data/ beside the binary
//
// What makes an archive portable is one extra file, datadir.txt = "data",
// which internal/paths.ReadDataLocation resolves against the program folder.
// It is written into the archive stream ONLY: dist/CS2Viewer/ is also what
// Inno Setup installs, and the file there would put an installed copy's
// matches in its own program folder (PayloadProblems refuses it).

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// portableLocation is the datadir.txt of every portable archive.
	portableLocation = "data\n"
	dataLocationFile = "datadir.txt" // internal/paths.DataLocationFile

	appImageToolURL  = "https://github.com/AppImage/appimagetool/releases/download/continuous/appimagetool-x86_64.AppImage"
	appImageToolName = "appimagetool-x86_64.AppImage"
)

// packagePortable writes dist/<appName>-<ver>-<suffix>: the bundle under a
// top-level <appName>/ folder plus datadir.txt. The suffix's extension picks
// the format - .zip for Windows (Explorer opens it natively), .tar.gz for
// Linux (it keeps the executable bits).
func packagePortable(ver, suffix string) error {
	out := filepath.Join(dist, fmt.Sprintf("%s-%s-%s", appName, ver, suffix))
	if err := writeArchive(out, map[string]string{dataLocationFile: portableLocation}); err != nil {
		return err
	}
	fmt.Printf("\nWrote %s\n", out)
	return nil
}

// memFile is an fs.FileInfo for a file that exists only in the archive.
type memFile struct {
	name string
	size int64
}

func (m memFile) Name() string       { return m.name }
func (m memFile) Size() int64        { return m.size }
func (m memFile) Mode() fs.FileMode  { return 0o644 }
func (m memFile) ModTime() time.Time { return time.Now() }
func (m memFile) IsDir() bool        { return false }
func (m memFile) Sys() any           { return nil }

// writeArchive writes app as <appName>/... into out (.zip or .tar.gz), then
// extra: file name under <appName>/ -> content.
func writeArchive(out string, extra map[string]string) (err error) {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(out)
		}
	}()

	// add writes one entry; src is a file to copy, or "" with data given.
	var add func(name string, info fs.FileInfo, src string, data []byte) error
	var finish func() error
	if strings.HasSuffix(out, ".zip") {
		zw := zip.NewWriter(f)
		add = func(name string, info fs.FileInfo, src string, data []byte) error {
			hdr, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			hdr.Name = name
			if info.IsDir() {
				hdr.Name += "/"
				_, err = zw.CreateHeader(hdr)
				return err
			}
			hdr.Method = zip.Deflate
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			return copyEntry(w, src, data)
		}
		finish = zw.Close
	} else {
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		add = func(name string, info fs.FileInfo, src string, data []byte) error {
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = name
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			return copyEntry(tw, src, data)
		}
		finish = func() error {
			if err := tw.Close(); err != nil {
				return err
			}
			return gz.Close()
		}
	}

	err = filepath.WalkDir(app, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(app, p)
		if err != nil {
			return err
		}
		name := appName
		if rel != "." {
			name = appName + "/" + filepath.ToSlash(rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return add(name, info, "", nil)
		}
		return add(name, info, p, nil)
	})
	if err != nil {
		return err
	}
	names := make([]string, 0, len(extra))
	for n := range extra {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		data := []byte(extra[n])
		if err := add(appName+"/"+n, memFile{name: n, size: int64(len(data))}, "", data); err != nil {
			return err
		}
	}
	return finish()
}

func copyEntry(w io.Writer, src string, data []byte) error {
	if src == "" {
		_, err := w.Write(data)
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = io.Copy(w, in)
	return err
}

// ── AppImage ─────────────────────────────────────────────────────────────────

// appRun starts the app from the mounted image. internal/desktop finds its
// payload beside the executable, and with no datadir.txt in the (read-only)
// image its data goes to the per-user default, ~/.local/share/cs2viewer.
const appRun = `#!/bin/sh
HERE="$(dirname "$(readlink -f "$0")")"
exec "$HERE/CS2Viewer" "$@"
`

// appDesktop is the image's menu entry. Terminal=false: with no terminal the
// app runs in the browser and Settings > Stop the app ends it (the desktop
// shell sets webserver.Options.Quit on that path).
const appDesktop = `[Desktop Entry]
Type=Application
Name=CS2 Demo Viewer
Comment=2D replays and stats for Counter-Strike 2 demos
Exec=CS2Viewer
Icon=cs2viewer
Terminal=false
Categories=Game;Utility;
`

// packageAppImage builds dist/<appName>-<ver>-x86_64.AppImage from a copy of
// the bundle. appimagetool is fetched once into build/, a build-time download
// like the WebView2 bootstrapper; without it the tar.gz is still a complete
// release, so a failed fetch is reported rather than fatal.
func packageAppImage(ver string) error {
	tool := filepath.Join(work, appImageToolName)
	if _, err := os.Stat(tool); err != nil {
		if err := os.MkdirAll(work, 0o755); err != nil {
			return err
		}
		fmt.Printf("Downloading appimagetool -> %s\n", tool)
		if err := download(appImageToolURL, tool); err != nil {
			fmt.Printf("\nNo AppImage was built: appimagetool could not be downloaded (%v).\n"+
				"The tar.gz is complete; re-run with -no-go once the download works.\n", err)
			return nil
		}
	}
	if err := os.Chmod(tool, 0o755); err != nil {
		return err
	}

	appDir := filepath.Join(work, "AppDir")
	if err := os.RemoveAll(appDir); err != nil {
		return err
	}
	if err := copyTree(app, appDir, nil); err != nil {
		return err
	}
	// The menu-entry script is the tar.gz's; the image carries its own entry.
	if err := os.Remove(filepath.Join(appDir, "install-menu-entry.sh")); err != nil && !os.IsNotExist(err) {
		return err
	}
	for name, body := range map[string]string{"AppRun": appRun, "cs2viewer.desktop": appDesktop} {
		mode := fs.FileMode(0o644)
		if name == "AppRun" {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(body), mode); err != nil {
			return err
		}
	}
	if err := copyFile(filepath.Join(root, "tools", "release", "installer", "cs2viewer.svg"),
		filepath.Join(appDir, "cs2viewer.svg")); err != nil {
		return err
	}

	out := filepath.Join(dist, fmt.Sprintf("%s-%s-x86_64.AppImage", appName, ver))
	fmt.Println(">", tool, appDir, out)
	cmd := exec.Command(tool, appDir, out)
	cmd.Dir = root
	// A container has no FUSE to mount appimagetool's own image with.
	cmd.Env = append(os.Environ(), "APPIMAGE_EXTRACT_AND_RUN=1", "ARCH=x86_64")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("appimagetool: %w", err)
	}
	fmt.Printf("\nWrote %s\n", out)
	return nil
}
