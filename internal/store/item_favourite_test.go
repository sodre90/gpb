package store

import (
	"reflect"
	"testing"
	"time"
)

func TestItemFavouriteSurvivesRelisting(t *testing.T) {
	store := openTestStore(t)
	seedFollowedAlbum(t, store, SyncAll, "item-1")

	if err := store.SetItemFavourite("item-1", true); err != nil {
		t.Fatalf("starring the item: %v", err)
	}
	later := noon.Add(24 * time.Hour)
	if err := store.UpsertItem(MediaItem{
		MediaKey: "item-1", Filename: "item-1.jpg", CapturedAt: later,
		ThumbnailURL: "https://photos.example/updated",
	}, later); err != nil {
		t.Fatalf("re-listing the item: %v", err)
	}

	item, err := store.Item("item-1")
	if err != nil {
		t.Fatalf("reading the item back: %v", err)
	}
	if !item.Favourite {
		t.Fatal("re-listing an item cleared its star")
	}
	if item.MediaKey == "" || item.ThumbnailURL != "https://photos.example/updated" {
		t.Fatalf("the re-listed item is %+v", item)
	}

	// The local insert path has its own statement; a freshly inserted item starts unstarred.
	local, err := store.CreateLocalAlbum("Local", noon)
	if err != nil {
		t.Fatalf("creating a local album: %v", err)
	}
	if err := store.InsertLocalItem(MediaItem{
		MediaKey: "local:abc", Filename: "local.jpg", CapturedAt: noon, LocalPath: "/pool/local.jpg",
	}, local.ID, noon); err != nil {
		t.Fatalf("inserting a local item: %v", err)
	}
	localItem, err := store.Item("local:abc")
	if err != nil {
		t.Fatalf("reading the local item: %v", err)
	}
	if localItem.Favourite {
		t.Fatal("a freshly inserted local item started starred")
	}

	if err := store.SetItemFavourite("missing", true); err == nil {
		t.Fatal("starring an unknown item succeeded")
	}
	if err := store.SetItemFavourite("item-1", false); err != nil {
		t.Fatalf("unstarring the item: %v", err)
	}
	unstarred, err := store.Item("item-1")
	if err != nil {
		t.Fatalf("reading the unstarred item: %v", err)
	}
	if unstarred.Favourite {
		t.Fatal("unstarring the item did not clear its star")
	}
}

func TestFilteredAlbumQueriesShowOnlyFavourites(t *testing.T) {
	store := openTestStore(t)
	captures := map[string]time.Time{
		"a-2024":  time.Date(2024, 3, 15, 12, 0, 0, 0, time.UTC),
		"b-2024":  time.Date(2024, 3, 16, 12, 0, 0, 0, time.UTC),
		"c-2026":  time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
		"undated": {},
	}
	albumID := seedDatedAlbum(t, store, captures)
	if err := store.UpsertAlbum(Album{ID: "other", Title: "Other", ItemCount: 1}, noon); err != nil {
		t.Fatalf("seeding another album: %v", err)
	}
	elsewhere := MediaItem{MediaKey: "elsewhere", Filename: "elsewhere.jpg", CapturedAt: time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC)}
	if err := store.UpsertItem(elsewhere, noon); err != nil {
		t.Fatalf("seeding elsewhere: %v", err)
	}
	if err := store.LinkItemToAlbum("other", "elsewhere"); err != nil {
		t.Fatalf("linking elsewhere: %v", err)
	}
	if err := store.SetItemFavourite("a-2024", true); err != nil {
		t.Fatalf("starring a-2024: %v", err)
	}
	if err := store.SetItemFavourite("c-2026", true); err != nil {
		t.Fatalf("starring c-2026: %v", err)
	}
	if err := store.SetItemState("a-2024", StateDone); err != nil {
		t.Fatalf("marking a-2024 done: %v", err)
	}
	if err := store.SetItemState("c-2026", StateFailed); err != nil {
		t.Fatalf("marking c-2026 failed: %v", err)
	}

	favourites, err := store.AlbumPageFiltered(albumID, true, 0, 10)
	if err != nil {
		t.Fatalf("paging favourites: %v", err)
	}
	if got := keysOf(favourites); !reflect.DeepEqual(got, []string{"a-2024", "c-2026"}) {
		t.Errorf("the favourites page runs %v, want [a-2024 c-2026]", got)
	}
	all, err := store.AlbumPageFiltered(albumID, false, 0, 10)
	if err != nil {
		t.Fatalf("paging all items: %v", err)
	}
	if got := keysOf(all); !reflect.DeepEqual(got, []string{"undated", "a-2024", "b-2024", "c-2026"}) {
		t.Errorf("the unfiltered page runs %v", got)
	}
	plainPage, err := store.AlbumPage(albumID, 0, 10)
	if err != nil {
		t.Fatalf("paging via AlbumPage: %v", err)
	}
	if got := keysOf(plainPage); !reflect.DeepEqual(got, keysOf(all)) {
		t.Errorf("AlbumPage returned %v, want the unfiltered page %v", got, keysOf(all))
	}

	count, err := store.AlbumItemCountFiltered(albumID, true)
	if err != nil || count != 2 {
		t.Fatalf("filtered count = %d, err %v, want 2", count, err)
	}
	allCount, err := store.AlbumItemCountFiltered(albumID, false)
	if err != nil || allCount != 4 {
		t.Fatalf("unfiltered count = %d, err %v, want 4", allCount, err)
	}
	plainCount, err := store.AlbumItemCount(albumID)
	if err != nil || plainCount != allCount {
		t.Fatalf("AlbumItemCount = %d, err %v, want %d", plainCount, err, allCount)
	}

	months, err := store.AlbumMonthsFiltered(albumID, true)
	if err != nil {
		t.Fatalf("folding favourites: %v", err)
	}
	wantMonths := []MonthCount{{Month: "2024-03", Count: 1}, {Month: "2026-01", Count: 1}}
	if !reflect.DeepEqual(months, wantMonths) {
		t.Errorf("the favourites folded to %+v, want %+v", months, wantMonths)
	}
	allMonths, err := store.AlbumMonthsFiltered(albumID, false)
	if err != nil {
		t.Fatalf("folding all items: %v", err)
	}
	plainMonths, err := store.AlbumMonths(albumID)
	if err != nil {
		t.Fatalf("folding via AlbumMonths: %v", err)
	}
	if !reflect.DeepEqual(allMonths, plainMonths) {
		t.Errorf("AlbumMonthsFiltered(false) = %+v, want %+v", allMonths, plainMonths)
	}

	stats, err := store.AlbumStatsFiltered(albumID, true)
	if err != nil {
		t.Fatalf("summarising favourites: %v", err)
	}
	wantStats := AlbumStats{Known: 2, Done: 1, Failed: 1}
	if stats != wantStats {
		t.Errorf("the favourites summary is %+v, want %+v", stats, wantStats)
	}
	allStats, err := store.AlbumStatsFiltered(albumID, false)
	if err != nil {
		t.Fatalf("summarising all items: %v", err)
	}
	plainStats, err := store.AlbumStats(albumID)
	if err != nil {
		t.Fatalf("summarising via AlbumStats: %v", err)
	}
	if allStats != plainStats {
		t.Errorf("AlbumStatsFiltered(false) = %+v, want %+v", allStats, plainStats)
	}
	if plainStats.Known != 4 || plainStats.Done != 1 || plainStats.Failed != 1 || plainStats.Pending != 2 {
		t.Errorf("the unfiltered summary is %+v", plainStats)
	}
}
