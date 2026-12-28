package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/store"
)

func seedVideoAndPhotos(h *harness, videos []string, photos []string, bodyFor func(key string) string) {
	h.source.items["album-1"] = nil
	captured := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	for i, key := range videos {
		h.source.items["album-1"] = append(h.source.items["album-1"], gphotos.MediaItem{
			MediaKey:   key,
			CapturedAt: captured.Add(time.Duration(100-i) * time.Minute),
			Width:      1920, Height: 1080,
			IsVideo: true,
		})
		h.source.bodies[key] = []byte(bodyFor(key))
	}
	for i, key := range photos {
		h.source.items["album-1"] = append(h.source.items["album-1"], gphotos.MediaItem{
			MediaKey:   key,
			CapturedAt: captured.Add(time.Duration(50-i) * time.Minute),
			Width:      1000, Height: 1000,
		})
		h.source.bodies[key] = []byte(bodyFor(key))
	}
	h.source.albums[0].ItemCount = len(videos) + len(photos)
}

func TestVideoBreakerIgnoresPhotoSuccessesAndTripsPersistentCooldown(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoBreakerThreshold = 3
	h.syncer.options.VideoCooldown = 24 * time.Hour

	seedVideoAndPhotos(h, []string{"v1", "v2", "v3", "v4"}, []string{"p1", "p2"}, func(key string) string { return "bytes-" + key })
	for _, key := range []string{"v1", "v2", "v3", "v4"} {
		h.source.failWith[key] = fmt.Errorf("%w: %w", gphotos.ErrSignedURLRejected, &gphotos.HTTPError{StatusCode: http.StatusForbidden})
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !report.VideoCooldownTripped {
		t.Fatal("expected VideoCooldownTripped to be true")
	}
	if report.Outcome != store.OutcomePartial {
		t.Errorf("outcome = %s, want partial", report.Outcome)
	}
	if report.Downloaded != 2 {
		t.Errorf("downloaded = %d, want 2 photos", report.Downloaded)
	}
	if report.Failed != 2 {
		t.Errorf("failed = %d, want 2 (tripping video must not increment Failed)", report.Failed)
	}
	if report.VideoCooldownUntil.Before(time.Now().Add(23 * time.Hour)) {
		t.Errorf("VideoCooldownUntil = %v, want ~24h from now", report.VideoCooldownUntil)
	}

	v3, err := h.store.Item("v3")
	if err != nil {
		t.Fatalf("reading v3: %v", err)
	}
	if v3.State != store.StateDiscovered || v3.FailCount != 0 {
		t.Errorf("tripping video v3 = state:%s fail_count:%d, want discovered/0", v3.State, v3.FailCount)
	}

	v4, err := h.store.Item("v4")
	if err != nil {
		t.Fatalf("reading v4: %v", err)
	}
	if v4.State != store.StateDiscovered || v4.FailCount != 0 {
		t.Errorf("unattempted video v4 = state:%s fail_count:%d, want discovered/0", v4.State, v4.FailCount)
	}

	cooldown, err := h.store.VideoCooldown()
	if err != nil || !cooldown.Active(time.Now()) {
		t.Fatalf("persisted cooldown = %+v (err=%v), want active", cooldown, err)
	}

	// Second run during active cooldown skips videos, does not re-trip, keeps .part files intact.
	part := partPath(h.temp, "v4")
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, []byte("partial-video"), 0o644); err != nil {
		t.Fatal(err)
	}

	callsBefore := h.source.calls()
	second, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	if second.VideoCooldownTripped {
		t.Error("second run during active cooldown must not set VideoCooldownTripped")
	}
	if second.VideoCooldownUntil.IsZero() {
		t.Error("second run should report VideoCooldownUntil")
	}
	if h.source.calls() != callsBefore {
		t.Errorf("second run attempted %d video calls during cooldown", h.source.calls()-callsBefore)
	}
	if _, err := os.Stat(part); err != nil {
		t.Errorf("tidyStagingDirectory deleted paused video partial file: %v", err)
	}

	// Clearing cooldown allows videos to run again.
	delete(h.source.failWith, "v1")
	delete(h.source.failWith, "v2")
	delete(h.source.failWith, "v3")
	delete(h.source.failWith, "v4")
	if err := h.store.ClearVideoCooldown(); err != nil {
		t.Fatal(err)
	}
	third, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("third Run failed: %v", err)
	}
	if third.VideosDownloaded != 4 {
		t.Errorf("third run downloaded %d videos, want 4", third.VideosDownloaded)
	}
}

