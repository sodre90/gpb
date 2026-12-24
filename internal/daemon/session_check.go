package daemon

import (
	"context"
	"errors"
	"log"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
)

// keepaliveClock decides when the next warmup is due. It counts from the last warmup anyone
// made, not only its own: the one at the start of every backup run rotates the cookies just as
// well, and a failure there needs the same retry as a failure here.
type keepaliveClock struct {
	interval time.Duration
	// retryWaits is how soon a check that could not be made is tried again, before the daemon
	// falls back to the interval. A failed check is nearly always Chrome starting too slowly,
	// and the next try minutes later goes through. Leaving it to the next keepalive kept the
	// "needs attention" warning up for half a day over nothing.
	retryWaits []time.Duration
	lastAsked  time.Time
	retries    int
}

func retryWaitsFrom(configured []config.Duration) []time.Duration {
	waits := make([]time.Duration, len(configured))
	for i, wait := range configured {
		waits[i] = wait.Duration
	}
	return waits
}

func (k *keepaliveClock) due(now time.Time, status auth.Status) (trigger string, due bool) {
	if status.Warming {
		return "", false
	}

	failed := status.State == auth.StateWarmupFailed
	if !failed {
		k.retries = 0
	}

	since := now.Sub(latest(status.LastWarmup, k.lastAsked))
	switch {
	case failed && since >= k.retryWait():
		k.retries++
		trigger = "retry"
	case since >= k.interval:
		trigger = "keepalive"
	default:
		return "", false
	}

	k.lastAsked = now
	return trigger, true
}

func (k *keepaliveClock) skipped(trigger string) {
	if trigger == "retry" && k.retries > 0 {
		k.retries--
	}
}

func (k *keepaliveClock) retryWait() time.Duration {
	if k.retries >= len(k.retryWaits) {
		return k.interval
	}
	return min(k.retryWaits[k.retries], k.interval)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// CheckSession is the Google page's "Check now", asked for from Home Assistant. It returns as
// soon as the check is under way: a warmup can take a minute, and the broker's message handler
// is not the place to wait one out. The verdict reaches Home Assistant through the state it
// already reads.
func (d *Daemon) CheckSession(reason string) error {
	if d.reauth != nil && d.reauth.Running() {
		return errors.New("a browser login is in progress")
	}
	if d.auth.Status().Warming {
		return errors.New("the Google session is already being checked")
	}
	parent := d.backgroundContext()
	if parent.Err() != nil {
		return parent.Err()
	}

	log.Printf("daemon: session check asked for (%s)", reason)
	ctx, cancel := context.WithTimeout(parent, d.backgroundCheckTimeout())
	d.auth.WarmupInBackground(ctx, func(_ *auth.Session, err error) {
		defer cancel()
		d.reportWarmup("asked-for", err)
	})
	return nil
}

// backgroundCheckTimeout has to outlast every attempt a warmup can make, the first, the one with
// --no-sandbox and the one after Google was not reached: a deadline that runs out first records
// nothing, so the page never learns how the check went.
func (d *Daemon) backgroundCheckTimeout() time.Duration {
	return auth.WarmupAttempts*d.cfg.Browser.WarmupTimeout.Duration + time.Minute
}
