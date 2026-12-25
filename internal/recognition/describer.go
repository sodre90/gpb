package recognition

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"gpb/internal/config"
	"gpb/internal/pictures"
	"gpb/internal/store"
)

// DescriptionState says how far the description of one photo has got. Done is asked for under the
// present model and language, with or without success; Off also stands for a photo that is not
// backed up.
type DescriptionState string

const (
	DescriptionOff     DescriptionState = "off"
	DescriptionWaiting DescriptionState = "waiting"
	DescriptionDone    DescriptionState = "done"
)

// Description is what is shown under Info for one photo. A text stored earlier is there whatever
// the state.
type Description struct {
	Text  string
	State DescriptionState
}

// Activity is what the writer of descriptions is doing, or what it waits for.
type Activity string

const (
	Writing Activity = "writing"
	// OutsideHours lasts until the hours begin, at Until.
	OutsideHours Activity = "outside its hours"
	// WaitingForModel is another model being loaded or loading.
	WaitingForModel Activity = "waiting for the model"
	// ModelUnknown is a server that does not list the model, which Problem says.
	ModelUnknown Activity = "model unknown"
	// ServerAsleep is a server that sleeps and may not be woken.
	ServerAsleep Activity = "waiting for the server"
	ServiceBusy  Activity = "busy"
	// GivenUp is getting nowhere: nothing is sent before Until.
	GivenUp      Activity = "given up"
	AllDescribed Activity = "everything described"
)

// DescriberStatus is how the writer of descriptions is doing. Problem is a sentence saying what is
// wrong, and empty when nothing is; Until says when gpb tries again. Library is the backed-up files, Scanned those asked about under
// the present model and language, and Unreadable those of them that brought nothing usable.
type DescriberStatus struct {
	On       bool
	Problem  string
	Activity Activity
	Until    time.Time
	// Any reports whether anything is stored, under whatever model and language.
	Any bool
	store.ScanProgress
}

// DescriberOptions is what a Describer is built from. It is off while the address is empty.
type DescriberOptions struct {
	Descriptions config.Descriptions
	Store        *store.Store
	// Renditions are Google's renditions at the sweep's pace.
	Renditions pictures.Renditions
	// BackupRunning keeps the writer off Google while a backup has its turn. It may be nil.
	BackupRunning func() bool
	// Erased is told that all descriptions were deleted, which the last copy of the database still
	// holds. It may be nil, and must not call back into the Describer.
	Erased func()
}

const (
	describeTimeout   = 2 * time.Minute
	wakingTimeout     = 5 * time.Minute
	cardsLookInterval = 2 * time.Second
	describedPerLine  = 1000
)

// Describer has a chat model write a few sentences about each backed-up picture. It is not part of
// Service's sweep: it keeps other hours, waits for another server and must never hold up search and
// faces.
type Describer struct {
	store         *store.Store
	client        *describeClient
	rules         sendingRules
	madeBy        string
	renditions    pictures.Renditions
	backupRunning func() bool
	erased        func()

	wakeable

	// writing is held while a description is written and while all of them are deleted, so that one
	// asked for before a deletion is never written after it.
	writing sync.Mutex
	endWalk context.CancelFunc

	health health
	counts countCache[store.ScanProgress]

	// mu guards what follows, which is read from outside the walk.
	mu       sync.Mutex
	activity Activity
	setbacks setbacks
	unlisted bool
	givenUp  map[string]time.Time

	// Only the goroutine in Run touches these.
	busy               busyStreak
	failedInARow       int
	restingBecause     reason
	describedSinceRest bool

	now                                        func() time.Time
	pause                                      func(ctx context.Context, wait time.Duration, wake <-chan struct{})
	momentLater                                func() time.Duration
	requestTimeout, testTimeout, wakingTimeout time.Duration
	lookAtCardsEach                            time.Duration
}

// NewDescriber builds a writer of descriptions; Run sets it to work.
func NewDescriber(options DescriberOptions) *Describer {
	d := &Describer{
		store:           options.Store,
		madeBy:          descriptionIdentity(options.Descriptions),
		renditions:      options.Renditions,
		backupRunning:   options.BackupRunning,
		erased:          options.Erased,
		wakeable:        newWakeable(),
		endWalk:         func() {},
		health:          health{service: "description"},
		counts:          countCache[store.ScanProgress]{keptFor: countsKeptFor},
		givenUp:         map[string]time.Time{},
		now:             time.Now,
		pause:           pause,
		momentLater:     aboutASecond,
		requestTimeout:  describeTimeout,
		testTimeout:     describeTimeout,
		wakingTimeout:   wakingTimeout,
		lookAtCardsEach: cardsLookInterval,
	}
	hours, err := options.Descriptions.Hours()
	if options.Descriptions.Enabled() && err == nil {
		d.client = newDescribeClient(options.Descriptions)
		d.rules = sendingRules{hours: hours, wake: options.Descriptions.Wake}
	}
	if d.backupRunning == nil {
		d.backupRunning = func() bool { return false }
	}
	if d.erased == nil {
		d.erased = func() {}
	}
	return d
}