func TestLongRetryAfterTripsVideoCooldownImmediatelyWithoutRetrying(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.VideoBreakerThreshold = 3
	h.syncer.options.VideoCooldown = 24 * time.Hour

	seedVideoAndPhotos(h, []string{"v1", "v2"}, []string{"p1"}, func(key string) string { return "bytes-" + key })
	h.source.failWith["v1"] = fmt.Errorf("%w: %w", gphotos.ErrSignedURLRejected, &gphotos.HTTPError{
		StatusCode: http.StatusForbidden,
		RetryAfter: 48 * time.Hour,
	})

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !report.VideoCooldownTripped {
		t.Fatal("expected immediate cooldown trip on Retry-After >= 1h")
	}
	if report.VideoCooldownUntil.Before(time.Now().Add(47 * time.Hour)) {
		t.Errorf("cooldown until %v should honor 48h Retry-After", report.VideoCooldownUntil)
	}
	if report.Downloaded != 1 {
		t.Errorf("photo was not downloaded: %d", report.Downloaded)
	}
	if h.source.calls() != 2 {
		t.Errorf("expected exactly 2 DownloadOriginal calls (1 for v1, 1 for p1), got %d", h.source.calls())
	}
}

func TestSignedURLRejectedRetriesAtMostOnce(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.MaxAttempts = 4
	seedVideoAndPhotos(h, nil, []string{"p1"}, func(key string) string { return "bytes-" + key })
	h.source.failWith["p1"] = fmt.Errorf("%w: %w", gphotos.ErrSignedURLRejected, &gphotos.HTTPError{StatusCode: http.StatusForbidden})

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Failed != 1 {
		t.Fatalf("failed = %d, want 1", report.Failed)
	}
	if h.source.calls() != 2 {
		t.Errorf("ErrSignedURLRejected made %d attempts, want 2 (1 retry)", h.source.calls())
	}
}

func TestUnexpectedHTMLAndDownloadRestrictedAreNotRetryable(t *testing.T) {
	for _, err := range []error{gphotos.ErrUnexpectedHTML, gphotos.ErrDownloadRestricted} {
		if Retryable(err) {
			t.Errorf("Retryable(%v) = true, want false", err)
		}
		if !isVideoRestrictionError(err) {
			t.Errorf("isVideoRestrictionError(%v) = false, want true", err)
		}
	}
}

