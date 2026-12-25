package recognition

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/store"
)

func TestEveryBackedUpPictureIsDescribedOnceTheNewestFirst(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 40)
	if err := l.store.UpsertItem(store.MediaItem{MediaKey: "not-backed-up", CapturedAt: newestCapture.Add(time.Hour)}, newestCapture); err != nil {
		t.Fatal(err)
	}
	server := newChatServer(t)
	arrive := together(t, 4)
	server.meet = func(int, *http.Request) { arrive() }
	d, clock := l.describer(server, inLanguage("English and Hungarian"))

	oneRound(d, clock, 0)

	asked := server.askedInOrder()
	if len(asked) != 40 {
		t.Fatalf("%d requests", len(asked))
	}
	first := slices.Sorted(slices.Values(asked[:4]))
	if !slices.Equal(first, []int{0, 1, 2, 3}) {
		t.Errorf("the first asked about were %v", first)
	}
	if server.mostAtOnce != 4 {
		t.Errorf("%d requests at once", server.mostAtOnce)
	}
	if progress := l.descriptions(d); progress != (store.ScanProgress{Library: 40, Scanned: 40}) {
		t.Errorf("progress %+v", progress)
	}
	if stored, found := l.described("item7"); !found || stored.Text != "Picture 7." || stored.Failed {
		t.Errorf("stored %+v, %v", stored, found)
	}
	if status := standing(t, d); status.Activity != AllDescribed || !status.On || !status.Any || status.Problem != "" {
		t.Errorf("status %+v", status)
	}

	oneRound(d, clock, 0)
	if server.requestCount() != 40 {
		t.Error("a second round asked again")
	}

	body := server.bodies[0]
	if body["model"] != "seeing-model" || body["max_tokens"] != 600.0 || body["temperature"] != 0.2 || body["thinking_token_budget"] != 0.0 {
		t.Errorf("asked with %v %v %v %v", body["model"], body["max_tokens"], body["temperature"], body["thinking_token_budget"])
	}
	message := body["messages"].([]any)[0].(map[string]any)
	words := message["content"].([]any)[1].(map[string]any)["text"].(string)
	if message["role"] != "user" || !strings.Contains(words, "Write in English and Hungarian. Answer with the description only.") {
		t.Errorf("asked as %v: %q", message["role"], words)
	}
	if server.keys[0] != "Bearer sk-secret" {
		t.Errorf("the request carried %q", server.keys[0])
	}
	if slices.ContainsFunc(server.lookKeys, func(key string) bool { return key != "" }) {
		t.Error("/health was asked with the key, which would wake a sleeping server")
	}
	if server.lookCount() < 40 {
		t.Errorf("/health was asked %d times for 40 requests", server.lookCount())
	}
}

func TestOutsideItsHoursNothingIsAskedNotEvenHealth(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 3)
	server := newChatServer(t)
	d, clock := l.describer(server, atNight, mayWake)
	clock.set(noonBefore)

	if status := standing(t, d); status.Activity != OutsideHours || !status.Until.Equal(elevenPM) {
		t.Errorf("status %q until %v", status.Activity, status.Until)
	}
	runUntil(d, clock, noonBefore.Add(10*time.Hour))

	if server.requestCount() != 0 || server.lookCount() != 0 {
		t.Errorf("%d requests and %d looks outside the hours", server.requestCount(), server.lookCount())
	}
	if rests := clock.restsTaken(); len(rests) != 40 || slices.Min(rests) != 15*time.Minute {
		t.Errorf("rested %d times, the shortest %v", len(rests), slices.Min(rests))
	}

	clock.set(elevenPM.Add(-10 * time.Minute))
	runUntil(d, clock, elevenPM.Add(time.Minute))
	if rests := clock.restsTaken(); rests[40] != 10*time.Minute {
		t.Errorf("ten minutes before the hours it rested %v", rests[40])
	}
	if server.requestCount() != 3 {
		t.Errorf("%d requests once the hours began", server.requestCount())
	}
}

func TestTheEndOfTheHoursStopsTheWalk(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	d, clock := l.describer(server, atNight)
	clock.set(time.Date(2026, 6, 3, 6, 59, 0, 0, time.UTC))
	arrive := together(t, 4)
	var sevenOClock sync.Once
	server.meet = func(int, *http.Request) {
		arrive()
		sevenOClock.Do(func() { clock.set(time.Date(2026, 6, 3, 7, 0, 0, 0, time.UTC)) })
	}

	oneRound(d, clock, 0)

	if server.requestCount() != 4 {
		t.Errorf("%d requests", server.requestCount())
	}
	if progress := l.descriptions(d); progress.Scanned != 4 {
		t.Errorf("what was under way is kept: %+v", progress)
	}
}