// descriptionIdentity names what a description depends on: another model or language asks again.
func descriptionIdentity(cfg config.Descriptions) string {
	return strings.TrimSpace(cfg.Model) + " in " + strings.TrimSpace(cfg.Language)
}

func pause(ctx context.Context, wait time.Duration, wake <-chan struct{}) {
	select {
	case <-ctx.Done():
	case <-wake:
	case <-time.After(wait):
	}
}

func aboutASecond() time.Duration { return 3*time.Second/4 + rand.N(time.Second/2) }

// Run describes whatever has not been: at once, then every quarter of an hour, when the hours begin
// and whenever Wake is called, until ctx ends.
func (d *Describer) Run(ctx context.Context) {
	if d.client == nil {
		<-ctx.Done()
		return
	}
	for ctx.Err() == nil {
		d.round(ctx)
		d.pause(ctx, d.untilNextRound(), d.wake)
	}
}

func (d *Describer) untilNextRound() time.Duration {
	now := d.now()
	if !d.rules.hours.Contains(now) {
		return min(roundInterval, d.rules.hours.NextStart(now).Sub(now))
	}
	return roundInterval
}

// round walks what is waiting, unless nothing could be sent in any case.
func (d *Describer) round(ctx context.Context) {
	d.walkAgain.Store(false)
	d.dropPendingRound()
	now := d.now()
	if d.client == nil || !d.rules.hours.Contains(now) || now.Before(d.held().givenUpUntil) {
		return
	}
	d.walk(ctx)
}

func (d *Describer) held() holds {
	d.mu.Lock()
	held := d.setbacks.holds()
	d.mu.Unlock()
	held.busyUntil = d.busy.until
	return held
}

// atOnce is one while gpb has got nowhere since the last description, or has been resting from a
// busy service.
func (d *Describer) atOnce() int {
	if d.unproven() || d.busy.rested > 0 {
		return 1
	}
	return requestsAtOnce
}

func (d *Describer) unproven() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.setbacks.count > 0
}

// nightEnds is when what has been given up tonight may be tried again.
func (d *Describer) nightEnds(now time.Time) time.Time {
	if d.rules.hours.AtAnyTime() {
		return now.Add(24 * time.Hour)
	}
	return d.rules.hours.NextStart(now)
}

// holdBack puts off the next try when the database would not take what a request brought.
func (d *Describer) holdBack() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.countSetback(d.now())
}

// gotNowhere puts off the next try when the service is at fault, and says what is wrong.
func (d *Describer) gotNowhere(cause error) {
	d.busy = busyStreak{}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.unlisted = false
	if d.countSetback(d.now()) {
		problem := d.health.whatIsWrong(cause)
		d.health.complain(problem, problem+" gpb will try again at "+d.nextTry().Format("15:04")+".", d.setbacks.retry)
	}
}

// countSetback puts off the next try, further each time and in the end to the next night. What
// fails before that try was sent before the first of them failed, and is not counted. d.mu is held.
func (d *Describer) countSetback(now time.Time) (counted bool) {
	if now.Before(d.setbacks.retry) {
		return false
	}
	d.setbacks.another(now, d.nightEnds(now))
	return true
}

// nextTry is when something can be sent again after getting nowhere: when the wait is over, or when
// the hours next begin if they have ended by then. d.mu is held.
func (d *Describer) nextTry() time.Time {
	retry := d.setbacks.retry
	if d.rules.hours.Contains(retry) {
		return retry
	}
	return d.rules.hours.NextStart(retry)
}

func (d *Describer) succeededInDescribing() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.setbacks = setbacks{}
	d.describedSinceRest = true
}

func (d *Describer) giveUpTonight(mediaKey string) {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.givenUp[mediaKey] = d.nightEnds(now)
}

func (d *Describer) notGivenUpTonight(waiting []store.MediaItem) []store.MediaItem {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	var toTry []store.MediaItem
	for _, item := range waiting {
		if until, given := d.givenUp[item.MediaKey]; !given || !now.Before(until) {
			delete(d.givenUp, item.MediaKey)
			toTry = append(toTry, item)
		}
	}
	return toTry
}

var restingSentences = map[reason]string{
	busyService:    "the description service is busy",
	failingService: "the description server answers /health with an error",
	sleepingServer: "the description server sleeps and may not be woken",
	modelNotLoaded: "the description model is not loaded, or another one is loading",
	givenUp:        "the description service could not be got to work",
}

