package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpb/internal/store"
)

func TestSyncerIgnoresLocalAlbumsAndLocalItems(t *testing.T) {
	h := newHarness(t, store.SyncAll, map[string]string{
		"g-1": "google photo",
	})
	now := time.Now().UTC()

	local, err := h.store.CreateLocalAlbum("Private Local", now)
	if err != nil {
		t.Fatalf("CreateLocalAlbum: %v", err)
	}

	body := []byte("local bytes")
	sum := sha256.Sum256(body)
	localPath := filepath.Join(h.syncer.options.PoolDir, "local", "2026", "2026-01", "local_item.jpg")
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(localPath, body, 0o644); err != nil {
		t.Fatalf("write local file: %v", err)
	}

	localKey := store.LocalPrefix + "abcdef0123456789"
	if err := h.store.InsertLocalItem(store.MediaItem{
		MediaKey:   localKey,
		Filename:   "local_item.jpg",
		CapturedAt: now,
		SizeBytes:  int64(len(body)),
		SHA256:     hex.EncodeToString(sum[:]),
		LocalPath:  localPath,
	}, local.ID, now); err != nil {
		t.Fatalf("InsertLocalItem: %v", err)
	}

	// Run full sync: local album must NEVER trigger AlbumItems or "unlisted" errors.
	report, err := h.syncer.Run(t.Context())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(report.UnlistedAlbums) != 0 {
		t.Fatalf("local album was wrongly reported unlisted: %v", report.UnlistedAlbums)
	}
	if _, err := h.syncer.ListAlbum(t.Context(), local.ID); err != nil {
		t.Fatalf("ListAlbum on local album failed: %v", err)
	}

	// Even if local file vanishes, reclaimVanishedFiles must leave its state as done.
	if err := os.Remove(localPath); err != nil {
		t.Fatalf("remove local file: %v", err)
	}
	if err := h.syncer.reclaimVanishedFiles(); err != nil {
		t.Fatalf("reclaimVanishedFiles: %v", err)
	}
	item, err := h.store.Item(localKey)
	if err != nil || item.State != store.StateDone {
		t.Fatalf("local item state changed on reclaim: %+v err=%v", item, err)
	}

	// downloadOne refuses local items directly.
	if _, err := h.syncer.downloadOne(t.Context(), item); err != errLocalItem {
		t.Fatalf("expected errLocalItem, got %v", err)
	}

	// Verify reports missing local file, and repair=true MUST NOT requeue it to download from Google.
	vr, err := Verify(t.Context(), h.store, true)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if vr.Requeued != 0 {
		t.Fatalf("expected 0 requeued for missing local file, got %d", vr.Requeued)
	}
	itemAfter, _ := h.store.Item(localKey)
	if itemAfter.State != store.StateDone {
		t.Fatalf("expected local item to remain StateDone after Verify repair, got %s", itemAfter.State)
	}
}

func TestDiscardStalePartsPreservesLocalUpload(t *testing.T) {
	tempDir := t.TempDir()
	stalePart := filepath.Join(tempDir, "stale-item.part")
	keptPart := filepath.Join(tempDir, "kept-item.part")
	localUpload := filepath.Join(tempDir, "local_0123456789abcdef.localupload")

	for _, p := range []string{stalePart, keptPart, localUpload} {
		if err := os.WriteFile(p, []byte("in-flight"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	discarded, err := discardStaleParts(tempDir, map[string]bool{"kept-item": true})
	if err != nil {
		t.Fatalf("discardStaleParts: %v", err)
	}
	if discarded != 1 {
		t.Fatalf("expected 1 discarded file, got %d", discarded)
	}
	if _, err := os.Stat(stalePart); !os.IsNotExist(err) {
		t.Fatalf("expected stale .part to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(keptPart); err != nil {
		t.Fatalf("expected kept .part to remain, stat err=%v", err)
	}
	if _, err := os.Stat(localUpload); err != nil {
		t.Fatalf("expected .localupload staging file to remain untouched, stat err=%v", err)
	}

	if got := permissionAlbum(store.LocalPrefix + "abc123"); got != "" {
		t.Fatalf("permissionAlbum(local) = %q, want empty", got)
	}
	if got := permissionAlbum(store.LibraryID); got != "" {
		t.Fatalf("permissionAlbum(library) = %q, want empty", got)
	}
	if got := permissionAlbum("google-album-1"); got != "google-album-1" {
		t.Fatalf("permissionAlbum(google) = %q, want google-album-1", got)
	}
}