func TestASleepingServerThatMayNotBeWokenIsSentNothing(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	numberedPictures(l, 3)
	server := newChatServer(t)
	server.healthy(asleepHealth)
	d, clock := l.describer(server)

	oneRound(d, clock, 30)

	if server.requestCount() != 0 {
		t.Errorf("%d requests to a sleeping server", server.requestCount())
	}
	if status := standing(t, d); status.Activity != ServerAsleep || status.Problem != "" {
		t.Errorf("status %+v", status)
	}
	if rests := clock.restsTaken(); slices.Min(rests) != time.Minute {
		t.Errorf("it looked again after %v", slices.Min(rests))
	}
	if said := strings.Count(logged.String(), "resting because"); said != 1 {
		t.Errorf("said %d times that it rests: %s", said, logged)
	}
}

func TestASleepingServerIsWokenByOneRequestAndNothingBesideIt(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 12)
	server := newChatServer(t)
	server.healthy(asleepHealth)
	d, clock := l.describer(server, mayWake)
	arrive := together(t, 4)
	var waking sync.Once
	aloneWhileWaking := 0
	server.meet = func(int, *http.Request) {
		first := false
		waking.Do(func() { first = true })
		if !first {
			arrive()
			return
		}
		// Long enough for a second request to show itself, should there be one.
		time.Sleep(100 * time.Millisecond)
		aloneWhileWaking = server.requestCount()
		server.healthy(residentHealth)
	}

	oneRound(d, clock, 0)

	if aloneWhileWaking != 1 {
		t.Errorf("%d requests by the time the server woke", aloneWhileWaking)
	}
	if server.mostAtOnce != 4 {
		t.Errorf("%d requests at once", server.mostAtOnce)
	}
	if progress := l.descriptions(d); progress.Scanned != 12 {
		t.Errorf("progress %+v", progress)
	}
}

func TestAServerIsNotWokenForNothing(t *testing.T) {
	empty := newLibrary(t)
	lost := newLibrary(t)
	lost.add("lost", 0)
	if err := os.Remove(lost.dir + "/lost.jpg"); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]*library{"nothing waits": empty, "nothing opens": lost} {
		server := newChatServer(t)
		server.healthy(asleepHealth)
		d, clock := l.describer(server, mayWake)

		oneRound(d, clock, 0)

		if server.requestCount() != 0 || server.lookCount() != 0 {
			t.Errorf("%s: %d requests and %d looks", name, server.requestCount(), server.lookCount())
		}
	}
}

func TestNothingIsSentWhileTheCardsAreAnotherModels(t *testing.T) {
	for name, forbidding := range map[string]struct {
		status   int
		health   string
		activity Activity
	}{
		"another model is loaded": {http.StatusOK, otherResidentHealth, WaitingForModel},
		"another one is loading":  {http.StatusOK, otherLoadingHealth, WaitingForModel},
		"/health fails":           {http.StatusBadGateway, "restarting", ServiceBusy},
		"the model is not listed": {http.StatusOK, unlistedHealth, ModelUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			numberedPictures(l, 6)
			server := newChatServer(t)
			server.health(forbidding.status, forbidding.health)
			d, clock := l.describer(server)

			oneRound(d, clock, 20)

			if server.requestCount() != 0 {
				t.Fatalf("%d requests", server.requestCount())
			}
			status := standing(t, d)
			if status.Activity != forbidding.activity {
				t.Errorf("activity %q", status.Activity)
			}
			unlisted := "The description service does not list a model called seeing-model."
			if forbidding.health == unlistedHealth && status.Problem != unlisted {
				t.Errorf("problem %q", status.Problem)
			}

			clock.onRest = func() { server.healthy(residentHealth) }
			oneRound(d, clock, 3)

			if server.forbidden != 0 || l.descriptions(d).Scanned != 6 {
				t.Errorf("%d forbidden requests, progress %+v", server.forbidden, l.descriptions(d))
			}
			if problem := standing(t, d).Problem; problem != "" {
				t.Errorf("problem left over: %q", problem)
			}
		})
	}
}

