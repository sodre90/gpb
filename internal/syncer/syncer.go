// Package syncer runs one backup pass: list what Google holds, work out what is owed, and
// download it politely enough that a personal account never looks like a scraper.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"gpb/internal/gphotos"
	"gpb/internal/store"
)

// Source is the upstream half of a run. *gphotos.Client satisfies it; tests supply a fake so
// the engine's retry, breaker and write protocol can be exercised without a network.
type Source interface {
	AccountID() string
	Albums(ctx context.Context, pageToken string) (gphotos.AlbumPage, error)
	SharedAlbums(ctx context.Context, pageToken string) (gphotos.AlbumPage, error)
	AlbumItems(ctx context.Context, albumID, pageToken string) (gphotos.ItemPage, error)
	Timeline(ctx context.Context, pageToken string) (gphotos.ItemPage, error)
	DownloadOriginal(ctx context.Context, mediaKey, albumID string, offset int64, w io.Writer) (gphotos.Download, error)
}

// BatchSource is an optional upgrade for Source. When implemented, the syncer fetches
// multiple items in one pLFTfd ZIP archive instead of one RPC and GET per item.
type BatchSource interface {
	DownloadBatch(ctx context.Context, mediaKeys []string, w io.Writer) (gphotos.Download, error)
}

var _ BatchSource = (*gphotos.Client)(nil)

// Exclusions reports items moved into the encrypted vault so sync skips
// listing and downloading them again, and records newly spotted duplicate keys
// whose content hash matches an excluded file.
type Exclusions interface {
	Validate() error
	HasMediaKey(mediaKey string) bool
	HasSHA256(sha256Hex string) bool
	Add(mediaKey, sha256Hex string) error
}

// Options are the politeness dials. Every default is chosen to be slow: the failure mode of
// being too fast is losing the account, and the failure mode of being too slow is that a
// nightly backup takes longer overnight.
type Options struct {
	PoolDir           string
	TempDir           string
	Workers           int
	RequestsPerSecond float64
	Burst             int
	MaxItemFailures   int
	BreakerThreshold  int
	MaxItemsPerRun    int
	Backoff           Backoff
	MaxAttempts       int
	// MinFreeBytes is the headroom the pool's filesystem must keep. A run stops when it would
	// eat into it, rather than discovering the end of the disk one failed write at a time.
	MinFreeBytes int64
	// PhotoBatchSize caps photos fetched together in one pLFTfd ZIP archive; 0 or 1 downloads
	// photos individually.
	PhotoBatchSize int
	// VideoBatchSize caps videos fetched together in one pLFTfd ZIP archive; 0 or 1 downloads
	// videos individually.
	VideoBatchSize int
	// VideoWorkers bounds concurrent video downloads inside the shared worker pool.
	VideoWorkers int
	// VideoPause is the quiet period between video download attempts.
	VideoPause time.Duration
	// MaxVideosPerRun caps videos started in one run; zero means unlimited.
	MaxVideosPerRun int
	// MaxVideoBytesPerRun caps wire bytes transferred for videos in one run; zero means unlimited.
	MaxVideoBytesPerRun int64
	// VideoCooldown is how long video downloads stay paused after Google restricts them.
	VideoCooldown time.Duration
	// VideoBreakerThreshold is consecutive video restriction failures before tripping cooldown.
	VideoBreakerThreshold int
	// AskAgainAfter is how long the feeder waits before asking the store for more work when the
	// workers have run dry and the listing is still going. It only matters on a first run, when
	// there is no backlog to be getting on with; after that the store always has more to offer
	// than the workers can take.
	AskAgainAfter time.Duration
	// Exclusions is optional; nil disables vault exclusion checks.
	Exclusions Exclusions
}

func DefaultOptions(poolDir, tempDir string) Options {
	return Options{
		PoolDir:               poolDir,
		TempDir:               tempDir,
		Workers:               3,
		RequestsPerSecond:     2,
		Burst:                 2,
		MaxItemFailures:       5,
		BreakerThreshold:      8,
		MaxItemsPerRun:        100000,
		Backoff:               DefaultBackoff(),
		MaxAttempts:           4,
		MinFreeBytes:          DiskFloor,
		PhotoBatchSize:        25,
		VideoBatchSize:        5,
		VideoWorkers:          1,
		VideoPause:            10 * time.Second,
		MaxVideosPerRun:       50,
		MaxVideoBytesPerRun:   5 << 30,
		VideoCooldown:         24 * time.Hour,
		VideoBreakerThreshold: 3,
		AskAgainAfter:         15 * time.Second,
	}
}

type Syncer struct {
	source   Source
	store    *store.Store
	poolDir  string
	tempDir  string
	options  Options
	limiter  *jitteredWaiter
	live     liveCounts
	inFlight *inFlightBoard
	batchSeq atomic.Int64
}

