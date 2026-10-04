// Package cliprecord is the Go destination for clip_record.py, per
// GO_MIGRATION.md's Phase 6. This file is Phase 0's Spike B: the netcon TCP
// console client, ported and tested in isolation before the rest of
// clip_record.py exists, because it is the single highest-novelty, most
// safety-adjacent piece of the whole migration (see GO_MIGRATION.md's risk
// register, #2).
//
// CS2 still supports Source's TCP console (-netconport <port>) - verified
// empirically on a real install (2026-08-18, see clip_record.py's module
// docstring): the socket accepts a connection ~1s after launch,
// "spec_player X; demo_gototick N; demo_pause" executes, and the game's own
// console stream answers with lines like:
//
//	Demo Skipping: skipping to demo tick 19680 …
//	Demo Skipping finished at tick 19680
//	CGameRules - paused on tick 22243
//
// Two things learned in that same session, both designed around below:
//   - An unknown or ignored command produces NO output on the netcon stream,
//     so silence never proves success - the jump is retried until the game
//     prints its own "Demo Skipping finished" line.
//   - The listener binds 0.0.0.0, not loopback, and CS2 offers no way to
//     restrict it, so a fresh ephemeral port is used per launch and the F8
//     bind (clip_record.py's build_watch_cfg_lines) stays in the cfg as a
//     fallback for when netcon can't be reached at all.
package cliprecord

import (
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	// TickRate matches clip_record.py's TICKRATE.
	TickRate = 64

	// WatchJumpKey matches clip_record.py's WATCH_JUMP_KEY - the F8 bind
	// that is always armed as a fallback for when netcon can't be reached.
	WatchJumpKey = "F8"

	// WatchPrerollTicks: how far before the moment to land, so it has some
	// run-up instead of starting on the kill itself. Matches
	// clip_record.py's WATCH_PREROLL_TICKS = TICKRATE * 5.
	WatchPrerollTicks = TickRate * 5

	// netconSeekDone is the substring of CS2's own console output that
	// confirms a seek actually landed - matches clip_record.py's
	// _NETCON_SEEK_DONE. Confirmation is the game's own line, never
	// silence: an ignored or too-early command prints nothing on this
	// channel at all.
	netconSeekDone = "demo skipping finished"
)

// These four are vars, not consts, because the Python originals
// (NETCON_CONNECT_TIMEOUT, NETCON_READY_TIMEOUT, NETCON_RETRY_SECONDS,
// NETCON_CLOSE_DRAIN) are deliberately overridden by tests to keep them
// fast - see netcon_test.go.
var (
	// NetconConnectTimeout: how long to wait for CS2 to open the port at
	// all.
	NetconConnectTimeout = 90 * time.Second
	// NetconReadyTimeout: how long to keep retrying the jump while the
	// demo loads.
	NetconReadyTimeout = 240 * time.Second
	// NetconRetrySeconds: gap between jump attempts.
	NetconRetrySeconds = 4 * time.Second
	// NetconCloseDrain: seconds spent draining the socket before closing
	// it - see netconClose.
	NetconCloseDrain = 2 * time.Second
	// netconSeekDrain: how long one seek attempt listens for the game's
	// confirmation (clip_record.py's 5 s). A var only so tests can shorten it.
	netconSeekDrain = 5 * time.Second
)

// unbindableNameChars mirrors clip_record.py's _UNBINDABLE_NAME_CHARS: a
// name is embedded unquoted inside a bind's own quoted string (a Source
// config has no escape for a nested quote), so a name containing either of
// these would break the bind or inject a second command into it. Such a
// player simply gets the seek without the POV - never a broken cfg.
var unbindableNameChars = []string{`"`, ";"}

// unquotableNameChars is the same guard for a line that CAN quote the name -
// a console socket write, or a cfg line of its own. Only a literal quote is
// inexpressible there (Source has no escape for one); a semicolon inside a
// quoted argument is just a character, so such a player keeps their POV
// instead of losing it the way the bind makes them.
var unquotableNameChars = []string{`"`}

