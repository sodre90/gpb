package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpb/internal/store"
	"gpb/internal/vault"
)

func TestExcludedEntireAlbumDoesNotTriggerDriftAbort(t *testing.T) {
	h := newHarness(t, store.SyncAll, map[string]string{
		"secret-1": "secret one",
		"secret-2": "secret two",
	})
	ex := vault.NewExclusions(t.TempDir())
	if err := ex.AddBatch([]string{"secret-1", "secret-2"}, ""); err != nil {
		t.Fatalf("AddBatch: %v", err)
	}
	h.syncer.options.Exclusions = ex

	report, err := h.syncer.Run(t.Context())
	if err != nil {
		t.Fatalf("Run failed on fully excluded album: %v", err)
	}
	if report.Downloaded != 0 || report.Failed != 0 || report.Listed != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if files := h.poolFiles(t); len(files) != 0 {
		t.Fatalf("expected empty pool, got %v", files)
	}
	counts, err := h.store.Counts()
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if len(counts) != 0 {
		t.Fatalf("expected no stored media items, got %+v", counts)
	}
}

func TestExcludedItemOnPageOneCountsAsKnownGround(t *testing.T) {
	h := libraryHarness(t, time.Time{})
	ex := vault.NewExclusions(t.TempDir())
	if err := ex.Add("recent-a", ""); err != nil {
		t.Fatalf("Add: %v", err)
	}
	h.syncer.options.Exclusions = ex

	// Enable new_only and seed recent-b (with recent-a vaulted/excluded).
	if err := h.store.SetLibrary(store.LibraryInstruction{Mode: store.SyncAll, NewOnly: true}); err != nil {
		t.Fatalf("SetLibrary: %v", err)
	}
	if err := h.store.MarkLibraryWalkedInFull(time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("MarkLibraryWalkedInFull: %v", err)
	}
	if err := h.store.UpsertItem(store.MediaItem{
		MediaKey:   "recent-b",
		CapturedAt: time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC),
	}, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := h.store.LinkItemToAlbum(store.LibraryID, "recent-b"); err != nil {
		t.Fatalf("LinkItemToAlbum: %v", err)
	}

	if _, err := h.syncer.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if pages := h.source.timelinePagesServed(); pages != 1 {
		t.Fatalf("expected new_only walk to stop on page 1, walked %d pages", pages)
	}
}

func TestDuplicateKeyMatchingExcludedSHA256IsDiscardedBeforeCommit(t *testing.T) {
	const secretBody = "byte-identical-secret-photo"
	sum := sha256.Sum256([]byte(secretBody))
	shaHex := hex.EncodeToString(sum[:])

	h := newHarness(t, store.SyncAll, map[string]string{
		"dup-key": secretBody,
	})
	h.syncer.options.BreakerThreshold = 1
	ex := vault.NewExclusions(t.TempDir())
	if err := ex.Add("original-key", shaHex); err != nil {
		t.Fatalf("Add: %v", err)
	}
	h.syncer.options.Exclusions = ex

	report, err := h.syncer.Run(t.Context())
	if err != nil {
		t.Fatalf("Run failed (breaker must not trip on excluded dup): %v", err)
	}
	if report.Downloaded != 0 || report.Failed != 0 || report.Skipped != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if files := h.poolFiles(t); len(files) != 0 {
		t.Fatalf("excluded duplicate landed in pool: %v", files)
	}
	if !ex.HasMediaKey("dup-key") {
		t.Fatal("expected dup-key to be added to exclusions")
	}
	if _, err := h.store.Item("dup-key"); err == nil {
		t.Fatal("expected dup-key to be forgotten from store")
	}

	// Second run must skip dup-key at listing time without downloading.
	beforeCalls := h.source.downloadCalls
	report2, err := h.syncer.Run(t.Context())
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if report2.Listed != 0 || h.source.downloadCalls != beforeCalls {
		t.Fatalf("expected second run to skip dup-key at listing: listed=%d calls=%d->%d",
			report2.Listed, beforeCalls, h.source.downloadCalls)
	}
}

func TestSyncerAbortsWhenExclusionKeyMissing(t *testing.T) {
	exDir := filepath.Join(t.TempDir(), "vault-data")
	ex := vault.NewExclusions(exDir)
	if err := ex.Add("secret-1", ""); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := os.Remove(filepath.Join(exDir, "exclusion.key")); err != nil {
		t.Fatalf("remove exclusion.key: %v", err)
	}

	h := newHarness(t, store.SyncAll, map[string]string{
		"secret-1": "must never be re-downloaded",
	})
	h.syncer.options.Exclusions = ex

	report, err := h.syncer.Run(t.Context())
	if !errors.Is(err, vault.ErrCorruptExclusions) {
		t.Fatalf("expected ErrCorruptExclusions from Syncer.Run, got err=%v report=%+v", err, report)
	}
	if report.Downloaded != 0 || report.Listed != 0 || h.source.downloadCalls != 0 {
		t.Fatalf("syncer proceeded despite corrupt exclusions: report=%+v calls=%d", report, h.source.downloadCalls)
	}
	if files := h.poolFiles(t); len(files) != 0 {
		t.Fatalf("expected empty pool, got %v", files)
	}
}