// jitteredWaiter wraps the shared token bucket with up to half an interval of random spread so
// sustained listings and downloads never tick at metronomic intervals while still staying at or
// below RequestsPerSecond.
type jitteredWaiter struct {
	limiter   *rate.Limiter
	maxJitter time.Duration
	randFloat func() float64
}

func newJitteredWaiter(rps float64, burst int) *jitteredWaiter {
	var maxJitter time.Duration
	if rps > 0 {
		interval := time.Duration(float64(time.Second) / rps)
		if interval >= 10*time.Millisecond {
			maxJitter = interval / 2
		}
	}
	return &jitteredWaiter{
		limiter:   rate.NewLimiter(rate.Limit(rps), burst),
		maxJitter: maxJitter,
		randFloat: rand.Float64,
	}
}

func (w *jitteredWaiter) Wait(ctx context.Context) error {
	if err := w.limiter.Wait(ctx); err != nil {
		return err
	}
	if w.maxJitter <= 0 {
		return nil
	}
	extra := time.Duration(w.randFloat() * float64(w.maxJitter))
	if extra <= 0 {
		return nil
	}
	timer := time.NewTimer(extra)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Progress is a run's tally while it is still running. The durable counts are written once, at
// the end, by FinishRun — so without this the one number a person watching a backup wants does
// not exist until the moment it stops mattering.
type Progress struct {
	// RunID names the run these counts belong to, and is zero for a job that opened no run row —
	// an album listing, a refresh — or for a sync that has not opened one yet. It is what lets a
	// page tell the run that is working from the one the daemon was killed under, which otherwise
	// look identical: both are rows with no finish time.
	RunID      int64
	Listed     int
	Downloaded int
	Failed     int
	// Owed is how much this run has to download: what the store still held as pending when the
	// feeder last asked, plus what this run has already brought down. It grows while the listing
	// is still discovering work, which is why it is read from the store rather than fixed at the
	// start.
	Owed  int
	Items []InFlight
}

// Equal is how the web server tells one moment of a run from the next. Progress was comparable
// with == until it started carrying the list of what is in flight.
func (p Progress) Equal(other Progress) bool {
	return p.RunID == other.RunID &&
		p.Listed == other.Listed &&
		p.Downloaded == other.Downloaded &&
		p.Failed == other.Failed &&
		p.Owed == other.Owed &&
		slices.Equal(p.Items, other.Items)
}

type liveCounts struct {
	runID      atomic.Int64
	listed     atomic.Int64
	downloaded atomic.Int64
	failed     atomic.Int64
	owed       atomic.Int64
}

// Progress is read from another goroutine — the web request serving the page that is watching
// this run — while the workers are still writing to it.
func (s *Syncer) Progress() Progress {
	return Progress{
		RunID:      s.live.runID.Load(),
		Listed:     int(s.live.listed.Load()),
		Downloaded: int(s.live.downloaded.Load()),
		Failed:     int(s.live.failed.Load()),
		Owed:       int(s.live.owed.Load()),
		Items:      s.inFlight.snapshot(),
	}
}

// noteOwed records the size of the work list from the one place that knows it: the feeder, which
// re-reads what is still pending whenever it has handed out everything it was given.
func (s *Syncer) noteOwed(pending int) {
	s.live.owed.Store(s.live.downloaded.Load() + int64(pending))
}

// Report is what a run tells the outside world. It is returned even when the run fails, so a
// caller can record the work that did land before the failure.
type Report struct {
	RunID                int64
	Listed               int
	Downloaded           int
	Failed               int
	Skipped              int
	Bytes                int64
	VideosDownloaded     int
	VideoBytes           int64
	VideoCooldownUntil   time.Time
	VideoCooldownTripped bool
	VideosCapped         bool
	// SkippedAlbums names the albums whose contents would not decode, and UnlistedAlbums the ones
	// Google has stopped listing at all. Both went unread and the run finished anyway, but they
	// ask different things of the user — a bug report and an unfollow — so they are counted apart.
	// Both are descriptions rather than ids because this is what the run page shows a person, and
	// an id on its own tells them nothing about what went unread.
	SkippedAlbums  []string
	UnlistedAlbums []string
	Outcome        store.Outcome
	Err            error
}

func New(source Source, db *store.Store, options Options) *Syncer {
	return &Syncer{
		source:   source,
		store:    db,
		poolDir:  options.PoolDir,
		tempDir:  options.TempDir,
		options:  options,
		limiter:  newJitteredWaiter(options.RequestsPerSecond, options.Burst),
		inFlight: newInFlightBoard(),
	}
}

// Limiter is the shared jittered token bucket. The gphotos client waits on it too, so listing
// and downloading draw from one budget instead of quietly doubling the request rate.
func (s *Syncer) Limiter() gphotos.Waiter {
	return s.limiter
}

func (s *Syncer) isExcludedKey(mediaKey string) bool {
	return s.options.Exclusions != nil && s.options.Exclusions.HasMediaKey(mediaKey)
}

func (s *Syncer) isExcludedSHA256(sha256Hex string) bool {
	return s.options.Exclusions != nil && s.options.Exclusions.HasSHA256(sha256Hex)
}

// Run performs one backup pass and always writes its report to the store, including on failure:
// a run that died is more interesting than one that never happened.
//
// The listing and the downloading happen at the same time. They used to be sequential, which
// meant nothing was fetched until every album and the whole library timeline had been walked —
// on a large account that is the better part of an hour in which a run appears to do nothing.
// Downloading only needs the work list to be non-empty, and on any run but the first it is
// non-empty before the run starts. Both halves wait on the one rate limiter, so doing them
// together does not ask Google for anything faster than doing them in turn did.
func (s *Syncer) Run(ctx context.Context) (Report, error) {
	startedAt := time.Now()
	runID, err := s.store.StartRun(startedAt)
	if err != nil {
		return Report{}, err
	}
	s.live.runID.Store(runID)
	report := Report{RunID: runID, Outcome: store.OutcomeOK}

	if s.options.Exclusions != nil {
		if err := s.options.Exclusions.Validate(); err != nil {
			return s.finish(report, fmt.Errorf("validating vault exclusions: %w", err))
		}
	}

	if err := s.reclaimVanishedFiles(); err != nil {
		return s.finish(report, err)
	}

	vg := newVideoGuard(s.options, s.store)
	if err := vg.loadCooldown(); err != nil {
		return s.finish(report, err)
	}

	backlog, err := s.pendingBatch(vg)
	if err != nil {
		return s.finish(report, err)
	}
	log.Printf("syncer: %d items owed before this run lists anything", len(backlog))

	return s.finish(s.listAndDownload(ctx, backlog, report, vg))
}

// tidyStagingDirectory drops partial downloads for items no longer owed. It belongs at the end
// of a run: it judges a part file by whether the work list still wants it, which is only a fair
// question once the listing has finished, and it deletes files, which is only safe once the
// workers have stopped. Running it first — as it did when a run listed everything before
// fetching anything — would now throw away the resume point of an item not yet listed.
func (s *Syncer) tidyStagingDirectory() {
	pending, err := s.store.Pending(s.options.MaxItemFailures, s.options.MaxItemsPerRun)
	if err != nil {
		log.Printf("syncer: could not read the work list to tidy the staging directory: %v", err)
		return
	}

	discarded, err := discardStaleParts(s.tempDir, pendingKeys(pending))
	if err != nil {
		log.Printf("syncer: could not tidy the staging directory: %v", err)
		return
	}
	if discarded > 0 {
		log.Printf("syncer: discarded %d leftovers of interrupted downloads and links", discarded)
	}
}

// listAndDownload runs both halves of a backup at once, starting the workers on the backlog
// while the listing is still discovering the rest.
func (s *Syncer) listAndDownload(ctx context.Context, backlog []store.MediaItem, report Report, vg *videoGuard) (Report, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var listed listingResult
	var listErr error
	listingDone := make(chan struct{})
	go func() {
		defer close(listingDone)
		listed, listErr = s.list(ctx)
	}()

	report, downloadErr := s.downloadWithGuard(ctx, backlog, listingDone, report, vg)

	// A download that stopped early — a full disk, a tripped breaker — leaves the listing walking
	// an account whose photos nothing is going to fetch, so it is cancelled rather than waited out.
	cancel()
	<-listingDone
	s.tidyStagingDirectory()

	report.Listed = listed.listed
	report.SkippedAlbums = listed.skipped
	report.UnlistedAlbums = listed.unlisted
	return report, worseOf(downloadErr, listErr)
}

// worseOf picks which half's failure the run is reported as. Cancellation is the least
// interesting answer either half can give, because the other half is usually what caused it.
func worseOf(downloadErr, listErr error) error {
	switch {
	case downloadErr != nil && !errors.Is(downloadErr, context.Canceled):
		return downloadErr
	case listErr != nil && !errors.Is(listErr, context.Canceled):
		return listErr
	case downloadErr != nil:
		return downloadErr
	default:
		return listErr
	}
}

func pendingKeys(items []store.MediaItem) map[string]bool {
	keys := make(map[string]bool, len(items))
	for _, item := range items {
		keys[safeName(item.MediaKey)] = true
	}
	return keys
}
