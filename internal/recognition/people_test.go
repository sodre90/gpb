package recognition

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gpb/internal/store"
)

// shown backs up one picture per key, each its own shade, holding the face given for it.
func shown(l *library, faces *fakeFaces, keys []string, look func(i int) []float64) {
	l.t.Helper()
	for i, key := range keys {
		shade := l.added
		l.add(key, shade)
		faces.found[shade] = oneFace(look(i))
	}
}

func sightingsOf(who, first int) func(int) []float64 {
	return func(i int) []float64 { return lookOf(who, first+i) }
}

func (l *library) facesOf(t *testing.T) (*Service, *fakeFaces) {
	t.Helper()
	faces := newFakeFaces(t)
	return l.service(nil, faces), faces
}

func TestThreeSightingsMakeAPersonAndTwoDoNot(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"a", "b"}, sightingsOf(1, 0))
	sweep(s)
	if people := l.people(); len(people) != 0 {
		t.Fatalf("two faces made %+v", people)
	}

	shown(l, faces, []string{"c", "d"}, sightingsOf(1, 2))
	shown(l, faces, []string{"stranger"}, sightingsOf(2, 4))
	sweep(s)

	people := l.people()
	if len(people) != 1 || people[0].Photos != 4 {
		t.Fatalf("people: %+v", people)
	}
	for _, key := range []string{"a", "b", "c", "d"} {
		if l.personIn(key) != people[0].ID {
			t.Errorf("%s is not in the person", key)
		}
	}
	if l.personIn("stranger") != 0 {
		t.Error("the stranger joined")
	}
	memoryMatchesTheDatabase(t, s)
}

func TestThreeCopiesOfOneFileMakeNoPerson(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	faces.found[0] = oneFace(lookOf(1, 0))
	for _, key := range []string{"original", "second", "third"} {
		l.add(key, 0, copyOf("the-same-file"))
	}
	sweep(s)

	if people := l.people(); len(people) != 0 {
		t.Fatalf("copies of one file made %+v", people)
	}

	// Two other photographs of the same face: now there are three pictures.
	faces.found[1] = oneFace(lookOf(1, 1))
	faces.found[2] = oneFace(lookOf(1, 2))
	l.add("another", 1)
	l.add("yet another", 2)
	sweep(s)

	people := l.people()
	if len(people) != 1 || people[0].Photos != 5 {
		t.Fatalf("three pictures in five files: %+v", people)
	}
	memoryMatchesTheDatabase(t, s)
}

func TestACopyFoundLaterGoesWhereTheOriginalWent(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	for i, key := range []string{"a", "b", "c"} {
		faces.found[i] = oneFace(lookOf(1, i))
		l.add(key, i, copyOf("sha-of-"+key))
	}
	sweep(s)
	l.add("copy of a", 0, copyOf("sha-of-a"))
	sweep(s)

	if people := l.people(); len(people) != 1 || people[0].Photos != 4 || l.personIn("copy of a") != l.personIn("a") {
		t.Fatalf("people: %+v", people)
	}
}

func TestTwoFacesInOnePictureAreTwoPeople(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"a", "b", "c"}, sightingsOf(1, 0))
	sweep(s)

	twins := []shownFace{
		{box: store.Box{X0: 0.1, Y0: 0.1, X1: 0.3, Y1: 0.3}, score: 0.9, vector: lookOf(1, 3)},
		{box: store.Box{X0: 0.4, Y0: 0.1, X1: 0.9, Y1: 0.9}, score: 0.8, vector: lookOf(1, 4)},
	}
	faces.found[3] = twins
	l.add("twins", 3)
	sweep(s)

	person := l.people()[0].ID
	for _, face := range l.facesNow()["twins"] {
		isBigger := face.Box.X1 > 0.5
		if (face.Person == person) != isBigger {
			t.Errorf("the bigger face is the one that joins: %+v", face)
		}
	}
	memoryMatchesTheDatabase(t, s)
}

