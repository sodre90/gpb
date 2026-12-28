package syncer

import (
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/store"
)

var errVideoCooldownTripped = errors.New("video downloads are paused by the cooldown")

func isVideoRestrictionError(err error) bool {
	if errors.Is(err, gphotos.ErrSignedURLRejected) ||
		errors.Is(err, gphotos.ErrUnexpectedHTML) ||
		errors.Is(err, gphotos.ErrDownloadRestricted) {
		return true
	}
	var httpErr *gphotos.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusTooManyRequests
}

// countingWriter counts wire bytes transferred during a stream without counting previously staged
// bytes in a .part file.
type countingWriter struct {
	inner io.Writer
	add   func(int64)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.inner.Write(p)
	if n > 0 && c.add != nil {
		c.add(int64(n))
	}
	return n, err
}

// videoGuard coordinates video pacing, per-run caps, the video-only restriction breaker, and the
// persistent cooldown independently of photo downloads.
type videoGuard struct {
	opts      Options
	store     *store.Store
	now       func() time.Time
	randFloat func() float64

	mu               sync.Mutex
	consecutive      int
	cooldownActive   bool
	cooldownUntil    time.Time
	cooldownTripped  bool
	cooldownReason   string
	videosStarted    int
	videosInFlight   int
	videosDownloaded int
	videoBytes       int64
	nextVideoAt      time.Time
	stateChanged     chan struct{}
	cooldownClosed   chan struct{}
	closeCooldownOne sync.Once
}

func newVideoGuard(opts Options, db *store.Store) *videoGuard {
	return &videoGuard{
		opts:           opts,
		store:          db,
		now:            time.Now,
		randFloat:      rand.Float64,
		stateChanged:   make(chan struct{}, 1),
		cooldownClosed: make(chan struct{}),
	}
}

// pauseDuration returns VideoPause plus up to 50% random jitter so consecutive video requests do
// not arrive on an exact clockwork interval while still respecting VideoPause as the floor.
func (g *videoGuard) pauseDuration() time.Duration {
	if g.opts.VideoPause <= 0 {
		return 0
	}
	return g.opts.VideoPause + time.Duration(g.randFloat()*0.5*float64(g.opts.VideoPause))
}

func (g *videoGuard) closeCooldown() {
	g.closeCooldownOne.Do(func() {
		close(g.cooldownClosed)
	})
}

func (g *videoGuard) cooldownDone() <-chan struct{} {
	return g.cooldownClosed
}

func (g *videoGuard) loadCooldown() error {
	cooldown, err := g.store.VideoCooldown()
	if err != nil {
		return err
	}
	now := g.now()
	if cooldown.Active(now) {
		g.mu.Lock()
		g.cooldownActive = true
		g.cooldownUntil = cooldown.Until
		g.cooldownReason = cooldown.Reason
		g.mu.Unlock()
		g.closeCooldown()
		return nil
	}
	if !cooldown.Until.IsZero() {
		if err := g.store.ClearVideoCooldown(); err != nil {
			log.Printf("syncer: could not clear expired video cooldown: %v", err)
		}
	}
	return nil
}

func (g *videoGuard) changed() <-chan struct{} {
	return g.stateChanged
}

func (g *videoGuard) signal() {
	select {
	case g.stateChanged <- struct{}{}:
	default:
	}
}

func (g *videoGuard) isInCooldown() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cooldownActive
}

func (g *videoGuard) hitCapLocked() bool {
	if g.opts.MaxVideosPerRun > 0 && g.videosStarted >= g.opts.MaxVideosPerRun {
		return true
	}
	if g.opts.MaxVideoBytesPerRun > 0 && g.videosStarted > 0 && g.videoBytes >= g.opts.MaxVideoBytesPerRun {
		return true
	}
	return false
}

func (g *videoGuard) hitCap() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hitCapLocked()
}

func (g *videoGuard) hitByteCap() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.opts.MaxVideoBytesPerRun > 0 && g.videoBytes >= g.opts.MaxVideoBytesPerRun
}

func (g *videoGuard) videosPaused() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cooldownActive || g.hitCapLocked()
}

func (g *videoGuard) canDispatch(videoSlots int) (ready bool, pauseWait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cooldownActive || g.hitCapLocked() {
		return false, 0
	}
	if g.videosInFlight >= videoSlots {
		return false, 0
	}
	now := g.now()
	if now.Before(g.nextVideoAt) {
		return false, g.nextVideoAt.Sub(now)
	}
	return true, 0
}

func (g *videoGuard) remainingVideoBudget() (limit int, bounded bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opts.MaxVideosPerRun <= 0 {
		return 0, false
	}
	return max(0, g.opts.MaxVideosPerRun-g.videosStarted), true
}

func (g *videoGuard) startVideos(count int) {
	if count < 0 {
		count = 0
	}
	g.mu.Lock()
	g.videosStarted += count
	g.videosInFlight++
	g.mu.Unlock()
}

func (g *videoGuard) startVideo() {
	g.startVideos(1)
}

func (g *videoGuard) finishVideo() {
	g.mu.Lock()
	if g.videosInFlight > 0 {
		g.videosInFlight--
	}
	if pause := g.pauseDuration(); pause > 0 {
		g.nextVideoAt = g.now().Add(pause)
	}
	g.mu.Unlock()
	g.signal()
}

func (g *videoGuard) addBytes(n int64) {
	if n <= 0 {
		return
	}
	g.mu.Lock()
	wasCapped := g.hitCapLocked()
	g.videoBytes += n
	crossed := !wasCapped && g.hitCapLocked()
	g.mu.Unlock()
	if crossed {
		g.signal()
	}
}

func (g *videoGuard) noteSuccess() {
	g.mu.Lock()
	g.consecutive = 0
	g.videosDownloaded++
	g.mu.Unlock()
}

// noteRestrictionFailure records a video restriction failure and reports whether the video should
// be left uncharged because cooldown is now active (either already active or newly tripped).
func (g *videoGuard) noteRestrictionFailure(err error) (inCooldown bool, trippedNow bool) {
	retryDelay := retryAfterOf(err)
	threshold := max(1, g.opts.VideoBreakerThreshold)
	now := g.now()

	var persistUntil time.Time
	var reason string

	g.mu.Lock()
	if g.cooldownActive {
		g.mu.Unlock()
		return true, false
	}

	g.consecutive++
	immediate := retryDelay >= time.Hour
	if !immediate && g.consecutive < threshold {
		g.mu.Unlock()
		return false, false
	}

	duration := max(g.opts.VideoCooldown, retryDelay)
	g.cooldownActive = true
	g.cooldownTripped = true
	g.cooldownReason = err.Error()
	reason = g.cooldownReason
	if duration > 0 {
		g.cooldownUntil = now.Add(duration)
		persistUntil = g.cooldownUntil
	}
	g.mu.Unlock()
	g.closeCooldown()
	g.signal()

	if persistUntil.After(now) {
		if storeErr := g.store.SetVideoCooldown(persistUntil, reason, now); storeErr != nil {
			log.Printf("syncer: could not persist the video cooldown: %v", storeErr)
		}
	}
	return true, true
}

func (g *videoGuard) downloaded() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.videosDownloaded
}

func (g *videoGuard) bytes() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.videoBytes
}

func (g *videoGuard) tripped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cooldownTripped
}

func (g *videoGuard) cooldownEnd() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.cooldownActive {
		return time.Time{}
	}
	return g.cooldownUntil
}
