package syncer

import (
	"context"
	"errors"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/store"
)

// reclaimVanishedFiles puts back on the work list anything the store calls done but the disk no
// longer has — DESIGN.md §9, "selected ∧ done but file missing → re-download". Without it the
// store's word is the only evidence a backup exists, and a file lost to a bad disk, a careless
// rsync or a half-restored snapshot is a gap nothing would ever notice, least of all the page
// that reports everything backed up.
func (s *Syncer) reclaimVanishedFiles() error {
	kept, err := s.store.DownloadedInSyncSet()
	if err != nil {
		return err
	}

	var lost int
	for _, item := range kept {
		if store.IsLocalKey(item.MediaKey) || item.LocalPath == "" {
			continue
		}
		if _, err := os.Stat(item.LocalPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			// An unreadable path is not a missing file, and re-downloading on the strength of a
			// permissions error would fetch the whole library the first time a mount went odd.
			log.Printf("syncer: could not check %s: %v", item.MediaKey, err)
			continue
		}
		if err := s.store.SetItemState(item.MediaKey, store.StateDiscovered); err != nil {
			return err
		}
		lost++
	}

	if lost > 0 {
		log.Printf("syncer: %d backed-up files are gone from disk and will be fetched again", lost)
	}
	return nil
}

// download runs the work list across a small worker pool. The breaker shares a cancellable
// context with the workers, so tripping it stops the whole run rather than only the worker
// that noticed.
func (s *Syncer) download(ctx context.Context, backlog []store.MediaItem,
	listingDone <-chan struct{}, report Report) (Report, error) {
	return s.downloadWithGuard(ctx, backlog, listingDone, report, newVideoGuard(s.options, s.store))
}

func (s *Syncer) downloadWithGuard(ctx context.Context, backlog []store.MediaItem,
	listingDone <-chan struct{}, report Report, vg *videoGuard) (Report, error) {

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	breaker := NewBreaker(s.options.BreakerThreshold)
	totalWorkers := max(1, s.options.Workers)
	videoSlots := min(max(1, s.options.VideoWorkers), totalWorkers)
	photoWork := make(chan []store.MediaItem)
	videoWork := make(chan videoJob)
	var photoBatchDisabled atomic.Bool
	var videoBatchDisabled atomic.Bool

	var mu sync.Mutex
	var workers sync.WaitGroup

	recordOutcome := func(item store.MediaItem, size int64, err error) {
		mu.Lock()
		switch {
		case err == nil:
			report.Downloaded++
			report.Bytes += size
			s.live.downloaded.Add(1)
		case errors.Is(err, errNoFollowedAlbum), errors.Is(err, errExcludedByVault), errors.Is(err, errLocalItem):
			report.Skipped++
		case errors.Is(err, errVideoCooldownTripped):
		default:
			report.Failed++
			s.live.failed.Add(1)
		}
		mu.Unlock()

		if err == nil {
			breaker.Succeed()
			return
		}
		if tellsTheBreakerNothing(item, err) {
			return
		}
		if breaker.Fail(err) {
			log.Printf("syncer: circuit breaker tripped after %d consecutive failures: %v",
				s.options.BreakerThreshold, err)
			cancel()
		}
	}

	runSingle := func(item store.MediaItem) {
		size, err := s.downloadOneWithGuard(ctx, item, vg)
		recordOutcome(item, size, err)
	}

	runBatch := func(items []store.MediaItem) {
		if len(items) == 0 {
			return
		}
		if items[0].IsVideo {
			defer vg.finishVideo()
		}
		if len(items) == 1 {
			runSingle(items[0])
			return
		}
		s.downloadBatch(ctx, items, vg, &photoBatchDisabled, &videoBatchDisabled, runSingle, recordOutcome)
	}

	for range videoSlots {
		workers.Add(1)
		go func() {
			defer workers.Done()
			vCh, pCh := videoWork, photoWork
			for vCh != nil || pCh != nil {
				if vCh != nil {
					select {
					case job, ok := <-vCh:
						if !ok {
							vCh = nil
							continue
						}
						<-job.ready
						runBatch(job.items)
						continue
					default:
					}
				}
				select {
				case job, ok := <-vCh:
					if !ok {
						vCh = nil
						continue
					}
					<-job.ready
					runBatch(job.items)
				case items, ok := <-pCh:
					if !ok {
						pCh = nil
						continue
					}
					runBatch(items)
				}
			}
		}()
	}

	for range totalWorkers - videoSlots {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for items := range photoWork {
				runBatch(items)
			}
		}()
	}

	noRoom := s.feed(ctx, photoWork, videoWork, videoSlots, backlog, listingDone, vg, &photoBatchDisabled, &videoBatchDisabled)
	close(photoWork)
	close(videoWork)
	workers.Wait()

	report.VideosDownloaded = vg.downloaded()
	report.VideoBytes = vg.bytes()
	report.VideoCooldownUntil = vg.cooldownEnd()
	report.VideoCooldownTripped = vg.tripped()
	if !vg.isInCooldown() && vg.hitCap() {
		if pendingVideos, err := s.store.CountPendingVideos(s.options.MaxItemFailures); err != nil {
			log.Printf("syncer: counting pending videos: %v", err)
		} else if pendingVideos > 0 {
			report.VideosCapped = true
		}
	}

	switch {
	case breaker.Tripped() != nil:
		return report, breaker.Tripped()
	case ctx.Err() != nil:
		return report, ctx.Err()
	case noRoom != nil:
		return report, noRoom
	case report.Failed > 0:
		report.Outcome = store.OutcomePartial
	}
	return report, nil
}

