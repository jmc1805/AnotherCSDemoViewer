// Command assetindex tints the Premier banner and writes the UI asset
// manifest - the last step of tools/extract_ui_assets.{sh,ps1,bat} when those
// are run by hand. It replaces `python assetindex.py <dir>` one for one.
//
//	assetindex <assets_dir>
//
// The app never runs this: it calls internal/assets.Finish in-process and sets
// CS2VIEWER_SKIP_INDEX so the scripts skip the step. Output matches the Python
// entry point it replaced: every log line on stdout, and on failure the lines
// before the last plus "error: <message>" on stderr, exiting 1.
package main

import (
	"fmt"
	"os"

	"github.com/cs2viewer/demoinfocs/internal/assets"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: assetindex <assets_dir>")
		os.Exit(2)
	}
	ok, msg, lines := assets.Finish(os.Args[1])
	if !ok && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "error: "+msg)
		os.Exit(1)
	}
}
