package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/links"
	"gpb/internal/store"
	"gpb/internal/syncer"
)

// runTimeout bounds a whole backup pass. It is generous because the pass is deliberately
// slow — a few requests a second against a large library — but it is not absent: a run that
// has hung for half a day is stuck, and holding the slot forever would block every later one.
const runTimeout = 12 * time.Hour

const copyLinking = "copy linking"

// Runner owns the one-run-at-a-time rule. The daemon and the web UI both ask it for work,
// and it is the only thing in the process that starts a sync, so the guard has nowhere to
// leak from.
type Runner struct {
	cfg   config.Config
	auth  *auth.Manager
	store *store.Store

	// notify is how a run that stopped for a reason nobody is watching for reaches the user. It
	// is optional so a Runner can be built and driven without one.
	notify func(event, message string)
	// finished is told that whatever was running no longer is. It is optional too.
	finished func()

	mu       sync.Mutex
	activity string
	cancel   context.CancelFunc
	// current is the pass in flight, held only so the UI can ask it how far it has got. It is
	// nil between runs and for the moment a claimed run spends connecting to Google.
	current  *syncer.Syncer
	inFlight sync.WaitGroup

	// copies is the last count of photos kept as separate files, held here because counting
	// takes the store's one connection for longer than a page may: 0.66 s at 97,000 items on a
	// laptop, measured 2026-09-23. It is recounted after every linking pass.
	copies        syncer.Linking
	copiesCounted bool
}

func NewRunner(cfg config.Config, manager *auth.Manager, db *store.Store) *Runner {
	return &Runner{cfg: cfg, auth: manager, store: db}
}

// StartSync begins a backup pass and returns immediately: a pass takes minutes to hours,
// and the HTTP request that asked for it cannot wait that long.
func (r *Runner) StartSync(reason string) error {
	return r.start("sync", reason, r.recordFailureToStart, func(ctx context.Context, pass *syncer.Syncer) error {
		report, err := pass.Run(ctx)
		log.Printf("daemon: sync finished %s — %d listed, %d downloaded, %d failed",
			report.Outcome, report.Listed, report.Downloaded, report.Failed)

		r.reportIfOutOfDisk(err)
		r.reportIfVideosRestricted(report)
		r.relinkAlbums()
		r.linkRepeatedCopies(ctx)
		return err
	})
}

// StartLinking makes each photo held as separate files under different keys one file, the pass a
// backup ends with, on its own. It asks nothing of Google, so it takes the pool lock but never
// starts a browser.
func (r *Runner) StartLinking(reason string) error {
	return r.launch(copyLinking, reason, func(ctx context.Context) error {
		unlock, err := engine.LockRun(r.cfg)
		if err != nil {
			return err
		}
		defer unlock()

		r.linkRepeatedCopies(ctx)
		return nil
	})
}

// linkRepeatedCopies runs after every backup because a run can still leave a second copy behind —
// two workers that fetch the same bytes at once each find nothing held yet — and the first pass
// after an upgrade converts every copy an older release made. It reads both copies of each photo
// it links, so that first pass is hours on a large library; one cut short is finished by the next.
// A failure is logged and not returned, for relinkAlbums' reason.
func (r *Runner) linkRepeatedCopies(ctx context.Context) {
	r.nowDoing(copyLinking)
	linking, err := syncer.LinkCopies(ctx, r.store, engine.Options(r.cfg).TempDir)
	for _, refusal := range linking.Refusals {
		log.Printf("daemon: left as a separate copy: %s", refusal)
	}
	if err != nil {
		log.Printf("daemon: copy linking stopped with %d copies linked: %v", linking.Linked, err)
		return
	}
	log.Printf("daemon: copy linking — %s", linking)
	r.CountCopies(ctx)
}

