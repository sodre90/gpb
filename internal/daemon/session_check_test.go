package daemon

import (
	"testing"
	"time"

	"gpb/internal/auth"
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
