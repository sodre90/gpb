package store

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func seedBackedUp(t *testing.T, s *Store, key string, capturedAt time.Time, sha string) {
	t.Helper()
	if err := s.UpsertItem(MediaItem{MediaKey: key, Filename: key + ".jpg", CapturedAt: capturedAt}, noon); err != nil {
		t.Fatalf("seeding %s: %v", key, err)
	}
	if err := s.MarkDownloaded(MediaItem{MediaKey: key, Filename: key + ".jpg", LocalPath: "/pool/" + key,
		SizeBytes: 1, SHA256: sha}, noon); err != nil {
		t.Fatalf("marking %s downloaded: %v", key, err)
	}
}

// personWith makes a person holding one face in each of the items given.
func personWith(t *testing.T, s *Store, keys ...string) (int64, []int64) {
	t.Helper()
	var person int64
	var faces []int64
	err := s.EditFaces(func(edit *FaceEdit) error {
		id, err := edit.NewPerson()
		if err != nil {
			return err
		}
		person = id
		for _, key := range keys {
			face, err := edit.AddFace(Face{MediaKey: key, Person: person, Box: Box{X1: 0.5, Y1: 0.5}, Score: 0.9, Vector: []byte{1, 2}})
			if err != nil {
				return err
			}
			if err := edit.RecordScan(key, "model", true, noon); err != nil {
				return err
			}
			faces = append(faces, face)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("making a person: %v", err)
	}
	return person, faces
}

func walk(t *testing.T, s *Store, wanted ScanWanted, pageSize int) []string {
	t.Helper()
	var keys []string
	var position ScanPosition
	for {
		page, next, err := s.WaitingForScan(wanted, position, pageSize)
		if err != nil {
			t.Fatalf("waiting: %v", err)
		}
		if len(page) == 0 {
			return keys
		}
		for _, item := range page {
			if item.MediaItem.MediaKey != item.MediaKey || item.LocalPath == "" {
				t.Fatalf("item not filled in: %+v", item)
			}
			keys = append(keys, item.MediaKey)
		}
		position = next
		if len(keys) > 100 {
			t.Fatal("the walk does not end")
		}
	}
}

func TestARoundWalksEveryWaitingPictureOnceNewestFirstAndTheUndatedLast(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "old", noon.Add(-48*time.Hour), "")
	seedBackedUp(t, s, "tie-b", noon, "")
	seedBackedUp(t, s, "tie-a", noon, "")
	seedBackedUp(t, s, "tie-c", noon, "")
	seedBackedUp(t, s, "new", noon.Add(time.Hour), "")
	seedBackedUp(t, s, "undated-2", time.Time{}, "")
	seedBackedUp(t, s, "undated-1", time.Time{}, "")
	seedBackedUp(t, s, "undated-3", time.Time{}, "")
	if err := s.UpsertItem(MediaItem{MediaKey: "not-backed-up", CapturedAt: noon}, noon); err != nil {
		t.Fatal(err)
	}

	want := []string{"new", "tie-a", "tie-b", "tie-c", "old", "undated-1", "undated-2", "undated-3"}
	for pageSize := 1; pageSize <= 9; pageSize++ {
		got := walk(t, s, ScanWanted{Search: "id"}, pageSize)
		if !slices.Equal(got, want) {
			t.Errorf("pages of %d walked %v, want %v", pageSize, got, want)
		}
	}
	if got := walk(t, s, ScanWanted{}, 4); len(got) != 0 {
		t.Errorf("with no service wanted %v waits", got)
	}
}

func TestAPictureWaitsForEachServiceSeparately(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"seen", "other-identity", "unreadable-lately", "unreadable-long-ago"} {
		seedBackedUp(t, s, key, noon, "")
	}
	save := func(key, identity string, readable bool, at time.Time) {
		t.Helper()
		if _, err := s.SaveSearchScans(identity, []PictureScan{{MediaKey: key, Readable: readable, Vector: []byte{1}}}, at); err != nil {
			t.Fatal(err)
		}
	}
	save("seen", "now", true, noon.Add(-30*24*time.Hour))
	save("other-identity", "before", true, noon)
	save("unreadable-lately", "now", false, noon.Add(-6*24*time.Hour))
	save("unreadable-long-ago", "now", false, noon.Add(-8*24*time.Hour))

	wanted := ScanWanted{Search: "now", RetryBefore: noon.Add(-7 * 24 * time.Hour)}
	if got, want := walk(t, s, wanted, 10), []string{"other-identity", "unreadable-long-ago"}; !slices.Equal(got, want) {
		t.Errorf("waiting for search: %v, want %v", got, want)
	}

	wanted.Faces = "faces-model"
	page, _, err := s.WaitingForScan(wanted, ScanPosition{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]string{}
	for _, item := range page {
		flags[item.MediaKey] = fmt.Sprintf("%v %v", item.WantsSearch, item.WantsFaces)
	}
	if flags["seen"] != "false true" || flags["other-identity"] != "true true" {
		t.Errorf("flags %v", flags)
	}
}

func TestASearchResultForAPhotoThatHasLeftIsNotRecorded(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "stays", noon, "")

	recorded, err := s.SaveSearchScans("id", []PictureScan{
		{MediaKey: "gone", Readable: true, Vector: []byte{1}},
		{MediaKey: "stays", Readable: true, Vector: []byte{2}},
	}, noon)
	if err != nil {
		t.Fatalf("saving: %v", err)
	}
	if !slices.Equal(recorded, []string{"stays"}) {
		t.Errorf("recorded %v", recorded)
	}
	if count, _ := s.PictureVectorCount("id"); count != 1 {
		t.Errorf("%d vectors", count)
	}
}