func (s *Syncer) pendingBatch(vg *videoGuard) ([]store.MediaItem, error) {
	if vg.videosPaused() {
		return s.store.PendingWithoutVideos(s.options.MaxItemFailures, s.options.MaxItemsPerRun)
	}
	return s.store.Pending(s.options.MaxItemFailures, s.options.MaxItemsPerRun)
}

// videoJob pairs a queued video batch with a gate closed right after the feeder records the
// batch as started, so a fast worker can never run finishVideo before startVideos.
type videoJob struct {
	items []store.MediaItem
	ready chan struct{}
}

// feed hands the workers everything this run owes. The work list is not known when the run
// starts, because the listing is still discovering it, so the feeder goes back to the store
// whenever it has handed out everything it was given. It stops once a query taken after the
// listing ended turns up nothing the workers have not already been offered.
func (s *Syncer) feed(ctx context.Context, photoWork chan<- []store.MediaItem, videoWork chan<- videoJob,
	videoSlots int, backlog []store.MediaItem, listingDone <-chan struct{}, vg *videoGuard,
	photoBatchDisabled, videoBatchDisabled *atomic.Bool) error {

	offered := map[string]bool{}
	batch, listingOver := backlog, false
	s.noteOwed(len(batch))

	for {
		fresh, waited, err := s.offer(ctx, photoWork, videoWork, videoSlots, batch, offered, listingDone, listingOver, vg, photoBatchDisabled, videoBatchDisabled)
		if err != nil {
			return err
		}
		if len(offered) >= s.options.MaxItemsPerRun || ctx.Err() != nil {
			return nil
		}
		if fresh == 0 && !waited {
			if listingOver {
				return nil
			}
			if !s.waitBeforeAskingAgain(ctx, listingDone) {
				return nil
			}
		}

		// Sampled before the query, so that a listing which ends during the query is treated as
		// still running and gets one more look. The other order would drop whatever it wrote last.
		listingOver = hasClosed(listingDone)
		if batch, err = s.pendingBatch(vg); err != nil {
			log.Printf("syncer: could not re-read the work list: %v", err)
			return nil
		}
		s.noteOwed(len(batch))
	}
}

