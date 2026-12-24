package recognition

import (
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gpb/internal/pictures"
	"gpb/internal/store"
)

const (
	batchSize          = 16
	openedAtOnce       = 4
	requestsAtOnce     = 4
	picturesPerRequest = 4

	roundInterval = 15 * time.Minute
	serviceRest   = 5 * time.Minute
	// testTimeout is what a service has for the test picture. It cannot be much less: Immich loads
	// its models on the first request it gets.
	testTimeout          = 30 * time.Second
	retryUnreadableAfter = 7 * 24 * time.Hour
	progressEvery        = 5000
)

// Run shows the services whatever they have not looked at: at once, then every quarter of an hour
// and whenever Wake is called, until ctx ends. It runs with both services off too, to keep what
// memory holds in step with the database.
func (s *Service) Run(ctx context.Context) {
	defer s.retries.Wait()
	for {
		s.round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(s.untilNextRound()):
		}
	}
}

func (s *Service) untilNextRound() time.Duration {
	if s.searchHealth.isDown() || s.faceHealth.isDown() {
		return min(roundInterval, s.serviceRest)
	}
	return roundInterval
}

// picture is one waiting item, opened and encoded for whoever is to look at it.
type picture struct {
	store.ScanItem
	forSearch, forFaces []byte
	unreadable          bool
}

// leftBehind is what a round could not do and will find still waiting. Its walk may start over,
// and what failed for a reason of its own is not taken up again in the same round.
type leftBehind struct {
	mu       sync.Mutex
	givenUp  map[attempt]bool
	unopened int
	example  error
	notNow   map[string]bool
}

// attempt is one service being shown one item.
type attempt struct {
	service  store.ScanService
	mediaKey string
}

func newLeftBehind() *leftBehind {
	return &leftBehind{givenUp: map[attempt]bool{}, notNow: map[string]bool{}}
}

// couldNotOpen keeps a file that could not be opened from both services. One that only waits for
// Google is left to be tried again.
func (l *leftBehind) couldNotOpen(mediaKey string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if errors.Is(err, pictures.ErrNotNow) {
		l.notNow[mediaKey] = true
		return
	}
	l.unopened++
	l.example = withoutPath(err)
	l.givenUp[attempt{store.ScanSearch, mediaKey}] = true
	l.givenUp[attempt{store.ScanFaces, mediaKey}] = true
}

func (l *leftBehind) giveUp(service store.ScanService, mediaKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.givenUp[attempt{service, mediaKey}] = true
}

// stillToTry takes out of a batch what this round has given up on already.
func (l *leftBehind) stillToTry(waiting []store.ScanItem) []store.ScanItem {
	l.mu.Lock()
	defer l.mu.Unlock()
	var toTry []store.ScanItem
	for _, item := range waiting {
		item.WantsSearch = item.WantsSearch && !l.givenUp[attempt{store.ScanSearch, item.MediaKey}]
		item.WantsFaces = item.WantsFaces && !l.givenUp[attempt{store.ScanFaces, item.MediaKey}]
		if item.WantsSearch || item.WantsFaces {
			toTry = append(toTry, item)
		}
	}
	return toTry
}

// walkingAgain forgets who waits for Google, since the walk is about to meet them again.
func (l *leftBehind) walkingAgain() {
	l.mu.Lock()
	defer l.mu.Unlock()
	clear(l.notNow)
}

func (l *leftBehind) report() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unopened > 0 {
		log.Printf("recognition: %d files could not be opened and will be tried again, for example: %v", l.unopened, l.example)
	}
	if len(l.notNow) > 0 {
		log.Printf("recognition: %d files wait for Google's picture of them", len(l.notNow))
	}
}

// round walks what is waiting, newest first, and starts the walk over when woken. Whatever fails
// for a passing reason is left behind, so that it never holds up what comes after it.
func (s *Service) round(ctx context.Context) {
	// Whatever was announced before now is read below.
	s.walkAgain.Store(false)
	s.dropPendingRound()
	s.searchHealth.countFailuresFromNothing()
	s.faceHealth.countFailuresFromNothing()
	if err := s.refreshMemory(); err != nil {
		log.Printf("recognition: reading what is stored: %v", err)
		return
	}
	mayScanFaces, err := s.facesAreThisModels()
	if err != nil {
		log.Printf("recognition: %v", err)
		return
	}
	s.testServices(ctx, mayScanFaces)

	batching, cancel := context.WithCancel(ctx)
	defer cancel()
	batches := make(chan []picture)
	left := newLeftBehind()
	go s.openBatches(batching, ctx, mayScanFaces, left, batches)

	looked := 0
	for batch := range batches {
		s.look(batching, batch, left)
		if looked/progressEvery != (looked+len(batch))/progressEvery {
			s.logProgress()
		}
		looked += len(batch)
	}
	if looked > 0 && ctx.Err() == nil {
		s.logProgress()
	}
}

