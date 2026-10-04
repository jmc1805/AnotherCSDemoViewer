#!/usr/bin/env bash
# run.sh - launcher (Linux/macOS). Run it from a terminal: double-clicking a
# bare .sh doesn't reliably open one.
# Starts the web app (bin/server) and opens it in your browser. Ctrl+C or
# closing the terminal window stops it (plain foreground process, no
# daemonizing). Keep in lockstep with run.bat.
set -e
cd "$(dirname "$0")"
if [ ! -x bin/server ]; then
  echo "bin/server is not built yet - run ./build.sh first (needs Go)." >&2
  exit 1
fi
exec bin/server --open
