package recognition

import "sync/atomic"

// wakeable is how a loop that rests between its walks is told that there is something to look for.
type wakeable struct {
	wake chan struct{}
	// walkAgain asks a walk that is under way to start over from the newest picture.
	walkAgain atomic.Bool
}

func newWakeable() wakeable { return wakeable{wake: make(chan struct{}, 1)} }

// Wake says that there is something new to look for: a resting loop looks now rather than when its
// rest is over, and a walk under way starts over from the newest picture.
func (w *wakeable) Wake() {
	w.walkAgain.Store(true)
	w.roundWithoutWaiting()
}

// roundWithoutWaiting has the next round follow the one under way, or begin now.
func (w *wakeable) roundWithoutWaiting() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// takeUpWake reports whether Wake has been called since it was last taken up, and takes with it
// the round that was to follow: the walk the caller is about to begin is that round.
func (w *wakeable) takeUpWake() bool {
	if !w.walkAgain.Swap(false) {
		return false
	}
	w.dropPendingRound()
	return true
}

func (w *wakeable) dropPendingRound() {
	select {
	case <-w.wake:
	default:
	}
}