// takeUpWake reports whether Wake has been called since it was last taken up, and takes with it
// the round that was to follow: the walk the caller is about to begin is that round.
func (s *Service) takeUpWake() bool {
	if !s.walkAgain.Swap(false) {
		return false
	}
	s.dropPendingRound()
	return true
}

func (s *Service) dropPendingRound() {
	select {
	case <-s.wake:
	default:
	}
}

// openBatches opens one batch while the one before it is being asked about.
func (s *Service) openBatches(ctx, running context.Context, mayScanFaces bool, left *leftBehind, batches chan<- []picture) {
	defer close(batches)
	google := &roundRenditions{renditions: s.sweepRenditions, backupRunning: s.backupRunning}
	opener := pictures.NewOpener(google)
	defer left.report()

	facesTested := s.facesInUse(mayScanFaces)
	var position store.ScanPosition
	for ctx.Err() == nil {
		// Face data was deleted or is to be collected again, or a run has finished.
		if s.takeUpWake() {
			position = store.ScanPosition{}
			google.gaveUp.Store(false)
			left.walkingAgain()
			var err error
			if mayScanFaces, err = s.facesAreThisModels(); err != nil {
				log.Printf("recognition: %v", err)
				return
			}
			if !facesTested && s.facesInUse(mayScanFaces) && !s.faceHealth.isDown() {
				s.testAndRecover(running, s.faceService())
				facesTested = true
			}
		}
		s.retryDownServices(running, mayScanFaces)
		wanted, err := s.wanted(mayScanFaces)
		if err != nil {
			log.Printf("recognition: %v", err)
			return
		}
		if wanted.Search == "" && wanted.Faces == "" {
			return
		}
		waiting, next, err := s.store.WaitingForScan(wanted, position, batchSize)
		if err != nil {
			log.Printf("recognition: %v", err)
			return
		}
		if len(waiting) == 0 {
			return
		}
		position = next
		if waiting = left.stillToTry(waiting); len(waiting) == 0 {
			continue
		}
		select {
		case batches <- s.openAll(ctx, opener, waiting, left):
		case <-ctx.Done():
		}
	}
}

// roundRenditions keeps the sweep off Google while a backup runs, and for the rest of a round once
// Google has said that asking is pointless.
type roundRenditions struct {
	renditions    pictures.Renditions
	backupRunning func() bool
	gaveUp        atomic.Bool
}

func (r *roundRenditions) Rendition(ctx context.Context, baseURL string, edge int, w io.Writer) (int64, error) {
	if r.renditions == nil || r.gaveUp.Load() || r.backupRunning() {
		return 0, pictures.ErrNotNow
	}
	written, err := r.renditions.Rendition(ctx, baseURL, edge, w)
	if errors.Is(err, pictures.ErrNotNow) {
		r.gaveUp.Store(true)
	}
	return written, err
}

func (s *Service) openAll(ctx context.Context, opener *pictures.Opener, waiting []store.ScanItem, left *leftBehind) []picture {
	opened := make([]*picture, len(waiting))
	atMost(openedAtOnce, len(waiting), func(i int) {
		ready, err := open(ctx, opener, waiting[i])
		switch {
		case ctx.Err() != nil:
		case err != nil:
			left.couldNotOpen(waiting[i].MediaKey, err)
		default:
			opened[i] = ready
		}
	})
	return present(opened)
}

func present[T any](all []*T) []T {
	var found []T
	for _, one := range all {
		if one != nil {
			found = append(found, *one)
		}
	}
	return found
}

