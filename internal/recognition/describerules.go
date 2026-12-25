package recognition

import (
	"errors"
	"net/http"
	"time"

	"gpb/internal/config"
)

// The rules on when a request may go to the chat server. The server runs several big models on the
// same graphics cards: a request for one that is not loaded pushes out the one somebody is using,
// and any request keeps the cards awake.

// serverState is what a look at the server's /health tells, as far as the rules care.
type serverState int

const (
	serverUnreachable serverState = iota
	// serverWithoutStates is another kind of server, which has no /health to tell them.
	serverWithoutStates
	serverFailing
	serverAsleep
	modelResident
	// cardsWanted is our model not being loaded, or another one being loaded just now.
	cardsWanted
	modelUnlisted
)

// takenAway reports whether requests under way are to be given up: the model they were sent to is
// no longer the one on the cards.
func takenAway(state serverState) bool {
	return state == serverAsleep || state == cardsWanted || state == modelUnlisted
}

type move int

const (
	sendNow move = iota
	// sendToWake is one request, with nothing beside it, into a server that sleeps.
	sendToWake
	restAWhile
	stopWalking
)

type reason int

const (
	noReason reason = iota
	outsideHours
	givenUp
	waitingToRetry
	busyService
	unreachableService
	failingService
	sleepingServer
	modelNotLoaded
	unlistedModel
)

type ruling struct {
	move move
	why  reason
	wait time.Duration
}

func rest(why reason, wait time.Duration) ruling {
	return ruling{move: restAWhile, why: why, wait: wait}
}

// holds are the moments before which gpb has decided for itself not to ask, whatever the server
// says. A moment that has passed holds nothing back.
type holds struct {
	givenUpUntil, retryAt, busyUntil time.Time
}

type sendingRules struct {
	hours config.Hours
	wake  bool
}

const lookAgainAfter = time.Minute

// rule is the whole of the rules. The server is only asked about when nothing gpb knows already
// forbids a request.
func (r sendingRules) rule(now time.Time, held holds, askServer func() serverState) ruling {
	switch {
	case !r.hours.Contains(now):
		return ruling{move: stopWalking, why: outsideHours}
	case now.Before(held.givenUpUntil):
		return ruling{move: stopWalking, why: givenUp}
	case now.Before(held.retryAt):
		return rest(waitingToRetry, held.retryAt.Sub(now))
	case now.Before(held.busyUntil):
		return rest(busyService, held.busyUntil.Sub(now))
	}
	switch askServer() {
	case serverWithoutStates, modelResident:
		return ruling{move: sendNow}
	case serverAsleep:
		if r.wake {
			return ruling{move: sendToWake}
		}
		return rest(sleepingServer, lookAgainAfter)
	case serverFailing:
		return rest(failingService, lookAgainAfter)
	case cardsWanted:
		return rest(modelNotLoaded, lookAgainAfter)
	case modelUnlisted:
		return rest(unlistedModel, lookAgainAfter)
	default:
		return rest(unreachableService, 0)
	}
}

var waitsBeforeAnotherTry = []time.Duration{5 * time.Minute, 15 * time.Minute, 45 * time.Minute}

// setbacks counts how often in one night gpb got nowhere. Every request keeps the cards awake, so
// after a few more tries there is none until the next night.
type setbacks struct {
	count            int
	nightEnds, retry time.Time
}

// another counts one more. nightEnds is used when this is the first of a night.
func (s *setbacks) another(now, nightEnds time.Time) {
	if !now.Before(s.nightEnds) {
		*s = setbacks{nightEnds: nightEnds}
	}
	s.count++
	if s.exhausted() {
		s.retry = s.nightEnds
		return
	}
	s.retry = now.Add(waitsBeforeAnotherTry[s.count-1])
}

func (s setbacks) exhausted() bool { return s.count > len(waitsBeforeAnotherTry) }

func (s setbacks) holds() holds {
	if s.exhausted() {
		return holds{givenUpUntil: s.retry}
	}
	return holds{retryAt: s.retry}
}

const (
	busyBeforeRest   = 3
	shortestBusyRest = 10 * time.Second
	longestBusyRest  = 5 * time.Minute
)

// busyStreak is the busy answers since the last one that was not. One alone is common while all is
// well.
type busyStreak struct {
	inARow int
	rested time.Duration
	until  time.Time
}

// another counts one more busy answer, and reports whether the service has stayed busy through the
// longest rest there is: gpb is then getting nowhere. Answers that arrive during a rest were asked
// for before it, and do not lengthen it.
func (b *busyStreak) another(now time.Time) (gettingNowhere bool) {
	b.inARow++
	switch {
	case b.inARow < busyBeforeRest, now.Before(b.until):
		return false
	case b.rested == longestBusyRest:
		return true
	}
	b.rested = min(max(2*b.rested, shortestBusyRest), longestBusyRest)
	b.until = now.Add(b.rested)
	return false
}

// fault is what a request that failed says about where the fault lies.
type fault int

const (
	// unclearFault is a failure that a broken service and one impossible picture both produce.
	unclearFault fault = iota
	busyAnswer
	serviceFault
	pictureRefused
)

// faultOf differs from judge in what a chat server says: 429 and 503 are no fault at all, and an
// answer that cannot be used may be the picture's doing.
func faultOf(err error) fault {
	var answered *serviceError
	if errors.As(err, &answered) &&
		(answered.status == http.StatusServiceUnavailable || answered.status == http.StatusTooManyRequests) {
		return busyAnswer
	}
	if errors.Is(err, errBadAnswer) {
		return pictureRefused
	}
	switch judge(err) {
	case requestRefused:
		return pictureRefused
	case serviceAtFault:
		return serviceFault
	default:
		return unclearFault
	}
}
