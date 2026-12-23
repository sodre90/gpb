package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalAlbumLifecycle(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC().Truncate(time.Second)

	// Seed a Google album and a Google media item.
	if err := db.UpsertAlbum(Album{ID: "google-1", Title: "Google Trip", Kind: AlbumOwned}, now); err != nil {
		t.Fatalf("UpsertAlbum: %v", err)
	}
	if err := db.UpsertItem(MediaItem{MediaKey: "gkey-1", Filename: "G.JPG", CapturedAt: now}, now); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := db.MarkDownloaded(MediaItem{MediaKey: "gkey-1", Filename: "G.JPG", LocalPath: "/pool/g.jpg", SizeBytes: 12}, now); err != nil {
		t.Fatalf("MarkDownloaded: %v", err)
	}

	// Refuse renaming/deleting Google albums via local methods.
	if err := db.RenameLocalAlbum("google-1", "Nope"); err == nil {
		t.Fatal("expected RenameLocalAlbum to reject Google album")
	}
	if err := db.DeleteLocalAlbum("google-1"); err == nil {
		t.Fatal("expected DeleteLocalAlbum to reject Google album")
	}

	// Create local album.
	local, err := db.CreateLocalAlbum("Printed Scans", now)
	if err != nil {
		t.Fatalf("CreateLocalAlbum: %v", err)
	}
	if !IsLocalKey(local.ID) || local.Kind != AlbumLocal || local.SyncMode != SyncAll || !local.OwnerIsAccount {
		t.Fatalf("unexpected local album: %+v", local)
	}

	// Local album appears in FollowedAlbums (so links.Rebuild creates its folder).
	followed, err := db.FollowedAlbums()
	if err != nil || len(followed) != 1 || followed[0].ID != local.ID {
		t.Fatalf("expected local album in FollowedAlbums, got %+v (err=%v)", followed, err)
	}

	// Rename local album.
	if err := db.RenameLocalAlbum(local.ID, "Family Scans"); err != nil {
		t.Fatalf("RenameLocalAlbum: %v", err)
	}
	got, err := db.Album(local.ID)
	if err != nil || got.Title != "Family Scans" {
		t.Fatalf("expected renamed title, got %+v (err=%v)", got, err)
	}

	// Insert local item and add Google item to local album.
	localKey := LocalPrefix + "0123456789abcdef"
	if err := db.InsertLocalItem(MediaItem{
		MediaKey:   localKey,
		Filename:   "scan.jpg",
		CapturedAt: now.Add(-time.Hour),
		SizeBytes:  42,
		SHA256:     "abc",
		LocalPath:  "/pool/local/scan.jpg",
	}, local.ID, now); err != nil {
		t.Fatalf("InsertLocalItem: %v", err)
	}
	if err := db.AddItemToLocalAlbum(local.ID, "gkey-1"); err != nil {
		t.Fatalf("AddItemToLocalAlbum: %v", err)
	}
	got, _ = db.Album(local.ID)
	if got.ItemCount != 2 {
		t.Fatalf("expected item_count=2, got %d", got.ItemCount)
	}

	// FirstDownloadedInAlbum returns newest downloaded item (gkey-1).
	cover, found, err := db.FirstDownloadedInAlbum(local.ID)
	if err != nil || !found || cover.MediaKey != "gkey-1" {
		t.Fatalf("FirstDownloadedInAlbum = %+v found=%v err=%v", cover, found, err)
	}

	// Remove item from local album.
	if err := db.RemoveItemFromLocalAlbum(local.ID, localKey); err != nil {
		t.Fatalf("RemoveItemFromLocalAlbum: %v", err)
	}
	got, _ = db.Album(local.ID)
	if got.ItemCount != 1 {
		t.Fatalf("expected item_count=1 after remove, got %d", got.ItemCount)
	}

	// Delete local album; Google media item must still exist!
	if err := db.DeleteLocalAlbum(local.ID); err != nil {
		t.Fatalf("DeleteLocalAlbum: %v", err)
	}
	if _, err := db.Album(local.ID); err == nil {
		t.Fatal("expected local album deleted")
	}
	if _, err := db.Item("gkey-1"); err != nil {
		t.Fatalf("Google item was wrongly deleted: %v", err)
	}
}