func TestAServerWithoutStatesIsSentTo(t *testing.T) {
	for name, health := range map[string]struct {
		status int
		body   string
	}{
		"no /health":        {http.StatusNotFound, "404 page not found"},
		"a plain ok":        {http.StatusOK, "OK"},
		"no list of models": {http.StatusOK, `{"status":"ok"}`},
		"an array":          {http.StatusOK, `["models"]`},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			numberedPictures(l, 3)
			server := newChatServer(t)
			server.health(health.status, health.body)
			d, clock := l.describer(server)

			oneRound(d, clock, 0)

			if progress := l.descriptions(d); progress.Scanned != 3 {
				t.Errorf("progress %+v", progress)
			}
		})
	}
}

func TestAnotherModelStartingToLoadTakesBackWhatIsUnderWay(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	d, clock := l.describer(server)
	d.lookAtCardsEach = 5 * time.Millisecond

	arrive := together(t, 4)
	var once sync.Once
	server.meet = func(_ int, r *http.Request) {
		if server.requestCount() > 4 {
			return
		}
		arrive()
		once.Do(func() { server.healthy(otherLoadingHealth) })
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
			t.Error("the request was never taken back")
		}
	}
	rests := 0
	clock.onRest = func() {
		if rests++; rests != 3 {
			return
		}
		if progress := l.descriptions(d); progress.Scanned != 0 {
			t.Errorf("something was recorded of what was taken back: %+v", progress)
		}
		if requests := server.requestCount(); requests != 4 {
			t.Errorf("%d requests while another model loads", requests)
		}
		server.healthy(residentHealth)
	}

	oneRound(d, clock, 100)

	if server.forbidden != 0 {
		t.Errorf("%d requests while another model was loading", server.forbidden)
	}
	if progress := l.descriptions(d); progress != (store.ScanProgress{Library: 10, Scanned: 10}) {
		t.Errorf("the walk did not go on: %+v", progress)
	}
	if server.takenBack != 4 || server.requestCount() != 14 {
		t.Errorf("%d taken back, %d requests in all", server.takenBack, server.requestCount())
	}
}

func TestAReasonToRestIsLoggedOnceWhateverStillComesBack(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	d, clock := l.describer(server)
	arrive := together(t, 4)
	server.meet = func(int, *http.Request) {
		if server.requestCount() > 4 {
			return
		}
		arrive()
		server.healthy(otherLoadingHealth)
	}
	rests := 0
	clock.onRest = func() {
		if rests++; rests == 3 {
			server.healthy(residentHealth)
		}
	}

	oneRound(d, clock, 100)

	if progress := l.descriptions(d); progress.Scanned != 10 {
		t.Errorf("progress %+v", progress)
	}
	if said := strings.Count(logged.String(), "resting because"); said != 1 {
		t.Errorf("one rest was logged %d times", said)
	}
}

// A burst is as many busy answers as there are pictures, so that no success can come between them.
func TestOneBusyAnswerCostsNoRestAndABurstDoes(t *testing.T) {
	for name, busy := range map[string]struct {
		pictures, answers         int
		shortestLong, longestRest time.Duration
	}{
		"one alone":      {pictures: 8, answers: 1, longestRest: time.Second},
		"three in a row": {pictures: 3, answers: 3, shortestLong: 9 * time.Second, longestRest: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			numberedPictures(l, busy.pictures)
			server := newChatServer(t)
			var mu sync.Mutex
			left := busy.answers
			server.reply = func(int) chatReply {
				mu.Lock()
				defer mu.Unlock()
				if left > 0 {
					left--
					return fails(http.StatusServiceUnavailable)
				}
				return says("A beach.")
			}
			d, clock := l.describer(server)

			oneRound(d, clock, 10)

			if progress := l.descriptions(d); progress != (store.ScanProgress{Library: busy.pictures, Scanned: busy.pictures}) {
				t.Errorf("progress %+v", progress)
			}
			longest := time.Duration(0)
			if rests := clock.restsTaken(); len(rests) > 0 {
				longest = slices.Max(rests)
			}
			if longest < busy.shortestLong || longest > busy.longestRest {
				t.Errorf("rested %v", clock.restsTaken())
			}
			if server.requestCount() != busy.pictures+busy.answers || standing(t, d).Problem != "" {
				t.Errorf("%d requests, problem %q", server.requestCount(), standing(t, d).Problem)
			}
		})
	}
}