// activityWhile is what the status says during a rest. The hours and the waits after getting
// nowhere are read from the clock instead.
var activityWhile = map[reason]Activity{
	busyService:    ServiceBusy,
	failingService: ServiceBusy,
	sleepingServer: ServerAsleep,
	modelNotLoaded: WaitingForModel,
	unlistedModel:  ModelUnknown,
}

// note keeps the status in step with the last ruling, and logs a reason to rest once until
// something is sent again after a description was written.
func (d *Describer) note(made ruling) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.activity = activityWhile[made.why]
	if made.move == sendNow && d.describedSinceRest {
		d.restingBecause, d.describedSinceRest = noReason, false
	}
	if sentence, worth := restingSentences[made.why]; worth && d.restingBecause != made.why {
		d.restingBecause = made.why
		log.Printf("recognition: resting because %s", sentence)
	}
}

// noteListing says once that the server does not know the model, and once that it does again.
func (d *Describer) noteListing(state serverState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch state {
	case modelUnlisted:
		if !d.unlisted {
			log.Printf("recognition: %s", d.unlistedSentence())
		}
		d.unlisted = true
	case modelResident, cardsWanted, serverWithoutStates:
		if d.unlisted {
			log.Print("recognition: the description service lists the model again")
		}
		d.unlisted = false
	}
}

func (d *Describer) unlistedSentence() string {
	return fmt.Sprintf("The description service does not list a model called %s.", d.client.model)
}

func (d *Describer) logProgress() {
	d.counts.forget()
	progress, err := d.progress()
	if err != nil {
		log.Printf("recognition: %v", err)
		return
	}
	log.Printf("recognition: descriptions: %d of %d backed-up files asked about, %d without a usable answer",
		progress.Scanned, progress.Library, progress.Unreadable)
}

func (d *Describer) progress() (store.ScanProgress, error) {
	return d.counts.read(d.now(), func() (store.ScanProgress, error) {
		return d.store.DescriptionProgress(d.madeBy)
	})
}

// Of is the description of one photo, and how far asking for it has got.
func (d *Describer) Of(item store.MediaItem) (Description, error) {
	stored, found, err := d.store.Description(item.MediaKey)
	if err != nil {
		return Description{}, err
	}
	of := Description{Text: stored.Text, State: DescriptionOff}
	switch {
	case d.client == nil:
	case found && stored.MadeBy == d.madeBy:
		of.State = DescriptionDone
	case item.LocalPath != "":
		of.State = DescriptionWaiting
	}
	return of, nil
}

// Status is what a page says about descriptions. Its counts are up to countsKeptFor old.
func (d *Describer) Status() (DescriberStatus, error) {
	stored, err := d.store.AnyDescriptions()
	if err != nil {
		return DescriberStatus{}, err
	}
	if d.client == nil {
		return DescriberStatus{Any: stored}, nil
	}
	progress, err := d.progress()
	if err != nil {
		return DescriberStatus{}, err
	}
	status := DescriberStatus{On: true, Any: stored, ScanProgress: progress}
	_, status.Problem = d.health.report()
	now := d.now()

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unlisted {
		status.Problem = d.unlistedSentence()
	}
	switch {
	case !d.rules.hours.Contains(now):
		status.Activity, status.Until = OutsideHours, d.rules.hours.NextStart(now)
	case now.Before(d.setbacks.retry):
		status.Activity, status.Until = GivenUp, d.nextTry()
	case progress.Scanned >= progress.Library:
		status.Activity = AllDescribed
	case d.activity != "":
		status.Activity = d.activity
	default:
		status.Activity = Writing
	}
	return status, nil
}

// DeleteAll erases every description. While the feature is on they are written again.
func (d *Describer) DeleteAll() error {
	if err := d.deleteWithNothingUnderWay(); err != nil {
		return err
	}
	d.counts.forget()
	d.erased()
	d.Wake()
	if err := d.store.ScrubWAL(); err != nil {
		return fmt.Errorf("the descriptions are deleted, but the database log could not be cleared of them: %w", err)
	}
	return nil
}

func (d *Describer) deleteWithNothingUnderWay() error {
	d.writing.Lock()
	defer d.writing.Unlock()
	d.endWalk()
	return d.store.DeleteAllDescriptions()
}

// beginWalk is a context for one walk, which deleting all descriptions ends.
func (d *Describer) beginWalk(ctx context.Context) (context.Context, context.CancelFunc) {
	d.writing.Lock()
	defer d.writing.Unlock()
	walking, end := context.WithCancel(ctx)
	d.endWalk = end
	return walking, end
}