// removedFrom is a person seen four times, and two sightings of a look-alike that the person's
// faces pulled in: closer to each other than to the person, though close enough to join.
func removedFrom(t *testing.T) (*library, *Service, *fakeFaces, int64) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"p1", "p2", "p3", "p4"}, sightingsOf(1, 0))
	shown(l, faces, []string{"x1", "x2"}, func(i int) []float64 { return lookAlikeOf(1, 4+i) })
	sweep(s)

	people := l.people()
	if len(people) != 1 || people[0].Photos != 6 {
		t.Fatalf("set up: %+v", people)
	}
	return l, s, faces, people[0].ID
}

// lookAlikeOf is somebody else who is 0.67 similar to who, and 0.9 to their own other sightings.
func lookAlikeOf(who, sighting int) []float64 {
	return along(faceWidth, map[int]float64{who: 0.5, 90: 0.4, 100 + sighting: 0.1})
}

func TestARemovedFaceDoesNotGoBackAndItsLookAlikesDoNotEither(t *testing.T) {
	l, s, faces, person := removedFrom(t)

	if err := s.RemovePhotos(person, []string{"x1", "x2"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"x1", "x2"} {
		if l.personIn(key) == person {
			t.Fatalf("%s went straight back", key)
		}
	}

	shown(l, faces, []string{"x3", "x4"}, func(i int) []float64 { return lookAlikeOf(1, 6+i) })
	sweep(s)

	for _, key := range []string{"x1", "x2", "x3", "x4"} {
		if l.personIn(key) == person {
			t.Errorf("%s joined the person its like was taken out of", key)
		}
	}
	if other := l.personIn("x3"); other == 0 || other != l.personIn("x1") || other != l.personIn("x4") {
		t.Error("the look-alikes make a person of their own")
	}
	for _, key := range []string{"p1", "p2", "p3", "p4"} {
		if l.personIn(key) != person {
			t.Errorf("%s left the person", key)
		}
	}
	memoryMatchesTheDatabase(t, s)
}

func TestOneRemovedFaceWaitsAloneWhileItsNeighbourStays(t *testing.T) {
	l, s, faces, person := removedFrom(t)

	if err := s.RemovePhotos(person, []string{"x1"}); err != nil {
		t.Fatal(err)
	}
	if l.personIn("x1") != 0 || l.personIn("x2") != person {
		t.Fatal("only the face taken out leaves")
	}

	// As near to the face that stayed as to the one taken out: it is kept out.
	shown(l, faces, []string{"x3"}, func(int) []float64 { return lookAlikeOf(1, 6) })
	sweep(s)
	if l.personIn("x3") == person {
		t.Error("the new look-alike joined")
	}
	memoryMatchesTheDatabase(t, s)
}

func TestRemovingEveryPhotoDeletesThePerson(t *testing.T) {
	l, s, _, person := removedFrom(t)

	if err := s.RemovePhotos(person, []string{"p1", "p2", "p3", "p4", "x1", "x2"}); err != nil {
		t.Fatal(err)
	}
	for _, other := range l.people() {
		if other.ID == person {
			t.Error("a person with no photos is left")
		}
	}
	memoryMatchesTheDatabase(t, s)
}

func twoPeople(t *testing.T) (l *library, s *Service, faces *fakeFaces, first, second int64) {
	l = newLibrary(t)
	s, faces = l.facesOf(t)
	shown(l, faces, []string{"a1", "a2", "a3"}, sightingsOf(1, 0))
	shown(l, faces, []string{"b1", "b2", "b3"}, sightingsOf(2, 3))
	sweep(s)
	return l, s, faces, l.personIn("a1"), l.personIn("b1")
}

func TestAMergeWhileASaveIsOnItsWayIsFollowed(t *testing.T) {
	l, s, faces, first, second := twoPeople(t)
	shown(l, faces, []string{"b4"}, sightingsOf(2, 6))
	var once sync.Once
	faces.meet = func(shade int) {
		if shade != noSuchShade {
			once.Do(func() {
				if _, err := s.Merge(first, second); err != nil {
					t.Error(err)
				}
			})
		}
	}

	sweep(s)

	people := l.people()
	if len(people) != 1 || people[0].ID != first || people[0].Photos != 7 {
		t.Fatalf("people: %+v", people)
	}
	memoryMatchesTheDatabase(t, s)
}

func TestAMergeAskedForDuringASaveWaitsItsTurn(t *testing.T) {
	l, s, faces, first, second := twoPeople(t)
	shown(l, faces, []string{"b4"}, sightingsOf(2, 6))
	merged := make(chan struct{})
	var mergeErr error
	var once sync.Once
	s.afterSave = func() {
		once.Do(func() {
			go func() {
				defer close(merged)
				_, mergeErr = s.Merge(first, second)
			}()
			select {
			case <-merged:
				t.Error("the merge went ahead in the middle of a save")
			case <-time.After(200 * time.Millisecond):
			}
		})
	}

	sweep(s)

	<-merged
	if mergeErr != nil {
		t.Fatal(mergeErr)
	}
	if people := l.people(); len(people) != 1 || people[0].Photos != 7 {
		t.Fatalf("people: %+v", people)
	}
	memoryMatchesTheDatabase(t, s)
}

func TestMergingKeepsTheNameThereIs(t *testing.T) {
	l, s, _, first, second := twoPeople(t)
	name := "  Somebody  "
	if person, err := s.UpdatePerson(second, PersonChange{Name: &name}); err != nil || person.Name != "Somebody" {
		t.Fatalf("renaming: %+v, %v", person, err)
	}

	merged, err := s.Merge(first, second)

	if err != nil || merged.ID != first || merged.Name != "Somebody" || merged.Photos != 6 {
		t.Fatalf("merged: %+v, %v", merged, err)
	}
	if len(l.people()) != 1 {
		t.Error("the other one is still there")
	}
	memoryMatchesTheDatabase(t, s)
}

func TestNamesAreTrimmedBoundedAndCanBeTakenAway(t *testing.T) {
	_, s, _, first, _ := twoPeople(t)
	long := strings.Repeat("é", nameLimit+1)
	if _, err := s.UpdatePerson(first, PersonChange{Name: &long}); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("a long name: %v", err)
	}
	exactly := strings.Repeat("é", nameLimit)
	if _, err := s.UpdatePerson(first, PersonChange{Name: &exactly}); err != nil {
		t.Errorf("a name at the limit: %v", err)
	}
	blank, hidden := "  ", true
	person, err := s.UpdatePerson(first, PersonChange{Name: &blank, Hidden: &hidden})
	if err != nil || person.Name != "" || !person.Hidden {
		t.Errorf("clearing and hiding: %+v, %v", person, err)
	}
	if visible, _ := s.People(false); len(visible) != 1 {
		t.Errorf("visible: %+v", visible)
	}
}

