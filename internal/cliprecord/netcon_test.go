package cliprecord

// Ported from test/clip_record_test.py's netcon section, literally: the
// fake console harness and every assertion are translated from that file,
// not re-derived from reading netcon.go. Per GO_MIGRATION.md's parity
// strategy, the Python test is the oracle.

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCS2Console is a minimal stand-in for CS2's -netconport listener,
// ported from test/clip_record_test.py's _FakeCS2Console.
//
// readyAfter delays the demo-loaded answer by N demo_gototick probes, so a
// test can exercise the "still loading" path; confirmSeek toggles the
// console line NetconJump looks for.
type fakeCS2Console struct {
	readyAfter  int
	confirmSeek bool
	atTick      *int // nil == Python's None: "playback isn't parked anywhere yet"
	// inMenu: no demo is playing (it ended, was quit, or never loaded) until
	// a playdemo arrives - every seek before that is ignored, silently, as a
	// real CS2 in its main menu ignores it.
	inMenu bool

	mu       sync.Mutex
	received []string
	probes   int

	port     int
	listener net.Listener
}

func newFakeCS2Console(t *testing.T) *fakeCS2Console {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake console listen: %v", err)
	}
	f := &fakeCS2Console{
		confirmSeek: true,
		listener:    l,
		port:        l.Addr().(*net.TCPAddr).Port,
	}
	go f.serve()
	return f
}