func containsAny(s string, substrings []string) bool {
	for _, sub := range substrings {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// PickFreePort returns an ephemeral port the OS says is free right now.
// CS2's console listener binds 0.0.0.0, so a fixed well-known port would be
// both guessable and prone to colliding with whatever else is running - this
// is asked for fresh per launch and handed straight to CS2. Matches
// clip_record.py's pick_free_port().
func PickFreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// CS2WatchLaunchArgs is argv for launching CS2 directly - no HLAE, no hook
// DLL, no injection. Matches clip_record.py's cs2_watch_launch_args().
// -netconport opens the TCP console NetconJump drives to perform the jump
// itself; omit it (netconPort == 0) and the cfg's F8 bind is the only way to
// reach the moment.
func CS2WatchLaunchArgs(cs2Exe, cfgName string, netconPort int, insecure bool) []string {
	args := []string{cs2Exe, "-steam", "-console"}
	if insecure {
		args = append(args, "-insecure")
	}
	if netconPort != 0 {
		args = append(args, "-netconport", fmt.Sprintf("%d", netconPort))
	}
	return append(args, "+exec", cfgName)
}

// watchLandingTick matches clip_record.py's watch_landing_tick(): where a
// jump actually lands, WatchPrerollTicks before the moment.
func watchLandingTick(tick int) int {
	landing := tick - WatchPrerollTicks
	if landing < 0 {
		return 0
	}
	return landing
}

// watchJumpCommand matches clip_record.py's watch_jump_command(): the one
// console command line that jumps to the moment - spectate the player,
// seek, pause.
//
// offset nudges the seek target by a tick and exists only for
// netconTryJump - see its comment for why. The key-bind path (not ported
// here; that's clip_record.py's build_watch_cfg_lines, unrelated to netcon)
// always uses offset 0.
func watchJumpCommand(tick int, focusPlayer string, offset int) string {
	landing := watchLandingTick(tick) + offset
	var parts []string
	if focusPlayer != "" && !containsAny(focusPlayer, unbindableNameChars) {
		// Unquoted, and that is a REAL limitation of the bind, not a
		// preference: a Source cfg has no escape for a quote nested
		// inside the bind's own quoted string. CS2's spec_player reads
		// Arg(1), so a name with a space ("depre??ed melkiy") ends at
		// the space and the bind silently spectates nobody - see
		// BuildSpecCfgLines for how that was measured, and note the
		// bind is only the fallback for when netcon cannot be reached.
		// netconJumpLines below has no such constraint and quotes.
		parts = append(parts, "spec_player "+focusPlayer)
	}
	parts = append(parts, fmt.Sprintf("demo_gototick %d", landing))
	parts = append(parts, "demo_pause")
	return strings.Join(parts, "; ")
}

// netconConnect connects to CS2's console, retrying until it exists.
// Returns nil if CS2 never opened it (wrong build, blocked port, launch
// failed) - in which case the caller falls back to the F8 bind. Matches
// clip_record.py's _netcon_connect().
func netconConnect(port int, timeout time.Duration) net.Conn {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err == nil {
			return conn
		}
		time.Sleep(2 * time.Second)
	}
	return nil
}

// netconDrain reads whatever the game has printed for up to `seconds`,
// lowercased. The console stream is chatty and asynchronous, so callers
// match on substrings rather than expecting a reply to line up with a
// request. Matches clip_record.py's _netcon_drain(): a per-read timeout is
// tolerated and simply causes another attempt (mirroring Python's
// `except socket.timeout: pass` inside the loop), while any other read
// error, or the peer closing, ends the drain early.
func netconDrain(conn net.Conn, seconds time.Duration) string {
	deadline := time.Now().Add(seconds)
	var out []byte
	buf := make([]byte, 8192)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := conn.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			break // peer closed or a real error: nothing left to drain
		}
		if n == 0 {
			break
		}
	}
	return strings.ToLower(string(out))
}

