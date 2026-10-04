package desktop

import (
	"os/exec"
	"runtime"

	"github.com/cs2viewer/demoinfocs/internal/procutil"
)

// OpenBrowser is webbrowser.open(): best-effort, and deliberately silent about
// failing. The caller has already logged the URL, and a browser that will not
// start is not a reason to take the server down.
//
// The helper carries procutil's no-window attributes for the same reason every
// other helper subprocess in this repo does: in a console-less build each
// console child would otherwise flash its own window (CLAUDE.md, "Every helper
// subprocess takes NO_WINDOW"). CS2 and HLAE remain the only launches without
// it, and neither goes through here.
func OpenBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.SysProcAttr = procutil.SysProcAttr()
	_ = cmd.Start()
}
