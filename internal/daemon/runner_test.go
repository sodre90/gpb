package daemon

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/syncer"
)

// The guard is the whole point of the runner: two passes sharing one pool would race on the
// same .part files and double the request rate against Google.
func TestRunnerAdmitsOneRunAtATime(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)

	if _, err := runner.claim("sync"); err != nil {
		t.Fatalf("claiming an idle runner: %v", err)
	}
	if _, err := runner.claim("album refresh"); !errors.Is(err, syncer.ErrRunInProgress) {
		t.Fatalf("a second claim returned %v, want ErrRunInProgress", err)
	}

	runner.release()

	if _, err := runner.claim("sync"); err != nil {
		t.Fatalf("the slot stayed held after release: %v", err)
	}
	runner.release()
}

func TestRunnerReportsWhatIsRunning(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)

	if activity := runner.Activity(); activity != "" {
		t.Fatalf("an idle runner reports %q, want nothing", activity)
	}

	runner.claim("album refresh")
	if activity := runner.Activity(); activity != "album refresh" {
		t.Fatalf("a busy runner reports %q", activity)
	}

	runner.release()
	if activity := runner.Activity(); activity != "" {
		t.Fatalf("a finished runner still reports %q", activity)
	}
}

// A full disk is the failure a user is least likely to meet on their own: the daemon keeps
// running, the UI keeps loading, and every run from then on stops having downloaded nothing.
func TestAFullDiskIsPushedToTheUserAndOtherFailuresAreNot(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)

	var events []string
	runner.notify = func(event, message string) { events = append(events, event+": "+message) }

	runner.reportIfOutOfDisk(nil)
	runner.reportIfOutOfDisk(errors.New("unexpected status 429 from the media host"))
	if len(events) != 0 {
		t.Fatalf("a run that did not run out of disk notified %v", events)
	}

	runner.reportIfOutOfDisk(fmt.Errorf("%w: 3.1 GB free, keeping 8.0 GB in reserve", syncer.ErrDiskFull))
	if len(events) != 1 {
		t.Fatalf("a run stopped by a full disk notified %v, want one event", events)
	}
	if !strings.HasPrefix(events[0], "disk_full: ") || !strings.Contains(events[0], "3.1 GB free") {
		t.Errorf("the notification does not say what happened: %q", events[0])
	}
}

func TestVideoRestrictionNotifiesOnceWhenTripped(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)

	var events []string
	runner.notify = func(event, message string) { events = append(events, event+": "+message) }

	until := time.Now().Add(24 * time.Hour)
	runner.reportIfVideosRestricted(syncer.Report{VideoCooldownUntil: until, VideoCooldownTripped: false})
	if len(events) != 0 {
		t.Fatalf("an already-active cooldown notified %v", events)
	}

	runner.reportIfVideosRestricted(syncer.Report{VideoCooldownUntil: until, VideoCooldownTripped: true})
	if len(events) != 1 || !strings.HasPrefix(events[0], "video_restricted: ") {
		t.Fatalf("a tripped cooldown notified %v, want one video_restricted event", events)
	}
	if !strings.Contains(events[0], until.Local().Format("2006-01-02 15:04")) {
		t.Errorf("notification does not include resume time: %q", events[0])
	}
}

// Stop cancels the run's context rather than only marking the slot free, so shutdown does
// not close the store out from under a pass still writing to it.
func TestStopCancelsTheRunInFlight(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)

	ctx, err := runner.claim("sync")
	if err != nil {
		t.Fatalf("claiming: %v", err)
	}
	go runner.release()

	runner.Stop()
	if ctx.Err() == nil {
		t.Fatal("the run context survived Stop")
	}
}

// Linking needs no browser, which is what lets the Review page's button and the end of a backup
// both run it: a runner built with no Google session at all has to be able to finish the pass.
func TestLinkingMakesRepeatedCopiesOneFileAndCountsThemAgain(t *testing.T) {
	daemon := scheduledDaemon(t, "03:30")
	daemon.runner.cfg.PhotosDir = t.TempDir()
	first := backUpFile(t, daemon.store, "album-key", "the same photo")
	second := backUpFile(t, daemon.store, "timeline-key", "the same photo")

	if _, counted := daemon.runner.SeparateCopies(); counted {
		t.Fatal("a runner that has never counted claims a count")
	}
	daemon.runner.CountCopies(t.Context())
	if copies, _ := daemon.runner.SeparateCopies(); copies.Separate != 1 {
		t.Fatalf("counted %+v before linking, want one extra file", copies)
	}

	if err := daemon.runner.StartLinking("test"); err != nil {
		t.Fatalf("starting the pass: %v", err)
	}
	daemon.runner.inFlight.Wait()

	firstInfo, _ := os.Stat(first)
	secondInfo, _ := os.Stat(second)
	if !os.SameFile(firstInfo, secondInfo) {
		t.Error("the two copies are still two files")
	}
	if copies, _ := daemon.runner.SeparateCopies(); copies.Separate != 0 {
		t.Errorf("counted %+v after linking, want nothing left", copies)
	}
	if activity := daemon.runner.Activity(); activity != "" {
		t.Errorf("the runner still reports %q after the pass", activity)
	}
}

func TestRunnerReloadsLimitsFromConfigWithoutRestart(t *testing.T) {
	dataDir := t.TempDir()
	cfg, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("loading initial config: %v", err)
	}
	customPhotos := t.TempDir()
	cfg.PhotosDir = customPhotos
	runner := NewRunner(cfg, nil, nil)

	edited, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("reloading config to edit: %v", err)
	}
	edited.Limits.DownloadWorkers = 2
	edited.Limits.RequestsPerSecond = 1.5
	edited.Limits.PhotoBatchSize = 15
	edited.Limits.VideoBatchSize = 3
	edited.Limits.VideoWorkers = 1
	edited.Limits.VideoPause = config.Duration{Duration: 20 * time.Second}
	edited.Limits.MaxVideosPerRun = 12
	edited.Limits.MaxVideoBytesPerRun = 2 << 30
	edited.Limits.VideoCooldown = config.Duration{Duration: 12 * time.Hour}
	if err := edited.Save(); err != nil {
		t.Fatalf("saving edited config: %v", err)
	}

	got := runner.currentConfig()
	if got.PhotosDir != customPhotos {
		t.Errorf("PhotosDir changed to %q, want %q", got.PhotosDir, customPhotos)
	}
	opts := engine.Options(got)
	if opts.Workers != 2 || opts.RequestsPerSecond != 1.5 ||
		opts.PhotoBatchSize != 15 || opts.VideoBatchSize != 3 ||
		opts.VideoWorkers != 1 || opts.VideoPause != 20*time.Second ||
		opts.MaxVideosPerRun != 12 || opts.MaxVideoBytesPerRun != 2<<30 ||
		opts.VideoCooldown != 12*time.Hour {
		t.Errorf("engine.Options did not pick up edited limits: %+v", opts)
	}

	// An unreadable config.toml falls back to the startup limits instead of crashing.
	if err := os.WriteFile(config.Path(dataDir), []byte("not valid toml = ["), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := runner.currentConfig()
	if fallback.Limits != cfg.Limits {
		t.Errorf("fallback limits = %+v, want startup limits %+v", fallback.Limits, cfg.Limits)
	}
}