// CountCopies counts the photos kept as separate files under different keys, for the Review page
// to show without counting them itself.
func (r *Runner) CountCopies(ctx context.Context) {
	counted, err := syncer.CountCopies(ctx, r.store)
	if err != nil {
		log.Printf("daemon: counting the photos kept as more than one file: %v", err)
		return
	}
	r.mu.Lock()
	r.copies, r.copiesCounted = counted, true
	r.mu.Unlock()
}

// SeparateCopies is the last count, and whether there has been one since the daemon started.
func (r *Runner) SeparateCopies() (syncer.Linking, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.copies, r.copiesCounted
}

// nowDoing renames the work in flight once a backup has moved on to something that is no longer
// the backup, and lets go of the pass so its final counts are not shown as this work's progress.
func (r *Runner) nowDoing(activity string) {
	r.mu.Lock()
	r.activity, r.current = activity, nil
	r.mu.Unlock()
}

// reportIfOutOfDisk pushes the one failure that otherwise passes for success. A backup stopped
// for want of disk leaves no sign a person will meet on their own — the UI has to be opened to
// see it, and every later run stops the same silent way. It is worth a notification for the
// reason a signed-out session is: nothing but a person can clear it.
func (r *Runner) reportIfOutOfDisk(err error) {
	if errors.Is(err, syncer.ErrDiskFull) {
		r.report("disk_full", "backup stopped: "+err.Error())
	}
}

func (r *Runner) reportIfVideosRestricted(report syncer.Report) {
	if !report.VideoCooldownTripped {
		return
	}
	until := "the next run"
	if !report.VideoCooldownUntil.IsZero() {
		until = report.VideoCooldownUntil.Local().Format("2006-01-02 15:04")
	}
	r.report("video_restricted", fmt.Sprintf(
		"Google restricted video downloads; videos are paused until %s. Photos continue backing up.",
		until))
}

func (r *Runner) report(event, message string) {
	if r.notify == nil {
		log.Printf("event: %s — %s", event, message)
		return
	}
	r.notify(event, message)
}

// StartRefresh re-reads the album list and nothing else. It is what makes the album picker
// usable on a fresh install, where there is nothing to pick from until Google is asked.
func (r *Runner) StartRefresh(reason string) error {
	return r.start("album refresh", reason, notWorthARunRow, func(ctx context.Context, pass *syncer.Syncer) error {
		return pass.RefreshAlbums(ctx)
	})
}

// StartAlbumListing walks one album's contents and downloads nothing. It is what makes the
// item grid usable: nothing lists an album's items until it is followed, so without this a
// user switching an album to "picked" would be shown an empty grid and no way to fill it.
func (r *Runner) StartAlbumListing(albumID, reason string) error {
	return r.start("album listing", reason, notWorthARunRow, func(ctx context.Context, pass *syncer.Syncer) error {
		listed, err := pass.ListAlbum(ctx, albumID)
		log.Printf("daemon: album listing finished — %d items", listed)
		return err
	})
}

// relinkAlbums refreshes the browsable album view. It runs even when the pass failed, since
// a partial run still downloaded files worth linking, and a failure here is logged rather
// than returned: the backup succeeded, and a convenience view is no reason to call it broken.
func (r *Runner) relinkAlbums() {
	report, err := links.Rebuild(r.store, r.cfg.PhotosDir)
	if err != nil {
		log.Printf("daemon: could not rebuild the album view: %v", err)
		return
	}
	log.Printf("daemon: album view rebuilt — %s", report)
}

// Activity names what is running, or "" when nothing is. The UI uses it both to disable the
// buttons and to decide whether the page should poll itself.
func (r *Runner) Activity() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activity
}

// Progress is how far the run in flight has got. Between runs it is zero, which the UI reads
// as "nothing to show" — the durable counts of the last finished run come from the store.
func (r *Runner) Progress() syncer.Progress {
	r.mu.Lock()
	pass := r.current
	r.mu.Unlock()

	if pass == nil {
		return syncer.Progress{}
	}
	return pass.Progress()
}

