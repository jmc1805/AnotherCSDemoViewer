package cliprecord

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// This file is the platform seam for watch mode's CS2 launch. Windows starts
// cs2.exe directly. Linux cannot: game/cs2.sh refuses to run outside Steam's
// "sniper" container runtime, so the launch goes through Steam itself
// (`steam -applaunch 730 <args>`), which forwards the arguments to the game.

// cs2LinuxBin is where a Linux install keeps the game binary.
var cs2LinuxBin = filepath.Join("game", "bin", "linuxsteamrt64", "cs2")

// CS2Installed reports whether gameDir holds a CS2 install of either
// platform. Recording still needs the Windows binary (HLAE), so it keeps
// using CS2ExePath; watch mode and the Settings page use this.
func CS2Installed(gameDir string) bool {
	return isFile(CS2ExePath(gameDir)) || isFile(filepath.Join(gameDir, cs2LinuxBin))
}

// linuxCS2Candidates are the usual native and Flatpak Steam libraries.
func linuxCS2Candidates() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	const app = "Counter-Strike Global Offensive"
	var out []string
	for _, root := range []string{
		filepath.Join(home, ".local", "share", "Steam"),
		filepath.Join(home, ".steam", "steam"),
		filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".local", "share", "Steam"),
	} {
		out = append(out, filepath.Join(root, "steamapps", "common", app))
	}
	return out
}

// steamLaunchArgv builds `steam -applaunch 730 <game args>`. CS2WatchLaunchArgs
// starts with the exe and -steam, both meaningless when Steam does the launch.
func steamLaunchArgv(steamBin, cfgName string, netconPort int) []string {
	args := CS2WatchLaunchArgs("", cfgName, netconPort, true)
	rest := args[1:]
	if len(rest) > 0 && rest[0] == "-steam" {
		rest = rest[1:]
	}
	return append([]string{steamBin, "-applaunch", "730"}, rest...)
}

// gameProcess stands in for CS2 when Steam launched it: the handle we hold is
// Steam's short-lived helper, not the game, so liveness is "cs2 is running",
// with a grace period because the game takes a while to appear at all.
type gameProcess struct{ started time.Time }

const gameStartGrace = 90 * time.Second

func (p *gameProcess) Running() bool {
	return time.Since(p.started) < gameStartGrace || cs2IsRunning()
}
func (p *gameProcess) ExitCode() int { return 0 }

// startWatchCS2 launches CS2 for watch mode on the current platform.
var startWatchCS2 = func(gameDir, cfgName string, port int) (process, error) {
	if runtime.GOOS != "linux" {
		cs2Exe := CS2ExePath(gameDir)
		return startVisible(CS2WatchLaunchArgs(cs2Exe, cfgName, port, true), filepath.Dir(cs2Exe))
	}
	steam, err := exec.LookPath("steam")
	if err != nil {
		return nil, clipErrorf("Steam was not found on PATH - CS2 has to be started through " +
			"Steam on Linux. Install/launch Steam, or start CS2 yourself with " +
			"-console -insecure and load the demo.")
	}
	if _, err := startVisible(steamLaunchArgv(steam, cfgName, port), gameDir); err != nil {
		return nil, err
	}
	return &gameProcess{started: time.Now()}, nil
}

// cs2Running is the non-Windows half of cs2IsRunning.
func cs2RunningPgrep() bool {
	out, _, code, err := runHelper(10*time.Second, "pgrep", "-x", "cs2")
	return err == nil && code == 0 && len(bytes.TrimSpace(out)) > 0
}
