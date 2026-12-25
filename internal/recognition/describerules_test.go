package recognition

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"gpb/internal/config"
)

func TestWhatMayBeSentFollowsFromTheServerTheClockAndTheSettings(t *testing.T) {
	night, err := config.Descriptions{From: "23:00", Until: "07:00"}.Hours()
	if err != nil {
		t.Fatal(err)
	}
	inHours, later := elevenPM, elevenPM.Add(time.Hour)
	waking, gentle := sendingRules{hours: night, wake: true}, sendingRules{hours: night}
	never := func() serverState {
		t.Error("the server was asked about although nothing may be sent")
		return modelResident
	}
	answers := func(state serverState) func() serverState { return func() serverState { return state } }

	for name, test := range map[string]struct {
		rules sendingRules
		now   time.Time
		held  holds
		ask   func() serverState
		want  ruling
	}{
		"outside hours": {waking, noonBefore, holds{}, never, ruling{move: stopWalking, why: outsideHours}},
		"given up":      {waking, inHours, holds{givenUpUntil: later}, never, ruling{move: stopWalking, why: givenUp}},
		"waiting to try again": {waking, inHours, holds{retryAt: later}, never,
			rest(waitingToRetry, time.Hour)},
		"a busy rest": {waking, inHours, holds{busyUntil: later}, never, rest(busyService, time.Hour)},
		"holds that have passed": {waking, later, holds{inHours, inHours, inHours}, answers(modelResident),
			ruling{move: sendNow}},
		"our model is loaded":     {gentle, inHours, holds{}, answers(modelResident), ruling{move: sendNow}},
		"a server without states": {gentle, inHours, holds{}, answers(serverWithoutStates), ruling{move: sendNow}},
		"asleep, may be woken":    {waking, inHours, holds{}, answers(serverAsleep), ruling{move: sendToWake}},
		"asleep, left to sleep": {gentle, inHours, holds{}, answers(serverAsleep),
			rest(sleepingServer, time.Minute)},
		"a failing /health": {waking, inHours, holds{}, answers(serverFailing), rest(failingService, time.Minute)},
		"another model has the cards": {waking, inHours, holds{}, answers(cardsWanted),
			rest(modelNotLoaded, time.Minute)},
		"our model is not listed": {waking, inHours, holds{}, answers(modelUnlisted),
			rest(unlistedModel, time.Minute)},
		"nothing to be reached": {waking, inHours, holds{}, answers(serverUnreachable),
			rest(unreachableService, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := test.rules.rule(test.now, test.held, test.ask); got != test.want {
				t.Errorf("ruled %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestRequestsUnderWayAreGivenUpOnlyWhenTheModelIsGone(t *testing.T) {
	gone := []serverState{serverAsleep, cardsWanted, modelUnlisted}
	for _, state := range []serverState{serverUnreachable, serverWithoutStates, serverFailing, serverAsleep,
		modelResident, cardsWanted, modelUnlisted} {
		if takenAway(state) != slices.Contains(gone, state) {
			t.Errorf("state %d: taken away %v", state, takenAway(state))
		}
	}
}

func TestANightHasThreeMoreTriesAndTheNextNightStartsAfresh(t *testing.T) {
	nightEnds := elevenPM.Add(24 * time.Hour)
	var counted setbacks
	now := elevenPM

	for _, wait := range []time.Duration{5 * time.Minute, 15 * time.Minute, 45 * time.Minute} {
		counted.another(now, nightEnds)
		if held := counted.holds(); held != (holds{retryAt: now.Add(wait)}) {
			t.Errorf("held %+v, want a wait of %v", held, wait)
		}
		now = now.Add(wait)
	}
	counted.another(now, nightEnds.Add(time.Hour))
	if held := counted.holds(); held != (holds{givenUpUntil: nightEnds}) {
		t.Errorf("after the last try: %+v", held)
	}

	counted.another(nightEnds, nightEnds.Add(24*time.Hour))
	if held := counted.holds(); held != (holds{retryAt: nightEnds.Add(5 * time.Minute)}) {
		t.Errorf("the next night: %+v", held)
	}
}

func TestOnlyAServiceThatStaysBusyMakesLongerRests(t *testing.T) {
	var streak busyStreak
	now := elevenPM
	for range busyBeforeRest - 1 {
		if streak.another(now) || !streak.until.IsZero() {
			t.Fatalf("rested before %d in a row: %+v", busyBeforeRest, streak)
		}
	}

	var rests []time.Duration
	for !streak.another(now) {
		rests = append(rests, streak.until.Sub(now))
		if streak.another(now) || streak.until.Sub(now) != rests[len(rests)-1] {
			t.Fatal("an answer that arrived during the rest lengthened it")
		}
		now = streak.until
	}

	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second,
		160 * time.Second, 5 * time.Minute}
	if !slices.Equal(rests, want) {
		t.Errorf("rested %v", rests)
	}
}

func TestWhatAFailedRequestSaysAboutTheFault(t *testing.T) {
	answered := func(status int) error { return &serviceError{status: status} }
	for _, test := range []struct {
		err  error
		want fault
	}{
		{answered(http.StatusServiceUnavailable), busyAnswer},
		{answered(http.StatusTooManyRequests), busyAnswer},
		{answered(http.StatusUnauthorized), serviceFault},
		{answered(http.StatusForbidden), serviceFault},
		{answered(http.StatusNotFound), serviceFault},
		{answered(http.StatusBadRequest), pictureRefused},
		{answered(http.StatusUnprocessableEntity), pictureRefused},
		{errBadAnswer, pictureRefused},
		{answered(http.StatusInternalServerError), unclearFault},
		{answered(http.StatusBadGateway), unclearFault},
		{errNoAnswerInTime, unclearFault},
		{fmt.Errorf("asking: %w", errors.New("reset")), unclearFault},
	} {
		if got := faultOf(test.err); got != test.want {
			t.Errorf("%v: fault %d, want %d", test.err, got, test.want)
		}
	}
}