var (
	nextSeven    = time.Date(2026, 6, 3, 7, 0, 0, 0, time.UTC)
	nextEleven   = elevenPM.Add(24 * time.Hour)
	dayAfterNoon = time.Date(2026, 6, 3, 12, 0, 0, 0, time.UTC)
)

func TestAPictureThatAlwaysTimesOutIsAskedAboutOnceANight(t *testing.T) {
	l := newLibrary(t)
	l.add("slow", 0)
	server := newChatServer(t)
	server.meet = func(shade int, _ *http.Request) {
		if shade == 0 {
			panic(http.ErrAbortHandler)
		}
	}
	d, clock := l.describer(server, atNight)
	takeSilenceForATimeout(d)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	if asked := server.askedInOrder(); !slices.Equal(asked, []int{0, noSuchShade}) {
		t.Errorf("in one night it asked about %v", asked)
	}
	if _, found := l.described("slow"); found {
		t.Error("the picture was marked")
	}

	runUntil(d, clock, nextEleven.Add(8*time.Hour))
	if requests := server.requestCount(); requests != 4 {
		t.Errorf("%d requests after two nights", requests)
	}
}

func TestAServiceThatIsDownAllNightIsAskedOnlyAFewTimes(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return fails(http.StatusInternalServerError) }
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	// Four at once, the test picture, and three more tries.
	if requests := server.requestCount(); requests != 8 {
		t.Errorf("%d requests in one night: %v", requests, server.askedInOrder())
	}
	if progress := l.descriptions(d); progress.Scanned != 0 {
		t.Errorf("pictures were marked: %+v", progress)
	}
	want := []time.Duration{5 * time.Minute, 15 * time.Minute, 45 * time.Minute}
	if rests := clock.restsTaken(); !slices.Equal(rests[:3], want) {
		t.Errorf("tried again after %v", rests[:3])
	}
	problem := standing(t, d).Problem
	if !strings.HasPrefix(problem, "The description service refused to work: it answered HTTP 500.") ||
		strings.Contains(problem, "try again") {
		t.Errorf("problem %q", problem)
	}
	if said := strings.Count(logged.String(), "refused to work"); said != 1 {
		t.Errorf("the problem was logged %d times", said)
	}
	if !strings.Contains(logged.String(), "gpb will try again at 23:05.") {
		t.Error("the log does not say when it tries again")
	}

	clock.set(nextSeven.Add(-6 * time.Hour))
	d.Wake()
	oneRound(d, clock, 0)
	if server.requestCount() != 8 {
		t.Error("waking it made it try again")
	}
	if status := standing(t, d); status.Activity != GivenUp || !status.Until.Equal(nextEleven) {
		t.Errorf("status %q until %v", status.Activity, status.Until)
	}

	clock.set(nextEleven)
	runUntil(d, clock, nextEleven.Add(10*time.Hour))
	if requests := server.requestCount(); requests != 12 {
		t.Errorf("%d requests after the second night", requests)
	}

	server.reply = func(int) chatReply { return says("A beach.") }
	clock.set(nextEleven.Add(24 * time.Hour))
	runUntil(d, clock, nextEleven.Add(25*time.Hour))
	if progress := l.descriptions(d); progress.Scanned != 10 || standing(t, d).Problem != "" {
		t.Errorf("once it works again: %+v, %q", progress, standing(t, d).Problem)
	}
	if !strings.Contains(logged.String(), "the description service answers again") {
		t.Error("the end of the problem was not logged")
	}
}

func TestWithoutHoursGivingUpLastsADay(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return fails(http.StatusUnauthorized) }
	d, clock := l.describer(server)

	runUntil(d, clock, noonBefore.Add(23*time.Hour))

	if requests := server.requestCount(); requests != 4 {
		t.Errorf("%d requests in a day", requests)
	}
	runUntil(d, clock, noonBefore.Add(26*time.Hour))
	if requests := server.requestCount(); requests != 8 {
		t.Errorf("%d requests after the next day began", requests)
	}
}

func TestAServiceThatCannotBeReachedIsLookedForOnlyAFewTimes(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.health(hangsUp, "")
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	if server.lookCount() != 4 || server.requestCount() != 0 {
		t.Errorf("%d looks and %d requests", server.lookCount(), server.requestCount())
	}
	if problem := standing(t, d).Problem; !strings.HasPrefix(problem, "The description service did not answer:") {
		t.Errorf("problem %q", problem)
	}
}