// specPlayerLine is the POV command as a STANDALONE console line, where
// the name can be quoted and so may contain spaces. Everything that writes
// straight to CS2's console uses this; only the F8 bind, which nests inside
// its own quoted string, cannot. See BuildSpecCfgLines for what an unquoted
// name costs.
func specPlayerLine(focusPlayer string) string {
	return fmt.Sprintf(`spec_player "%s"`, focusPlayer)
}

// netconJumpLines is watchJumpCommand's console-socket twin: the same three
// commands, one per line, with the name quoted. Splitting the bind string on
// "; " would have re-used its unquotable form for no reason - the socket is
// not a bind.
func netconJumpLines(tick int, focusPlayer string, offset int) []string {
	var lines []string
	if focusPlayer != "" && !containsAny(focusPlayer, unquotableNameChars) {
		lines = append(lines, specPlayerLine(focusPlayer))
	}
	lines = append(lines, fmt.Sprintf("demo_gototick %d", watchLandingTick(tick)+offset))
	return append(lines, "demo_pause")
}

// netconTryJump sends the jump once and reports whether the game confirmed
// the seek. Matches clip_record.py's _netcon_try_jump().
//
// offset alternates the target between the landing tick and one tick past
// it, because CS2 prints NOTHING for a seek to the tick it is already
// sitting on - indistinguishable from a seek ignored because the demo
// hadn't loaded yet. Observed on a real run (2026-08-18): once an earlier
// attempt had parked the demo on the target, every later attempt looked
// like a failure and the loop spun until it timed out. Alternating
// guarantees at least one of any two consecutive attempts is a real move.
func netconTryJump(conn net.Conn, tick int, focusPlayer string, offset int) (bool, error) {
	for _, line := range netconJumpLines(tick, focusPlayer, offset) {
		if err := writeLine(conn, line); err != nil {
			return false, err
		}
	}
	return strings.Contains(netconDrain(conn, netconSeekDrain), netconSeekDone), nil
}

func writeLine(conn net.Conn, line string) error {
	_, err := conn.Write([]byte(line + "\n"))
	return err
}

// netconClose closes a console connection without throwing away what was
// just written. Matches clip_record.py's _netcon_close() - see that
// function's docstring and this package's doc comment for the full
// rationale. This is NOT tidiness: it is the difference between the last
// command arriving and being discarded.
//
// CS2 streams console output continuously and this client reads only the
// lines it needs, so there is essentially always unread data sitting in the
// receive buffer. Closing a connection in that state makes the OS abort it
// with an RST instead of a graceful FIN, and an RST discards data still in
// flight - so the final spec_player, written a microsecond before the
// close, never reaches the game. Measured on loopback against a stand-in
// console (in the original Python), that lost the POV re-assert in roughly
// one run in five.
//
// The graceful sequence is half-close (flush our side, send EOF), then read
// until the peer closes back or the deadline passes, then close.
func netconClose(conn net.Conn, drain time.Duration) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	deadline := time.Now().Add(drain)
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := conn.Read(buf)
		if err != nil {
			// A read timeout (no data within 200ms - we've caught up
			// with the stream) or any other error (peer already gone)
			// both end the drain the same way the Python client's
			// single try/except OSError around its whole drain loop
			// does: stop draining, then close.
			break
		}
		if n == 0 {
			break // peer closed: everything we sent was accepted
		}
	}
	_ = conn.Close()
}

// netconDriveSeek runs the retry loop and the two post-seek re-asserts
// (the landing-tick correction when an odd attempt lands one tick past the
// mark, and the POV re-assert), mirroring netcon_jump()'s single
// try/except OSError block in Python: any write/read failure anywhere in
// here is reported the same way, rather than the retry loop and the
// re-asserts having separate error handling.
func netconDriveSeek(conn net.Conn, tick int, focusPlayer string) (seeked bool, attempts int, err error) {
	return netconSeekLoop(conn, tick, focusPlayer, seekLimits{timeout: NetconReadyTimeout})
}

