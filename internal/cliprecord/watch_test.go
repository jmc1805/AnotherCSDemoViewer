package cliprecord

// Tests for the watch session: a job reports a jump as done only once CS2
// has confirmed it, and a session that believes a demo is open re-checks with
// a quick seek before trusting that.

import (
	"strings"
	"testing"
	"time"
)

// fastWatch shortens the netcon timings for a test.
func fastWatch(t *testing.T, ready time.Duration) {
	realReady, realGap, realDrain, realSeek := NetconReadyTimeout, NetconRetrySeconds, NetconCloseDrain, netconSeekDrain
	NetconReadyTimeout, NetconRetrySeconds, NetconCloseDrain = ready, 100*time.Millisecond, 200*time.Millisecond
	netconSeekDrain = 600 * time.Millisecond // the fake answers at once
	t.Cleanup(func() {
		NetconReadyTimeout, NetconRetrySeconds, NetconCloseDrain, netconSeekDrain = realReady, realGap, realDrain, realSeek
	})
}

// jobFor sets up a session at gen and returns a job of that generation, as
// LaunchDemoAt would have.
func jobFor(t *testing.T, dem string, verified, loading bool) *watchJob {
	t.Helper()
	t.Cleanup(func() { withSession(nil, 0, "") })
	watchSession.mu.Lock()
	setWatchSession(&fakeProc{alive: true}, 1, dem)
	watchSession.verified, watchSession.loading = verified, loading
	watchSession.gen++
	gen := watchSession.gen
	watchSession.mu.Unlock()
	return newWatchJob(gen, WatchStarting, "")
}

func sessionState() (verified, loading bool) {
	watchSession.mu.Lock()
	defer watchSession.mu.Unlock()
	return watchSession.verified, watchSession.loading
}

func statusOf(t *testing.T, j *watchJob) WatchStatus {
	t.Helper()
	st, ok := WatchJobStatus(j.id)
	if !ok {
		t.Fatalf("job %s unknown", j.id)
	}
	return st
}

// CS2 is in its menu (the demo ended, was quit, or never loaded) while the
// session believes the demo is open. The jump must notice that its quick
// seeks go unanswered, reload the demo, and only then report success.
func TestVerifiedDemoThatIsNoLongerOpenIsReloaded(t *testing.T) {
	fastWatch(t, 20*time.Second)
	fake := newFakeCS2Console(t)
	fake.inMenu = true
	defer fake.close()
	dem := `C:\demos\match.dem`
	j := jobFor(t, dem, true, false)

	driveWatch(j, watchRequest{port: fake.port, connectWait: time.Second, tick: 20000,
		focusPlayer: "Alice", demPath: dem, mode: modeVerified})

	got := fake.receivedSnapshot()
	pd := indexOf(got, `playdemo "`+dem+`"`)
	if pd < 0 {
		t.Fatalf("the demo was never reloaded: %v", got)
	}
	seeksBefore := 0
	for _, c := range got[:pd] {
		if strings.HasPrefix(c, "demo_gototick") {
			seeksBefore++
		}
	}
	if seeksBefore != quickSeekAttempts {
		t.Errorf("tried %d quick seeks before reloading, want %d: %v", seeksBefore, quickSeekAttempts, got)
	}
	if st := statusOf(t, j); st.State != WatchDone {
		t.Errorf("status = %+v, want done after the reload", st)
	}
	if v, l := sessionState(); !v || l {
		t.Errorf("session verified %v loading %v - want verified once CS2 confirmed", v, l)
	}
	if !strings.HasPrefix(got[0], "bind F8 ") || !strings.Contains(got[0], "demo_gototick "+itoa(WatchLandingTick(20000))) {
		t.Errorf("the F8 fallback was not re-armed for this moment first: %v", got[0])
	}
}

// A demo that really is open: one quick seek, no reload.
func TestVerifiedDemoJumpsWithoutReloading(t *testing.T) {
	fastWatch(t, 20*time.Second)
	fake := newFakeCS2Console(t)
	defer fake.close()
	dem := `C:\demos\match.dem`
	j := jobFor(t, dem, true, false)

	driveWatch(j, watchRequest{port: fake.port, connectWait: time.Second, tick: 20000,
		focusPlayer: "Alice", demPath: dem, mode: modeVerified})

	if anyHasPrefix(fake.receivedSnapshot(), "playdemo") {
		t.Error("an open, answering demo was reloaded")
	}
	if st := statusOf(t, j); st.State != WatchDone || !strings.Contains(st.Message, "tick "+itoa(WatchLandingTick(20000))) {
		t.Errorf("status = %+v", st)
	}
}

// A demo that never loads is reported as failed - never as "jumping" - and
// the session forgets it, so the next click reloads instead of trusting it.
func TestDemoThatNeverLoadsIsReportedAndForgotten(t *testing.T) {
	fastWatch(t, 3*time.Second)
	fake := newFakeCS2Console(t)
	fake.confirmSeek = false
	defer fake.close()
	dem := `C:\demos\match.dem`
	j := jobFor(t, dem, false, true)

	driveWatch(j, watchRequest{port: fake.port, connectWait: time.Second, tick: 20000,
		demPath: dem, mode: modeLoad})

	if st := statusOf(t, j); st.State != WatchFailed || !strings.Contains(st.Message, "never confirmed") {
		t.Errorf("status = %+v, want failed", st)
	}
	if v, l := sessionState(); v || l {
		t.Errorf("session verified %v loading %v - want neither after a failed load", v, l)
	}
}