func TestAServerThatStaysBusyIsGivenUpOn(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return fails(http.StatusServiceUnavailable) }
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	// Six while four go out at once, one after each rest up to the longest, and three more tries.
	if requests := server.requestCount(); requests != 15 {
		t.Errorf("%d requests in one night", requests)
	}
	if progress := l.descriptions(d); progress.Scanned != 0 {
		t.Errorf("pictures were marked: %+v", progress)
	}
	if problem := standing(t, d).Problem; problem != "The description service has stayed busy." {
		t.Errorf("problem %q", problem)
	}
}

// refusingDescriptions has the database turn down every description from now on, as a full or
// read-only disk would, while the rest of it goes on working.
func refusingDescriptions(t *testing.T, l *library) {
	t.Helper()
	db, err := sql.Open("sqlite", l.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER refuse_descriptions BEFORE INSERT ON picture_descriptions
		BEGIN SELECT RAISE(ABORT, 'no room'); END`); err != nil {
		t.Fatal(err)
	}
}

func TestADatabaseThatTakesNoDescriptionIsNotAskedForMoreAllNight(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 10)
	refusingDescriptions(t, l)
	server := newChatServer(t)
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	// Four at once, and three more tries.
	if requests := server.requestCount(); requests != 7 {
		t.Errorf("%d requests in one night", requests)
	}
}

func TestATryThatWouldFallAfterTheHoursIsSaidToBeWhenTheyNextBegin(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return fails(http.StatusUnauthorized) }
	d, clock := l.describer(server, atNight)
	justBeforeSeven := nextSeven.Add(-2 * time.Minute)
	clock.set(justBeforeSeven)

	oneRound(d, clock, 0)
	clock.set(justBeforeSeven)

	status := standing(t, d)
	if status.Activity != GivenUp || !status.Until.Equal(nextEleven) {
		t.Errorf("status %q until %v", status.Activity, status.Until)
	}
	if !strings.Contains(logged.String(), "gpb will try again at 23:00.") {
		t.Error("the log says something else")
	}
}

func TestAWakingRequestThatIsNotAnsweredIsTriedOnlyAFewTimes(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.healthy(asleepHealth)
	server.meet = func(int, *http.Request) { panic(http.ErrAbortHandler) }
	d, clock := l.describer(server, atNight, mayWake)
	takeSilenceForATimeout(d)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	// The request that woke nothing and three more tries, each with the time of a waking one.
	if asked := server.askedInOrder(); !slices.Equal(asked, []int{0, 0, 0, 0}) {
		t.Errorf("asked about %v", asked)
	}
	if _, found := l.described("item"); found {
		t.Error("the picture was marked")
	}
	if problem := standing(t, d).Problem; !strings.Contains(problem, "did not answer in time") {
		t.Errorf("problem %q", problem)
	}
}

func TestARefusedPictureIsMarkedAndARefusingServiceMarksNothing(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		l := newLibrary(t)
		numberedPictures(l, 6)
		server := newChatServer(t)
		server.reply = func(shade int) chatReply {
			if shade == 2 {
				return fails(status)
			}
			return says("A beach.")
		}
		d, clock := l.describer(server)

		oneRound(d, clock, 0)

		if progress := l.descriptions(d); progress != (store.ScanProgress{Library: 6, Scanned: 6, Unreadable: 1}) {
			t.Errorf("HTTP %d: %+v", status, progress)
		}
		if stored, _ := l.described("item2"); !stored.Failed || stored.Text != "" {
			t.Errorf("HTTP %d: stored %+v", status, stored)
		}

		broken := newLibrary(t)
		numberedPictures(broken, 6)
		server.reply = func(int) chatReply { return fails(status) }
		d, clock = broken.describer(server)
		oneRound(d, clock, 0)
		if progress := broken.descriptions(d); progress.Scanned != 0 {
			t.Errorf("HTTP %d from everything marked %+v", status, progress)
		}
		if problem := standing(t, d).Problem; !strings.Contains(problem, "refused to work") {
			t.Errorf("HTTP %d: problem %q", status, problem)
		}
	}
}

func TestAFailedPictureIsTriedAgainAfterAWeek(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.reply = func(shade int) chatReply {
		if shade == 0 {
			return fails(http.StatusBadRequest)
		}
		return says("A gradient.")
	}
	d, clock := l.describer(server)
	oneRound(d, clock, 0)

	clock.set(noonBefore.Add(6 * 24 * time.Hour))
	oneRound(d, clock, 0)
	if requests := server.requestCount(); requests != 2 {
		t.Errorf("%d requests six days on", requests)
	}

	clock.set(noonBefore.Add(8 * 24 * time.Hour))
	oneRound(d, clock, 0)
	if requests := server.requestCount(); requests != 4 {
		t.Errorf("%d requests eight days on", requests)
	}
}

func TestAServiceThatFailsEveryPictureButPassesItsTestIsLeftAlone(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 60)
	server := newChatServer(t)
	server.reply = func(shade int) chatReply {
		if shade == noSuchShade {
			return says("A gradient.")
		}
		return fails(http.StatusInternalServerError)
	}
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	if requests := server.requestCount(); requests > 50 {
		t.Errorf("%d requests in one night", requests)
	}
	if progress := l.descriptions(d); progress.Scanned != 0 {
		t.Errorf("pictures were marked: %+v", progress)
	}
	before := server.requestCount()
	clock.set(nextSeven.Add(-3 * time.Hour))
	oneRound(d, clock, 0)
	if server.requestCount() != before {
		t.Error("it went on although given up")
	}
}

func TestAServiceThatRefusesEveryPictureButPassesItsTestIsLeftAlone(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	numberedPictures(l, 100)
	server := newChatServer(t)
	server.reply = func(shade int) chatReply {
		if shade == noSuchShade {
			return says("A gradient.")
		}
		return fails(http.StatusBadRequest)
	}
	d, clock := l.describer(server, atNight)

	runUntil(d, clock, nextSeven.Add(time.Hour))

	// At most each of the first twenty with a test picture, and three more tries of two requests.
	if requests := server.requestCount(); requests > 2*failuresInARow+6 {
		t.Errorf("%d requests in one night", requests)
	}
	if marked := l.descriptions(d).Scanned; marked > failuresInARow+3+requestsAtOnce {
		t.Errorf("%d pictures were marked in one night", marked)
	}
	if problem := standing(t, d).Problem; !strings.Contains(problem, "has failed 20 pictures in a row") {
		t.Errorf("problem %q", problem)
	}
	if strings.Contains(logged.String(), "answers again") {
		t.Error("the log says that it works again")
	}
}

func TestOneRefusedPictureAfterAnOutageIsMarkedAndEndsTheProblem(t *testing.T) {
	l := newLibrary(t)
	l.add("refused", 1)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return fails(http.StatusUnauthorized) }
	d, clock := l.describer(server)
	clock.onRest = func() {
		server.mu.Lock()
		defer server.mu.Unlock()
		server.reply = func(shade int) chatReply {
			if shade == noSuchShade {
				return says("A gradient.")
			}
			return fails(http.StatusBadRequest)
		}
	}

	oneRound(d, clock, 3)

	if progress := l.descriptions(d); progress.Unreadable != 1 {
		t.Errorf("progress %+v", progress)
	}
	if status := standing(t, d); status.Problem != "" || status.Activity != AllDescribed {
		t.Errorf("status %q, problem %q", status.Activity, status.Problem)
	}
}

func TestAnUnlistedModelDoesNotHideThatTheServerIsGone(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	server.healthy(unlistedHealth)
	d, clock := l.describer(server)
	clock.onRest = func() { server.health(hangsUp, "") }

	oneRound(d, clock, 2)

	if problem := standing(t, d).Problem; !strings.HasPrefix(problem, "The description service did not answer:") {
		t.Errorf("problem %q", problem)
	}
}

func TestAWrongKeyPutsTheServiceDownWithItsSentence(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		l := newLibrary(t)
		numberedPictures(l, 6)
		server := newChatServer(t)
		server.reply = func(int) chatReply { return fails(status) }
		d, clock := l.describer(server)

		oneRound(d, clock, 0)

		if server.requestCount() > 4 {
			t.Errorf("HTTP %d: %d requests, a test picture among them: %v", status, server.requestCount(), server.askedInOrder())
		}
		if slices.Contains(server.askedInOrder(), noSuchShade) {
			t.Errorf("HTTP %d: the test picture was sent", status)
		}
		if problem := standing(t, d).Problem; !strings.Contains(problem, "Check its address, key and model.") {
			t.Errorf("HTTP %d: problem %q", status, problem)
		}
	}
}

func TestCutOffAndEmptyAnswersAreNotKeptAndQuotedOnesAreUnquoted(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 5)
	server := newChatServer(t)
	server.reply = func(shade int) chatReply {
		switch shade {
		case 0:
			return chatReply{content: "A dog runs across the", finish: "length"}
		case 1:
			return says("  \n ")
		case 2:
			return says("  \"A beach at noon.\"  ")
		case 3:
			return says("A sign.\x07")
		default:
			return says("Two people.\nOne dog.")
		}
	}
	d, clock := l.describer(server)

	oneRound(d, clock, 0)

	want := map[string]string{"item0": "", "item1": "", "item2": "A beach at noon.", "item3": "", "item4": "Two people.\nOne dog."}
	for key, text := range want {
		if stored, found := l.described(key); !found || stored.Text != text || stored.Failed != (text == "") {
			t.Errorf("%s: %+v, %v", key, stored, found)
		}
	}
}

func TestAnotherLanguageReplacesTheTextAndAFailureKeepsIt(t *testing.T) {
	l := newLibrary(t)
	l.add("item", 0)
	server := newChatServer(t)
	describe := func(language string, reply chatReply) *Describer {
		t.Helper()
		server.reply = func(shade int) chatReply {
			if shade == noSuchShade {
				return says("A gradient.")
			}
			return reply
		}
		d, clock := l.describer(server, inLanguage(language))
		oneRound(d, clock, 0)
		return d
	}

	describe("English", says("A beach."))
	describe("Hungarian", says("Egy strand."))
	if stored, _ := l.described("item"); stored.Text != "Egy strand." || stored.Failed {
		t.Errorf("after the change: %+v", stored)
	}

	german := describe("German", fails(http.StatusBadRequest))
	stored, _ := l.described("item")
	if stored.Text != "Egy strand." || !stored.Failed || stored.MadeBy != "seeing-model in German" {
		t.Errorf("after a failure: %+v", stored)
	}
	item, err := l.store.Item("item")
	if err != nil {
		t.Fatal(err)
	}
	if of, err := german.Of(item); err != nil || of != (Description{"Egy strand.", DescriptionDone}) {
		t.Errorf("shown as %+v, %v", of, err)
	}
}

func TestAPhotoThatLeavesTheLibraryIsNeitherSentNorWritten(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 10)
	server := newChatServer(t)
	arrive := together(t, 4)
	var once sync.Once
	gone := make(chan struct{})
	server.meet = func(int, *http.Request) {
		arrive()
		once.Do(func() {
			l.forget("item1")
			l.forget("item7")
			close(gone)
		})
		<-gone
	}
	d, clock := l.describer(server)

	oneRound(d, clock, 0)

	if asked := server.askedInOrder(); slices.Contains(asked, 7) || len(asked) != 9 {
		t.Errorf("asked about %v", asked)
	}
	for _, key := range []string{"item1", "item7"} {
		if _, found := l.described(key); found {
			t.Errorf("%s was written", key)
		}
	}
}

func TestDeletingAllDescriptionsKeepsNothingAskedForBefore(t *testing.T) {
	l := newLibrary(t)
	numberedPictures(l, 8)
	server := newChatServer(t)
	d, clock := l.describer(server)
	erased := 0
	d.erased = func() { erased++ }
	oneRound(d, clock, 0)
	if err := l.store.BackupTo(l.dir + "/copy.db"); err != nil {
		t.Fatal(err)
	}

	if err := d.DeleteAll(); err != nil {
		t.Fatal(err)
	}

	if owed, err := l.store.FreshCopyOwed(); err != nil || !owed {
		t.Errorf("the copy still holds the text: %v %v", owed, err)
	}
	if status := standing(t, d); erased != 1 || status.Any || status.Scanned != 0 {
		t.Errorf("erased told %d times, status %+v", erased, status)
	}

	arrive := together(t, 4)
	var once sync.Once
	server.meet = func(int, *http.Request) {
		arrive()
		once.Do(func() {
			if err := d.DeleteAll(); err != nil {
				t.Error(err)
			}
		})
	}
	oneRound(d, clock, 0)
	if any, _ := l.store.AnyDescriptions(); any {
		t.Error("something asked for before the deletion was written after it")
	}

	server.meet = func(int, *http.Request) {}
	oneRound(d, clock, 0)
	if progress := l.descriptions(d); progress.Scanned != 8 {
		t.Errorf("they are not written again: %+v", progress)
	}
}

func TestHowTheDescriptionOfAPhotoStands(t *testing.T) {
	l := newLibrary(t)
	l.add("described", 0)
	l.add("refused", 1)
	server := newChatServer(t)
	server.reply = func(shade int) chatReply {
		if shade == 1 {
			return fails(http.StatusBadRequest)
		}
		return says("A beach.")
	}
	d, clock := l.describer(server)
	off := NewDescriber(DescriberOptions{Store: l.store})
	item := func(key string) store.MediaItem {
		t.Helper()
		found, err := l.store.Item(key)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	check := func(d *Describer, asked store.MediaItem, want Description) {
		t.Helper()
		if of, err := d.Of(asked); err != nil || of != want {
			t.Errorf("%s: %+v, %v, want %+v", asked.MediaKey, of, err, want)
		}
	}

	check(d, item("described"), Description{"", DescriptionWaiting})
	check(d, store.MediaItem{MediaKey: "not-backed-up"}, Description{"", DescriptionOff})
	check(off, item("described"), Description{"", DescriptionOff})

	oneRound(d, clock, 0)

	check(d, item("described"), Description{"A beach.", DescriptionDone})
	check(d, item("refused"), Description{"", DescriptionDone})
	check(off, item("described"), Description{"A beach.", DescriptionOff})
	sameModelWithoutAddress := config.Descriptions{Model: "seeing-model", Language: "English"}
	switchedOff := NewDescriber(DescriberOptions{Store: l.store, Descriptions: sameModelWithoutAddress})
	if switchedOff.madeBy != d.madeBy {
		t.Fatalf("made by %q, want %q", switchedOff.madeBy, d.madeBy)
	}
	check(switchedOff, item("described"), Description{"A beach.", DescriptionOff})

	status := standing(t, off)
	if status.On || !status.Any || status.Activity != "" {
		t.Errorf("off: %+v", status)
	}
}

func TestPicturesOnlyGoogleCanMakeWaitWhileABackupRuns(t *testing.T) {
	l := newLibrary(t)
	l.add("heic", 0, onlyAtGoogle)
	server := newChatServer(t)
	google := &countedRenditions{picture: flatJPEG(t, 3, 64, 48)}
	backingUp := true
	d, clock := l.describer(server)
	d.renditions, d.backupRunning = google, func() bool { return backingUp }

	oneRound(d, clock, 0)
	if google.asked.Load() != 0 || server.requestCount() != 0 {
		t.Errorf("%d renditions and %d requests during a backup", google.asked.Load(), server.requestCount())
	}

	backingUp = false
	oneRound(d, clock, 0)
	if asked := server.askedInOrder(); !slices.Equal(asked, []int{3}) {
		t.Errorf("asked about %v", asked)
	}
}

func TestNothingTheDescriberLogsOrSaysIsPrivate(t *testing.T) {
	logged := captureLog(t)
	l := newLibrary(t)
	l.add("secretfilename", 0)
	if err := os.Remove(l.dir + "/secretfilename.jpg"); err != nil {
		t.Fatal(err)
	}
	numberedPictures(l, 2)
	server := newChatServer(t)
	server.reply = func(int) chatReply { return says("A very private description.") }
	d, clock := l.describer(server)
	oneRound(d, clock, 0)

	unreachable := newChatServer(t)
	unreachable.Close()
	l.add("another", 4)
	down, downClock := l.describer(unreachable, inLanguage("Hungarian"))
	oneRound(down, downClock, 0)

	said := logged.String() + standing(t, down).Problem
	for _, expected := range []string{"descriptions: 2 of 3", "could not be opened", "the connection was refused"} {
		if !strings.Contains(said, expected) {
			t.Errorf("%q is missing from %q", expected, said)
		}
	}
	for _, private := range []string{"secretfilename", "sk-secret", "very private", strings.TrimPrefix(unreachable.URL, "http://"),
		strings.TrimPrefix(server.URL, "http://"), "127.0.0.1"} {
		if strings.Contains(said, private) {
			t.Errorf("%q is in %q", private, said)
		}
	}
}

func TestTheWriterLooksAgainWhenWokenAndStopsWithItsContext(t *testing.T) {
	l := newLibrary(t)
	l.add("first", 0)
	server := newChatServer(t)
	d := NewDescriber(DescriberOptions{Descriptions: config.Descriptions{URL: server.URL, Model: "seeing-model", Language: "English"}, Store: l.store})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		d.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("it did not stop")
		}
	}()
	eventually(t, func() bool { return server.requestCount() == 1 })

	l.add("second", 1)
	d.Wake()

	eventually(t, func() bool { return server.requestCount() == 2 })
}
