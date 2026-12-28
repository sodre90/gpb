package engine

import (
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/syncer"
)

// Options is the only place the file's limits become the run's limits, and nothing else would
// notice if a setting stopped being copied: the daemon would go on running happily on the
// defaults, and the settings page would go on showing a number that meant nothing.
func TestTheConfiguredLimitsReachTheSyncer(t *testing.T) {
	cfg := config.Defaults()
	cfg.Limits.DownloadWorkers = 7
	cfg.Limits.RequestsPerSecond = 4.5
	cfg.Limits.MinFreeBytes = 50 << 30
	cfg.Limits.PhotoBatchSize = 40
	cfg.Limits.VideoBatchSize = 8
	cfg.Limits.VideoWorkers = 2
	cfg.Limits.VideoPause = config.Duration{Duration: 30 * time.Second}
	cfg.Limits.MaxVideosPerRun = 12
	cfg.Limits.MaxVideoBytesPerRun = 2 << 30
	cfg.Limits.VideoCooldown = config.Duration{Duration: 6 * time.Hour}

	options := Options(cfg)
	if options.Workers != 7 {
		t.Errorf("the syncer runs %d workers, want the configured 7", options.Workers)
	}
	if options.RequestsPerSecond != 4.5 {
		t.Errorf("the syncer asks %v times a second, want the configured 4.5", options.RequestsPerSecond)
	}
	if options.MinFreeBytes != 50<<30 {
		t.Errorf("the syncer keeps %d bytes free, want the configured %d", options.MinFreeBytes, 50<<30)
	}
	if options.PhotoBatchSize != 40 {
		t.Errorf("PhotoBatchSize = %d, want 40", options.PhotoBatchSize)
	}
	if options.VideoBatchSize != 8 {
		t.Errorf("VideoBatchSize = %d, want 8", options.VideoBatchSize)
	}
	if options.VideoWorkers != 2 {
		t.Errorf("VideoWorkers = %d, want 2", options.VideoWorkers)
	}
	if options.VideoPause != 30*time.Second {
		t.Errorf("VideoPause = %v, want 30s", options.VideoPause)
	}
	if options.MaxVideosPerRun != 12 {
		t.Errorf("MaxVideosPerRun = %d, want 12", options.MaxVideosPerRun)
	}
	if options.MaxVideoBytesPerRun != 2<<30 {
		t.Errorf("MaxVideoBytesPerRun = %d, want %d", options.MaxVideoBytesPerRun, int64(2<<30))
	}
	if options.VideoCooldown != 6*time.Hour {
		t.Errorf("VideoCooldown = %v, want 6h", options.VideoCooldown)
	}
}

// The free-space floor is named in two places: config writes it into config.toml, and the syncer
// falls back to it when nothing configures one. Configuration must not import the sync engine to
// borrow the number, so they hold it separately — and this is where both are in scope to check
// that they still agree.
func TestTheConfiguredFloorAndTheSyncersOwnFallbackAgree(t *testing.T) {
	cfgDefaults := config.Defaults().Limits
	syncDefaults := syncer.DefaultOptions("", "")

	if cfgDefaults.MinFreeBytes != int64(syncer.DiskFloor) {
		t.Errorf("config defaults the floor to %d bytes and the syncer to %d", cfgDefaults.MinFreeBytes, int64(syncer.DiskFloor))
	}
	if cfgDefaults.PhotoBatchSize != syncDefaults.PhotoBatchSize {
		t.Errorf("PhotoBatchSize default mismatch: config %d, syncer %d", cfgDefaults.PhotoBatchSize, syncDefaults.PhotoBatchSize)
	}
	if cfgDefaults.VideoBatchSize != syncDefaults.VideoBatchSize {
		t.Errorf("VideoBatchSize default mismatch: config %d, syncer %d", cfgDefaults.VideoBatchSize, syncDefaults.VideoBatchSize)
	}
	if cfgDefaults.VideoWorkers != syncDefaults.VideoWorkers {
		t.Errorf("VideoWorkers default mismatch: config %d, syncer %d", cfgDefaults.VideoWorkers, syncDefaults.VideoWorkers)
	}
	if cfgDefaults.VideoPause.Duration != syncDefaults.VideoPause {
		t.Errorf("VideoPause default mismatch: config %v, syncer %v", cfgDefaults.VideoPause.Duration, syncDefaults.VideoPause)
	}
	if cfgDefaults.MaxVideosPerRun != syncDefaults.MaxVideosPerRun {
		t.Errorf("MaxVideosPerRun default mismatch: config %d, syncer %d", cfgDefaults.MaxVideosPerRun, syncDefaults.MaxVideosPerRun)
	}
	if cfgDefaults.MaxVideoBytesPerRun != syncDefaults.MaxVideoBytesPerRun {
		t.Errorf("MaxVideoBytesPerRun default mismatch: config %d, syncer %d", cfgDefaults.MaxVideoBytesPerRun, syncDefaults.MaxVideoBytesPerRun)
	}
	if cfgDefaults.VideoCooldown.Duration != syncDefaults.VideoCooldown {
		t.Errorf("VideoCooldown default mismatch: config %v, syncer %v", cfgDefaults.VideoCooldown.Duration, syncDefaults.VideoCooldown)
	}
}

// Zero is the off switch, and it is the one value a copy that only takes non-empty settings would
// silently drop — leaving the default floor in place under someone who turned it off.
func TestAFloorTurnedOffInTheFileReachesTheSyncerAsOff(t *testing.T) {
	cfg := config.Defaults()
	cfg.Limits.MinFreeBytes = 0
	cfg.Limits.PhotoBatchSize = 0
	cfg.Limits.VideoBatchSize = 0
	cfg.Limits.VideoPause = config.Duration{}
	cfg.Limits.MaxVideosPerRun = 0
	cfg.Limits.MaxVideoBytesPerRun = 0
	cfg.Limits.VideoCooldown = config.Duration{}

	options := Options(cfg)
	if options.MinFreeBytes != 0 {
		t.Errorf("the syncer keeps %d bytes free despite the check being turned off", options.MinFreeBytes)
	}
	if options.PhotoBatchSize != 0 || options.VideoBatchSize != 0 {
		t.Errorf("zero batch sizes were not preserved: photo=%d video=%d", options.PhotoBatchSize, options.VideoBatchSize)
	}
	if options.VideoPause != 0 || options.MaxVideosPerRun != 0 || options.MaxVideoBytesPerRun != 0 || options.VideoCooldown != 0 {
		t.Errorf("zero video limits were not preserved: %+v", options)
	}
}