func TestAnUnknownPersonIsAnError(t *testing.T) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	l.add("a", 0)
	s := l.service(search, faces)
	sweep(s)
	const nobody = 999

	name := "x"
	_, searched := s.Search(context.Background(), "a dog", store.Where{Person: nobody})
	_, updated := s.UpdatePerson(nobody, PersonChange{Name: &name})
	_, merged := s.Merge(nobody, nobody+1)
	_, read := s.Person(nobody)
	_, cover := s.Cover(context.Background(), nobody)
	for operation, err := range map[string]error{"search": searched, "update": updated, "merge": merged,
		"read": read, "cover": cover, "remove": s.RemovePhotos(nobody, []string{"a"}), "keep apart": s.KeepApart(nobody, nobody+1)} {
		if !errors.Is(err, ErrNoSuchPerson) {
			t.Errorf("%s: %v", operation, err)
		}
	}
	if len(search.phrases) != 0 {
		t.Error("the service was asked about a search for nobody")
	}
}

func TestDeletingAllFaceDataStaysDeletedAfterARestart(t *testing.T) {
	l, s, faces, _, _ := twoPeople(t)
	erased := 0
	s.erased = func() { erased++ }

	if err := s.DeleteFaces(true); err != nil {
		t.Fatal(err)
	}
	if len(l.people()) != 0 || len(l.facesNow()) != 0 || s.people.len() != 0 || erased != 1 {
		t.Fatalf("something is left: %d people, %d in memory, erased told %d times", len(l.people()), s.people.len(), erased)
	}

	l.restart()
	asked := len(faces.asked)
	s = l.service(nil, faces)
	sweep(s)

	if len(faces.asked) != asked || len(l.people()) != 0 || len(l.facesNow()) != 0 {
		t.Fatalf("faces came back after a restart: %d more requests", len(faces.asked)-asked)
	}
	status, err := s.Status()
	if err != nil || !status.Faces.Stopped || status.HasPeople {
		t.Errorf("status: %+v, %v", status.Faces, err)
	}

	if err := s.StartFaceScanning(); err != nil {
		t.Fatal(err)
	}
	sweep(s)
	if people := l.people(); len(people) != 2 {
		t.Errorf("after starting again: %+v", people)
	}
}

