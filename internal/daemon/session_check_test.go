package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
)

var keepaliveStart = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

func okSince(warmup time.Time) auth.Status {
	return auth.Status{State: auth.StateOK, LastWarmup: warmup}
}

func failedSince(warmup time.Time) auth.Status {
	return auth.Status{State: auth.StateWarmupFailed, LastWarmup: warmup}
}

var defaultRetryWaits = []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour}

func expectDue(t *testing.T, k *keepaliveClock, now time.Time, status auth.Status, wantTrigger string) {
	t.Helper()
	trigger, due := k.due(now, status)
	if !due || trigger != wantTrigger {
		t.Fatalf("at %s: got (%q, due=%v), want (%q, due=true)", now.Format("15:04"), trigger, due, wantTrigger)
	}
}

func expectNotDue(t *testing.T, k *keepaliveClock, now time.Time, status auth.Status) {
	t.Helper()
	if trigger, due := k.due(now, status); due {
		t.Fatalf("at %s: a %q check was due, want nothing", now.Format("15:04"), trigger)
	}
}

func TestAHealthySessionIsCheckedAgainOnlyOnceTheIntervalHasPassedSinceTheLastWarmup(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	status := okSince(keepaliveStart)

	expectNotDue(t, k, keepaliveStart.Add(6*time.Hour-time.Minute), status)
	expectDue(t, k, keepaliveStart.Add(6*time.Hour), status, "keepalive")
}

func TestAWarmupSomebodyElseMadePostponesTheKeepalive(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits, lastAsked: keepaliveStart}
	backupRun := keepaliveStart.Add(4 * time.Hour)
	status := okSince(backupRun)

	expectNotDue(t, k, keepaliveStart.Add(6*time.Hour), status)
	expectNotDue(t, k, backupRun.Add(6*time.Hour-time.Minute), status)
	expectDue(t, k, backupRun.Add(6*time.Hour), status, "keepalive")
}

func TestAFailedCheckIsRetriedAfterFiveMinutesThenFifteenThenAnHourThenOnlyAtTheInterval(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	at := keepaliveStart

	for _, wait := range []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour} {
		previous := at
		expectNotDue(t, k, previous.Add(wait-time.Minute), failedSince(previous))
		at = previous.Add(wait)
		expectDue(t, k, at, failedSince(previous), "retry")
	}

	expectNotDue(t, k, at.Add(time.Hour+time.Minute), failedSince(at))
	expectNotDue(t, k, at.Add(6*time.Hour-time.Minute), failedSince(at))
	expectDue(t, k, at.Add(6*time.Hour), failedSince(at), "retry")
}

func TestRetryWaitsNeverExceedTheKeepaliveInterval(t *testing.T) {
	k := &keepaliveClock{interval: 10 * time.Minute, retryWaits: defaultRetryWaits}
	at := keepaliveStart

	expectDue(t, k, at.Add(5*time.Minute), failedSince(at), "retry")
	at = at.Add(5 * time.Minute)

	expectNotDue(t, k, at.Add(10*time.Minute-time.Minute), failedSince(at))
	expectDue(t, k, at.Add(10*time.Minute), failedSince(at), "retry")
}

func TestASessionThatRecoversStartsTheRetryWaitsOver(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	at := keepaliveStart

	at = at.Add(5 * time.Minute)
	expectDue(t, k, at, failedSince(keepaliveStart), "retry")
	at = at.Add(15 * time.Minute)
	expectDue(t, k, at, failedSince(at.Add(-15*time.Minute)), "retry")

	expectNotDue(t, k, at.Add(time.Minute), okSince(at))

	failedAt := at.Add(time.Minute)
	expectNotDue(t, k, failedAt.Add(5*time.Minute-time.Second), failedSince(failedAt))
	expectDue(t, k, failedAt.Add(5*time.Minute), failedSince(failedAt), "retry")
}

func TestASessionThatNeedsASignInIsNotRetriedEarly(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	status := auth.Status{State: auth.StateAuthRequired, LastWarmup: keepaliveStart}

	expectNotDue(t, k, keepaliveStart.Add(5*time.Minute), status)
	expectNotDue(t, k, keepaliveStart.Add(6*time.Hour-time.Minute), status)
	expectDue(t, k, keepaliveStart.Add(6*time.Hour), status, "keepalive")
}

func TestNothingIsDueWhileAWarmupIsAlreadyInFlight(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	status := auth.Status{State: auth.StateWarmupFailed, LastWarmup: keepaliveStart, Warming: true}

	expectNotDue(t, k, keepaliveStart.Add(24*time.Hour), status)
}

func TestAnEmptyRetryListWaitsForTheKeepaliveInterval(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour}

	expectNotDue(t, k, keepaliveStart.Add(5*time.Minute), failedSince(keepaliveStart))
	expectNotDue(t, k, keepaliveStart.Add(6*time.Hour-time.Minute), failedSince(keepaliveStart))
	expectDue(t, k, keepaliveStart.Add(6*time.Hour), failedSince(keepaliveStart), "retry")
}