func TestOnlyVectorsOfTheIdentityAskedForAreRead(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"a", "b", "c", "d"} {
		seedBackedUp(t, s, key, noon, "")
	}
	for key, identity := range map[string]string{"a": "new", "b": "old", "c": "new", "d": "old"} {
		if _, err := s.SaveSearchScans(identity, []PictureScan{{MediaKey: key, Readable: true, Vector: []byte{9}}}, noon); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SaveSearchScans("new", []PictureScan{{MediaKey: "d", Readable: false}}, noon); err != nil {
		t.Fatal(err)
	}

	var keys []string
	for after := ""; ; {
		page, err := s.PictureVectors("new", after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		after = page[0].MediaKey
		keys = append(keys, after)
	}
	if !slices.Equal(keys, []string{"a", "c"}) {
		t.Errorf("read %v", keys)
	}
}

func TestTheGridNarrowsToOnePersonAndNeverToEveryoneForAnUnknownOne(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"a", "b", "c"} {
		seedBackedUp(t, s, key, noon, "")
	}
	person, _ := personWith(t, s, "a", "c")

	for _, expectation := range []struct {
		person int64
		want   int
	}{{0, 3}, {person, 2}, {person + 100, 0}, {-1, 0}} {
		count, err := s.EveryItemCount(Where{Person: expectation.person})
		if err != nil || count != expectation.want {
			t.Errorf("person %d: %d items, %v, want %d", expectation.person, count, err, expectation.want)
		}
	}
}

