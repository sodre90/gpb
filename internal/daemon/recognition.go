package daemon

import (
	"context"
	"sync"
	"time"

	"gpb/internal/engine"
	"gpb/internal/recognition"
)

// sweepRenditionsPerSecond is the pace at which the sweep asks Google for the pictures it cannot
// make from the files itself. It has days to get through a library, and the grid somebody is
// scrolling and the nightly backup share the same account.
const sweepRenditionsPerSecond = 1

// eraseSettlesAfter is how long no more has to be erased before the copy is taken, so that moving
// many photos to the vault one after another makes one copy and not one each.
const eraseSettlesAfter = 30 * time.Second

func (d *Daemon) buildRecognition() {
	d.erased = make(chan struct{}, 1)
	d.eraseSettles = eraseSettlesAfter
	// One source for the sweep and the descriptions, so that together they keep the sweep's pace.
	sweepRenditions := engine.NewImageSource(d.auth, sweepRenditionsPerSecond, 1)
	backupRunning := func() bool { return d.runner.Activity() != "" }
	d.recognition = recognition.New(recognition.Options{
		Search:          d.cfg.Search,
		Faces:           d.cfg.Faces,
		Store:           d.store,
		SweepRenditions: sweepRenditions,
		ViewRenditions:  engine.NewImageSource(d.auth, d.cfg.Thumbs.RequestsPerSecond, engine.GridBurst),
		BackupRunning:   backupRunning,
		Erased:          d.copyDatabaseSoon,
	})
	d.describer = recognition.NewDescriber(recognition.DescriberOptions{
		Descriptions:  d.cfg.Descriptions,
		Store:         d.store,
		Renditions:    sweepRenditions,
		BackupRunning: backupRunning,
		Erased:        d.copyDatabaseSoon,
	})
	d.store.OnForget(d.forgotten)
	d.runner.finished = d.lookAtWhatIsNew
}

func (d *Daemon) lookAtWhatIsNew() {
	d.recognition.Wake()
	d.describer.Wake()
}

// forgotten is told of every item the store removes, a move to the vault above all. Neither what
// is in memory nor the last copy of the database may go on holding what was known about it.
func (d *Daemon) forgotten(mediaKey string) {
	d.recognition.Forgotten(mediaKey)
	d.copyDatabaseSoon()
}

// copyDatabaseSoon has the copying goroutine look at whether a fresh copy is owed. It never waits.
func (d *Daemon) copyDatabaseSoon() {
	select {
	case d.erased <- struct{}{}:
	default:
	}
}

func (d *Daemon) waitForErasingToSettle(ctx context.Context) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-d.erased:
		case <-time.After(d.eraseSettles):
			return true
		}
	}
}

// startSweep runs the sweep and the writer of descriptions until the returned function is called,
// which returns once both have stopped: the store must not be closed under them.
func (d *Daemon) startSweep(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var sweeping sync.WaitGroup
	sweeping.Go(func() { d.recognition.Run(ctx) })
	sweeping.Go(func() { d.describer.Run(ctx) })
	return func() {
		cancel()
		sweeping.Wait()
	}
}
