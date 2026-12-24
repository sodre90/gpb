package recognition

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpb/internal/pictures"
	"gpb/internal/store"
)

// numbered backs up count pictures, newest first, the shade of each its number, every one with a
// face of somebody else.
func numbered(l *library, faces *fakeFaces, count int) {
	l.t.Helper()
	for shade := range count {
		l.add("item"+number(int64(shade)), shade)
		faces.found[shade] = oneFace(lookOf(shade%90+1, 0))
	}
}

func times(asked []int, shade int) (count int) {
	for _, one := range asked {
		if one == shade {
			count++
		}
	}
	return count
}

func problems(t *testing.T, s *Service) (search, faces string) {
	t.Helper()
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	return status.Search.Problem, status.Faces.Problem
}

// failsEveryPhotograph answers the test picture and nothing else.
func failsEveryPhotograph(search *fakeSearch, faces *fakeFaces) {
	search.refuse = func(shades []int) int {
		if slices.Equal(shades, []int{noSuchShade}) {
			return 0
		}
		return http.StatusInternalServerError
	}
	faces.refuse = func(shade int) int {
		if shade == noSuchShade {
			return 0
		}
		return http.StatusInternalServerError
	}
}

func TestTwentyPicturesFailedInARowPutAServiceDown(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 60)
	failsEveryPhotograph(search, faces)
	s := l.service(search, faces)

	sweep(s)

	searchProblem, faceProblem := problems(t, s)
	for name, problem := range map[string]string{"search": searchProblem, "face": faceProblem} {
		if !strings.Contains(problem, "answers the test picture but has failed 20 pictures in a row") {
			t.Errorf("%s: %q", name, problem)
		}
	}
	// Four may be on their way when the twentieth comes back.
	if asked := len(faces.askedAbout()); asked < failuresInARow || asked > failuresInARow+requestsAtOnce {
		t.Errorf("%d photographs were sent for faces", asked)
	}
	if l.searchProgress().Scanned != 0 || l.faceProgress().Scanned != 0 {
		t.Errorf("something was recorded: %+v %+v", l.searchProgress(), l.faceProgress())
	}
}

func TestAPictureThatSucceedsStartsTheCountOfFailuresAgain(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 100)
	fails := func(shade int) bool { return shade >= 0 && shade%4 == 0 }
	search.refuse = func(shades []int) int {
		if slices.ContainsFunc(shades, fails) {
			return http.StatusInternalServerError
		}
		return 0
	}
	faces.refuse = func(shade int) int {
		if fails(shade) {
			return http.StatusInternalServerError
		}
		return 0
	}
	s := l.service(search, faces)

	sweep(s)

	if searchProblem, faceProblem := problems(t, s); searchProblem != "" || faceProblem != "" {
		t.Errorf("%q %q", searchProblem, faceProblem)
	}
	want := store.ScanProgress{Library: 100, Scanned: 75}
	if l.searchProgress() != want || l.faceProgress() != want {
		t.Errorf("search %+v, faces %+v", l.searchProgress(), l.faceProgress())
	}
}

// A library that has been looked at but for a few pictures that always fail has no successes left
// to start the count again.
func TestFailuresOfEarlierRoundsAreNotCounted(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 5)
	failsEveryPhotograph(search, faces)
	s := l.service(search, faces)

	for range 5 {
		sweep(s)
	}

	if searchProblem, faceProblem := problems(t, s); searchProblem != "" || faceProblem != "" {
		t.Errorf("%q %q", searchProblem, faceProblem)
	}
	if asked := len(faces.askedAbout()); asked != 25 {
		t.Errorf("%d photographs were sent for faces in five rounds", asked)
	}
}

func TestAServiceThatStopsWorkingIsTestedBeforeItsRequestIsTakenApart(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 4)
	var tested atomic.Bool
	search.refuse = func([]int) int {
		if tested.CompareAndSwap(false, true) {
			return 0
		}
		return http.StatusInternalServerError
	}
	s := l.service(search, nil)

	sweep(s)

	sizes := []int{}
	for _, request := range search.requests {
		sizes = append(sizes, len(request))
	}
	if !slices.Equal(sizes, []int{1, 4, 1}) {
		t.Errorf("requests of these sizes: %v", sizes)
	}
}