func TestForgettingAPhotoTakesItsFacesCoverAndAnyoneLeftWithNone(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"vaulted", "kept"} {
		seedBackedUp(t, s, key, noon, "")
	}
	alone, aloneFaces := personWith(t, s, "vaulted")
	both, bothFaces := personWith(t, s, "vaulted", "kept")
	for person, face := range map[int64]Face{alone: {ID: aloneFaces[0], MediaKey: "vaulted"}, both: {ID: bothFaces[0], MediaKey: "vaulted"}} {
		if saved, err := s.SaveCover(person, face, []byte("a crop")); err != nil || !saved {
			t.Fatalf("saving a cover: %v %v", saved, err)
		}
	}
	name := "Somebody"
	if err := s.ChangePerson(alone, PersonChange{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSearchScans("id", []PictureScan{{MediaKey: "vaulted", Readable: true, Vector: []byte{1}}}, noon); err != nil {
		t.Fatal(err)
	}
	saveDescription(t, s, "vaulted", "model", "A beach.", noon)
	var told []string
	s.OnForget(func(key string) {
		if count, err := s.FaceCount(); err != nil || count != 1 {
			t.Errorf("told before the removal was committed: %d faces, %v", count, err)
		}
		told = append(told, key)
	})

	if err := s.Forget("vaulted"); err != nil {
		t.Fatalf("forgetting: %v", err)
	}

	if _, err := s.Person(alone); !errors.Is(err, ErrNoSuchPerson) {
		t.Errorf("the person left with no face is still there: %v", err)
	}
	if _, _, has, err := s.Cover(both); err != nil || has {
		t.Errorf("the cover cut from the forgotten photo is still there: %v %v", has, err)
	}
	for _, table := range []string{"picture_vectors", "picture_scans", "faces", "picture_descriptions"} {
		var left int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE media_key = 'vaulted'`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%s still holds %d rows of the forgotten photo (%v)", table, left, err)
		}
	}
	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Error("the database copy still holds what was erased and is not owed a fresh one")
	}
	if !slices.Equal(told, []string{"vaulted"}) {
		t.Errorf("told of %v", told)
	}
}

func TestForgettingAPhotoNothingLookedAtOwesNoCopy(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "plain", noon, "")
	if err := s.Forget("plain"); err != nil {
		t.Fatal(err)
	}
	if owed, _ := s.FreshCopyOwed(); owed {
		t.Error("a copy is owed although nothing of search, faces or descriptions was erased")
	}
}

func TestForgettingAPhotoThatOnlyHadADescriptionOwesACopy(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "described", noon, "")
	saveDescription(t, s, "described", "model", "A beach.", noon)

	if err := s.Forget("described"); err != nil {
		t.Fatal(err)
	}

	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Error("the database copy still holds the description and is not owed a fresh one")
	}
}

func TestMergingKeepsANameAndCarriesOverWhoIsKeptApart(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"a", "b", "c", "d"} {
		seedBackedUp(t, s, key, noon, "")
	}
	into, intoFaces := personWith(t, s, "a")
	from, fromFaces := personWith(t, s, "b")
	third, _ := personWith(t, s, "c")
	removed, _ := personWith(t, s, "d")
	name := "Kept"
	if err := s.ChangePerson(from, PersonChange{Name: &name}); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]int64{{from, third}, {into, from}} {
		if err := s.KeepApart(pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	// Each of the two has a face that was taken out of the other. Of two strangers' faces, one was
	// taken out of both of them and one out of the one that is to be merged away.
	var stranger, outOfFrom int64
	if err := s.EditFaces(func(edit *FaceEdit) error {
		if err := errors.Join(edit.keepOut(intoFaces[0], from), edit.keepOut(fromFaces[0], into)); err != nil {
			return err
		}
		var first, second error
		stranger, first = edit.AddFace(Face{MediaKey: "d", Vector: []byte{1}, NotPeople: []int64{from, into}})
		outOfFrom, second = edit.AddFace(Face{MediaKey: "d", Vector: []byte{1}, NotPeople: []int64{from}})
		return errors.Join(first, second)
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.MergePeople(into, into); !errors.Is(err, ErrSamePerson) {
		t.Errorf("merging somebody with themselves gave %v", err)
	}
	if person, err := s.Person(into); err != nil || person.Photos != 1 {
		t.Fatalf("merging somebody with themselves left %+v, %v", person, err)
	}
	if err := s.MergePeople(into, from); err != nil {
		t.Fatalf("merging: %v", err)
	}

	merged, err := s.Person(into)
	if err != nil || merged.Name != "Kept" || merged.Photos != 2 {
		t.Errorf("merged into %+v, %v", merged, err)
	}
	if _, err := s.Person(from); !errors.Is(err, ErrNoSuchPerson) {
		t.Errorf("the merged person is still there: %v", err)
	}
	apart, err := s.KeptApart()
	if err != nil || len(apart) != 1 || !apart[PairOf(into, third)] {
		t.Errorf("kept apart: %v, %v (removed person %d)", apart, err, removed)
	}
	keptOut := exclusionsOf(t, s)
	if len(keptOut) != 2 || !slices.Equal(keptOut[stranger], []int64{into}) || !slices.Equal(keptOut[outOfFrom], []int64{into}) {
		t.Errorf("after the merge these are kept out: %v", keptOut)
	}
	if err := s.MergePeople(into, from); !errors.Is(err, ErrNoSuchPerson) {
		t.Errorf("merging somebody gone gave %v", err)
	}
}

func TestDeletingAllFacesStaysDeletedAndStoppedAcrossAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedBackedUp(t, s, "a", noon, "")
	personWith(t, s, "a")
	if _, err := s.SaveSearchScans("id", []PictureScan{{MediaKey: "a", Readable: true, Vector: []byte{1}}}, noon); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteAllFaces(true); err != nil {
		t.Fatalf("deleting: %v", err)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if stopped, err := s.FaceScanningStopped(); err != nil || !stopped {
		t.Errorf("stopped %v, %v", stopped, err)
	}
	if any, _ := s.AnyPeople(); any {
		t.Error("people survived")
	}
	if count, _ := s.FaceCount(); count != 0 {
		t.Errorf("%d faces survived", count)
	}
	if progress, _ := s.ScanProgress(ScanFaces, "model"); progress.Scanned != 0 {
		t.Errorf("%d face scans survived", progress.Scanned)
	}
	if progress, _ := s.ScanProgress(ScanSearch, "id"); progress.Scanned != 1 {
		t.Error("what search saw went with the faces")
	}
	if err := s.StartFaceScanning(); err != nil {
		t.Fatal(err)
	}
	if stopped, _ := s.FaceScanningStopped(); stopped {
		t.Error("starting again left it stopped")
	}
}

func TestACoverIsOnlyKeptWhileItsFaceIsStillThatPersons(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"a", "b"} {
		seedBackedUp(t, s, key, noon, "")
	}
	person, faces := personWith(t, s, "a", "b")
	if err := s.Forget("a"); err != nil {
		t.Fatal(err)
	}

	saved, err := s.SaveCover(person, Face{ID: faces[0], MediaKey: "a"}, []byte("a crop of a vaulted photo"))

	if err != nil || saved {
		t.Errorf("saved %v, %v", saved, err)
	}
	if picture, _, _, _ := s.Cover(person); picture != nil {
		t.Error("the crop was stored")
	}
}

func TestFacesOfAnotherModelAreNoticed(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "a", noon, "")
	seedBackedUp(t, s, "empty", noon, "")
	if err := s.EditFaces(func(edit *FaceEdit) error { return edit.RecordScan("empty", "other", true, noon) }); err != nil {
		t.Fatal(err)
	}
	if other, err := s.FacesFromAnotherModel("model"); err != nil || other {
		t.Errorf("a photo with no faces counted as another model's: %v %v", other, err)
	}
	personWith(t, s, "a")
	if other, _ := s.FacesFromAnotherModel("model"); other {
		t.Error("the model's own faces counted as another's")
	}
	if other, _ := s.FacesFromAnotherModel("newer"); !other {
		t.Error("another model's faces went unnoticed")
	}
}

func TestACopySettlesWhatIsOwedAndAFailedOneDoesNot(t *testing.T) {
	s := openTestStore(t)
	if err := s.DeleteAllFaces(false); err != nil {
		t.Fatal(err)
	}
	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Fatal("deleting all face data owes no copy")
	}

	if err := s.BackupTo(filepath.Join(t.TempDir(), "no", "such", "directory", "copy.db")); err == nil {
		t.Fatal("a copy into a missing directory succeeded")
	}
	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Error("a failed copy settled what was owed")
	}

	path := filepath.Join(t.TempDir(), "copy.db")
	if err := s.BackupTo(path); err != nil {
		t.Fatal(err)
	}
	if owed, _ := s.FreshCopyOwed(); owed {
		t.Error("a copy left it owed")
	}

	// The copy was taken while it was still owed: had it been settled beforehand, a process
	// stopped half way through would have forgotten that it was.
	copied, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if owed, _ := copied.FreshCopyOwed(); !owed {
		t.Error("what was owed was settled before the copy was made")
	}
}

func TestSomethingErasedWhileACopyIsMadeIsStillOwedOne(t *testing.T) {
	s := openTestStore(t)
	if err := s.DeleteAllFaces(false); err != nil {
		t.Fatal(err)
	}
	beforeTheCopy, err := s.erasureCount()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAllFaces(false); err != nil {
		t.Fatal(err)
	}

	if err := s.settleErasures(beforeTheCopy); err != nil {
		t.Fatal(err)
	}

	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Error("the second deletion was settled by a copy that may not have seen it")
	}
}

// exclusionsOf is who each face is kept out of, for those that are kept out of anybody.
func exclusionsOf(t *testing.T, s *Store) map[int64][]int64 {
	t.Helper()
	faces, err := s.StoredFaces(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	keptOut := map[int64][]int64{}
	for _, face := range faces {
		if len(face.NotPeople) > 0 {
			slices.Sort(face.NotPeople)
			keptOut[face.ID] = face.NotPeople
		}
	}
	return keptOut
}

func TestAnExclusionGoesWithItsFaceAndWithItsPerson(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"a", "b", "c"} {
		seedBackedUp(t, s, key, noon, "")
	}
	first, firstFaces := personWith(t, s, "a")
	second, _ := personWith(t, s, "b")
	_, faces := personWith(t, s, "c")
	if err := s.EditFaces(func(edit *FaceEdit) error {
		return errors.Join(edit.Exclude(faces[0], first), edit.Exclude(faces[0], second),
			edit.Exclude(faces[0], second), edit.keepOut(firstFaces[0], second))
	}); err != nil {
		t.Fatal(err)
	}
	rows := func() (count int) {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM face_exclusions`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	want := map[int64][]int64{faces[0]: {first, second}, firstFaces[0]: {second}}
	if got := exclusionsOf(t, s); !maps.EqualFunc(got, want, slices.Equal) || rows() != 3 {
		t.Fatalf("kept out: %v, %d rows", got, rows())
	}

	if err := s.Forget("b"); err != nil {
		t.Fatal(err)
	}
	if got := exclusionsOf(t, s); len(got) != 1 || !slices.Equal(got[faces[0]], []int64{first}) || rows() != 1 {
		t.Errorf("after the second person went: %v, %d rows", got, rows())
	}
	if err := s.Forget("c"); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 {
		t.Errorf("after the face went: %d rows", rows())
	}

	seedBackedUp(t, s, "d", noon, "")
	_, again := personWith(t, s, "d")
	if err := s.EditFaces(func(edit *FaceEdit) error { return edit.Exclude(again[0], first) }); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAllFaces(false); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 {
		t.Errorf("after all face data was deleted: %d rows", rows())
	}
}

func TestAPictureShownTwiceIsNotMadeUnreadableByTheSecondAnswer(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "read", noon, "")
	seedBackedUp(t, s, "refused", noon, "")
	save := func(identity, key string, readable bool) []string {
		t.Helper()
		recorded, err := s.SaveSearchScans(identity, []PictureScan{{MediaKey: key, Readable: readable, Vector: []byte{9}}}, noon)
		if err != nil {
			t.Fatal(err)
		}
		return recorded
	}
	faceScan := func(readable bool) {
		t.Helper()
		if err := s.EditFaces(func(edit *FaceEdit) error { return edit.RecordScan("read", "faces", readable, noon) }); err != nil {
			t.Fatal(err)
		}
	}
	save("model", "read", true)
	faceScan(true)

	if recorded := save("model", "read", false); len(recorded) != 0 {
		t.Errorf("recorded %v", recorded)
	}
	faceScan(false)

	if count, err := s.PictureVectorCount("model"); err != nil || count != 1 {
		t.Errorf("%d vectors, %v", count, err)
	}
	for service, identity := range map[ScanService]string{ScanSearch: "model", ScanFaces: "faces"} {
		if progress, err := s.ScanProgress(service, identity); err != nil || progress.Unreadable != 0 || progress.Scanned != 1 {
			t.Errorf("%s: %+v, %v", service, progress, err)
		}
	}

	// A refused picture that is read after all is kept, and another model's answer replaces any.
	save("model", "refused", false)
	if recorded := save("model", "refused", true); len(recorded) != 1 {
		t.Errorf("reading what was refused recorded %v", recorded)
	}
	if recorded := save("another", "read", false); len(recorded) != 1 {
		t.Errorf("another model's refusal recorded %v", recorded)
	}
}
