package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpb/internal/links"
	"gpb/internal/store"
	"gpb/internal/thumbs"
)

func TestUploadToLocalAlbum(t *testing.T) {
	root := t.TempDir()
	photosDir := filepath.Join(root, "photos")
	poolDir := filepath.Join(photosDir, "pool")
	tempDir := filepath.Join(photosDir, ".tmp")
	thumbDir := filepath.Join(root, "thumbs")

	db, err := store.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.UTC)
	if err := db.UpsertAlbum(store.Album{ID: "google-album", Title: "Google"}, now); err != nil {
		t.Fatalf("UpsertAlbum: %v", err)
	}
	local, err := db.CreateLocalAlbum("Offline Photos", now)
	if err != nil {
		t.Fatalf("CreateLocalAlbum: %v", err)
	}

	pngBytes := makeTestPNG(t)
	cache := thumbs.NewCache(thumbDir, 10<<20)

	// Reject Google albums.
	if _, err := UploadToLocalAlbum(context.Background(), bytes.NewReader(pngBytes), LocalUploadOptions{
		Store:     db,
		Thumbs:    cache,
		PoolDir:   poolDir,
		TempDir:   tempDir,
		PhotosDir: photosDir,
		AlbumID:   "google-album",
		Filename:  "bad.png",
		Now:       now,
	}); err == nil {
		t.Fatal("expected UploadToLocalAlbum to reject non-local album")
	}

	// Upload PNG into local album.
	item, err := UploadToLocalAlbum(context.Background(), bytes.NewReader(pngBytes), LocalUploadOptions{
		Store:     db,
		Thumbs:    cache,
		PoolDir:   poolDir,
		TempDir:   tempDir,
		PhotosDir: photosDir,
		AlbumID:   local.ID,
		Filename:  "../folder/vacation.png",
		Now:       now,
	})
	if err != nil {
		t.Fatalf("UploadToLocalAlbum: %v", err)
	}
	if !store.IsLocalKey(item.MediaKey) || item.State != store.StateDone {
		t.Fatalf("unexpected local item: %+v", item)
	}
	if item.Filename != "vacation.png" {
		t.Fatalf("expected sanitized filename vacation.png, got %q", item.Filename)
	}
	if item.SHA256 == "" || item.SizeBytes != int64(len(pngBytes)) {
		t.Fatalf("unexpected hash/size: %+v", item)
	}
	if _, err := os.Stat(item.LocalPath); err != nil {
		t.Fatalf("local pool file missing: %v", err)
	}
	if cached, ok := cache.Peek(item.MediaKey); !ok || len(cached) == 0 {
		t.Fatalf("expected thumbnail cached for %s", item.MediaKey)
	}
	linkDir := filepath.Join(photosDir, links.DirName, "Offline Photos")
	entries, err := os.ReadDir(linkDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 symlink in %s, got %v (err=%v)", linkDir, entries, err)
	}
}