func TestDeletingWithoutStoppingStartsOver(t *testing.T) {
	l, s, _, _, _ := twoPeople(t)

	if err := s.DeleteFaces(false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.wake:
	default:
		t.Error("the sweep was not woken")
	}
	sweep(s)

	if people := l.people(); len(people) != 2 {
		t.Errorf("people: %+v", people)
	}
	memoryMatchesTheDatabase(t, s)
}

func TestFacesDeletedWhileAPictureIsLookedAtAreNotStored(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"a"}, sightingsOf(1, 0))
	var once sync.Once
	faces.meet = func(shade int) {
		if shade != noSuchShade {
			once.Do(func() {
				if err := s.DeleteFaces(true); err != nil {
					t.Error(err)
				}
			})
		}
	}

	sweep(s)

	if len(l.facesNow()) != 0 || s.people.len() != 0 || l.faceProgress().Scanned != 0 {
		t.Error("faces looked at before the deletion were stored after it")
	}
}

func TestMemoryStaysAsItWasWhenASaveFails(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"a", "b", "c", "d"}, sightingsOf(1, 0))
	l.breakWrites(`BEFORE INSERT ON faces WHEN NEW.media_key = 'd'`)

	sweep(s)

	if len(l.facesNow()) != 0 || s.people.len() != 0 {
		t.Fatalf("%d faces stored, %d in memory", len(l.facesNow()), s.people.len())
	}
	memoryMatchesTheDatabase(t, s)

	l.mendWrites()
	sweep(s)
	if people := l.people(); len(people) != 1 || people[0].Photos != 4 {
		t.Errorf("after mending: %+v", people)
	}
	memoryMatchesTheDatabase(t, s)
}

func TestMemoryStaysAsItWasWhenAPeopleOperationFails(t *testing.T) {
	for name, operation := range map[string]struct {
		trigger string
		run     func(s *Service, first, second int64) error
	}{
		"remove photos": {`BEFORE UPDATE ON faces WHEN OLD.media_key = 'a2'`,
			func(s *Service, first, _ int64) error { return s.RemovePhotos(first, []string{"a1", "a2"}) }},
		"merge": {`BEFORE DELETE ON people`,
			func(s *Service, first, second int64) error { _, err := s.Merge(first, second); return err }},
		"delete all": {`BEFORE DELETE ON people`,
			func(s *Service, _, _ int64) error { return s.DeleteFaces(true) }},
	} {
		t.Run(name, func(t *testing.T) {
			l, s, _, first, second := twoPeople(t)
			l.breakWrites(operation.trigger)

			if err := operation.run(s, first, second); err == nil {
				t.Fatal("the database refused and no error came back")
			}

			if s.people.len() != 6 || len(s.people.members) != 2 {
				t.Errorf("memory changed: %d faces, %v", s.people.len(), s.people.members)
			}
			memoryMatchesTheDatabase(t, s)
		})
	}
}

