package store

import (
	"testing"
	"time"
)

func TestSecureDeletePragmaEnabled(t *testing.T) {
	s := openTestStore(t)
	var mode int
	if err := s.db.QueryRow("PRAGMA secure_delete").Scan(&mode); err != nil {
		t.Fatalf("reading PRAGMA secure_delete: %v", err)
	}
	if mode != 1 {
		t.Fatalf("PRAGMA secure_delete = %d, want 1", mode)
	}
}

func TestVaultStoreHelpers(t *testing.T) {
	s := openTestStore(t)
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	for _, item := range []struct {
		key, path, sha string
	}{
		{"k1", "/pool/2026/2026-05/k1_a.jpg", "sha-same"},
		{"k2", "/pool/2026/2026-05/k2_a.jpg", "sha-same"},
		{"k3", "/pool/2026/2026-05/k3_b.jpg", "sha-other"},
	} {
		if err := s.UpsertItem(MediaItem{MediaKey: item.key, ThumbnailURL: "https://example/" + item.key}, at); err != nil {
			t.Fatalf("UpsertItem %s: %v", item.key, err)
		}
		if err := s.MarkDownloaded(MediaItem{
			MediaKey:  item.key,
			Filename:  item.key + ".jpg",
			LocalPath: item.path,
			SizeBytes: 123,
			SHA256:    item.sha,
		}, at); err != nil {
			t.Fatalf("MarkDownloaded %s: %v", item.key, err)
		}
	}

	// ItemsBySHA256.
	twins, err := s.ItemsBySHA256("sha-same")
	if err != nil {
		t.Fatalf("ItemsBySHA256: %v", err)
	}
	if len(twins) != 2 || twins[0].MediaKey != "k1" || twins[1].MediaKey != "k2" {
		t.Fatalf("unexpected ItemsBySHA256 result: %+v", twins)
	}
	if empty, err := s.ItemsBySHA256(""); err != nil || len(empty) != 0 {
		t.Fatalf("expected empty result for empty sha256, got %+v err=%v", empty, err)
	}

	// ItemByLocalPath.
	got, found, err := s.ItemByLocalPath("/pool/2026/2026-05/k2_a.jpg")
	if err != nil || !found || got.MediaKey != "k2" {
		t.Fatalf("ItemByLocalPath: got=%+v found=%v err=%v", got, found, err)
	}
	if _, found, err := s.ItemByLocalPath("/pool/missing.jpg"); err != nil || found {
		t.Fatalf("expected missing path not found, got found=%v err=%v", found, err)
	}

	// AlbumsByCoverURL and ClearAlbumCover.
	if err := s.UpsertAlbum(Album{ID: "alb-1", Title: "One", CoverURL: "https://example/k1"}, at); err != nil {
		t.Fatalf("UpsertAlbum alb-1: %v", err)
	}
	if err := s.UpsertAlbum(Album{ID: "alb-2", Title: "Two", CoverURL: "https://example/k1"}, at); err != nil {
		t.Fatalf("UpsertAlbum alb-2: %v", err)
	}
	if err := s.UpsertAlbum(Album{ID: "alb-3", Title: "Three", CoverURL: "https://example/k3"}, at); err != nil {
		t.Fatalf("UpsertAlbum alb-3: %v", err)
	}

	ids, err := s.AlbumsByCoverURL("https://example/k1")
	if err != nil || len(ids) != 2 || ids[0] != "alb-1" || ids[1] != "alb-2" {
		t.Fatalf("AlbumsByCoverURL: ids=%v err=%v", ids, err)
	}
	if err := s.ClearAlbumCover("alb-1"); err != nil {
		t.Fatalf("ClearAlbumCover: %v", err)
	}
	alb, err := s.Album("alb-1")
	if err != nil || alb.CoverURL != "" {
		t.Fatalf("expected cleared cover_url, got %q err=%v", alb.CoverURL, err)
	}
}