func TestPhotosDoNotStarveWhileVideoIsRunningOrPaused(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 2
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoPause = 200 * time.Millisecond

	seedVideoAndPhotos(h, []string{"v1", "v2"}, []string{"p1", "p2"}, func(key string) string { return "data-" + key })

	var mu sync.Mutex
	var order []string
	var v1Started, releaseV1 = make(chan struct{}), make(chan struct{})
	var v1Once sync.Once
	var activeVideos atomic.Int32
	var maxVideos atomic.Int32

	h.syncer.source = &hookedSource{
		fakeSource: h.source,
		beforeWrite: func(key string) {
			mu.Lock()
			order = append(order, key)
			mu.Unlock()
			if strings.HasPrefix(key, "v") {
				cur := activeVideos.Add(1)
				for {
					prev := maxVideos.Load()
					if cur <= prev || maxVideos.CompareAndSwap(prev, cur) {
						break
					}
				}
			}
			if key == "v1" {
				v1Once.Do(func() { close(v1Started) })
				<-releaseV1
			}
		},
		afterWrite: func(key string) {
			if strings.HasPrefix(key, "v") {
				activeVideos.Add(-1)
			}
		},
	}

	done := make(chan Report, 1)
	var runErr error
	go func() {
		var r Report
		r, runErr = h.syncer.Run(context.Background())
		done <- r
	}()

	<-v1Started
	// Wait until both photos finish while v1 is still blocked!
	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		p1Done := contains(order, "p1")
		p2Done := contains(order, "p2")
		mu.Unlock()
		if p1Done && p2Done {
			break
		}
		select {
		case <-deadline:
			close(releaseV1)
			t.Fatalf("photos starved while v1 was running; started so far: %v", order)
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(releaseV1)

	report := <-done
	if runErr != nil {
		t.Fatalf("Run failed: %v", runErr)
	}
	if report.Downloaded != 4 || report.VideosDownloaded != 2 {
		t.Errorf("report = %+v, want 4 downloaded (2 videos)", report)
	}
	if maxVideos.Load() != 1 {
		t.Errorf("max concurrent videos = %d, want 1", maxVideos.Load())
	}
}

func TestMaxVideosPerRunAndMaxVideoBytesPerRunCaps(t *testing.T) {
	t.Run("count cap", func(t *testing.T) {
		h := newHarness(t, store.SyncAll, nil)
		h.syncer.options.MaxVideosPerRun = 2
		seedVideoAndPhotos(h, []string{"v1", "v2", "v3"}, []string{"p1"}, func(key string) string { return "body-" + key })

		report, err := h.syncer.Run(context.Background())
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if report.Outcome != store.OutcomeOK {
			t.Errorf("outcome = %s, want ok", report.Outcome)
		}
		if report.VideosDownloaded != 2 || !report.VideosCapped {
			t.Errorf("report = %+v, want VideosDownloaded=2 VideosCapped=true", report)
		}
		if report.Downloaded != 3 {
			t.Errorf("downloaded = %d, want 3 (2 videos + 1 photo)", report.Downloaded)
		}
	})

	t.Run("byte cap always admits first video and counts wire bytes", func(t *testing.T) {
		h := newHarness(t, store.SyncAll, nil)
		h.syncer.options.MaxVideosPerRun = 0
		h.syncer.options.MaxVideoBytesPerRun = 10
		seedVideoAndPhotos(h, []string{"v1", "v2"}, nil, func(key string) string { return strings.Repeat("x", 25) })

		report, err := h.syncer.Run(context.Background())
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if report.VideosDownloaded != 1 || report.VideoBytes != 25 || !report.VideosCapped {
			t.Errorf("report = %+v, want VideosDownloaded=1 VideoBytes=25 VideosCapped=true", report)
		}
	})

	t.Run("resumed video counts only wire bytes", func(t *testing.T) {
		h := newHarness(t, store.SyncAll, nil)
		h.syncer.options.MaxVideoBytesPerRun = 20
		seedVideoAndPhotos(h, []string{"v1", "v2"}, nil, func(key string) string { return "0123456789abcdefghij" }) // 20 bytes

		part := partPath(h.temp, "v1")
		if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(part, []byte("0123456789abcde"), 0o644); err != nil { // 15 bytes staged
			t.Fatal(err)
		}

		report, err := h.syncer.Run(context.Background())
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		// v1 transfers only 5 wire bytes (not 20), so v2 (20 wire bytes) is still admitted -> 25 total wire bytes!
		if report.VideosDownloaded != 2 || report.VideoBytes != 25 {
			t.Errorf("report = %+v, want VideosDownloaded=2 VideoBytes=25", report)
		}
	})
}

func TestVideoPauseSeparatesConsecutiveVideos(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoPause = 80 * time.Millisecond
	seedVideoAndPhotos(h, []string{"v1", "v2"}, nil, func(key string) string { return "vid-" + key })

	var mu sync.Mutex
	starts := map[string]time.Time{}
	h.syncer.source = &hookedSource{
		fakeSource: h.source,
		beforeWrite: func(key string) {
			mu.Lock()
			starts[key] = time.Now()
			mu.Unlock()
		},
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.VideosDownloaded != 2 {
		t.Fatalf("VideosDownloaded = %d, want 2", report.VideosDownloaded)
	}
	gap := starts["v2"].Sub(starts["v1"])
	if gap < 60*time.Millisecond {
		t.Errorf("second video started %v after first, want >= ~80ms pause", gap)
	}
}

type hookedSource struct {
	*fakeSource
	beforeWrite func(key string)
	afterWrite  func(key string)
}

func (s *hookedSource) DownloadOriginal(ctx context.Context, mediaKey, albumID string, offset int64, w io.Writer) (gphotos.Download, error) {
	if s.beforeWrite != nil {
		s.beforeWrite(mediaKey)
	}
	if s.afterWrite != nil {
		defer s.afterWrite(mediaKey)
	}
	return s.fakeSource.DownloadOriginal(ctx, mediaKey, albumID, offset, w)
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func TestVideoCooldownRunDetailFormatting(t *testing.T) {
	until := time.Date(2026, 12, 29, 15, 4, 0, 0, time.Local)
	if got := runDetail(Report{VideoCooldownTripped: true, VideoCooldownUntil: until}); !strings.Contains(got, "Google restricted video downloads") || !strings.Contains(got, "Photos are still being backed up.") {
		t.Errorf("tripped detail = %q", got)
	}
	if got := runDetail(Report{VideoCooldownUntil: until}); !strings.Contains(got, "Videos were skipped while the Google video download cooldown lasts") {
		t.Errorf("active cooldown detail = %q", got)
	}
	if got := runDetail(Report{VideosCapped: true}); !strings.Contains(got, "Paused remaining videos after reaching this run's video limit") {
		t.Errorf("capped detail = %q", got)
	}
}

func TestPhotoSuccessDoesNotResetVideoBreakerAndNormalBreakerIgnoresTrippingVideo(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	vg := newVideoGuard(Options{VideoBreakerThreshold: 3, VideoCooldown: time.Hour}, h.store)
	if inCooldown, _ := vg.noteRestrictionFailure(errors.New("403 a")); inCooldown {
		t.Fatal("tripped after 1 failure")
	}
	if inCooldown, _ := vg.noteRestrictionFailure(errors.New("403 b")); inCooldown {
		t.Fatal("tripped after 2 failures")
	}
	// Photo success never calls vg.noteSuccess().
	inCooldown, tripped := vg.noteRestrictionFailure(errors.New("403 c"))
	if !inCooldown || !tripped {
		t.Fatalf("expected trip on 3rd failure, got inCooldown=%v tripped=%v", inCooldown, tripped)
	}
	if !tellsTheBreakerNothing(store.MediaItem{IsVideo: true}, errVideoCooldownTripped) {
		t.Error("expected errVideoCooldownTripped to tell the general breaker nothing")
	}
}

func TestFeederRequeriesPhotosWhenVideosPauseAfterListingFinishes(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 2
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.MaxItemsPerRun = 2
	h.syncer.options.MaxVideoBytesPerRun = 10

	// Put two videos newest so the initial Pending(..., 2) batch holds only videos while p1
	// sits behind them in SQLite.
	seedVideoAndPhotos(h, []string{"v1", "v2"}, []string{"p1"}, func(string) string {
		return strings.Repeat("x", 20)
	})
	base := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	for _, it := range h.source.items["album-1"] {
		if err := h.store.UpsertItem(toStoreItem(it), base); err != nil {
			t.Fatalf("seeding %s: %v", it.MediaKey, err)
		}
		if err := h.store.LinkItemToAlbum("album-1", it.MediaKey); err != nil {
			t.Fatalf("linking %s: %v", it.MediaKey, err)
		}
	}

	v1Entered := make(chan struct{})
	releaseV1 := make(chan struct{})
	h.syncer.source = &hookedSource{
		fakeSource: h.source,
		beforeWrite: func(key string) {
			if key == "v1" {
				close(v1Entered)
				<-releaseV1
			}
		},
	}

	done := make(chan Report, 1)
	go func() {
		rep, err := h.syncer.Run(context.Background())
		if err != nil {
			t.Errorf("Run failed: %v", err)
		}
		done <- rep
	}()

	<-v1Entered
	// Give the fast fake listing time to finish so offer enters the post-listing wait on v1.
	time.Sleep(40 * time.Millisecond)
	close(releaseV1)

	rep := <-done
	if rep.VideosDownloaded != 1 {
		t.Errorf("VideosDownloaded = %d, want 1", rep.VideosDownloaded)
	}
	if rep.Downloaded != 2 {
		t.Errorf("Downloaded = %d, want 2 (v1 + p1)", rep.Downloaded)
	}
	if item, err := h.store.Item("p1"); err != nil || item.State != store.StateDone {
		t.Errorf("p1 state = %v (err %v), want done after v1 hit the video byte cap", item.State, err)
	}
}

func TestDownloadRestrictedDoesNotReportAuthRequiredAndFatalVideoErrorNotSwallowedInCooldown(t *testing.T) {
	restricted := fmt.Errorf("%w: %w", gphotos.ErrDownloadRestricted, gphotos.ErrSessionRejected)
	if got := OutcomeOf(restricted); got != store.OutcomeError {
		t.Errorf("OutcomeOf(ErrDownloadRestricted wrapping ErrSessionRejected) = %q, want %q", got, store.OutcomeError)
	}

	h := newHarness(t, store.SyncAll, nil)
	seedVideoAndPhotos(h, []string{"v1"}, nil, func(string) string { return "v1-bytes" })
	if err := h.store.UpsertItem(store.MediaItem{MediaKey: "v1", Filename: "v1", IsVideo: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.store.LinkItemToAlbum("album-1", "v1"); err != nil {
		t.Fatal(err)
	}

	vg := newVideoGuard(Options{VideoBreakerThreshold: 1, VideoCooldown: time.Hour}, h.store)
	h.source.failWith["v1"] = gphotos.ErrProtocolDrift
	h.syncer.source = &hookedSource{
		fakeSource: h.source,
		beforeWrite: func(key string) {
			if key == "v1" {
				// Another worker trips cooldown while v1 is in flight, then v1 fails with protocol drift.
				vg.noteRestrictionFailure(gphotos.ErrSignedURLRejected)
			}
		},
	}

	item, err := h.store.Item("v1")
	if err != nil {
		t.Fatal(err)
	}
	_, dlErr := h.syncer.downloadOneWithGuard(context.Background(), item, vg)
	if !errors.Is(dlErr, gphotos.ErrProtocolDrift) {
		t.Fatalf("downloadOneWithGuard returned %v, want ErrProtocolDrift (must not swallow fatal errors)", dlErr)
	}
}

func TestVideoPauseAndRequestWaiterApplyBoundedJitter(t *testing.T) {
	vg := newVideoGuard(Options{VideoPause: 10 * time.Second}, nil)
	vg.randFloat = func() float64 { return 0.0 }
	if got := vg.pauseDuration(); got != 10*time.Second {
		t.Errorf("min pauseDuration = %v, want 10s", got)
	}
	vg.randFloat = func() float64 { return 0.5 }
	if got := vg.pauseDuration(); got != 12500*time.Millisecond {
		t.Errorf("mid pauseDuration = %v, want 12.5s", got)
	}
	vg.randFloat = func() float64 { return 1.0 }
	if got := vg.pauseDuration(); got != 15*time.Second {
		t.Errorf("max pauseDuration = %v, want 15s", got)
	}
	vg.opts.VideoPause = 0
	if got := vg.pauseDuration(); got != 0 {
		t.Errorf("zero VideoPause gave %v, want 0", got)
	}

	fast := newJitteredWaiter(1000, 10)
	if fast.maxJitter != 0 {
		t.Errorf("fast test waiter maxJitter = %v, want 0", fast.maxJitter)
	}

	slow := newJitteredWaiter(2, 2)
	if slow.maxJitter != 250*time.Millisecond {
		t.Fatalf("2 req/s waiter maxJitter = %v, want 250ms", slow.maxJitter)
	}
	slow.maxJitter = 40 * time.Millisecond
	slow.randFloat = func() float64 { return 1.0 }
	started := time.Now()
	if err := slow.Wait(context.Background()); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond {
		t.Errorf("Wait returned in %v, want >= ~40ms jitter", elapsed)
	}

	// Cancellation while blocked inside the jitter timer (after limiter.Wait succeeds) must
	// wake promptly instead of sleeping through maxJitter.
	longJitter := newJitteredWaiter(2, 2)
	longJitter.maxJitter = 5 * time.Second
	longJitter.randFloat = func() float64 { return 1.0 }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	cancelStart := time.Now()
	if err := longJitter.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Wait cancelled during jitter sleep = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
		t.Errorf("Wait blocked for %v after context deadline during jitter sleep", elapsed)
	}
}