// Stop cancels a run in flight and waits for it to unwind. The wait is what makes shutdown
// safe rather than merely quick: the run writes to the store as it goes, and closing the
// database out from under it would turn an orderly stop into a pile of errors. A cancelled
// pass loses nothing — every finished item is already committed, and the next run resumes.
func (r *Runner) Stop() {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()

	r.inFlight.Wait()
}

func (r *Runner) start(activity, reason string, onFailureToStart func(error),
	work func(context.Context, *syncer.Syncer) error) error {
	return r.launch(activity, reason, func(ctx context.Context) error {
		return r.run(ctx, onFailureToStart, work)
	})
}

func (r *Runner) launch(activity, reason string, job func(context.Context) error) error {
	ctx, err := r.claim(activity)
	if err != nil {
		return err
	}

	log.Printf("daemon: %s starting (%s)", activity, reason)
	go func() {
		defer r.release()
		if err := job(ctx); err != nil {
			log.Printf("daemon: %s failed: %v", activity, err)
		}
	}()
	return nil
}

// notWorthARunRow is for the jobs that are not the backup. An album refresh that could not
// reach Google is a page saying so, not an entry in the backup history.
func notWorthARunRow(error) {}

// recordFailureToStart writes the run that never got as far as reporting for itself. A backup
// that dies taking the lock, warming the profile or connecting to Google has still happened as
// far as anyone waiting for it is concerned, and leaving no row made it invisible twice over:
// absent from the runs page, and absent from the schedule, which went on owing a backup and
// asking for it again every tick — measured at roughly 1,400 browser launches a day.
func (r *Runner) recordFailureToStart(cause error) {
	at := time.Now()
	runID, err := r.store.StartRun(at)
	if err != nil {
		log.Printf("daemon: could not record a run that failed to start: %v", err)
		return
	}
	if err := r.store.FinishRun(store.SyncRun{
		ID:      runID,
		Outcome: syncer.OutcomeOf(cause),
		Error:   cause.Error(),
	}, at); err != nil {
		log.Printf("daemon: could not record a run that failed to start: %v", err)
	}
}

// claim takes the in-process slot before anything expensive happens, so a double-click on
// "Sync now" is refused in microseconds rather than after starting a browser.
func (r *Runner) claim(activity string) (context.Context, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.activity != "" {
		return nil, syncer.ErrRunInProgress
	}

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	r.activity, r.cancel = activity, cancel
	r.inFlight.Add(1)
	return ctx, nil
}

func (r *Runner) release() {
	r.mu.Lock()
	r.cancel()
	r.activity, r.cancel, r.current = "", nil, nil
	r.mu.Unlock()

	if r.finished != nil {
		r.finished()
	}
	r.inFlight.Done()
}

// currentConfig refreshes the run's limits from config.toml so edits saved on the settings page
// take effect on the very next run without restarting the daemon. Process-lifetime paths such as
// PhotosDir remain anchored to startup.
func (r *Runner) currentConfig() config.Config {
	cfg := r.cfg
	if cfg.DataDir() == "" {
		return cfg
	}
	reloaded, err := config.Load(cfg.DataDir())
	if err != nil {
		log.Printf("daemon: re-reading the config for this run's limits: %v", err)
		return cfg
	}
	cfg.Limits = reloaded.Limits
	return cfg
}

// run holds the cross-process lock for the whole pass, not just the setup: the point is to
// exclude a `podman exec gpb gpb sync` that would otherwise share the pool.
func (r *Runner) run(ctx context.Context, onFailureToStart func(error),
	work func(context.Context, *syncer.Syncer) error) error {
	unlock, err := engine.LockRun(r.cfg)
	if err != nil {
		onFailureToStart(err)
		return err
	}
	defer unlock()

	syncEngine, err := engine.Connect(ctx, r.auth, r.store, engine.Options(r.currentConfig()))
	if err != nil {
		onFailureToStart(err)
		return err
	}

	r.mu.Lock()
	r.current = syncEngine
	r.mu.Unlock()

	return work(ctx, syncEngine)
}