func (f *fakeCS2Console) serve() {
	conn, err := f.listener.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))

	var buf []byte
	readBuf := make([]byte, 4096)
	for {
		n, err := conn.Read(readBuf)
		if n > 0 {
			buf = append(buf, readBuf[:n]...)
		}
		for {
			idx := strings.IndexByte(string(buf), '\n')
			if idx < 0 {
				break
			}
			line := strings.TrimSpace(string(buf[:idx]))
			buf = buf[idx+1:]
			if line == "" {
				continue
			}
			f.mu.Lock()
			f.received = append(f.received, line)
			f.mu.Unlock()
			reply := f.reply(line)
			if len(reply) > 0 {
				if _, werr := conn.Write(reply); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (f *fakeCS2Console) reply(cmd string) []byte {
	if strings.HasPrefix(cmd, "playdemo") {
		f.mu.Lock()
		f.inMenu, f.atTick = false, nil
		f.mu.Unlock()
		return nil
	}
	if !strings.HasPrefix(cmd, "demo_gototick") {
		return nil // quiet commands print nothing
	}
	f.mu.Lock()
	if f.inMenu {
		f.mu.Unlock()
		return nil
	}
	f.probes++
	probes := f.probes
	f.mu.Unlock()

	// Still loading, or a game that never confirms: a real CS2 prints
	// nothing at all for a seek it ignores.
	if probes <= f.readyAfter || !f.confirmSeek {
		return nil
	}
	fields := strings.Fields(cmd)
	tick := fields[len(fields)-1]
	tickN, err := strconv.Atoi(tick)
	if err != nil {
		return nil
	}
	// ...and nothing for a seek to the tick it is ALREADY on.
	if f.atTick != nil && tickN == *f.atTick {
		return nil
	}
	f.atTick = &tickN
	return []byte("Demo Skipping: skipping to demo tick " + tick + "\r\n" +
		"Demo Skipping finished at tick " + tick + "\r\n")
}

// waitFor blocks until predicate(received) holds, or the timeout expires.
// NetconJump writes its trailing commands and returns without waiting for
// them to be read, so the fake's reader goroutine is still draining the
// connection when a test starts asserting - polling for the expected state
// keeps that race out of the assertions, matching
// _FakeCS2Console.wait_for's own comment.
func (f *fakeCS2Console) waitFor(timeout time.Duration, predicate func([]string) bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		f.mu.Lock()
		got := append([]string(nil), f.received...)
		f.mu.Unlock()
		if predicate(got) {
			return true
		}
		if time.Now().After(deadline) {
			return predicate(got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *fakeCS2Console) receivedSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.received...)
}

func (f *fakeCS2Console) close() {
	_ = f.listener.Close()
}

func countOf(items []string, target string) int {
	n := 0
	for _, it := range items {
		if it == target {
			n++
		}
	}
	return n
}

func indexOf(items []string, target string) int {
	for i, it := range items {
		if it == target {
			return i
		}
	}
	return -1
}

func anyHasPrefix(items []string, prefix string) bool {
	for _, it := range items {
		if strings.HasPrefix(it, prefix) {
			return true
		}
	}
	return false
}

// ── ported tests ──────────────────────────────────────────────────────────

func TestPickFreePortReturnsAUsablePort(t *testing.T) {
	port, err := PickFreePort()
	if err != nil {
		t.Fatalf("PickFreePort: %v", err)
	}
	if !(port > 1024 && port < 65536) {
		t.Fatalf("expected a high, non-privileged port, got %d", port)
	}
}

func TestNetconLaunchArgIsOptIn(t *testing.T) {
	withPort := CS2WatchLaunchArgs(`C:\cs2.exe`, "w", 51423, true)
	if !containsAny(strings.Join(withPort, " "), []string{"-netconport"}) ||
		!containsAny(strings.Join(withPort, " "), []string{"51423"}) {
		t.Errorf("the port should be passed to CS2: %v", withPort)
	}
	without := CS2WatchLaunchArgs(`C:\cs2.exe`, "w", 0, true)
	if containsAny(strings.Join(without, " "), []string{"-netconport"}) {
		t.Errorf("expected -netconport omitted when no port is given (F8-only launch): %v", without)
	}
}

func TestNetconJumpDrivesTheMoment(t *testing.T) {
	fake := newFakeCS2Console(t)
	defer fake.close()

	if !NetconJump(fake.port, 20000, "Alice", nil) {
		t.Fatal("expected success when the game confirms the seek")
	}
	// The trailing commands (the re-asserted POV, the pause) are written
	// without waiting for a reply, so wait for the fake to have read them.
	alice := specPlayerLine("Alice")
	fake.waitFor(2*time.Second, func(got []string) bool {
		return countOf(got, alice) >= 2 && anyHasPrefix(got, "demo_pause")
	})

	received := fake.receivedSnapshot()
	landing := 20000 - WatchPrerollTicks
	spec := indexOf(received, alice)
	seek := indexOf(received, "demo_gototick "+strconv.Itoa(landing))
	if spec < 0 || seek < 0 || spec >= seek {
		t.Errorf("expected spec_player before demo_gototick, got %v", received)
	}
	if !anyHasPrefix(received, "demo_pause") {
		t.Errorf("expected the demo to land paused, got %v", received)
	}
	if countOf(received, alice) < 2 {
		t.Errorf("expected the POV to be re-asserted after the seek lands, got %v", received)
	}
}

// TestNetconJumpQuotesANameWithASpace is the watch-mode half of the bug that
// cost the clip recorder five of seven POVs: CS2's spec_player reads Arg(1),
// so an unquoted "depre??ed melkiy" ends at the space and spectates nobody.
// A console socket write is a top-level command and CAN quote, unlike the F8
// bind - so here the name must arrive whole.
func TestNetconJumpQuotesANameWithASpace(t *testing.T) {
	const name = "depre??ed melkiy"
	fake := newFakeCS2Console(t)
	defer fake.close()

	if !NetconJump(fake.port, 20000, name, nil) {
		t.Fatal("expected success when the game confirms the seek")
	}
	want := `spec_player "` + name + `"`
	fake.waitFor(2*time.Second, func(got []string) bool { return countOf(got, want) >= 2 })

	received := fake.receivedSnapshot()
	if countOf(received, want) < 2 {
		t.Errorf("expected %q twice (pre-seek and re-assert), got %v", want, received)
	}
	for _, line := range received {
		if line == "spec_player "+name {
			t.Errorf("name written unquoted - CS2 would read only %q: %v",
				strings.SplitN(name, " ", 2)[0], received)
		}
	}
}

// TestNetconCloseDoesNotDiscardTheLastCommand is the single highest-value
// test in this port: the socket must be closed gracefully, or the final
// command is lost. NetconJump writes spec_player and closes immediately
// afterwards. CS2 streams console output that it never fully reads, and
// closing a connection with unread data in the receive buffer makes the OS
// send an RST rather than a FIN - which discards what was just written. The
// POV re-assert then silently does not happen, and the demo plays from the
// wrong player's view.
//
// One iteration would pass even with the bug present (the Python original
// documented dropping it roughly one run in five), so this repeats at the
// same count as the Python oracle: a regression shows up as a handful of
// failures, not a coin flip.
func TestNetconCloseDoesNotDiscardTheLastCommand(t *testing.T) {
	const runs = 12
	lost := 0
	for i := 0; i < runs; i++ {
		fake := newFakeCS2Console(t)
		NetconJump(fake.port, 20000, "Alice", nil)
		if !fake.waitFor(3*time.Second, func(got []string) bool {
			return countOf(got, specPlayerLine("Alice")) >= 2
		}) {
			lost++
		}
		fake.close()
	}
	if lost != 0 {
		t.Errorf("expected the last command to survive the close in all %d runs, lost %d", runs, lost)
	}
}

func TestNetconJumpRetriesWhileTheDemoIsStillLoading(t *testing.T) {
	// A seek sent before the demo is playing is silently ignored - the
	// whole reason this retries instead of probing readiness first.
	fake := newFakeCS2Console(t)
	fake.readyAfter = 2
	defer fake.close()

	realGap := NetconRetrySeconds
	NetconRetrySeconds = 200 * time.Millisecond // keep the test quick
	defer func() { NetconRetrySeconds = realGap }()

	if !NetconJump(fake.port, 20000, "Alice", nil) {
		t.Fatal("expected success once the game finally accepts the seek")
	}

	landing := 20000 - WatchPrerollTicks
	var seeks []int
	for _, c := range fake.receivedSnapshot() {
		if strings.HasPrefix(c, "demo_gototick") {
			fields := strings.Fields(c)
			n, _ := strconv.Atoi(fields[len(fields)-1])
			seeks = append(seeks, n)
		}
	}
	if len(seeks) < 3 {
		t.Errorf("expected to keep asking until the game confirmed (2 ignored, 3rd landed), got %v", seeks)
	}
	for _, s := range seeks {
		if s != landing && s != landing+1 {
			t.Errorf("expected attempts to only ever target the landing tick or the one next to it, got %d in %v", s, seeks)
		}
	}
	if len(seeks) > 0 && seeks[len(seeks)-1] != landing {
		t.Errorf("expected the demo to end up on the landing tick %d, got %d", landing, seeks[len(seeks)-1])
	}
}

func TestNetconJumpSurvivesADemoAlreadyParkedOnTheTarget(t *testing.T) {
	// The failure this alternation exists for: an earlier jump left
	// playback exactly on the landing tick, so a plain re-seek there
	// prints nothing and looks identical to "not loaded yet".
	landing := 20000 - WatchPrerollTicks
	fake := newFakeCS2Console(t)
	fake.atTick = &landing
	defer fake.close()

	realGap := NetconRetrySeconds
	NetconRetrySeconds = 200 * time.Millisecond
	defer func() { NetconRetrySeconds = realGap }()

	if !NetconJump(fake.port, 20000, "Alice", nil) {
		t.Fatal("expected the jump to still confirm, by nudging one tick past the mark")
	}

	var seeks []int
	sawNeighbour := false
	for _, c := range fake.receivedSnapshot() {
		if strings.HasPrefix(c, "demo_gototick") {
			fields := strings.Fields(c)
			n, _ := strconv.Atoi(fields[len(fields)-1])
			seeks = append(seeks, n)
			if n == landing+1 {
				sawNeighbour = true
			}
		}
	}
	if !sawNeighbour {
		t.Errorf("expected the neighbouring tick to have been tried (never silent), got %v", seeks)
	}
	if len(seeks) == 0 || seeks[len(seeks)-1] != landing {
		t.Errorf("expected to step back onto the landing tick %d at the end, got %v", landing, seeks)
	}
}

func TestNetconJumpReportsFailureWhenTheSeekIsNeverConfirmed(t *testing.T) {
	fake := newFakeCS2Console(t)
	fake.confirmSeek = false
	defer fake.close()

	realTimeout, realGap := NetconReadyTimeout, NetconRetrySeconds
	NetconReadyTimeout = 6 * time.Second
	NetconRetrySeconds = 200 * time.Millisecond
	defer func() {
		NetconReadyTimeout = realTimeout
		NetconRetrySeconds = realGap
	}()

	if NetconJump(fake.port, 20000, "Alice", nil) {
		t.Error("expected silence to never be treated as success (an ignored command prints nothing)")
	}
}

func TestNetconJumpGivesUpWhenNothingIsListening(t *testing.T) {
	// The Python oracle leaves NETCON_CONNECT_TIMEOUT at its real 90s value
	// for this test and simply asserts the wait is bounded by it. Waiting
	// out a real 90s in an automated Go test suite buys nothing beyond what
	// a much shorter bound already proves (that the wait terminates and is
	// governed by NetconConnectTimeout, not that 90s specifically is
	// correct - that figure is asserted by inspection of netcon.go, not by
	// a timer). Shortened here for practicality; this is a deliberate,
	// documented deviation from the literal-port rule, not a silent one.
	realTimeout := NetconConnectTimeout
	NetconConnectTimeout = 500 * time.Millisecond
	defer func() { NetconConnectTimeout = realTimeout }()

	port, err := PickFreePort() // free == nothing listening on it
	if err != nil {
		t.Fatalf("PickFreePort: %v", err)
	}
	var logged []string
	start := time.Now()
	if NetconJump(port, 20000, "Alice", func(msg string) { logged = append(logged, msg) }) {
		t.Error("expected false rather than a hang/panic when CS2 never opens the port")
	}
	if time.Since(start) >= NetconConnectTimeout+10*time.Second {
		t.Errorf("expected the wait to be bounded by NetconConnectTimeout, took %v", time.Since(start))
	}
	sawFallback := false
	for _, m := range logged {
		if strings.Contains(m, "F8") || strings.Contains(m, "bind") {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Errorf("expected a log message naming the F8 bind fallback, got %v", logged)
	}
}

func TestNetconJumpWithoutAPlayerStillSeeks(t *testing.T) {
	fake := newFakeCS2Console(t)
	defer fake.close()

	if !NetconJump(fake.port, 20000, "", nil) {
		t.Fatal("expected the seek to succeed")
	}
	if anyHasPrefix(fake.receivedSnapshot(), "spec_player") {
		t.Errorf("expected no spec_player command when no name is given, got %v", fake.receivedSnapshot())
	}
}
