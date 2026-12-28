package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/homeassistant"
	"gpb/internal/recognition"
	"gpb/internal/store"
	"gpb/internal/version"
	"gpb/internal/web"
)

// scheduleInterval is how often the daemon asks whether a backup is owed. The question costs one
// indexed row and a look at the clock, and asking it often is what lets a daemon that was
// restarted — or was simply down when the hour came round — pick the schedule up promptly
// instead of waiting out a whole day.
const scheduleInterval = time.Minute

// defaultScheduleJitter spreads each night's start across a 15-minute window after sync_at so
// the account does not wake up at the exact same second every night of the year. The offset is
// derived deterministically per calendar day and install so restarts never double-run a day.
const defaultScheduleJitter = 15 * time.Minute

const databaseFileName = "state.db"

type Daemon struct {
	cfg            config.Config
	auth           *auth.Manager
	reauth         *auth.ReauthStack
	store          *store.Store
	runner         *Runner
	web            *web.Server
	bridge         *homeassistant.Bridge
	scheduleJitter time.Duration

	recognition *recognition.Service
	describer   *recognition.Describer
	// erased wakes the database copy after search, face or description data has been removed.
	erased       chan struct{}
	eraseSettles time.Duration

	ctxMu  sync.RWMutex
	runCtx context.Context

	stateMu           sync.Mutex
	lastReportedState auth.State

	countsMu sync.Mutex
	counts   dashboardCounts
}

func New(cfg config.Config) (*Daemon, error) {
	if err := os.MkdirAll(cfg.ProfileDir(), 0o700); err != nil {
		return nil, err
	}

	db, err := store.Open(filepath.Join(cfg.DataDir(), databaseFileName))
	if err != nil {
		return nil, err
	}

	manager := auth.NewManager(cfg.ProfileDir(), cfg.Browser)
	reauth := auth.NewReauthStack(manager, cfg.ProfileDir())

	daemon := &Daemon{
		cfg:               cfg,
		auth:              manager,
		reauth:            reauth,
		store:             db,
		runner:            NewRunner(cfg, manager, db),
		scheduleJitter:    defaultScheduleJitter,
		lastReportedState: auth.StateUnknown,
	}
	daemon.runner.notify = daemon.Notify
	daemon.buildRecognition()
	daemon.bridge = homeassistant.New(daemon.mqttSettings, cfg.Web.ExternalURL, daemon, daemon)
	daemon.web = web.NewServer(web.Deps{
		Config:        cfg,
		Auth:          manager,
		Reauth:        reauth,
		Store:         db,
		Runs:          daemon.runner,
		Notify:        daemon.Notify,
		HomeAssistant: daemon.bridge,
		Recognition:   daemon.recognition,
		Describer:     daemon.describer,
		OnWarmup:      func(err error) { daemon.reportWarmup("web ui", err) },
	})
	return daemon, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	d.ctxMu.Lock()
	d.runCtx = ctx
	d.ctxMu.Unlock()

	log.Printf("daemon: gpb %s", version.Current)

	if !d.cfg.HasPassword() {
		log.Print("daemon: no web password is set; run `gpb passwd` before the UI is usable")
	}

	d.reauth.OnClosed(d.verifyAfterReauth)
	defer d.reauth.Stop("daemon shutting down")

	defer d.store.Close()
	defer d.runner.Stop()
	defer d.web.LockAllVaults()
	stopSweep := d.startSweep(ctx)
	defer stopSweep()

	go d.keepalive(ctx)
	go d.backUpOnSchedule(ctx)
	go d.copyDatabaseOnSchedule(ctx)
	go d.verifyOnSchedule(ctx)
	go d.runner.CountCopies(ctx)
	go d.locateFiles(ctx)
	go d.bridge.Run(ctx)

	log.Printf("daemon: web UI on %s over %s", d.cfg.Web.Listen, d.cfg.Web.TLS.Scheme())
	return d.web.ListenAndServe(ctx)
}