func takeBatch(items []store.MediaItem, maxSize int, batchAllowed bool, tempDir string) (chunk, rest []store.MediaItem) {
	if len(items) == 0 {
		return nil, nil
	}
	if !batchAllowed || maxSize <= 1 || store.IsLocalKey(items[0].MediaKey) || hasPartFile(tempDir, items[0].MediaKey) {
		return items[:1], items[1:]
	}
	limit := min(maxSize, len(items))
	end := 1
	for end < limit {
		if store.IsLocalKey(items[end].MediaKey) || hasPartFile(tempDir, items[end].MediaKey) {
			break
		}
		end++
	}
	return items[:end], items[end:]
}

// offer splits one batch into photos and videos and dispatches them while respecting video
// pacing, concurrency, and cooldown without letting paused videos starve photos.
func (s *Syncer) offer(ctx context.Context, photoWork chan<- []store.MediaItem, videoWork chan<- videoJob,
	videoSlots int, batch []store.MediaItem, offered map[string]bool,
	listingDone <-chan struct{}, listingOver bool, vg *videoGuard,
	photoBatchDisabled, videoBatchDisabled *atomic.Bool) (fresh int, waited bool, err error) {

	_, canBatch := s.source.(BatchSource)
	var photos, videos []store.MediaItem
	paused := vg.videosPaused()
	for _, item := range batch {
		if offered[item.MediaKey] {
			continue
		}
		if item.IsVideo {
			if !paused {
				videos = append(videos, item)
			}
			continue
		}
		photos = append(photos, item)
	}

	for len(photos) > 0 || (len(videos) > 0 && !vg.videosPaused()) {
		remainingItems := s.options.MaxItemsPerRun - len(offered)
		if remainingItems <= 0 || ctx.Err() != nil {
			return fresh, false, nil
		}

		var photoCh chan<- []store.MediaItem
		var nextPhotoBatch, photoTail []store.MediaItem
		if len(photos) > 0 {
			photoMax := min(s.options.PhotoBatchSize, remainingItems)
			photoBatchAllowed := canBatch && !photoBatchDisabled.Load() && !vg.isInCooldown()
			nextPhotoBatch, photoTail = takeBatch(photos, photoMax, photoBatchAllowed, s.tempDir)
			photoCh = photoWork
		}

		var videoCh chan<- videoJob
		var nextVideoJob videoJob
		var videoTail []store.MediaItem
		var pauseTimer *time.Timer
		var pauseC <-chan time.Time
		if len(videos) > 0 && !vg.videosPaused() {
			ready, wait := vg.canDispatch(videoSlots)
			switch {
			case ready:
				videoMax := min(s.options.VideoBatchSize, remainingItems)
				if budget, bounded := vg.remainingVideoBudget(); bounded {
					videoMax = min(videoMax, budget)
				}
				var nextVideoBatch []store.MediaItem
				videoBatchAllowed := canBatch && !videoBatchDisabled.Load()
				nextVideoBatch, videoTail = takeBatch(videos, videoMax, videoBatchAllowed, s.tempDir)
				videoCh = videoWork
				nextVideoJob = videoJob{items: nextVideoBatch, ready: make(chan struct{})}
			case wait > 0:
				pauseTimer = time.NewTimer(wait)
				pauseC = pauseTimer.C
			}
		}

		if photoCh != nil || videoCh != nil {
			// The feeder is the one place that sees every item before it is fetched, and it is
			// single threaded, so the space check belongs here rather than in each worker.
			if noRoom := s.roomToContinue(); noRoom != nil {
				stopTimer(pauseTimer)
				log.Printf("syncer: stopping this run: %v", noRoom)
				return fresh, false, noRoom
			}
		}

		var refreshTimer *time.Timer
		var refreshC <-chan time.Time
		var listDoneC <-chan struct{}
		if len(photos) == 0 && !listingOver {
			refreshTimer = time.NewTimer(s.options.AskAgainAfter)
			refreshC = refreshTimer.C
			listDoneC = listingDone
		}

		select {
		case photoCh <- nextPhotoBatch:
			for _, item := range nextPhotoBatch {
				offered[item.MediaKey] = true
			}
			photos = photoTail
			fresh += len(nextPhotoBatch)
		case videoCh <- nextVideoJob:
			for _, item := range nextVideoJob.items {
				offered[item.MediaKey] = true
			}
			videos = videoTail
			vg.startVideos(len(nextVideoJob.items))
			close(nextVideoJob.ready)
			fresh += len(nextVideoJob.items)
		case <-pauseC:
		case <-vg.changed():
		case <-refreshC:
			stopTimer(pauseTimer)
			stopTimer(refreshTimer)
			return fresh, true, nil
		case <-listDoneC:
			stopTimer(pauseTimer)
			stopTimer(refreshTimer)
			return fresh, true, nil
		case <-ctx.Done():
			stopTimer(pauseTimer)
			stopTimer(refreshTimer)
			return fresh, false, nil
		}
		stopTimer(pauseTimer)
		stopTimer(refreshTimer)
	}
	return fresh, !paused && vg.videosPaused(), nil
}