func TestATestPictureIsNotWaitedForAsLongAsAPhotograph(t *testing.T) {
	for name, hanging := range map[string]func(*testing.T, *library, func()) *Service{
		"search": func(t *testing.T, l *library, hang func()) *Service {
			search := newFakeSearch(t)
			search.meet = func([]int) { hang() }
			return l.service(search, nil)
		},
		"faces": func(t *testing.T, l *library, hang func()) *Service {
			faces := newFakeFaces(t)
			faces.meet = func(int) { hang() }
			return l.service(nil, faces)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLibrary(t)
			l.add("item", 0)
			release := make(chan struct{})
			s := hanging(t, l, func() {
				select {
				case <-release:
				case <-time.After(3 * time.Second):
				}
			})
			defer close(release)
			s.testTimeout = 100 * time.Millisecond
			started := time.Now()

			sweep(s)

			if took := time.Since(started); took > 2*time.Second {
				t.Errorf("the round took %v", took)
			}
			if search, faces := problems(t, s); !strings.Contains(search+faces, "did not answer") {
				t.Errorf("problems %q %q", search, faces)
			}
		})
	}
}

func everyItemHasOneFace(t *testing.T, l *library, count int) {
	t.Helper()
	if want := (store.ScanProgress{Library: count, Scanned: count}); l.faceProgress() != want {
		t.Errorf("faces: %+v", l.faceProgress())
	}
	stored := l.facesNow()
	if len(stored) != count {
		t.Errorf("%d items have faces, not %d", len(stored), count)
	}
	for key, faces := range stored {
		if len(faces) != 1 {
			t.Errorf("%s holds %d faces", key, len(faces))
		}
	}
}

func once(do func()) func(int) {
	var done atomic.Bool
	return func(shade int) {
		if shade == 20 && done.CompareAndSwap(false, true) {
			do()
		}
	}
}

func TestDeletingFaceDataInTheMiddleOfARoundStartsItsWalkAgain(t *testing.T) {
	l := newLibrary(t)
	faces := newFakeFaces(t)
	numbered(l, faces, 40)
	s := l.service(nil, faces)
	faces.meet = once(func() {
		if err := s.DeleteFaces(false); err != nil {
			t.Error(err)
		}
	})

	sweep(s)

	everyItemHasOneFace(t, l, 40)
	memoryMatchesTheDatabase(t, s)
}

func TestStartingToLookForFacesAgainTakesEffectInTheMiddleOfARound(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 40)
	s := l.service(search, faces)
	if err := s.DeleteFaces(true); err != nil {
		t.Fatal(err)
	}
	var started atomic.Bool
	search.meet = func(shades []int) {
		if slices.Contains(shades, 0) && started.CompareAndSwap(false, true) {
			if err := s.StartFaceScanning(); err != nil {
				t.Error(err)
			}
		}
	}

	sweep(s)

	everyItemHasOneFace(t, l, 40)
	if len(faces.asked) == 0 || faces.asked[0] != noSuchShade {
		t.Error("the face service was sent a photograph before it was tested")
	}
}

func TestDeletingAnotherModelsFacesInTheMiddleOfARoundStartsTheLookingForThem(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 4)
	sweep(l.service(nil, faces, func(options *Options) { options.Faces.Model = "antelope" }))
	for shade := 4; shade < 40; shade++ {
		l.add("item"+number(int64(shade)), shade)
		faces.found[shade] = oneFace(lookOf(shade+1, 0))
	}
	s := l.service(search, faces)
	var deleted atomic.Bool
	search.meet = func(shades []int) {
		if slices.Contains(shades, 20) && deleted.CompareAndSwap(false, true) {
			if err := s.DeleteFaces(false); err != nil {
				t.Error(err)
			}
		}
	}

	sweep(s)

	everyItemHasOneFace(t, l, 40)
}

// signedOut is Google until somebody signs in.
type signedOut struct {
	signedIn atomic.Bool
	picture  []byte
}

func (g *signedOut) Rendition(_ context.Context, _ string, _ int, w io.Writer) (int64, error) {
	if !g.signedIn.Load() {
		return 0, pictures.ErrNotNow
	}
	written, err := w.Write(g.picture)
	return int64(written), err
}

