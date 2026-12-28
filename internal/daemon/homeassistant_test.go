package daemon

import (
	"testing"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/store"
)

// The bridge asks every five seconds and the count walks every item, so the daemon answers
// from memory between recounts — sooner while a run is changing the numbers.
func TestTheDashboardCountsAreRememberedBetweenRecounts(t *testing.T) {
	daemon := scheduledDaemon(t, "03:30")
	now := time.Now()
	seed := func(key string) {
		t.Helper()
		if err := daemon.store.UpsertAlbum(store.Album{ID: "a", Title: "A"}, now); err != nil {
			t.Fatal(err)
		}
		if err := daemon.store.SetAlbumSyncMode("a", store.SyncAll); err != nil {
			t.Fatal(err)
		}
		if err := daemon.store.UpsertItem(store.MediaItem{MediaKey: key, Filename: key + ".jpg"}, now); err != nil {
			t.Fatal(err)
		}
		if err := daemon.store.LinkItemToAlbum("a", key); err != nil {
			t.Fatal(err)
		}
	}

	seed("one")
	first, err := daemon.countBackupSet(false, now)
	if err != nil || first.Known != 1 {
		t.Fatalf("the first count is %+v (%v), want 1 known", first, err)
	}

	seed("two")
	if again, _ := daemon.countBackupSet(false, now.Add(time.Minute)); again.Known != 1 {
		t.Errorf("a minute later, idle, the count is %d, want the remembered 1", again.Known)
	}
	if running, _ := daemon.countBackupSet(true, now.Add(time.Minute)); running.Known != 2 {
		t.Errorf("a minute later, with a run going, the count is %d, want a fresh 2", running.Known)
	}
	if later, _ := daemon.countBackupSet(false, now.Add(time.Minute+recountWhileIdle)); later.Known != 2 {
		t.Errorf("after the idle interval the count is %d, want a fresh 2", later.Known)
	}
}

// A dashboard's library switch is one setting out of four, and switching it must leave the
// other three as the albums page last saved them — a date bound dropped on the way through is a
// walk of the whole account, and a weekly walk dropped is deletions nobody notices.
func TestSwitchingTheLibraryFromADashboardKeepsTheRestOfItsInstruction(t *testing.T) {
	daemon := scheduledDaemon(t, "03:30")
	saved := store.LibraryInstruction{
		Mode:           store.SyncNone,
		Since:          time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC),
		NewOnly:        true,
		WeeklyFullWalk: false,
	}
	if err := daemon.store.SetLibrary(saved); err != nil {
		t.Fatalf("saving the instruction: %v", err)
	}

	if err := daemon.SetLibraryMode(string(store.SyncAll)); err != nil {
		t.Fatalf("switching the library on: %v", err)
	}

	library, err := daemon.store.Library()
	if err != nil {
		t.Fatalf("reading the library: %v", err)
	}
	saved.Mode = store.SyncAll
	if got := library.LibraryInstruction(); got != saved {
		t.Errorf("the library reads %+v after the switch, want %+v", got, saved)
	}
}

func TestSnapshotReportsVideosPausedDuringActiveCooldown(t *testing.T) {
	daemon := scheduledDaemon(t, "03:30")
	daemon.auth = auth.NewManager(t.TempDir(), config.Defaults().Browser)
	if daemon.Snapshot().VideosPaused {
		t.Fatal("fresh daemon reported videos paused")
	}

	now := time.Now()
	if err := daemon.store.SetVideoCooldown(now.Add(24*time.Hour), "HTTP 403", now); err != nil {
		t.Fatal(err)
	}
	if !daemon.Snapshot().VideosPaused {
		t.Fatal("active cooldown was not reported as videos_paused")
	}

	if err := daemon.store.ClearVideoCooldown(); err != nil {
		t.Fatal(err)
	}
	if daemon.Snapshot().VideosPaused {
		t.Fatal("cleared cooldown still reported as videos_paused")
	}
}