func stopTimer(timer *time.Timer) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

// waitBeforeAskingAgain paces the feeder when the workers have run dry but the listing has not
// finished. The listing ending cuts the wait short, so a run does not sit out an interval it is
// no longer waiting for anything. It reports whether the run is still worth continuing.
func (s *Syncer) waitBeforeAskingAgain(ctx context.Context, listingDone <-chan struct{}) bool {
	timer := time.NewTimer(s.options.AskAgainAfter)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-listingDone:
		return true
	case <-ctx.Done():
		return false
	}
}

func hasClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

var (
	errNoFollowedAlbum = errors.New("the item is no longer in any followed album")
	errLocalItem       = errors.New("local items are never downloaded from Google")
)

func (s *Syncer) downloadOne(ctx context.Context, item store.MediaItem) (int64, error) {
	return s.downloadOneWithGuard(ctx, item, nil)
}

// downloadOneWithGuard retries a single item with backoff. It records the outcome in the store before
// returning, so a crash between here and the end of the run does not lose the fact.
func (s *Syncer) downloadOneWithGuard(ctx context.Context, item store.MediaItem, vg *videoGuard) (int64, error) {
	if store.IsLocalKey(item.MediaKey) {
		return 0, errLocalItem
	}
	if item.IsVideo && vg != nil && vg.isInCooldown() {
		return 0, errVideoCooldownTripped
	}
	albumID, err := s.store.AlbumForItem(item.MediaKey)
	if err != nil {
		return 0, err
	}
	if albumID == "" {
		return 0, errNoFollowedAlbum
	}

	if err := s.store.SetItemState(item.MediaKey, store.StateDownloading); err != nil {
		return 0, err
	}

	flight := s.inFlight.start(item, albumID)
	defer flight.done()

	var lastErr error
	for attempt := range max(1, s.options.MaxAttempts) {
		if attempt > 0 {
			delay := s.options.Backoff.Delay(attempt-1, retryAfterOf(lastErr))
			if item.IsVideo && vg != nil {
				if err := s.pauseVideo(ctx, delay, vg); err != nil {
					if errors.Is(err, errVideoCooldownTripped) {
						s.revertToDiscovered(item.MediaKey)
						return 0, errVideoCooldownTripped
					}
					return 0, s.recordFailure(ctx, item.MediaKey, err)
				}
			} else if err := s.pause(ctx, delay); err != nil {
				return 0, s.recordFailure(ctx, item.MediaKey, err)
			}
		}
		if item.IsVideo && vg != nil && vg.isInCooldown() {
			s.revertToDiscovered(item.MediaKey)
			return 0, errVideoCooldownTripped
		}

		result, err := s.fetchWithGuard(ctx, item, permissionAlbum(albumID), flight, vg)
		if err == nil {
			if item.IsVideo && vg != nil {
				vg.noteSuccess()
			}
			return result.Size, s.recordSuccess(item, result)
		}
		if errors.Is(err, errExcludedByVault) {
			return 0, errExcludedByVault
		}

		lastErr = err
		if !Retryable(err) {
			break
		}
		if errors.Is(err, gphotos.ErrSignedURLRejected) && attempt >= 1 {
			break
		}
		if item.IsVideo && isVideoRestrictionError(err) && retryAfterOf(err) >= time.Hour {
			break
		}
		log.Printf("syncer: attempt %d for an item failed, will retry: %v", attempt+1, err)
	}

	if item.IsVideo && vg != nil && ctx.Err() == nil {
		if isVideoRestrictionError(lastErr) {
			inCooldown, trippedNow := vg.noteRestrictionFailure(lastErr)
			if inCooldown {
				if trippedNow {
					log.Printf("syncer: video cooldown tripped: %v", lastErr)
				}
				s.revertToDiscovered(item.MediaKey)
				return 0, errVideoCooldownTripped
			}
		} else if vg.isInCooldown() && Retryable(lastErr) {
			s.revertToDiscovered(item.MediaKey)
			return 0, errVideoCooldownTripped
		}
	}

	return 0, s.recordFailure(ctx, item.MediaKey, lastErr)
}

