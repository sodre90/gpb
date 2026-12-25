package recognition

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"gpb/internal/pictures"
	"gpb/internal/store"
)

// describable is one waiting picture, opened and encoded.
type describable struct {
	mediaKey   string
	jpeg       []byte
	unreadable bool
	notBefore  time.Time
}

// suspect is a picture that failed, while the test picture has yet to tell whose fault it was.
type suspect struct {
	picture describable
	fault   fault
}

// outgoing is what is to be sent next: a picture, or the test picture, which has none.
type outgoing struct {
	picture *describable
	at      int
}

func (o outgoing) isTest() bool { return o.picture == nil }

type answer struct {
	picture *describable
	text    string
	err     error
	waking  bool
	// takenBack is a request given up because the model left the cards, or the walk ended.
	takenBack bool
}

// describingWalk is one walk through what is waiting. Every decision in it is taken by the
// goroutine that runs it; the others only send a request and report what came back.
type describingWalk struct {
	d   *Describer
	ctx context.Context

	batches   <-chan []describable
	exhausted bool
	queue     []describable
	taken     map[string]bool
	suspects  []suspect

	answers     chan answer
	requests    sync.WaitGroup
	underWay    int
	waking      bool
	testing     bool
	retryTestAt time.Time

	// onTheCards is the context of the requests that are given up when the model leaves the cards.
	onTheCards context.Context
	takeBack   context.CancelFunc

	lookFailed error
	stopped    bool
	written    int
}

func (d *Describer) walk(ctx context.Context) {
	ctx, end := d.beginWalk(ctx)
	defer end()

	left := newLeftBehind()
	batches := make(chan []describable)
	opening, stopOpening := context.WithCancel(ctx)
	var opened sync.WaitGroup
	defer opened.Wait()
	defer stopOpening()
	opened.Go(func() { d.openToDescribe(opening, left, batches) })

	w := &describingWalk{d: d, ctx: ctx, batches: batches, taken: map[string]bool{},
		answers: make(chan answer, requestsAtOnce)}
	w.onTheCards, w.takeBack = context.WithCancel(ctx)
	defer func() { w.takeBack() }()
	w.run()

	if w.written > 0 && ctx.Err() == nil {
		d.logProgress()
	}
}

// openToDescribe opens one batch while the one before it is being described.
func (d *Describer) openToDescribe(ctx context.Context, left *leftBehind, batches chan<- []describable) {
	defer close(batches)
	defer left.report()
	google := &roundRenditions{renditions: d.renditions, backupRunning: d.backupRunning}
	opener := pictures.NewOpener(google)

	var position store.ScanPosition
	for ctx.Err() == nil {
		if d.takeUpWake() {
			position = store.ScanPosition{}
			google.gaveUp.Store(false)
			left.walkingAgain()
		}
		waiting, next, err := d.store.WaitingForDescription(d.madeBy, d.now().Add(-retryUnreadableAfter), position, batchSize)
		if err != nil {
			log.Printf("recognition: %v", err)
			return
		}
		if len(waiting) == 0 {
			return
		}
		position = next
		if waiting = d.notGivenUpTonight(waiting); len(waiting) == 0 {
			continue
		}
		select {
		case batches <- openEach(ctx, opener, waiting, left):
		case <-ctx.Done():
		}
	}
}

