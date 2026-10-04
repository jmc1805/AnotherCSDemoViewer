package cliprecord

// Watch mode's live session (clip_record.py's _WATCH_SESSION and
// launch_demo_at()): the CS2 this process launched, and the jumps driven into
// it. Nothing here injects anything - CS2 is launched plain and steered over
// its own TCP console (see netcon.go).
//
// How a click becomes a jump:
//
//   - LaunchDemoAt decides what the jump must do first (launch CS2, load the
//     demo, wait for a load already under way, or just seek), starts it on a
//     goroutine and returns at once - CS2 takes tens of seconds to load a demo.
//   - The jump is a job. It reports each step, and the browser polls it
//     (WatchJobStatus), so the user sees the real outcome rather than the
//     intention.
//   - "Loaded" means CS2 confirmed it. A playdemo can fail without a word
//     (CS2 in its menu, a Steam dialog in the way) and a seek into a CS2 with
//     no demo is ignored silently, so the session never assumes the demo it
//     asked for is the demo that is playing - it waits for the game's own
//     "Demo Skipping finished" line.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cs2viewer/demoinfocs/internal/paths"
	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// watchSession is _WATCH_SESSION + _WATCH_LOCK: the CS2 this process
// launched, keyed on its process handle rather than just its port, because
// once CS2 exits the ephemeral port goes back to the OS and could belong to
// anything.
//
// demPath is the demo last ASKED for. verified says CS2 confirmed a seek on
// it since (the game's own "Demo Skipping finished" line - the one signal
// measured on a real install), and loading says a playdemo for it is still
// waiting for that confirmation. Only verified lets a click skip the reload.
// gen counts jumps: each click supersedes the one before it.
var watchSession struct {
	mu       sync.Mutex
	proc     process
	port     int
	demPath  string
	verified bool
	loading  bool
	gen      uint64
}

// watchSessionPort matches watch_session_port(): 0 when nothing of ours is
// running. The caller holds watchSession.mu.
func watchSessionPort() int {
	if watchSession.proc == nil || !watchSession.proc.Running() {
		return 0
	}
	return watchSession.port
}

// WatchSessionPort is watchSessionPort under the session lock.
func WatchSessionPort() int {
	watchSession.mu.Lock()
	defer watchSession.mu.Unlock()
	return watchSessionPort()
}

func setWatchSession(proc process, port int, demPath string) {
	watchSession.proc, watchSession.port, watchSession.demPath = proc, port, demPath
	watchSession.verified, watchSession.loading = false, false
}

// ── jobs: what the browser polls ─────────────────────────────────────────

// Watch job states. "superseded" is a job a newer click took the console
// from; the browser stops polling it quietly.
const (
	WatchStarting   = "starting"
	WatchLoading    = "loading"
	WatchJumping    = "jumping"
	WatchDone       = "done"
	WatchFailed     = "failed"
	WatchSuperseded = "superseded"
)

// WatchStatus is one job's state as GET /demo/watch/status reports it.
type WatchStatus struct {
	State   string
	Message string
}

type watchJob struct {
	id  string
	gen uint64

	mu     sync.Mutex
	status WatchStatus
}

func (j *watchJob) set(state, msg string) {
	j.mu.Lock()
	j.status = WatchStatus{State: state, Message: msg}
	j.mu.Unlock()
	watchLog(fmt.Sprintf("job %s: %s - %s", j.id, state, msg))
}

// watchJobs keeps the recent jobs. A status is only read while one toast is
// polling it, so the newest watchJobsKept are plenty.
var watchJobs = struct {
	mu    sync.Mutex
	byID  map[string]*watchJob
	order []string
}{byID: map[string]*watchJob{}}

const watchJobsKept = 32

func newWatchJob(gen uint64, state, msg string) *watchJob {
	var b [8]byte
	_, _ = rand.Read(b[:])
	j := &watchJob{id: hex.EncodeToString(b[:]), gen: gen, status: WatchStatus{State: state, Message: msg}}
	watchJobs.mu.Lock()
	defer watchJobs.mu.Unlock()
	watchJobs.byID[j.id] = j
	watchJobs.order = append(watchJobs.order, j.id)
	for len(watchJobs.order) > watchJobsKept {
		delete(watchJobs.byID, watchJobs.order[0])
		watchJobs.order = watchJobs.order[1:]
	}
	return j
}