func (d *Daemon) backUpOnSchedule(ctx context.Context) {
	ticker := time.NewTicker(scheduleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			d.startBackupIfOwed(now)
		}
	}
}

func (d *Daemon) startBackupIfOwed(now time.Time) {
	reason, owed := d.backupOwed(now)
	if !owed {
		return
	}

	if err := d.runner.StartSync(reason); err != nil {
		log.Printf("daemon: the scheduled backup could not start: %v", err)
	}
}

// backupOwed answers from what the store already records rather than from a timer this process
// holds in memory. A daemon that was restarted has no memory of the hour going past, and the run
// it was killed in the middle of is the one thing nobody else will restart — which is how a
// restart used to stop the backup silently and for good.
func (d *Daemon) backupOwed(now time.Time) (string, bool) {
	if d.runner.Activity() != "" {
		return "", false
	}

	runs, err := d.store.RecentRuns(1)
	if err != nil {
		log.Printf("daemon: could not read the last run: %v", err)
		return "", false
	}

	switch {
	case len(runs) == 0:
		return "nothing has been backed up yet", true
	// Killed outright leaves no finishing time; asked to stop leaves one and says why. Both mean
	// the same thing to a schedule — the backup was cut off rather than answered.
	case runs[0].FinishedAt.IsZero(), runs[0].Outcome == store.OutcomeInterrupted:
		return "the last run was interrupted", true
	case runs[0].StartedAt.Before(d.lastScheduledFor(now)):
		return "scheduled", true
	default:
		return "", false
	}
}

// lastScheduledFor is the most recent window the backup was meant to serve: today's base
// sync_at once today's jittered launch time has passed, and yesterday's before then. Comparing
// against the unjittered base keeps a manual run after sync_at from triggering a second pass
// minutes later, while the deterministic daily offset prevents double-runs across restarts.
func (d *Daemon) lastScheduledFor(now time.Time) time.Time {
	cfg := d.reloadedConfig()
	at, err := cfg.SyncTime()
	if err != nil {
		log.Printf("daemon: the configured backup time is unusable, so nothing is scheduled: %v", err)
		return time.Time{}
	}

	for daysAgo := range 2 {
		window := time.Date(now.Year(), now.Month(), now.Day()-daysAgo, at.Hour(), at.Minute(), 0, 0, now.Location())
		if !window.Add(d.dailyScheduleOffsetWithSalt(window, cfg.Web.PasswordHash)).After(now) {
			return window
		}
	}
	return time.Date(now.Year(), now.Month(), now.Day()-2, at.Hour(), at.Minute(), 0, 0, now.Location())
}

func (d *Daemon) dailyScheduleOffset(day time.Time) time.Duration {
	return d.dailyScheduleOffsetWithSalt(day, d.reloadedConfig().Web.PasswordHash)
}

func (d *Daemon) dailyScheduleOffsetWithSalt(day time.Time, salt string) time.Duration {
	if d.scheduleJitter <= 0 {
		return 0
	}
	sum := sha256.Sum256([]byte(d.cfg.DataDir() + "\x00" + salt + "\x00" + day.Format("2006-01-02")))
	return time.Duration(binary.BigEndian.Uint64(sum[:8]) % uint64(d.scheduleJitter))
}

// scheduledTimeOfDay re-reads the config so that a backup time changed on the settings page takes
// effect without restarting the daemon, the way the web password already does.
func (d *Daemon) scheduledTimeOfDay() (time.Time, error) {
	return d.reloadedConfig().SyncTime()
}

func (d *Daemon) reloadedConfig() config.Config {
	cfg, err := config.Load(d.cfg.DataDir())
	if err != nil {
		log.Printf("daemon: re-reading the config for the backup time: %v", err)
		return d.cfg
	}
	return cfg
}