func TestWhatWaitedForGoogleIsTakenUpAsSoonAsARunHasFinished(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	google := &signedOut{picture: flatJPEG(t, 7, 64, 48)}
	l.add("heic", 0, onlyAtGoogle)
	for shade := 1; shade < 40; shade++ {
		l.add("item"+number(int64(shade)), shade)
	}
	s := l.service(search, nil, func(options *Options) { options.SweepRenditions = google })
	var finished atomic.Bool
	search.meet = func(shades []int) {
		if slices.Contains(shades, 20) && finished.CompareAndSwap(false, true) {
			google.signedIn.Store(true)
			s.Wake()
		}
	}

	sweep(s)

	if want := (store.ScanProgress{Library: 40, Scanned: 40}); l.searchProgress() != want {
		t.Errorf("search: %+v", l.searchProgress())
	}
}

func TestWakingDoesNotHaveWhatFailedTriedAgainInTheSameRound(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 40)
	const fails, missing = 0, 1
	gone := filepath.Join(l.dir, "item1.jpg")
	contents, err := os.ReadFile(gone)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	faces.refuse = func(shade int) int {
		if shade == fails {
			return http.StatusInternalServerError
		}
		return 0
	}
	search.refuse = func(shades []int) int {
		if slices.Contains(shades, fails) {
			return http.StatusInternalServerError
		}
		return 0
	}
	s := l.service(search, faces)
	var restored sync.Once
	faces.meet = func(shade int) {
		// From the second batch on, by which time the first has been dealt with.
		if shade >= batchSize {
			restored.Do(func() {
				if err := os.WriteFile(gone, contents, 0o600); err != nil {
					t.Error(err)
				}
			})
			s.Wake()
		}
	}

	sweep(s)

	if asked := times(faces.askedAbout(), fails); asked != 1 {
		t.Errorf("the picture that fails was sent for faces %d times", asked)
	}
	alone := 0
	for _, request := range search.requests {
		if slices.Equal(request, []int{fails}) {
			alone++
		}
	}
	if alone != 1 {
		t.Errorf("the picture that fails was sent to search on its own %d times", alone)
	}
	if asked := times(faces.askedAbout(), missing); asked != 0 {
		t.Errorf("the file that could not be opened was taken up again")
	}
	if want := (store.ScanProgress{Library: 40, Scanned: 38}); l.faceProgress() != want {
		t.Errorf("faces: %+v", l.faceProgress())
	}
}

func TestAWalkThatStartsAgainGetsPastAWholeBatchItHasGivenUpOn(t *testing.T) {
	l := newLibrary(t)
	faces := newFakeFaces(t)
	numbered(l, faces, 64)
	for shade := range batchSize {
		if err := os.Remove(filepath.Join(l.dir, "item"+number(int64(shade))+".jpg")); err != nil {
			t.Fatal(err)
		}
	}
	s := l.service(nil, faces)
	faces.meet = once(s.Wake)

	sweep(s)

	if want := (store.ScanProgress{Library: 64, Scanned: 48}); l.faceProgress() != want {
		t.Errorf("faces: %+v", l.faceProgress())
	}
}

func TestAServiceThatComesBackDoesNotTakeTheWalkBackToWhereItFailed(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	numbered(l, faces, 64)
	// The newest picture knocks the search service over: its next test fails, the one after does not.
	var knockedOver atomic.Bool
	search.refuse = func(shades []int) int {
		switch {
		case slices.Contains(shades, 0):
			knockedOver.Store(true)
			return http.StatusInternalServerError
		case slices.Contains(shades, noSuchShade) && knockedOver.Swap(false):
			return http.StatusInternalServerError
		}
		return 0
	}
	// The faces keep the walk going for long enough for search to be tried again during it.
	faces.meet = func(int) { time.Sleep(20 * time.Millisecond) }
	s := l.service(search, faces)
	s.serviceRest = 0

	sweep(s)

	if asked := times(search.askedAbout(), 0); asked != 1 {
		t.Errorf("the picture that knocked it over was sent %d times", asked)
	}
	// Twelve were on their way when it fell over; the walk goes on to show it more.
	if scanned := l.searchProgress().Scanned; scanned <= 12 {
		t.Errorf("search looked at %d pictures in all", scanned)
	}
}