func open(ctx context.Context, opener *pictures.Opener, item store.ScanItem) (*picture, error) {
	opened, err := opener.Open(ctx, item.MediaItem)
	if errors.Is(err, pictures.ErrUnreadable) {
		return &picture{ScanItem: item, unreadable: true}, nil
	}
	if err != nil {
		return nil, err
	}
	ready := &picture{ScanItem: item}
	if item.WantsSearch {
		if ready.forSearch, err = pictures.JPEG(opened, searchEdge); err != nil {
			return nil, err
		}
	}
	if item.WantsFaces {
		if ready.forFaces, err = pictures.JPEG(opened, pictures.Edge); err != nil {
			return nil, err
		}
	}
	return ready, nil
}

// wanted is what the next batch is to be picked for: the services that are on and answering, and
// faces only while face data has not been deleted for good.
func (s *Service) wanted(mayScanFaces bool) (store.ScanWanted, error) {
	wanted := store.ScanWanted{RetryBefore: s.now().Add(-retryUnreadableAfter)}
	if s.search != nil && !s.searchHealth.isDown() {
		wanted.Search = searchIdentity(s.search.model)
	}
	if mayScanFaces && !s.faceHealth.isDown() {
		stopped, err := s.store.FaceScanningStopped()
		if err != nil {
			return store.ScanWanted{}, err
		}
		if !stopped {
			wanted.Faces = s.faces.model
		}
	}
	return wanted, nil
}

// facesAreThisModels is false while the stored faces are another model's: scanning on would mix
// them, and scanning again would throw the names away. It is asked when a walk starts, since only
// the deleting of all face data changes the answer.
func (s *Service) facesAreThisModels() (bool, error) {
	if s.faces == nil {
		return false, nil
	}
	otherModel, err := s.store.FacesFromAnotherModel(s.faces.model)
	if err != nil {
		return false, err
	}
	if otherModel && s.toldOtherModel.CompareAndSwap(false, true) {
		log.Printf("recognition: %s", s.otherModelSentence())
	}
	return !otherModel, nil
}

// testPicture is what a service is asked about before a round. A refusal of it is the fault of the
// service or of its settings, and no photograph is marked for that.
var testPicture = sync.OnceValue(func() []byte {
	const side = 128
	gradient := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			gradient.SetRGBA(x, y, color.RGBA{R: uint8(x * 2), G: uint8(y * 2), B: 128, A: 255})
		}
	}
	encoded, err := pictures.JPEG(gradient, side)
	if err != nil {
		panic(err)
	}
	return encoded
})

type testable struct {
	health *health
	ask    func(context.Context) error
}

func (s *Service) searchService() testable {
	return testable{&s.searchHealth, s.askSearchAboutTheTestPicture}
}

func (s *Service) faceService() testable {
	return testable{&s.faceHealth, s.askFacesAboutTheTestPicture}
}

func (s *Service) facesInUse(mayScanFaces bool) bool {
	stopped, err := s.store.FaceScanningStopped()
	return mayScanFaces && err == nil && !stopped
}

// inUse are the services this round may send pictures to.
func (s *Service) inUse(mayScanFaces bool) []testable {
	var services []testable
	if s.search != nil {
		services = append(services, s.searchService())
	}
	if s.facesInUse(mayScanFaces) {
		services = append(services, s.faceService())
	}
	return services
}

// testServices asks each service about the built-in picture before a round. One already known to
// be down is tried off to the side, so that waiting for it never holds back the other.
func (s *Service) testServices(ctx context.Context, mayScanFaces bool) {
	var tests sync.WaitGroup
	for _, service := range s.inUse(mayScanFaces) {
		if !service.health.isDown() {
			tests.Go(func() { s.testAndRecover(ctx, service) })
		}
	}
	s.retryDownServices(ctx, mayScanFaces)
	tests.Wait()
}

func (s *Service) retryDownServices(ctx context.Context, mayScanFaces bool) {
	for _, service := range s.inUse(mayScanFaces) {
		if !service.health.claimRetry(s.now()) {
			continue
		}
		s.retries.Go(func() {
			defer service.health.retried()
			// The walk under way goes on from where it is, so that a picture which took the
			// service down is not the first it is shown again.
			if s.testAndRecover(ctx, service) {
				s.roundWithoutWaiting()
			}
		})
	}
}

func (s *Service) askSearchAboutTheTestPicture(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.testTimeout)
	defer cancel()
	_, err := s.search.pictures(ctx, [][]byte{testPicture()})
	return err
}

