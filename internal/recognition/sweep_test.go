package recognition

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/store"
)

func TestARoundShowsBothServicesEveryBackedUpPictureOnce(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	var shades []int
	for shade := range 23 {
		l.add("item"+number(int64(shade)), shade)
		shades = append(shades, shade)
	}
	s := l.service(search, faces)

	sweep(s)

	if got := search.askedAbout(); !slices.Equal(got, shades) {
		t.Errorf("search was asked about %v", got)
	}
	if got := faces.askedAbout(); !slices.Equal(got, shades) {
		t.Errorf("faces was asked about %v", got)
	}
	for _, request := range search.requests {
		if len(request) > picturesPerRequest {
			t.Errorf("a request carried %d pictures", len(request))
		}
	}
	if progress := l.searchProgress(); progress.Scanned != 23 || progress.Unreadable != 0 {
		t.Errorf("search progress %+v", progress)
	}
	if progress := l.faceProgress(); progress.Scanned != 23 || progress.Unreadable != 0 {
		t.Errorf("face progress %+v", progress)
	}
	if s.vectors.len() != 23 {
		t.Errorf("%d vectors in memory", s.vectors.len())
	}
	memoryMatchesTheDatabase(t, s)

	sweep(s)
	if got := search.askedAbout(); len(got) != 23 {
		t.Errorf("a second round asked again: %d pictures in all", len(got))
	}
}

func TestAPhotoVaultedWhileTheServicesLookAtItLeavesNothing(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	for i, key := range []string{"a", "vaulted", "b"} {
		l.add(key, i)
		faces.found[i] = oneFace(lookOf(1, i))
	}
	var once sync.Once
	gone := make(chan struct{})
	whileLooking := func(shade int) {
		if shade == 1 {
			once.Do(func() {
				l.forget("vaulted")
				close(gone)
			})
			<-gone
		}
	}
	faces.meet = whileLooking
	search.meet = func(shades []int) {
		for _, shade := range shades {
			whileLooking(shade)
		}
	}
	s := l.service(search, faces)

	sweep(s)

	if l.facesNow()["vaulted"] != nil {
		t.Error("a face of the vaulted photo is stored")
	}
	if _, held := s.vectors.slots["vaulted"]; held {
		t.Error("the vaulted photo's vector is in the index")
	}
	if len(s.people.byKey["vaulted"]) > 0 {
		t.Error("the vaulted photo's face is in the grouper")
	}
	if people := l.people(); len(people) != 0 {
		t.Errorf("two faces that are left made %+v: the third one counted", people)
	}
	if len(l.facesNow()) != 2 || s.vectors.len() != 2 {
		t.Errorf("the others: %d faces, %d vectors", len(l.facesNow()), s.vectors.len())
	}
	memoryMatchesTheDatabase(t, s)
}

func TestAPhotoForgottenBetweenASaveAndTheMemoryLeavesNothingBehind(t *testing.T) {
	for name, wired := range map[string]func(*library) *Service{
		"search": func(l *library) *Service { return l.service(newFakeSearch(t), nil) },
		"faces": func(l *library) *Service {
			faces := newFakeFaces(t)
			faces.found[0] = oneFace(lookOf(1, 0))
			return l.service(nil, faces)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			l.add("a", 0)
			s := wired(l)
			forgotten := forgetRightAfterTheSave(l, s, "a")

			sweep(s)
			<-forgotten

			if s.vectors.len() != 0 || s.people.len() != 0 {
				t.Errorf("memory still holds %d vectors and %d faces", s.vectors.len(), s.people.len())
			}
			memoryMatchesTheDatabase(t, s)
		})
	}
}