func (s *Syncer) revertToDiscovered(mediaKey string) {
	if err := s.store.SetItemState(mediaKey, store.StateDiscovered); err != nil {
		log.Printf("syncer: could not revert item to discovered: %v", err)
	}
}

// permissionAlbum is what the download RPC is told to check the item against. The library is
// this store's own row and not an album Google has ever heard of, so an item covered only by it
// is asked for with no album at all.
func permissionAlbum(albumID string) string {
	if albumID == store.LibraryID || store.IsLocalKey(albumID) {
		return ""
	}
	return albumID
}

func (s *Syncer) recordSuccess(item store.MediaItem, result downloaded) error {
	landed := store.MediaItem{
		MediaKey:  item.MediaKey,
		Filename:  result.Filename,
		LocalPath: result.Path,
		SizeBytes: result.Size,
		SHA256:    result.SHA256,
	}
	if err := s.store.MarkDownloaded(landed, time.Now()); err != nil {
		return err
	}
	// The place is read while the file is still in the page cache; the sweep would get to it
	// eventually, but a photo from today's trip should be findable tonight.
	return LocateOne(s.store, landed)
}

// recordFailure returns the original cause, not the bookkeeping error: the caller needs to
// know why the download failed, and a store problem on top of it is a separate log line.
//
// A run being torn down is not the item's failure and is not charged as one. fail_count is
// permanent — nothing in the daemon, the CLI or the schedule ever resets it — and Pending
// stops offering an item once it is high enough, so charging everything in flight at every
// shutdown would retire a photo from the backup for the crime of having been mid-download
// during a handful of restarts. The item is left in 'downloading', which is the state the
// engine already requeues from after a crash.
//
// The run's own context is the test rather than the shape of the error, because a download
// has a two-hour deadline of its own: that one expiring is a real failure of a real item.
func (s *Syncer) recordFailure(ctx context.Context, mediaKey string, cause error) error {
	if cause == nil {
		cause = errors.New("the download failed for an unrecorded reason")
	}
	if ctx.Err() != nil {
		return cause
	}
	if err := s.store.MarkFailed(mediaKey, cause); err != nil {
		log.Printf("syncer: could not record a failure: %v", err)
	}
	return cause
}

func (s *Syncer) pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Syncer) pauseVideo(ctx context.Context, delay time.Duration, vg *videoGuard) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-vg.cooldownDone():
		return errVideoCooldownTripped
	case <-ctx.Done():
		return ctx.Err()
	}
}