// seekLimits bounds one netconSeekLoop. maxAttempts 0 means "until timeout";
// cancelled, when set, is polled between attempts so a newer jump can take
// the console over instead of two loops steering one CS2 against each other.
type seekLimits struct {
	timeout     time.Duration
	maxAttempts int
	cancelled   func() bool
}

// errSeekCancelled ends a loop a newer jump superseded.
var errSeekCancelled = fmt.Errorf("superseded by a newer jump")

func netconSeekLoop(conn net.Conn, tick int, focusPlayer string, lim seekLimits) (seeked bool, attempts int, err error) {
	deadline := time.Now().Add(lim.timeout)
	offset := 0
	for time.Now().Before(deadline) && !seeked {
		if lim.maxAttempts > 0 && attempts >= lim.maxAttempts {
			break
		}
		if lim.cancelled != nil && lim.cancelled() {
			return false, attempts, errSeekCancelled
		}
		attempts++
		offset = attempts % 2
		seeked, err = netconTryJump(conn, tick, focusPlayer, offset)
		if err != nil {
			return false, attempts, err
		}
		if !seeked && (lim.maxAttempts == 0 || attempts < lim.maxAttempts) {
			time.Sleep(NetconRetrySeconds)
		}
	}
	if seeked && lim.cancelled != nil && lim.cancelled() {
		// Landed, but a newer click already owns the console: leave the
		// POV and the landing correction to it.
		return seeked, attempts, errSeekCancelled
	}
	if seeked && offset != 0 {
		// Landed one tick past the mark on an odd attempt - step back
		// onto it. This one is always a real move, so it is never
		// silent.
		if err = writeLine(conn, fmt.Sprintf("demo_gototick %d", watchLandingTick(tick))); err == nil {
			err = writeLine(conn, "demo_pause")
		}
		if err != nil {
			return seeked, attempts, err
		}
	}
	if seeked && focusPlayer != "" && !containsAny(focusPlayer, unquotableNameChars) {
		// Re-assert the POV now that the seek has landed: this is the
		// moment the HLAE path can only approximate with addAtTick, and
		// the reason its recordings sometimes followed the wrong
		// player.
		if err = writeLine(conn, specPlayerLine(focusPlayer)); err == nil {
			err = writeLine(conn, "demo_pause")
		}
		if err != nil {
			return seeked, attempts, err
		}
	}
	return seeked, attempts, nil
}

// NetconJump connects to a launched CS2 and drives it to the moment.
// Returns true when the seek was confirmed by the game's own console
// output. Matches clip_record.py's netcon_jump().
//
// Intended to run on a background goroutine (as clip_record.py's caller
// runs it on a background thread): CS2 takes tens of seconds to reach the
// demo, and whatever started it must not block on this. Failure is never
// fatal - the F8 bind in the watch cfg is still armed, so the user can
// always jump manually.
func NetconJump(port, tick int, focusPlayer string, onLog func(string)) bool {
	log := func(msg string) {
		if onLog != nil {
			onLog(msg)
		}
	}

	conn := netconConnect(port, NetconConnectTimeout)
	if conn == nil {
		log(fmt.Sprintf("netcon: CS2 never opened port %d; leaving the F8 bind to do the job", port))
		return false
	}
	defer netconClose(conn, NetconCloseDrain)

	seeked, attempts, err := netconDriveSeek(conn, tick, focusPlayer)
	if err != nil {
		log(fmt.Sprintf("netcon: connection lost (%v)", err))
		return false
	}
	if seeked {
		log(fmt.Sprintf("netcon: jumped to the moment (attempt %d)", attempts))
	} else {
		log(fmt.Sprintf("netcon: the game never confirmed the seek; press %s in game to jump manually", WatchJumpKey))
	}
	return seeked
}