// forgetRightAfterTheSave has the item forgotten once the save that holds it is committed and
// before the sweep has done anything more, and gives that long enough to reach memory, were it not
// made to wait its turn.
func forgetRightAfterTheSave(l *library, s *Service, key string) <-chan struct{} {
	forgotten := make(chan struct{})
	var once sync.Once
	s.afterSave = func() {
		once.Do(func() {
			go func() {
				defer close(forgotten)
				l.forget(key)
			}()
			for {
				if items, err := l.store.Items([]string{key}); err != nil || len(items) == 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			select {
			case <-forgotten:
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
	return forgotten
}

func TestAServiceThatRefusesEverythingMarksNothingUnreadable(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusUnauthorized,
		http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			l := newLibrary(t)
			search, faces := newFakeSearch(t), newFakeFaces(t)
			for shade := range 6 {
				l.add("item"+number(int64(shade)), shade)
			}
			search.refuse = func([]int) int { return status }
			faces.refuse = func(int) int { return status }
			s := l.service(search, faces)

			sweep(s)

			if progress := l.searchProgress(); progress.Scanned != 0 || progress.Unreadable != 0 {
				t.Errorf("search: %+v", progress)
			}
			if progress := l.faceProgress(); progress.Scanned != 0 || progress.Unreadable != 0 {
				t.Errorf("faces: %+v", progress)
			}
			if got := search.askedAbout(); len(got) != 0 {
				t.Errorf("search was still sent photos %v", got)
			}
			status, err := s.Status()
			if err != nil {
				t.Fatal(err)
			}
			for name, service := range map[string]ServiceStatus{"search": status.Search, "faces": status.Faces.ServiceStatus} {
				if service.Answering || service.Problem == "" {
					t.Errorf("%s status says nothing: %+v", name, service)
				}
			}
		})
	}
}

// A service that passes the test and then turns everything down is at fault too.
func TestAServiceThatStartsRefusingMidRoundMarksNothingUnreadable(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	for shade := range 6 {
		l.add("item"+number(int64(shade)), shade)
	}
	var searchCalls, faceCalls atomic.Int32
	search.refuse = func([]int) int {
		if searchCalls.Add(1) > 1 {
			return http.StatusBadRequest
		}
		return 0
	}
	faces.refuse = func(int) int {
		if faceCalls.Add(1) > 1 {
			return http.StatusBadRequest
		}
		return 0
	}
	s := l.service(search, faces)

	sweep(s)

	if progress := l.searchProgress(); progress.Scanned != 0 || progress.Unreadable != 0 {
		t.Errorf("search: %+v", progress)
	}
	if progress := l.faceProgress(); progress.Scanned != 0 || progress.Unreadable != 0 {
		t.Errorf("faces: %+v", progress)
	}
}

func TestOneBadPictureAmongFourIsMarkedAndTheOthersAreDone(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	const bad = 2
	for shade := range 4 {
		l.add("item"+number(int64(shade)), shade)
	}
	search.refuse = func(shades []int) int {
		if slices.Contains(shades, bad) {
			return http.StatusBadRequest
		}
		return 0
	}
	faces.refuse = func(shade int) int {
		if shade == bad {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	s := l.service(search, faces)

	sweep(s)

	want := store.ScanProgress{Library: 4, Scanned: 4, Unreadable: 1}
	if progress := l.searchProgress(); progress != want {
		t.Errorf("search: %+v", progress)
	}
	if progress := l.faceProgress(); progress != want {
		t.Errorf("faces: %+v", progress)
	}
	if s.vectors.len() != 3 {
		t.Errorf("%d vectors, not the three good ones", s.vectors.len())
	}
	if _, held := s.vectors.slots["item2"]; held {
		t.Error("the bad picture is in the index")
	}
	if !s.searchHealth.answered || !s.faceHealth.answered {
		t.Error("one bad picture put a service down")
	}
}

func TestWithNobodySignedInThePicturesBehindTheHEICsAreStillDone(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	for i := range batchSize + 4 {
		l.add("heic"+number(int64(i)), 0, onlyAtGoogle)
	}
	for shade := range 5 {
		l.add("jpeg"+number(int64(shade)), shade+1)
	}
	signedOut := engine.NewImageSource(auth.NewManager(t.TempDir(), config.Defaults().Browser), 1000, 16)
	s := l.service(search, faces, func(o *Options) { o.SweepRenditions = signedOut })

	sweep(s)

	want := []int{1, 2, 3, 4, 5}
	if got := search.askedAbout(); !slices.Equal(got, want) {
		t.Errorf("search saw %v", got)
	}
	if got := faces.askedAbout(); !slices.Equal(got, want) {
		t.Errorf("faces saw %v", got)
	}
	want2 := store.ScanProgress{Library: batchSize + 9, Scanned: 5}
	if progress := l.searchProgress(); progress != want2 {
		t.Errorf("the HEICs must stay waiting, not be marked: %+v", progress)
	}
}

func TestTheSweepLeavesGoogleAloneWhileABackupRuns(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	l.add("heic", 0, onlyAtGoogle)
	l.add("jpeg", 1)
	google := &countedRenditions{picture: flatJPEG(t, 2, 64, 48)}
	backing := true
	s := l.service(search, nil, func(o *Options) {
		o.SweepRenditions = google
		o.BackupRunning = func() bool { return backing }
	})

	sweep(s)
	if google.asked.Load() != 0 {
		t.Errorf("Google was asked %d times during a backup", google.asked.Load())
	}
	if got := search.askedAbout(); !slices.Equal(got, []int{1}) {
		t.Errorf("the local file was not done: %v", got)
	}

	backing = false
	sweep(s)
	if got := search.askedAbout(); !slices.Equal(got, []int{1, 2}) || google.asked.Load() != 1 {
		t.Errorf("after the backup: %v, %d asked", got, google.asked.Load())
	}
}

func TestOneServiceBeingDownDoesNotHoldUpTheOther(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	for shade := range 3 {
		l.add("item"+number(int64(shade)), shade)
	}
	var down atomic.Bool
	down.Store(true)
	search.refuse = func([]int) int {
		if down.Load() {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	s := l.service(search, faces)
	now := newestCapture
	s.now = func() time.Time { return now }

	sweep(s)

	if l.faceProgress().Scanned != 3 {
		t.Errorf("faces: %+v", l.faceProgress())
	}
	if search.requestCount() != 1 {
		t.Errorf("a service that is down was asked %d times", search.requestCount())
	}
	if wait := s.untilNextRound(); wait != serviceRest {
		t.Errorf("the next round is in %v", wait)
	}

	sweep(s)
	if search.requestCount() != 1 {
		t.Error("it was asked again before its rest was over")
	}

	down.Store(false)
	now = now.Add(serviceRest + time.Second)
	sweep(s)
	select {
	case <-s.wake:
	default:
		t.Error("the service came back and the sweep was not woken")
	}
	sweep(s)
	if l.searchProgress().Scanned != 3 {
		t.Errorf("search after it came back: %+v", l.searchProgress())
	}
}

// A service that accepts the connection and never answers is the slow way of being down. Trying it
// again happens beside the round, not before it.
func TestAServiceThatHangsWhileDownDoesNotHoldUpARound(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	release := make(chan struct{})
	var hang atomic.Bool
	search.refuse = func([]int) int {
		if hang.Load() {
			<-release
		}
		return http.StatusServiceUnavailable
	}
	s := l.service(search, faces)
	now := newestCapture
	s.now = func() time.Time { return now }
	sweep(s)

	hang.Store(true)
	now = now.Add(serviceRest + time.Second)
	l.add("new", 0)
	done := make(chan struct{})
	go func() {
		s.round(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the round waits for the service that is down")
	}
	close(release)
	s.retries.Wait()
	if l.faceProgress().Scanned != 1 {
		t.Errorf("faces: %+v", l.faceProgress())
	}
}

func TestRunLooksAgainWhenWokenAndStopsWithItsContext(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	s := l.service(search, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()

	l.add("late", 3)
	deadline := time.After(10 * time.Second)
	for l.searchProgress().Scanned != 1 {
		s.Wake()
		select {
		case <-deadline:
			t.Fatal("waking it did nothing")
		case <-time.After(10 * time.Millisecond):
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run does not end")
	}
}

func TestAPhotoTheCommandLineMovedAwayLeavesMemoryAtTheNextRound(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	l.add("a", 0)
	l.add("b", 1)
	faces.found[0] = oneFace(lookOf(1, 0))
	faces.found[1] = oneFace(lookOf(2, 0))
	s := l.service(search, faces)
	sweep(s)

	// Another process tells this one nothing.
	l.store.OnForget(func(string) {})
	l.forget("a")
	sweep(s)

	if s.vectors.len() != 1 || s.people.len() != 1 {
		t.Errorf("memory holds %d vectors and %d faces", s.vectors.len(), s.people.len())
	}
	memoryMatchesTheDatabase(t, s)
}

func TestVectorsOfAnotherModelNeverEnterTheIndex(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	l.add("a", 0)
	l.add("b", 1)
	for _, key := range []string{"a", "b"} {
		stale := asBytes(quantized(subject(1)))
		_, err := l.store.SaveSearchScans("older-model 512px 70",
			[]store.PictureScan{{MediaKey: key, Readable: true, Vector: stale}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}
	// The second picture cannot be looked at now, so its old vector is all there is of it.
	if err := os.Remove(l.dir + "/b.jpg"); err != nil {
		t.Fatal(err)
	}
	s := l.service(search, nil)

	found, err := s.Search(context.Background(), "anything", store.Where{})
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Items) != 0 || found.Indexed != 0 || found.Library != 2 {
		t.Fatalf("another model's vectors were searched: %+v", found)
	}

	sweep(s)

	if s.vectors.len() != 1 || s.vectors.keys[0] != "a" {
		t.Errorf("the index holds %v", s.vectors.keys)
	}
}

func TestStoredFacesOfAnotherModelStopTheLookingAndSaySo(t *testing.T) {
	l := newLibrary(t)
	faces := newFakeFaces(t)
	l.add("old", 0)
	faces.found[0] = oneFace(lookOf(1, 0))
	sweep(l.service(nil, faces))

	l.add("new", 1)
	other := l.service(nil, faces, func(o *Options) { o.Faces.Model = "antelopev2" })
	sweep(other)

	if got := faces.askedAbout(); !slices.Equal(got, []int{0}) {
		t.Errorf("pictures were shown to the new model: %v", got)
	}
	status, err := other.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !status.Faces.OtherModel || !strings.Contains(status.Faces.Problem, "antelopev2") {
		t.Errorf("status: %+v", status.Faces)
	}

	if err := other.DeleteFaces(false); err != nil {
		t.Fatal(err)
	}
	sweep(other)
	if got := faces.askedAbout(); !slices.Equal(got, []int{0, 0, 1}) {
		t.Errorf("after deleting, it starts over: %v", got)
	}
}

func TestNothingIsLoggedThatNamesAPictureAServiceOrAKey(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	l := newLibrary(t)
	l.add("secretfilename", 0)
	if err := os.Remove(l.dir + "/secretfilename.jpg"); err != nil {
		t.Fatal(err)
	}
	l.add("fine", 1)
	s := l.service(newFakeSearch(t), nil, func(o *Options) {
		o.Faces = config.Faces{URL: "http://user:hunter2@127.0.0.1:1", Model: "buffalo_l"}
		o.Search.APIKey = "sk-secret"
	})

	sweep(s)

	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	said := logged.String() + status.Faces.Problem
	if !strings.Contains(said, "could not be opened") || !strings.Contains(said, "face service did not answer") {
		t.Fatalf("the log says too little to test: %q", said)
	}
	for _, private := range []string{"secretfilename", "hunter2", "sk-secret", "127.0.0.1:1/predict"} {
		if strings.Contains(said, private) {
			t.Errorf("%q is in %q", private, said)
		}
	}
}

func TestOnlyAPictureThatWasRefusedIsBlamed(t *testing.T) {
	for status, want := range map[int]verdict{
		http.StatusBadRequest: requestRefused, http.StatusUnprocessableEntity: requestRefused,
		http.StatusUnauthorized: serviceAtFault, http.StatusForbidden: serviceAtFault, http.StatusNotFound: serviceAtFault,
		http.StatusMethodNotAllowed: serviceAtFault, http.StatusTooManyRequests: serviceAtFault,
		http.StatusRequestTimeout: faultUnclear, http.StatusRequestEntityTooLarge: faultUnclear,
		http.StatusUnsupportedMediaType: faultUnclear, http.StatusInternalServerError: faultUnclear,
		http.StatusBadGateway: faultUnclear, http.StatusFound: faultUnclear,
	} {
		if got := judge(&serviceError{status: status}); got != want {
			t.Errorf("HTTP %d: verdict %d, not %d", status, got, want)
		}
	}
}

func TestAPictureTooLargeForAServiceStaysWaiting(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	const tooLarge = 2
	for shade := range 4 {
		l.add("item"+number(int64(shade)), shade)
	}
	search.refuse = func(shades []int) int {
		if slices.Contains(shades, tooLarge) {
			return http.StatusRequestEntityTooLarge
		}
		return 0
	}
	faces.refuse = func(shade int) int {
		if shade == tooLarge {
			return http.StatusUnsupportedMediaType
		}
		return 0
	}
	s := l.service(search, faces)

	sweep(s)

	want := store.ScanProgress{Library: 4, Scanned: 3}
	if progress := l.searchProgress(); progress != want {
		t.Errorf("search: %+v", progress)
	}
	if progress := l.faceProgress(); progress != want {
		t.Errorf("faces: %+v", progress)
	}
}