func TestASkippedRetryDoesNotConsumeTheRetryLadder(t *testing.T) {
	k := &keepaliveClock{interval: 6 * time.Hour, retryWaits: defaultRetryWaits}
	at := keepaliveStart

	at = at.Add(5 * time.Minute)
	expectDue(t, k, at, failedSince(keepaliveStart), "retry")
	k.skipped("retry")

	// Skipping keeps lastAsked intact so a busy profile is not retried every minute, and
	// restores the 5m slot instead of advancing to 15m.
	expectNotDue(t, k, at.Add(time.Minute), failedSince(keepaliveStart))
	expectNotDue(t, k, at.Add(5*time.Minute-time.Minute), failedSince(keepaliveStart))

	at = at.Add(5 * time.Minute)
	expectDue(t, k, at, failedSince(keepaliveStart), "retry")
	for _, wait := range []time.Duration{15 * time.Minute, time.Hour} {
		previous := at
		expectNotDue(t, k, previous.Add(wait-time.Minute), failedSince(previous))
		at = previous.Add(wait)
		expectDue(t, k, at, failedSince(previous), "retry")
	}

	// Once the ladder is exhausted, skipping a retry at the interval stays at the interval.
	previous := at
	at = previous.Add(6 * time.Hour)
	expectDue(t, k, at, failedSince(previous), "retry")
	k.skipped("retry")

	expectNotDue(t, k, at.Add(time.Hour), failedSince(previous))
	expectNotDue(t, k, at.Add(6*time.Hour-time.Minute), failedSince(previous))
	expectDue(t, k, at.Add(6*time.Hour), failedSince(previous), "retry")
}

func testFakeBrowser(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	script := filepath.Join(dir, "chrome")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n: > \"$GPB_TEST_MARKER\"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatalf("writing fake browser: %v", err)
	}
	t.Setenv("GPB_TEST_MARKER", marker)
	t.Setenv("GPB_CHROME_PATH", script)

	if runtime.GOOS != "darwin" {
		for _, tool := range []string{"Xvfb", "x11vnc", "websockify"} {
			fake := filepath.Join(dir, tool)
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
				t.Fatalf("writing fake %s: %v", tool, err)
			}
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return marker
}

func waitUntil(t *testing.T, what string, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestCheckSessionRejectsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	manager := auth.NewManager(t.TempDir(), config.Defaults().Browser)
	d := &Daemon{
		cfg:               config.Defaults(),
		auth:              manager,
		runCtx:            ctx,
		lastReportedState: auth.StateUnknown,
	}

	if err := d.CheckSession("test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckSession with a cancelled daemon context returned %v, want context.Canceled", err)
	}
	if manager.Status().Warming {
		t.Fatal("CheckSession started a warmup even though the daemon context was cancelled")
	}

	d.verifyAfterReauth("test")
	if manager.Status().Warming {
		t.Fatal("verifyAfterReauth started a warmup even though the daemon context was cancelled")
	}
}

func TestCheckSessionRejectsWhileWarmingAndCancelsCleanlyOnShutdown(t *testing.T) {
	marker := testFakeBrowser(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	manager := auth.NewManager(t.TempDir(), config.Defaults().Browser)
	d := &Daemon{
		cfg:               config.Defaults(),
		auth:              manager,
		runCtx:            ctx,
		lastReportedState: auth.StateUnknown,
	}

	if err := d.CheckSession("first"); err != nil {
		t.Fatalf("first CheckSession failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		waitUntil(t, "the background warmup to stop", 5*time.Second, func() bool {
			return !manager.Status().Warming
		})
	})

	if err := d.CheckSession("second"); err == nil {
		t.Fatal("CheckSession accepted a second check while one was already warming")
	}

	waitUntil(t, "the fake browser to start", 5*time.Second, func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})

	cancel()
	waitUntil(t, "the cancelled warmup to finish", 5*time.Second, func() bool {
		return !manager.Status().Warming
	})

	status := manager.Status()
	if status.State != auth.StateUnknown || !status.LastWarmup.IsZero() || status.LastError != "" {
		t.Errorf("cancelling an in-flight CheckSession altered the session verdict: %+v", status)
	}
}

func TestCheckSessionRefusesWhileALoginBrowserIsRunning(t *testing.T) {
	testFakeBrowser(t)

	profileDir := t.TempDir()
	manager := auth.NewManager(profileDir, config.Defaults().Browser)
	reauth := auth.NewReauthStack(manager, profileDir)
	if err := reauth.Start("session-1"); err != nil {
		t.Fatalf("starting the fake login browser: %v", err)
	}
	t.Cleanup(func() { reauth.Stop("test finished") })

	d := &Daemon{
		cfg:               config.Defaults(),
		auth:              manager,
		reauth:            reauth,
		lastReportedState: auth.StateUnknown,
	}

	if err := d.CheckSession("test"); err == nil {
		t.Fatal("CheckSession accepted a check while a login browser held the profile")
	}
	if manager.Status().Warming {
		t.Fatal("CheckSession marked a warmup as in flight while a login browser was running")
	}
}