// WatchJobStatus reports a job's state; false for an unknown (or long
// forgotten) id.
func WatchJobStatus(id string) (WatchStatus, bool) {
	watchJobs.mu.Lock()
	j := watchJobs.byID[id]
	watchJobs.mu.Unlock()
	if j == nil {
		return WatchStatus{}, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status, true
}

// ── driving one jump ─────────────────────────────────────────────────────

// watchMode is what a jump must do before it can seek.
type watchMode int

const (
	// modeFresh: CS2 was just launched with the watch cfg, whose playdemo is
	// already queued - wait for the console, then for the demo.
	modeFresh watchMode = iota
	// modeWait: a playdemo for this demo is still loading (an earlier click
	// is waiting on it) - don't restart the load, just wait for it.
	modeWait
	// modeVerified: CS2 confirmed this demo earlier - seek at once, and
	// reload it if the seek is not confirmed quickly (it may have ended or
	// been quit since).
	modeVerified
	// modeLoad: play the demo over the console first (another demo is open,
	// or the last attempt on this one failed).
	modeLoad
)

type watchRequest struct {
	port int
	// connectWait: how long the console gets to answer. Long for a CS2 that
	// is still starting, short for one whose console was just seen alive.
	connectWait time.Duration
	tick        int
	focusPlayer string
	demPath     string
	mode        watchMode
}

// quickSeekAttempts: how many seeks a modeVerified jump tries before it
// stops trusting that the demo is still loaded. Two, because CS2 prints
// nothing for a seek to the tick it is already on - netconTryJump alternates
// the target by one tick, so two attempts always include a real move.
const quickSeekAttempts = 2

// netconSend writes console lines, each checked by the same offline guard
// every cfg line passes - the socket is a second way to type into the same
// console, so it gets the same rule.
func netconSend(conn net.Conn, lines ...string) error {
	if err := AssertOfflineOnly(lines); err != nil {
		return err
	}
	for _, ln := range lines {
		if err := writeLine(conn, ln); err != nil {
			return err
		}
	}
	return nil
}

// startJumpThread runs a jump in the background: CS2 needs tens of seconds
// to reach a demo. A seam, so the session tests need no game.
var startJumpThread = func(j *watchJob, r watchRequest) {
	go func() {
		// A panic here would end the whole app, not just this jump.
		defer func() {
			if rec := recover(); rec != nil {
				j.set(WatchFailed, fmt.Sprintf("Unexpected error while driving CS2: %v", rec))
			}
		}()
		driveWatch(j, r)
	}()
}

// driveWatch connects to the session's console and gets CS2 onto the moment,
// reporting every step on the job and recording on the session whether the
// demo is now known to be loaded.
func driveWatch(j *watchJob, r watchRequest) {
	cancelled := func() bool {
		watchSession.mu.Lock()
		defer watchSession.mu.Unlock()
		return watchSession.gen != j.gen
	}
	// settle records the outcome on the session - only if no newer click has
	// taken over, and only for the demo this job was about.
	settle := func(verified bool) {
		watchSession.mu.Lock()
		defer watchSession.mu.Unlock()
		if watchSession.gen == j.gen && watchSession.demPath == r.demPath {
			watchSession.verified, watchSession.loading = verified, false
		}
	}
	landing := watchLandingTick(r.tick)
	who := ""
	if r.focusPlayer != "" {
		who = fmt.Sprintf(" from %s's POV", r.focusPlayer)
	}

	if r.connectWait > netconSwitchConnectTimeout {
		j.set(WatchStarting, "CS2 is starting - waiting for its console…")
	}
	conn := netconConnect(r.port, r.connectWait)
	if conn == nil {
		settle(false)
		j.set(WatchFailed, fmt.Sprintf("CS2's console never answered (port %d), so the jump could not be "+
			"made. If CS2 is open, press %s in game to jump; otherwise close it and click again.",
			r.port, WatchJumpKey))
		return
	}
	defer netconClose(conn, NetconCloseDrain)

	fail := func(err error) {
		if err == errSeekCancelled {
			j.set(WatchSuperseded, "A newer jump took over.")
			return
		}
		settle(false)
		j.set(WatchFailed, fmt.Sprintf("Lost CS2's console (%v). Press %s in game to jump manually.", err, WatchJumpKey))
	}

	// The F8 fallback bind is only in the cfg a fresh launch runs; re-arm it
	// for THIS moment, or after a reuse it jumps to the previous one.
	if r.mode != modeFresh {
		if err := netconSend(conn, BuildWatchCfgLines(r.demPath, r.tick, r.focusPlayer, WatchJumpKey)[0]); err != nil {
			fail(err)
			return
		}
	}

	mode := r.mode
	if mode == modeVerified {
		j.set(WatchJumping, fmt.Sprintf("Jumping to tick %d%s…", landing, who))
		seeked, _, err := netconSeekLoop(conn, r.tick, r.focusPlayer, seekLimits{
			timeout: NetconReadyTimeout, maxAttempts: quickSeekAttempts, cancelled: cancelled})
		if err != nil {
			fail(err)
			return
		}
		if seeked {
			settle(true)
			j.set(WatchDone, fmt.Sprintf("In CS2: tick %d%s, paused - press space to play.", landing, who))
			return
		}
		// No confirmation: the demo is not playing any more (it ended, was
		// quit, or never loaded). Load it again, then seek.
		mode = modeLoad
	}
	if mode == modeLoad {
		if err := netconSend(conn, fmt.Sprintf(`playdemo "%s"`, r.demPath)); err != nil {
			fail(err)
			return
		}
		watchSession.mu.Lock()
		if watchSession.gen == j.gen {
			watchSession.verified, watchSession.loading = false, true
		}
		watchSession.mu.Unlock()
	}
	j.set(WatchLoading, "CS2 is loading the demo…")
	seeked, _, err := netconSeekLoop(conn, r.tick, r.focusPlayer, seekLimits{
		timeout: NetconReadyTimeout, cancelled: cancelled})
	if err != nil {
		fail(err)
		return
	}
	if !seeked {
		settle(false)
		j.set(WatchFailed, fmt.Sprintf("CS2 never confirmed the demo loaded (waited %s). Check the CS2 "+
			"window: if the demo is open, press %s to jump; if it is in the menu, click again to "+
			"reload it.", NetconReadyTimeout.Round(time.Second), WatchJumpKey))
		return
	}
	settle(true)
	j.set(WatchDone, fmt.Sprintf("In CS2: tick %d%s, paused - press space to play.", landing, who))
}

// netconSwitchConnectTimeout is netcon_switch_demo()'s timeout=5: how long a
// session's console gets to answer before it counts as gone.
var netconSwitchConnectTimeout = 5 * time.Second

// watchLog matches _watch_log(): stderr, unbuffered, so the jump thread's
// progress reaches a log file.
var watchLog = func(msg string) { fmt.Fprintf(os.Stderr, "[demo watch] %s\n", msg) }

// SetWatchLog redirects the demo-watch jump thread's diagnostics. The desktop
// build calls it once at startup, before anything can serve a request: linked
// -H windowsgui it has no stderr at all, so without this the netcon progress
// that desktop.py's _LogStream captured into app.log would simply vanish - and
// a demo jump that silently does nothing is the failure that log exists for.
// The message is passed WITHOUT the "[demo watch] " prefix, so the sink can
// apply its own.
func SetWatchLog(f func(msg string)) {
	if f == nil {
		watchLog = func(msg string) { fmt.Fprintf(os.Stderr, "[demo watch] %s\n", msg) }
		return
	}
	watchLog = f
}

// watchReadyFn is the seam test_launch_demo_at_* stub, so the session paths
// are exercised without a configured CS2 install.
var watchReadyFn = WatchReady

// consoleAnswers is the liveness probe for a session's console: a connect,
// nothing written. A seam for the session tests.
var consoleAnswers = func(port int) bool {
	conn := netconConnect(port, netconSwitchConnectTimeout)
	if conn == nil {
		return false
	}
	_ = conn.Close()
	return true
}

// normcase is os.path.normcase: case-folded with forward slashes turned to
// backslashes on Windows, the identity elsewhere.
func normcase(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	return pyval.Lower(strings.ReplaceAll(p, "/", `\`))
}

// LaunchDemoAt matches launch_demo_at(): put CS2 on demPath at tick from
// focusPlayer's POV, reusing a CS2 this process launched whenever it can,
// and only launching when nothing of ours is running. Returns the first
// message and the job id whose status says how it actually went; a
// *ClipError is the user-facing refusal, anything else an unexpected failure.
//
// The first message never claims the jump happened - that is the job's to
// report, once CS2 has confirmed it.
func LaunchDemoAt(cfg *paths.Config, demPath string, tick int, focusPlayer string) (string, string, error) {
	settings, err := LoadSettings(cfg)
	if err != nil {
		return "", "", err
	}
	if !watchReadyFn(settings) {
		return "", "", &ClipError{"Not configured - set the CS2 game directory in Settings first " +
			"(CS2 Installation card)."}
	}
	if !isFile(demPath) {
		return "", "", clipErrorf("Original demo not found: %s", demPath)
	}

	watchSession.mu.Lock()
	defer watchSession.mu.Unlock()
	if port := watchSessionPort(); port != 0 {
		// While CS2 is still starting with a demo queued its console is not
		// open yet - that is not a dead session, so wait for the console
		// instead of discarding the session (cs2IsRunning would then refuse
		// the click as a CS2 we did not start).
		alive := consoleAnswers(port)
		if alive || watchSession.loading {
			wait := netconSwitchConnectTimeout
			if !alive {
				wait = NetconConnectTimeout
			}
			mode := modeLoad
			msg := "CS2 is already open - loading this demo…"
			if normcase(watchSession.demPath) == normcase(demPath) {
				switch {
				case watchSession.verified:
					mode, msg = modeVerified, "CS2 is already open on this demo - jumping…"
				case watchSession.loading:
					mode, msg = modeWait, "CS2 is still loading this demo - it will jump once it is in…"
				default:
					// Requested earlier but never confirmed, and no load is
					// under way: that load failed, so load it again.
					msg = "CS2 is open but this demo is not confirmed loaded - reloading it…"
				}
			}
			watchSession.gen++
			if mode == modeLoad {
				watchSession.demPath, watchSession.verified, watchSession.loading = demPath, false, true
			}
			j := newWatchJob(watchSession.gen, WatchStarting, msg)
			startJumpThread(j, watchRequest{port: port, connectWait: wait, tick: tick,
				focusPlayer: focusPlayer, demPath: demPath, mode: mode})
			return msg, j.id, nil
		}
		// The console stopped answering: start a fresh one.
		setWatchSession(nil, 0, "")
	}

	if cs2IsRunning() {
		return "", "", &ClipError{"CS2 is already running, but it was not started from here so " +
			"there is no console to drive - close it and click again, or " +
			"load the demo yourself in game."}
	}

	gameDir := *settings.CS2GameDir
	cfgDir := CS2CfgDir(gameDir)
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return "", "", err
	}
	cfgPath, err := WriteWatchCfg(cfgDir, demPath, tick, focusPlayer, WatchCfgName)
	if err != nil {
		return "", "", err
	}
	// Source's exec takes the cfg name without its extension.
	cfgName, _ := splitext(filepath.Base(cfgPath))
	port, err := PickFreePort()
	if err != nil {
		return "", "", err
	}
	proc, err := startWatchCS2(gameDir, cfgName, port)
	if err != nil {
		return "", "", clipErrorf("Could not launch CS2: %v", err)
	}
	setWatchSession(proc, port, demPath)
	watchSession.loading = true
	watchSession.gen++
	msg := fmt.Sprintf("CS2 is starting with the demo - it will jump by itself once loaded, "+
		"and this message will say when it has. If it does not, press %s in game. "+
		"CS2 was launched with -insecure, so close and restart it normally before "+
		"playing an official match.", WatchJumpKey)
	j := newWatchJob(watchSession.gen, WatchStarting, msg)
	startJumpThread(j, watchRequest{port: port, connectWait: NetconConnectTimeout, tick: tick,
		focusPlayer: focusPlayer, demPath: demPath, mode: modeFresh})
	return msg, j.id, nil
}
