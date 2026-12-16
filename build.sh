#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"

# Builds every Go binary the app is made of into bin/. Keep in lockstep with
# build.ps1 (same targets, same order).
usage() {
  cat >&2 <<EOF
Usage: $(basename "$0") [options]

Builds the app into bin/:
  server      the web app, for a browser tab   (run.sh starts it)
  desktop     the same app in its own window   (browser fallback off Windows)
  parser      reads a .dem into match data     (run by the server on upload)
  overwatch   the trust analysis's 2nd pass    (run by the server)
  assetindex  tints + indexes extracted icons  (run by tools/assets/extract_ui_assets.*)

For a packaged release (dist/, installer) use: go run ./tools/release/builddesktop

Options:
  -h, --help   Show this help and exit.
EOF
}

for arg in "$@"; do
  case "$arg" in
    -h|--help) usage; exit 0 ;;
    *) echo "unknown flag: $arg" >&2; usage; exit 2 ;;
  esac
done

echo "Downloading dependencies..."
go mod download
mkdir -p bin   # compiled binaries live under bin/
for cmd in server desktop parser overwatch assetindex; do
  echo "Building $cmd..."
  go build -o "bin/$cmd" "./cmd/$cmd"
done

echo "Done. Start the app with ./run.sh (browser) or bin/desktop (window)."