func (s *Service) askFacesAboutTheTestPicture(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.testTimeout)
	defer cancel()
	_, err := s.faces.detect(ctx, testPicture())
	return err
}

// passesItsTest finds a service down when it fails the test picture. Being stopped half way says
// nothing about it.
func (s *Service) passesItsTest(ctx context.Context, service testable) bool {
	err := service.ask(ctx)
	switch {
	case ctx.Err() != nil:
		return false
	case err != nil:
		service.health.down(err, s.now(), s.serviceRest)
		return false
	default:
		return true
	}
}

func (s *Service) testAndRecover(ctx context.Context, service testable) bool {
	passed := s.passesItsTest(ctx, service)
	if passed {
		service.health.up()
	}
	return passed
}

// look asks both services about a batch. Neither waits for the other.
func (s *Service) look(ctx context.Context, batch []picture, left *leftBehind) {
	var services sync.WaitGroup
	services.Go(func() { s.lookWithSearch(ctx, batch, left) })
	services.Go(func() { s.lookForFaces(ctx, batch, left) })
	services.Wait()
}

func (s *Service) lookWithSearch(ctx context.Context, batch []picture, left *leftBehind) {
	if s.search == nil {
		return
	}
	var results []store.PictureScan
	var toAsk []picture
	for _, waiting := range batch {
		switch {
		case !waiting.WantsSearch:
		case waiting.unreadable:
			results = append(results, store.PictureScan{MediaKey: waiting.MediaKey})
		default:
			toAsk = append(toAsk, waiting)
		}
	}

	requests := slices.Collect(slices.Chunk(toAsk, picturesPerRequest))
	answers := make([][]store.PictureScan, len(requests))
	atMost(requestsAtOnce, len(requests), func(i int) { answers[i] = s.embed(ctx, requests[i], left) })
	s.keepSearchResults(append(results, slices.Concat(answers...)...), videosAmong(batch))
}

func videosAmong(batch []picture) map[string]bool {
	videos := map[string]bool{}
	for _, item := range batch {
		videos[item.MediaKey] = item.IsVideo
	}
	return videos
}

// embed asks about the pictures of one request and returns what is to be recorded about them.
// What it leaves out stays waiting.
func (s *Service) embed(ctx context.Context, request []picture, left *leftBehind) []store.PictureScan {
	if ctx.Err() != nil || s.searchHealth.isDown() {
		return nil
	}
	jpegs := make([][]byte, len(request))
	for i, asked := range request {
		jpegs[i] = asked.forSearch
	}
	vectors, err := s.search.pictures(ctx, jpegs)
	if err == nil {
		s.searchHealth.countFailuresFromNothing()
		scans := make([]store.PictureScan, len(request))
		for i, vector := range vectors {
			scans[i] = store.PictureScan{MediaKey: request[i].MediaKey, Readable: true, Vector: asBytes(vector)}
		}
		return scans
	}

	fault := judge(err)
	switch {
	case ctx.Err() != nil:
		return nil
	case fault == serviceAtFault:
		s.searchHealth.down(err, s.now(), s.serviceRest)
		return nil
	case len(request) > 1:
		// A service that hangs is found out by the test, not by a timeout for each picture.
		if fault == faultUnclear && !s.passesItsTest(ctx, s.searchService()) {
			return nil
		}
		var one []store.PictureScan
		for single := range slices.Chunk(request, 1) {
			one = append(one, s.embed(ctx, single, left)...)
		}
		return one
	case !s.passesItsTest(ctx, s.searchService()):
		return nil
	case fault == requestRefused:
		return []store.PictureScan{{MediaKey: request[0].MediaKey}}
	default:
		left.giveUp(store.ScanSearch, request[0].MediaKey)
		s.searchHealth.failedAPicture(s.now(), s.serviceRest)
		return nil
	}
}

