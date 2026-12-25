package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func walkUndescribed(t *testing.T, s *Store, madeBy string, retryBefore time.Time, pageSize int) []string {
	t.Helper()
	var keys []string
	var position ScanPosition
	for {
		page, next, err := s.WaitingForDescription(madeBy, retryBefore, position, pageSize)
		if err != nil {
			t.Fatalf("waiting: %v", err)
		}
		if len(page) == 0 {
			return keys
		}
		for _, item := range page {
			if item.LocalPath == "" {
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

func saveDescription(t *testing.T, s *Store, key, madeBy, text string, at time.Time) bool {
	t.Helper()
	wrote, err := s.SaveDescription(PictureDescription{MediaKey: key, MadeBy: madeBy, Text: text,
		Failed: text == "", DescribedAt: at})
	if err != nil {
		t.Fatalf("saving a description: %v", err)
	}
	return wrote
}

func descriptionOf(t *testing.T, s *Store, key string) PictureDescription {
	t.Helper()
	stored, found, err := s.Description(key)
	if err != nil || !found {
		t.Fatalf("reading the description of %s: found %v, %v", key, found, err)
	}
	return stored
}

func TestBackedUpPicturesWaitForADescriptionNewestFirstAndTheUndatedLast(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "old", noon.Add(-48*time.Hour), "")
	seedBackedUp(t, s, "tie-b", noon, "")
	seedBackedUp(t, s, "tie-a", noon, "")
	seedBackedUp(t, s, "new", noon.Add(time.Hour), "")
	seedBackedUp(t, s, "undated-2", time.Time{}, "")
	seedBackedUp(t, s, "undated-1", time.Time{}, "")
	if err := s.UpsertItem(MediaItem{MediaKey: "not-backed-up", CapturedAt: noon}, noon); err != nil {
		t.Fatal(err)
	}

	want := []string{"new", "tie-a", "tie-b", "old", "undated-1", "undated-2"}
	for pageSize := 1; pageSize <= 7; pageSize++ {
		if got := walkUndescribed(t, s, "now", noon, pageSize); !slices.Equal(got, want) {
			t.Errorf("pages of %d walked %v, want %v", pageSize, got, want)
		}
	}
}

func TestAPictureIsAskedAboutAgainUnderOtherSettingsOrLongAfterAFailure(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"described", "under-before", "failed-lately", "failed-long-ago"} {
		seedBackedUp(t, s, key, noon, "")
	}
	saveDescription(t, s, "described", "now", "A beach.", noon.Add(-30*24*time.Hour))
	saveDescription(t, s, "under-before", "before", "A beach.", noon)
	saveDescription(t, s, "failed-lately", "now", "", noon.Add(-6*24*time.Hour))
	saveDescription(t, s, "failed-long-ago", "now", "", noon.Add(-8*24*time.Hour))

	got := walkUndescribed(t, s, "now", noon.Add(-7*24*time.Hour), 10)

	if want := []string{"failed-long-ago", "under-before"}; !slices.Equal(got, want) {
		t.Errorf("waiting %v, want %v", got, want)
	}
}

func TestOnlyANewTextTakesTheOldOnesPlace(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "item", noon, "")
	later := noon.Add(time.Hour)

	expect := func(step string, wrote bool, wroteWant bool, text, madeBy string, failed bool) {
		t.Helper()
		stored := descriptionOf(t, s, "item")
		if wrote != wroteWant || stored.Text != text || stored.MadeBy != madeBy || stored.Failed != failed {
			t.Errorf("%s: wrote %v, stored %+v", step, wrote, stored)
		}
	}

	wrote := saveDescription(t, s, "item", "English", "", noon)
	expect("a first failure", wrote, true, "", "English", true)
	wrote = saveDescription(t, s, "item", "English", "", later)
	expect("another failure", wrote, true, "", "English", true)
	if at := descriptionOf(t, s, "item").DescribedAt; !at.Equal(later) {
		t.Errorf("the failure is dated %v", at)
	}
	wrote = saveDescription(t, s, "item", "English", "A beach.", later)
	expect("a success", wrote, true, "A beach.", "English", false)
	wrote = saveDescription(t, s, "item", "English", "", later)
	expect("a failure after it under the same settings", wrote, false, "A beach.", "English", false)
	wrote = saveDescription(t, s, "item", "magyar", "", later)
	expect("a failure under other settings", wrote, true, "A beach.", "magyar", true)
	wrote = saveDescription(t, s, "item", "magyar", "Egy strand.", later)
	expect("a success under them", wrote, true, "Egy strand.", "magyar", false)
}

func TestADescriptionForAPhotoThatHasLeftIsNotRecorded(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "item", noon, "")
	if err := s.Forget("item"); err != nil {
		t.Fatal(err)
	}

	if saveDescription(t, s, "item", "now", "A beach.", noon) {
		t.Error("it was recorded")
	}
	if any, err := s.AnyDescriptions(); err != nil || any {
		t.Errorf("something is stored: %v %v", any, err)
	}
}

func TestDescriptionProgressCountsWhatWasAskedUnderTheSettingsNow(t *testing.T) {
	s := openTestStore(t)
	for _, key := range []string{"described", "failed", "under-before", "waiting"} {
		seedBackedUp(t, s, key, noon, "")
	}
	if err := s.UpsertItem(MediaItem{MediaKey: "not-backed-up", CapturedAt: noon}, noon); err != nil {
		t.Fatal(err)
	}
	saveDescription(t, s, "described", "now", "A beach.", noon)
	saveDescription(t, s, "failed", "now", "", noon)
	saveDescription(t, s, "under-before", "before", "A beach.", noon)

	progress, err := s.DescriptionProgress("now")

	if want := (ScanProgress{Library: 4, Scanned: 2, Unreadable: 1}); err != nil || progress != want {
		t.Errorf("progress %+v %v, want %+v", progress, err, want)
	}
}

func TestDeletingAllDescriptionsOwesACopy(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "item", noon, "")
	saveDescription(t, s, "item", "now", "A beach.", noon)

	if err := s.DeleteAllDescriptions(); err != nil {
		t.Fatal(err)
	}

	if any, err := s.AnyDescriptions(); err != nil || any {
		t.Errorf("something is left: %v %v", any, err)
	}
	if owed, _ := s.FreshCopyOwed(); !owed {
		t.Error("the database copy still holds what was deleted and is not owed a fresh one")
	}
}

func TestWaitingPicturesAreFoundThroughTheCaptureDateIndex(t *testing.T) {
	s := openTestStore(t)
	seedBackedUp(t, s, "item", noon, "")
	_, afterOne, err := s.WaitingForDescription("now", noon, ScanPosition{}, 1)
	if err != nil {
		t.Fatal(err)
	}

	for name, where := range map[string]condition{
		"the first of the dated": ScanPosition{}.datedCondition(),
		"further on":             afterOne.datedCondition(),
		"the undated":            ScanPosition{undated: true}.undatedCondition(),
	} {
		query, args := undescribedQuery("now", noon, 16, where)
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var step string
			if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, step)
		}
		rows.Close()
		said := strings.Join(plan, "\n")
		t.Logf("%s:\n%s", name, said)
		if !strings.Contains(said, "SEARCH media_items USING INDEX media_items_captured_at") ||
			strings.Contains(said, "TEMP B-TREE") {
			t.Errorf("%s:\n%s", name, said)
		}
	}
}