func TestLocalAlbumIsolatedFromGoogleSync(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC().Truncate(time.Second)

	local, err := db.CreateLocalAlbum("Curated Local", now)
	if err != nil {
		t.Fatalf("CreateLocalAlbum: %v", err)
	}

	// SetAlbumSyncMode must refuse local albums.
	if err := db.SetAlbumSyncMode(local.ID, SyncNone); !errors.Is(err, ErrLocalAlbumSyncMode) {
		t.Fatalf("expected ErrLocalAlbumSyncMode, got %v", err)
	}
	gotLocal, err := db.Album(local.ID)
	if err != nil || gotLocal.SyncMode != SyncAll {
		t.Fatalf("local album sync_mode changed unexpectedly: %+v (err=%v)", gotLocal, err)
	}

	// An unfollowed, undownloaded Google photo placed into a local album must NOT enter Pending,
	// DownloadedInSyncSet, or AlbumForItem.
	if err := db.UpsertAlbum(Album{ID: "unfollowed", Title: "Unfollowed", Kind: AlbumOwned}, now); err != nil {
		t.Fatalf("UpsertAlbum: %v", err)
	}
	if err := db.UpsertItem(MediaItem{MediaKey: "g-unfollowed", Filename: "u.jpg", CapturedAt: now}, now); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := db.LinkItemToAlbum("unfollowed", "g-unfollowed"); err != nil {
		t.Fatalf("LinkItemToAlbum: %v", err)
	}
	if err := db.AddItemToLocalAlbum(local.ID, "g-unfollowed"); err != nil {
		t.Fatalf("AddItemToLocalAlbum: %v", err)
	}
	pending, err := db.Pending(5, 100)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	for _, item := range pending {
		if item.MediaKey == "g-unfollowed" {
			t.Fatalf("local album wrongly pulled unfollowed Google item into Pending()")
		}
	}
	albumID, err := db.AlbumForItem("g-unfollowed")
	if err != nil {
		t.Fatalf("AlbumForItem: %v", err)
	}
	if albumID != "" {
		t.Fatalf("AlbumForItem returned %q for item only in unfollowed + local album; want empty", albumID)
	}

	// A Google photo that is also in a local album must still be marked missing_upstream when
	// dropped from its only Google album.
	if err := db.UpsertAlbum(Album{ID: "followed", Title: "Followed", Kind: AlbumOwned}, now); err != nil {
		t.Fatalf("UpsertAlbum: %v", err)
	}
	if err := db.SetAlbumSyncMode("followed", SyncAll); err != nil {
		t.Fatalf("SetAlbumSyncMode: %v", err)
	}
	if err := db.UpsertItem(MediaItem{MediaKey: "g-dropped", Filename: "d.jpg", CapturedAt: now}, now); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := db.MarkDownloaded(MediaItem{MediaKey: "g-dropped", Filename: "d.jpg", LocalPath: "/pool/d.jpg", SizeBytes: 10}, now); err != nil {
		t.Fatalf("MarkDownloaded: %v", err)
	}
	if err := db.LinkItemToAlbum("followed", "g-dropped"); err != nil {
		t.Fatalf("LinkItemToAlbum: %v", err)
	}
	if err := db.AddItemToLocalAlbum(local.ID, "g-dropped"); err != nil {
		t.Fatalf("AddItemToLocalAlbum: %v", err)
	}
	// AlbumForItem must return the Google album, never the local:<hex> ID.
	albumID, err = db.AlbumForItem("g-dropped")
	if err != nil {
		t.Fatalf("AlbumForItem: %v", err)
	}
	if albumID != "followed" {
		t.Fatalf("AlbumForItem returned %q; want %q", albumID, "followed")
	}

	deps, err := db.Reconcile("followed", []string{"g-dropped"}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if deps.GoneFromGoogle != 1 {
		t.Fatalf("expected GoneFromGoogle=1 even though item is in a local album, got %+v", deps)
	}
	dropped, err := db.Item("g-dropped")
	if err != nil {
		t.Fatalf("Item: %v", err)
	}
	if dropped.State != StateMissingUpstream {
		t.Fatalf("expected StateMissingUpstream, got %s", dropped.State)
	}

	// DownloadedInSyncSet must also exclude a downloaded Google item that is only in a local album.
	if err := db.UpsertItem(MediaItem{MediaKey: "g-local-only", Filename: "lo.jpg", CapturedAt: now}, now); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := db.MarkDownloaded(MediaItem{MediaKey: "g-local-only", Filename: "lo.jpg", LocalPath: "/pool/lo.jpg", SizeBytes: 10}, now); err != nil {
		t.Fatalf("MarkDownloaded: %v", err)
	}
	if err := db.AddItemToLocalAlbum(local.ID, "g-local-only"); err != nil {
		t.Fatalf("AddItemToLocalAlbum: %v", err)
	}
	synced, err := db.DownloadedInSyncSet()
	if err != nil {
		t.Fatalf("DownloadedInSyncSet: %v", err)
	}
	for _, item := range synced {
		if item.MediaKey == "g-local-only" {
			t.Fatalf("DownloadedInSyncSet wrongly included Google item only in a local album")
		}
	}
}

func TestALocalAlbumIsNotPartOfTheBackupFromGoogle(t *testing.T) {
	db, now := openWithALocalAlbumOfOne(t)

	set, err := db.BackupSet()
	if err != nil {
		t.Fatalf("BackupSet: %v", err)
	}
	if !set.Empty() || set.Expected != 0 {
		t.Errorf("a store holding only a local album reports %d albums and %d items under backup", set.Albums, set.Expected)
	}

	if err := db.UpsertItem(MediaItem{MediaKey: "from-google", Filename: "G.JPG", CapturedAt: now}, now); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := db.FlagForReview([]string{"from-google"}); err != nil {
		t.Fatalf("FlagForReview: %v", err)
	}
	if err := db.AddItemToLocalAlbum(onlyLocalAlbum(t, db).ID, "from-google"); err != nil {
		t.Fatalf("AddItemToLocalAlbum: %v", err)
	}
	waiting, err := db.CountNeedingReview()
	if err != nil {
		t.Fatalf("CountNeedingReview: %v", err)
	}
	groups, err := db.ItemsNeedingReview(StateDiscovered)
	if err != nil {
		t.Fatalf("ItemsNeedingReview: %v", err)
	}
	if waiting != 0 || len(groups) != 0 {
		t.Errorf("a local album put %d items in %d groups up for review", waiting, len(groups))
	}
}

func TestForgettingAnItemLowersItsLocalAlbumsCount(t *testing.T) {
	db, _ := openWithALocalAlbumOfOne(t)

	if err := db.Forget(onlyLocalItem); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if album := onlyLocalAlbum(t, db); album.ItemCount != 0 {
		t.Errorf("the album still claims %d items after its only one was forgotten", album.ItemCount)
	}
}

const onlyLocalItem = LocalPrefix + "0123456789abcdef"

func openWithALocalAlbumOfOne(t *testing.T) (*Store, time.Time) {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	album, err := db.CreateLocalAlbum("Printed Scans", now)
	if err != nil {
		t.Fatalf("CreateLocalAlbum: %v", err)
	}
	if err := db.InsertLocalItem(MediaItem{
		MediaKey: onlyLocalItem, Filename: "scan.jpg", CapturedAt: now, SizeBytes: 42, SHA256: "abc",
		LocalPath: "/pool/local/scan.jpg",
	}, album.ID, now); err != nil {
		t.Fatalf("InsertLocalItem: %v", err)
	}
	return db, now
}

func onlyLocalAlbum(t *testing.T, db *Store) Album {
	t.Helper()
	followed, err := db.FollowedAlbums()
	if err != nil || len(followed) != 1 {
		t.Fatalf("expected the one local album, got %+v (err=%v)", followed, err)
	}
	return followed[0]
}