func (s *Service) keepSearchResults(scans []store.PictureScan, videos map[string]bool) {
	if len(scans) == 0 {
		return
	}
	s.writing.Lock()
	defer s.writing.Unlock()

	if err := s.loadLocked(); err != nil {
		log.Printf("recognition: reading what is stored: %v", err)
		return
	}
	recorded, err := s.store.SaveSearchScans(searchIdentity(s.search.model), scans, s.now())
	if err != nil {
		log.Printf("recognition: %v", err)
		return
	}
	s.afterSave()

	kept := map[string]bool{}
	for _, key := range recorded {
		kept[key] = true
	}
	for _, scan := range scans {
		switch {
		case !kept[scan.MediaKey]:
		case scan.Readable:
			s.vectors.put(scan.MediaKey, videos[scan.MediaKey], fromBytes(scan.Vector))
		default:
			s.vectors.remove(scan.MediaKey)
		}
	}
}

type faceResult struct {
	mediaKey string
	readable bool
	found    []detection
}

func (s *Service) lookForFaces(ctx context.Context, batch []picture, left *leftBehind) {
	if s.faces == nil {
		return
	}
	results := make([]*faceResult, len(batch))
	atMost(requestsAtOnce, len(batch), func(i int) { results[i] = s.detect(ctx, batch[i], left) })
	s.keepFaces(present(results))
}

// detect asks about one picture. Nothing is returned for one that stays waiting.
func (s *Service) detect(ctx context.Context, waiting picture, left *leftBehind) *faceResult {
	switch {
	case !waiting.WantsFaces:
		return nil
	case waiting.unreadable:
		return &faceResult{mediaKey: waiting.MediaKey}
	case ctx.Err() != nil || s.faceHealth.isDown():
		return nil
	}
	found, err := s.faces.detect(ctx, waiting.forFaces)
	if err == nil {
		s.faceHealth.countFailuresFromNothing()
		return &faceResult{mediaKey: waiting.MediaKey, readable: true, found: found}
	}

	fault := judge(err)
	switch {
	case ctx.Err() != nil:
		return nil
	case fault == serviceAtFault:
		s.faceHealth.down(err, s.now(), s.serviceRest)
		return nil
	case !s.passesItsTest(ctx, s.faceService()):
		return nil
	case fault == requestRefused:
		return &faceResult{mediaKey: waiting.MediaKey}
	default:
		left.giveUp(store.ScanFaces, waiting.MediaKey)
		s.faceHealth.failedAPicture(s.now(), s.serviceRest)
		return nil
	}
}

// keepFaces records a batch in one transaction and groups it, in the order it was walked.
func (s *Service) keepFaces(results []faceResult) {
	if len(results) == 0 {
		return
	}
	s.writing.Lock()
	defer s.writing.Unlock()

	if err := s.loadLocked(); err != nil {
		log.Printf("recognition: reading what is stored: %v", err)
		return
	}
	err := s.store.EditFaces(func(edit *store.FaceEdit) error {
		// The data may have been deleted for good while the service was looking.
		stopped, err := edit.ScanningStopped()
		if err != nil || stopped {
			return err
		}
		for _, result := range results {
			if err := s.keepFacesOf(edit, result); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("recognition: recording faces: %v", err)
		s.restoreMemory()
		return
	}
	s.revision++
	s.afterSave()
}

// keepFacesOf leaves out altogether an item that has left the store: nothing of it may reach the
// database or the grouping.
func (s *Service) keepFacesOf(edit *store.FaceEdit, result faceResult) error {
	held, err := edit.Holds(result.mediaKey)
	if err != nil || !held {
		return err
	}
	if err := edit.RecordScan(result.mediaKey, s.faces.model, result.readable, s.now()); err != nil {
		return err
	}
	if len(result.found) == 0 || len(s.people.byKey[result.mediaKey]) > 0 {
		return nil
	}
	sha256, err := edit.SHA256(result.mediaKey)
	if err != nil {
		return err
	}
	for _, found := range biggestFirst(result.found, func(face detection) store.Box { return face.box }) {
		if err := s.addFace(edit, result.mediaKey, pictureOf(result.mediaKey, sha256), found); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) logProgress() {
	s.counts.forget()
	counts, err := s.currentCounts()
	if err != nil {
		log.Printf("recognition: %v", err)
		return
	}
	if s.search != nil {
		log.Printf("recognition: search has looked at %d of %d backed-up files, %d could not be read",
			counts.search.Scanned, counts.search.Library, counts.search.Unreadable)
	}
	if s.faces != nil {
		log.Printf("recognition: faces: %d of %d backed-up files looked at, %d could not be read",
			counts.faces.Scanned, counts.faces.Library, counts.faces.Unreadable)
	}
}