func openEach(ctx context.Context, opener *pictures.Opener, waiting []store.MediaItem, left *leftBehind) []describable {
	opened := make([]*describable, len(waiting))
	atMost(openedAtOnce, len(waiting), func(i int) {
		ready, err := openForDescribing(ctx, opener, waiting[i])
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

func openForDescribing(ctx context.Context, opener *pictures.Opener, item store.MediaItem) (*describable, error) {
	opened, err := opener.Open(ctx, item)
	if errors.Is(err, pictures.ErrUnreadable) {
		return &describable{mediaKey: item.MediaKey, unreadable: true}, nil
	}
	if err != nil {
		return nil, err
	}
	jpeg, err := pictures.JPEG(opened, descriptionEdge)
	if err != nil {
		return nil, err
	}
	return &describable{mediaKey: item.MediaKey, jpeg: jpeg}, nil
}

func (w *describingWalk) run() {
	defer w.requests.Wait()
	cards := time.NewTicker(w.d.lookAtCardsEach)
	defer cards.Stop()
	for w.ctx.Err() == nil {
		switch {
		case w.sendNext():
		case w.finished():
			return
		default:
			w.wait(cards.C)
		}
	}
}

func (w *describingWalk) finished() bool {
	nothingLeft := w.exhausted && len(w.queue) == 0 && len(w.suspects) == 0
	return w.underWay == 0 && (w.stopped || nothingLeft)
}

// sendNext sends one request, rests or stops, as the rules have it, and reports false when there is
// nothing to do but wait for what is under way or for more pictures.
func (w *describingWalk) sendNext() bool {
	if w.stopped || w.waking || w.underWay >= w.d.atOnce() {
		return false
	}
	now := w.d.now()
	next, delayed := w.next(now)
	if next == nil {
		if delayed > 0 && w.underWay == 0 {
			w.d.pause(w.ctx, delayed, nil)
			return true
		}
		return false
	}
	made := w.d.rules.rule(now, w.d.held(), w.lookAtServer)
	if w.ctx.Err() != nil {
		return false
	}
	w.d.note(made)
	switch {
	case made.move == stopWalking:
		w.stopped = true
	case made.why == unreachableService:
		w.getNowhere(w.lookFailed)
	case made.move == sendNow:
		w.send(*next, false)
	case w.underWay > 0:
		return false
	case made.move == sendToWake:
		w.send(*next, true)
	default:
		w.d.pause(w.ctx, made.wait, nil)
	}
	return true
}

// next is what would be sent now. While pictures are suspect that is the test picture and nothing
// else. delayed is how long until there is something, when all of it waits for a moment.
func (w *describingWalk) next(now time.Time) (_ *outgoing, delayed time.Duration) {
	if len(w.suspects) > 0 {
		switch {
		case w.testing:
			return nil, 0
		case now.Before(w.retryTestAt):
			return nil, w.retryTestAt.Sub(now)
		}
		return &outgoing{}, 0
	}
	for i := range w.queue {
		wait := w.queue[i].notBefore.Sub(now)
		if wait <= 0 {
			return &outgoing{picture: &w.queue[i], at: i}, 0
		}
		if delayed == 0 || wait < delayed {
			delayed = wait
		}
	}
	return nil, delayed
}

func (w *describingWalk) lookAtServer() serverState {
	state, err := w.d.client.state(w.ctx)
	w.lookFailed = err
	w.d.noteListing(state)
	return state
}

func (w *describingWalk) send(next outgoing, waking bool) {
	jpeg, timeout := testPicture(), w.d.testTimeout
	var picture *describable
	if next.isTest() {
		w.testing = true
	} else {
		taken := *next.picture
		picture, jpeg, timeout = &taken, taken.jpeg, w.d.requestTimeout
		w.queue = slices.Delete(w.queue, next.at, next.at+1)
		if !w.stillStored(picture.mediaKey) {
			return
		}
	}
	ctx := w.onTheCards
	if waking {
		ctx, timeout, w.waking = w.ctx, w.d.wakingTimeout, true
	}
	w.underWay++
	w.requests.Go(func() {
		text, err := w.d.client.describe(ctx, jpeg, timeout)
		w.answers <- answer{picture: picture, text: text, err: err, waking: waking, takenBack: ctx.Err() != nil}
	})
}

// stillStored keeps a picture that was opened a while ago, and has since been moved to the vault or
// otherwise left the store, from being sent anywhere.
func (w *describingWalk) stillStored(mediaKey string) bool {
	items, err := w.d.store.Items([]string{mediaKey})
	if err != nil {
		log.Printf("recognition: %v", err)
	}
	return len(items) == 1
}

func (w *describingWalk) wait(cards <-chan time.Time) {
	var more <-chan []describable
	if !w.stopped && !w.exhausted && len(w.queue) == 0 {
		more = w.batches
	}
	select {
	case <-w.ctx.Done():
	case came := <-w.answers:
		w.take(came)
	case batch, open := <-more:
		w.exhausted = !open
		w.add(batch)
	case <-cards:
		w.watchTheCards()
	}
}

// watchTheCards gives up the requests under way when the model they were sent to is no longer the
// one on the cards. The one sent to wake the server is left alone.
func (w *describingWalk) watchTheCards() {
	if w.underWay == 0 || w.waking {
		return
	}
	if takenAway(w.lookAtServer()) {
		w.takeBack()
		w.onTheCards, w.takeBack = context.WithCancel(w.ctx)
	}
}

// add takes a batch into the queue, leaving out what this walk has had before it started over.
func (w *describingWalk) add(batch []describable) {
	for _, picture := range batch {
		switch {
		case w.taken[picture.mediaKey]:
		case picture.unreadable:
			w.save(picture.mediaKey, "", true)
		default:
			w.queue = append(w.queue, picture)
		}
		w.taken[picture.mediaKey] = true
	}
}

func (w *describingWalk) take(came answer) {
	w.underWay--
	if came.waking {
		w.waking = false
	}
	if came.picture == nil {
		w.testing = false
	}
	switch {
	case w.ctx.Err() != nil:
	case came.err == nil:
		w.succeeded(came)
	case came.takenBack:
		w.sendFirst(came.picture)
	default:
		w.failed(came)
	}
}

func (w *describingWalk) succeeded(came answer) {
	w.d.busy = busyStreak{}
	if came.picture == nil {
		w.blameTheSuspects()
		return
	}
	w.d.failedInARow = 0
	w.d.health.up()
	// A description the database would not take is no success: asking again would bring another.
	if w.save(came.picture.mediaKey, came.text, false) {
		w.d.succeededInDescribing()
	}
}

func (w *describingWalk) failed(came answer) {
	kind := faultOf(came.err)
	isTest := came.picture == nil
	switch {
	case kind == busyAnswer && !came.waking && !w.d.unproven():
		w.waitOutBusy(came.picture)
	case kind == pictureRefused && !isTest:
		w.suspects = append(w.suspects, suspect{*came.picture, kind})
	case kind == unclearFault && !isTest && !came.waking && !w.d.unproven():
		w.suspects = append(w.suspects, suspect{*came.picture, kind})
	default:
		w.sendLast(came.picture)
		w.getNowhere(causeOf(came.err))
	}
}

func causeOf(err error) error {
	if faultOf(err) == busyAnswer {
		return errStaysBusy
	}
	return err
}

func (w *describingWalk) waitOutBusy(picture *describable) {
	now := w.d.now()
	again := now.Add(w.d.momentLater())
	if picture == nil {
		w.retryTestAt = again
	} else {
		picture.notBefore = again
		w.sendFirst(picture)
	}
	if w.d.busy.another(now) {
		w.getNowhere(errStaysBusy)
	}
}

// sendFirst leaves a picture waiting, ahead of the older ones. The test picture has none.
func (w *describingWalk) sendFirst(picture *describable) {
	if picture != nil {
		w.queue = slices.Insert(w.queue, 0, *picture)
	}
}

// sendLast leaves a picture waiting behind the others, so that one that takes the service down is
// not the first it is shown again.
func (w *describingWalk) sendLast(picture *describable) {
	if picture != nil {
		w.queue = append(w.queue, *picture)
	}
}

// getNowhere leaves the suspects waiting, since nothing is known against them.
func (w *describingWalk) getNowhere(cause error) {
	for _, one := range w.suspects {
		w.sendLast(&one.picture)
	}
	w.suspects = nil
	w.d.gotNowhere(cause)
}

// blameTheSuspects settles the pictures that failed, now that the service has passed its test. One
// that was refused is marked; one that only failed is given up for the night. A service that fails
// one after another gets nowhere all the same, until it has described something.
func (w *describingWalk) blameTheSuspects() {
	w.d.failedInARow += len(w.suspects)
	for _, one := range w.suspects {
		if one.fault == pictureRefused {
			w.save(one.picture.mediaKey, "", true)
		} else {
			w.d.giveUpTonight(one.picture.mediaKey)
		}
	}
	w.suspects = nil
	if w.d.failedInARow >= failuresInARow {
		w.getNowhere(errKeepsFailing)
		return
	}
	w.d.health.up()
}

// save records what came of one picture, and reports false when the database would not keep it.
func (w *describingWalk) save(mediaKey, text string, failed bool) (kept bool) {
	recorded, err := w.saveUnlessEnded(store.PictureDescription{
		MediaKey: mediaKey, Text: text, MadeBy: w.d.madeBy, Failed: failed, DescribedAt: w.d.now(),
	})
	if err != nil {
		log.Printf("recognition: %v", err)
		w.d.holdBack()
		return false
	}
	if recorded {
		w.written++
		if w.written%describedPerLine == 0 {
			w.d.logProgress()
		}
	}
	return true
}

func (w *describingWalk) saveUnlessEnded(description store.PictureDescription) (bool, error) {
	w.d.writing.Lock()
	defer w.d.writing.Unlock()
	if w.ctx.Err() != nil {
		return false, nil
	}
	return w.d.store.SaveDescription(description)
}