func (d *Daemon) keepalive(ctx context.Context) {
	d.warmupOnce(ctx, "startup")
	clock := keepaliveClock{
		interval:   d.cfg.Schedule.KeepaliveInterval.Duration,
		retryWaits: retryWaitsFrom(d.cfg.Schedule.WarmupRetries),
		lastAsked:  time.Now(),
	}

	ticker := time.NewTicker(scheduleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if trigger, due := clock.due(now, d.auth.Status()); due {
				if errors.Is(d.warmupOnce(ctx, trigger), auth.ErrProfileBusy) {
					clock.skipped(trigger)
				}
			}
		}
	}
}

func (d *Daemon) warmupOnce(ctx context.Context, trigger string) error {
	log.Printf("daemon: %s warmup starting", trigger)
	_, err := d.auth.Warmup(ctx)
	d.reportWarmup(trigger, err)
	return err
}

func (d *Daemon) reportWarmup(trigger string, err error) {
	switch {
	case errors.Is(err, auth.ErrProfileBusy):
		log.Printf("daemon: %s warmup skipped, a browser login or another check holds the profile", trigger)
		return
	case errors.Is(err, context.Canceled):
		log.Printf("daemon: %s warmup cancelled", trigger)
		return
	case err != nil:
		log.Printf("daemon: %s warmup failed: %v", trigger, err)
	default:
		log.Printf("daemon: %s warmup ok", trigger)
	}

	d.reportStateChange()
}

// reportStateChange fires the notify hook only when health flips, so a session that has
// been broken for a week does not page the user every keepalive tick.
func (d *Daemon) reportStateChange() {
	d.stateMu.Lock()
	state := d.auth.Status().State
	unchanged := state == d.lastReportedState
	d.lastReportedState = state
	d.stateMu.Unlock()

	if unchanged {
		return
	}

	switch state {
	case auth.StateAuthRequired:
		d.Notify("auth_required", "Google sign-in needed: "+d.reauthLink())
	case auth.StateWarmupFailed:
		d.Notify("warmup_failed", "The Google session could not be checked: "+d.auth.Status().LastError)
	case auth.StateOK:
		d.Notify("auth_ok", "Google session is healthy again")
	}
}

// reauthLink is where the user has to go, said as precisely as this process can. Only the
// operator knows the address the UI answers on from outside the container, so an unset
// external_url gets the page name rather than a guessed URL that would send them somewhere
// that does not answer.
func (d *Daemon) reauthLink() string {
	if d.cfg.Web.ExternalURL == "" {
		return "open the gpb web UI and go to the Google page"
	}
	return strings.TrimSuffix(d.cfg.Web.ExternalURL, "/") + "/reauth"
}

func (d *Daemon) backgroundContext() context.Context {
	d.ctxMu.RLock()
	defer d.ctxMu.RUnlock()
	if d.runCtx == nil {
		return context.Background()
	}
	return d.runCtx
}

// verifyAfterReauth returns as soon as the check is registered. It runs on the web handler
// that closed the login browser, which is holding a redirect open — but the warmup itself
// can take a minute, and the page it redirects to has to already know a check is under way.
func (d *Daemon) verifyAfterReauth(reason string) {
	parent := d.backgroundContext()
	if parent.Err() != nil {
		log.Printf("daemon: post-reauth warmup skipped (%s): %v", reason, parent.Err())
		return
	}

	log.Printf("daemon: post-reauth warmup starting (%s)", reason)

	ctx, cancel := context.WithTimeout(parent, d.backgroundCheckTimeout())
	d.auth.WarmupInBackground(ctx, func(_ *auth.Session, err error) {
		defer cancel()
		d.reportWarmup("post-reauth", err)
		if errors.Is(err, context.Canceled) || parent.Err() != nil {
			return
		}
		d.Notify("reauth_finished", "browser login closed ("+reason+"); session is now "+string(d.auth.Status().State))
	})
}