func TestConsoleThatNeverAnswersIsReported(t *testing.T) {
	fastWatch(t, time.Second)
	port, err := PickFreePort() // nothing listens here
	if err != nil {
		t.Fatal(err)
	}
	j := jobFor(t, `C:\d.dem`, true, false)
	driveWatch(j, watchRequest{port: port, connectWait: 100 * time.Millisecond, tick: 20000,
		demPath: `C:\d.dem`, mode: modeVerified})
	if st := statusOf(t, j); st.State != WatchFailed || !strings.Contains(st.Message, "never answered") {
		t.Errorf("status = %+v", st)
	}
	if v, _ := sessionState(); v {
		t.Error("an unreachable console left the demo marked as confirmed")
	}
}

// A newer click supersedes an older jump: the old one stops steering the
// console and does not touch the session.
func TestANewerJumpSupersedesTheOld(t *testing.T) {
	fastWatch(t, 20*time.Second)
	fake := newFakeCS2Console(t)
	fake.confirmSeek = false
	defer fake.close()
	dem := `C:\demos\match.dem`
	j := jobFor(t, dem, false, true)

	done := make(chan struct{})
	go func() {
		driveWatch(j, watchRequest{port: fake.port, connectWait: time.Second, tick: 20000,
			demPath: dem, mode: modeWait})
		close(done)
	}()
	time.Sleep(300 * time.Millisecond)
	watchSession.mu.Lock()
	watchSession.gen++ // what the next click's LaunchDemoAt does
	watchSession.mu.Unlock()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the superseded jump kept going")
	}
	if st := statusOf(t, j); st.State != WatchSuperseded {
		t.Errorf("status = %+v, want superseded", st)
	}
	if _, l := sessionState(); !l {
		t.Error("a superseded job settled the session it no longer owns")
	}
}

// ── LaunchDemoAt picks the right mode ───────────────────────────────────

func TestLaunchDemoAtReloadsADemoThatWasNeverConfirmed(t *testing.T) {
	jumped := stubWatch(t)
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem) // asked for, never confirmed, not loading
	msg, _, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(*jumped) != 1 || (*jumped)[0].mode != modeLoad || strings.Contains(msg, "already open on this demo") {
		t.Errorf("msg %q jumped %+v - an unconfirmed demo must be reloaded, not trusted", msg, *jumped)
	}
}

func TestLaunchDemoAtWaitsForADemoStillLoading(t *testing.T) {
	jumped := stubWatch(t)
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem)
	watchSession.loading = true
	if _, _, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice"); err != nil {
		t.Fatal(err)
	}
	if len(*jumped) != 1 || (*jumped)[0].mode != modeWait {
		t.Errorf("jumped %+v - a load in progress must not be restarted", *jumped)
	}
}

// Clicking again while CS2 is still starting (its console not open yet) must
// wait for the console, not drop the session and refuse the click.
func TestLaunchDemoAtWaitsForAConsoleStillStarting(t *testing.T) {
	jumped := stubWatch(t)
	consoleAnswers = func(int) bool { return false }
	realRunning := cs2IsRunning
	cs2IsRunning = func() bool { return true }
	defer func() { cs2IsRunning = realRunning }()
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem)
	watchSession.loading = true
	if _, _, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice"); err != nil {
		t.Fatalf("refused a CS2 we launched that is still starting: %v", err)
	}
	if len(*jumped) != 1 || (*jumped)[0].connectWait != NetconConnectTimeout {
		t.Errorf("jumped %+v - want a long wait for the console", *jumped)
	}
}

func TestLaunchDemoAtDropsADeadConsole(t *testing.T) {
	jumped := stubWatch(t)
	consoleAnswers = func(int) bool { return false }
	realRunning := cs2IsRunning
	cs2IsRunning = func() bool { return true }
	defer func() { cs2IsRunning = realRunning }()
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem)
	watchSession.verified = true // not loading: the console really is gone
	_, _, err := LaunchDemoAt(testCfg(t), dem, 20000, "Alice")
	if !IsClipError(err) || len(*jumped) != 0 {
		t.Errorf("err %v jumped %+v", err, *jumped)
	}
	if WatchSessionPort() != 0 {
		t.Error("the dead session was kept")
	}
}

func TestEachClickSupersedesTheLast(t *testing.T) {
	stubWatch(t)
	dem := thisDemo(t)
	withSession(&fakeProc{alive: true}, 51000, dem)
	watchSession.verified = true
	_, a, _ := LaunchDemoAt(testCfg(t), dem, 20000, "Alice")
	_, b, _ := LaunchDemoAt(testCfg(t), dem, 30000, "Alice")
	ja, jb := watchJobs.byID[a], watchJobs.byID[b]
	if ja == nil || jb == nil || ja.gen >= jb.gen || a == b {
		t.Errorf("jobs %v %v", ja, jb)
	}
}