// seeded is a person the store is given directly, with one face on each of the keys.
func (l *library) seeded(t *testing.T, vector []float64, keys ...string) int64 {
	t.Helper()
	var person int64
	err := l.store.EditFaces(func(edit *store.FaceEdit) error {
		var err error
		if person, err = edit.NewPerson(); err != nil {
			return err
		}
		for _, key := range keys {
			face := store.Face{MediaKey: key, Person: person, Box: store.Box{X1: 1, Y1: 1}, Score: 0.9,
				Vector: asBytes(quantized(vector))}
			if _, err := edit.AddFace(face); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return person
}

func suggestedPairs(t *testing.T, s *Service) []store.PersonPair {
	t.Helper()
	suggestions, err := s.Suggestions()
	if err != nil {
		t.Fatal(err)
	}
	var pairs []store.PersonPair
	for _, suggestion := range suggestions {
		pairs = append(pairs, store.PairOf(suggestion.A.ID, suggestion.B.ID))
	}
	return pairs
}

func TestSuggestionsArePeopleWhoLookAlikeAndCouldBeOne(t *testing.T) {
	l := newLibrary(t)
	s, _ := l.facesOf(t)
	for i, key := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		l.add(key, i)
	}
	alike := func(own float64) []float64 {
		return along(faceWidth, map[int]float64{1: own, 2 + int(own*100): 1 - own})
	}
	one := l.seeded(t, alike(0.90), "a")
	two := l.seeded(t, alike(0.80), "b")
	three := l.seeded(t, alike(0.70), "c")
	l.seeded(t, lookOf(50, 0), "d")
	// Somebody who is in one photograph with the first cannot be that same person.
	beside := l.seeded(t, alike(0.95), "a", "e")

	// Nearest first: 0.87, 0.85, 0.82, 0.79 and 0.75 similar.
	want := []store.PersonPair{store.PairOf(two, beside), store.PairOf(one, two), store.PairOf(three, beside),
		store.PairOf(one, three), store.PairOf(two, three)}
	if got := suggestedPairs(t, s); !slices.Equal(got, want) {
		t.Errorf("suggested %v, not %v", got, want)
	}

	if err := s.KeepApart(one, two); err != nil {
		t.Fatal(err)
	}
	hidden := true
	if _, err := s.UpdatePerson(three, PersonChange{Hidden: &hidden}); err != nil {
		t.Fatal(err)
	}
	if got := suggestedPairs(t, s); !slices.Equal(got, []store.PersonPair{store.PairOf(two, beside)}) {
		t.Errorf("after keeping apart and hiding: %v", got)
	}

	if _, err := s.Merge(two, beside); err != nil {
		t.Fatal(err)
	}
	if got := suggestedPairs(t, s); len(got) != 0 {
		t.Errorf("after merging: %v", got)
	}
}

func TestACoverIsCutOnceAndKept(t *testing.T) {
	l, s, _, first, _ := twoPeople(t)

	cover, err := s.Cover(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	picture, err := jpeg.Decode(bytes.NewReader(cover.JPEG))
	if err != nil || picture.Bounds().Dx() > coverEdge || picture.Bounds().Dx() != picture.Bounds().Dy() {
		t.Fatalf("the cover: %v, %v", picture.Bounds(), err)
	}
	for _, key := range []string{"a1", "a2", "a3"} {
		if err := os.Remove(l.dir + "/" + key + ".jpg"); err != nil {
			t.Fatal(err)
		}
	}
	again, err := s.Cover(context.Background(), first)
	if err != nil || again.Face != cover.Face || !bytes.Equal(again.JPEG, cover.JPEG) {
		t.Errorf("the second time: %v", err)
	}
}

func TestACoverCutFromAFaceThatIsTakenOutGoesWithIt(t *testing.T) {
	l, s, _, first, _ := twoPeople(t)
	cover, err := s.Cover(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	var itsPhoto string
	for key, faces := range l.facesNow() {
		if faces[0].ID == cover.Face {
			itsPhoto = key
		}
	}

	if err := s.RemovePhotos(first, []string{itsPhoto}); err != nil {
		t.Fatal(err)
	}

	if _, _, made, err := l.store.Cover(first); err != nil || made {
		t.Errorf("the face that is not theirs still stands for them: %v, %v", made, err)
	}
	next, err := s.Cover(context.Background(), first)
	if err != nil || next.Face == cover.Face {
		t.Errorf("the next cover: face %d, %v", next.Face, err)
	}
}

func TestACoverThatCannotBeCutSaysSo(t *testing.T) {
	l, s, _, first, _ := twoPeople(t)
	for _, key := range []string{"a1", "a2", "a3"} {
		if err := os.Remove(l.dir + "/" + key + ".jpg"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Cover(context.Background(), first); !errors.Is(err, ErrNoCover) {
		t.Errorf("got %v", err)
	}
}

func TestAFaceStaysOutOfEveryoneItWasTakenOutOf(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	member := func(who int) func(int) []float64 {
		return func(i int) []float64 { return along(faceWidth, map[int]float64{who: 0.95, 100*who + i: 0.05}) }
	}
	shown(l, faces, []string{"a1", "a2", "a3"}, member(1))
	shown(l, faces, []string{"b1", "b2", "b3"}, member(2))
	sweep(s)
	// A face like both of them, and more like the first.
	shown(l, faces, []string{"f"}, func(int) []float64 { return along(faceWidth, map[int]float64{1: 0.55, 2: 0.45}) })
	sweep(s)
	first, second := l.personIn("a1"), l.personIn("b1")
	if first == 0 || second == 0 || first == second || l.personIn("f") != first {
		t.Fatalf("people %d and %d, the face in %d", first, second, l.personIn("f"))
	}
	keptOutOf := func(key string) []int64 {
		t.Helper()
		people := l.facesNow()[key][0].NotPeople
		slices.Sort(people)
		return people
	}

	if err := s.RemovePhotos(first, []string{"f"}); err != nil {
		t.Fatal(err)
	}
	if l.personIn("f") != second || !slices.Equal(keptOutOf("f"), []int64{first}) {
		t.Fatalf("taken out of the first, the face is in %d and kept out of %v", l.personIn("f"), keptOutOf("f"))
	}
	memoryMatchesTheDatabase(t, s)

	l.restart()
	s = l.service(nil, faces)
	if err := s.RemovePhotos(second, []string{"f"}); err != nil {
		t.Fatal(err)
	}
	if l.personIn("f") != 0 || !slices.Equal(keptOutOf("f"), []int64{first, second}) {
		t.Fatalf("taken out of both, the face is in %d and kept out of %v", l.personIn("f"), keptOutOf("f"))
	}
	memoryMatchesTheDatabase(t, s)

	// A copy of the photograph is kept out of the same people.
	faces.found[l.added] = faces.found[6]
	l.add("copy of f", l.added, copyOf("sha-f"))
	sweep(s)
	if l.personIn("copy of f") != 0 || !slices.Equal(keptOutOf("copy of f"), []int64{first, second}) {
		t.Errorf("the copy is in %d and kept out of %v", l.personIn("copy of f"), keptOutOf("copy of f"))
	}
	memoryMatchesTheDatabase(t, s)
}

func wantPeopleIn(t *testing.T, s *Service, key string, state PeopleState, ids ...int64) {
	t.Helper()
	item, err := s.store.Item(key)
	if err != nil {
		t.Fatal(err)
	}
	found, err := s.PeopleIn(item)
	if err != nil {
		t.Fatal(err)
	}
	listed := make([]int64, 0, len(found.People))
	for _, person := range found.People {
		listed = append(listed, person.ID)
	}
	if found.State != state || !slices.Equal(listed, ids) {
		t.Errorf("%s holds %v and is %q, want %v and %q", key, listed, found.State, ids, state)
	}
}

func TestThePeopleInAPhotoFollowTheSweepAndWhatTheOwnerDoes(t *testing.T) {
	l := newLibrary(t)
	s, faces := l.facesOf(t)
	shown(l, faces, []string{"a", "b", "c"}, sightingsOf(1, 0))
	wantPeopleIn(t, s, "a", PeopleWaiting)

	sweep(s)
	ada := l.people()[0].ID
	wantPeopleIn(t, s, "a", PeopleDone, ada)

	if err := s.RemovePhotos(ada, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	wantPeopleIn(t, s, "a", PeopleDone)
	wantPeopleIn(t, s, "b", PeopleDone, ada)

	if err := s.DeleteFaces(false); err != nil {
		t.Fatal(err)
	}
	wantPeopleIn(t, s, "b", PeopleWaiting)

	if err := s.DeleteFaces(true); err != nil {
		t.Fatal(err)
	}
	wantPeopleIn(t, s, "b", PeopleOff)
}
