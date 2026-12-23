package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/links"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/thumbs"
	"gpb/internal/vault"
)

type writerFetcher struct{ body []byte }

func (f writerFetcher) Thumbnail(_ context.Context, _ string, w io.Writer) (int64, error) {
	n, err := w.Write(f.body)
	return int64(n), err
}

type staticSource struct {
	albums []gphotos.Album
	items  map[string][]gphotos.MediaItem
	bodies map[string][]byte
}

func (s *staticSource) AccountID() string { return "acct-1" }
func (s *staticSource) Albums(context.Context, string) (gphotos.AlbumPage, error) {
	return gphotos.AlbumPage{Albums: s.albums}, nil
}
func (s *staticSource) SharedAlbums(context.Context, string) (gphotos.AlbumPage, error) {
	return gphotos.AlbumPage{}, nil
}
func (s *staticSource) AlbumItems(_ context.Context, albumID, _ string) (gphotos.ItemPage, error) {
	return gphotos.ItemPage{AlbumID: albumID, Items: s.items[albumID]}, nil
}
func (s *staticSource) Timeline(context.Context, string) (gphotos.ItemPage, error) {
	return gphotos.ItemPage{}, nil
}
func (s *staticSource) DownloadOriginal(_ context.Context, mediaKey, _ string, _ int64, w io.Writer) (gphotos.Download, error) {
	b := s.bodies[mediaKey]
	n, err := w.Write(b)
	return gphotos.Download{Size: int64(n), Filename: mediaKey + ".png"}, err
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 100, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 100; x++ {
			img.Set(x, y, color.NRGBA{200, 80, 40, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestMoveLibraryItemCopyAndMoveModes(t *testing.T) {
	root := t.TempDir()
	photosDir := filepath.Join(root, "photos")
	poolDir := filepath.Join(photosDir, "pool")
	tempDir := filepath.Join(photosDir, ".tmp")
	dataDir := filepath.Join(root, "data")
	vaultDir := filepath.Join(photosDir, "vault")
	vaultDataDir := filepath.Join(dataDir, "vault")
	thumbDir := filepath.Join(dataDir, "cache", "thumbs")

	for _, d := range []string{poolDir, tempDir, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	db, err := store.Open(filepath.Join(dataDir, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()

	v, _, _, err := vault.Init(vaultDir, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("vault.Init: %v", err)
	}
	ex := vault.NewExclusions(vaultDataDir)
	thumbCache := thumbs.NewCache(thumbDir, 1<<20)

	pngBytes := makeTestPNG(t)
	sum := sha256.Sum256(pngBytes)
	shaHex := hex.EncodeToString(sum[:])

	at := time.Date(2026, 7, 4, 15, 0, 0, 0, time.UTC)
	monthDir := filepath.Join(poolDir, "2026", "2026-07")
	if err := os.MkdirAll(monthDir, 0o755); err != nil {
		t.Fatalf("mkdir month: %v", err)
	}
	p1 := filepath.Join(monthDir, "mk1_secret.png")
	p2 := filepath.Join(monthDir, "mk2_secret.png")
	if err := os.WriteFile(p1, pngBytes, 0o644); err != nil {
		t.Fatalf("write p1: %v", err)
	}
	if err := os.Link(p1, p2); err != nil {
		t.Fatalf("hardlink p2: %v", err)
	}
	// Seed a stale .part file for mk1 to verify cleanup.
	partPath := filepath.Join(tempDir, "mk1.part")
	if err := os.WriteFile(partPath, []byte("partial"), 0o644); err != nil {
		t.Fatalf("write part: %v", err)
	}

	if err := db.UpsertAlbum(store.Album{ID: "alb-1", Title: "Trip", ItemCount: 2, CoverURL: "https://example/mk1"}, at); err != nil {
		t.Fatalf("UpsertAlbum: %v", err)
	}
	if err := db.SetAlbumSyncMode("alb-1", store.SyncAll); err != nil {
		t.Fatalf("SetAlbumSyncMode: %v", err)
	}
	for _, rec := range []struct{ key, path string }{{"mk1", p1}, {"mk2", p2}} {
		if err := db.UpsertItem(store.MediaItem{MediaKey: rec.key, CapturedAt: at, ThumbnailURL: "https://example/" + rec.key}, at); err != nil {
			t.Fatalf("UpsertItem %s: %v", rec.key, err)
		}
		if err := db.LinkItemToAlbum("alb-1", rec.key); err != nil {
			t.Fatalf("LinkItemToAlbum %s: %v", rec.key, err)
		}
		if err := db.MarkDownloaded(store.MediaItem{
			MediaKey:  rec.key,
			Filename:  rec.key + "_secret.png",
			LocalPath: rec.path,
			SizeBytes: int64(len(pngBytes)),
			SHA256:    shaHex,
		}, at); err != nil {
			t.Fatalf("MarkDownloaded %s: %v", rec.key, err)
		}
	}

	// Build album symlinks and seed cached thumbnails for mk1, mk2, and alb-1 cover.
	if _, err := links.Rebuild(db, photosDir); err != nil {
		t.Fatalf("links.Rebuild: %v", err)
	}
	fetcher := writerFetcher{body: []byte("cached-jpg")}
	for _, k := range []string{"mk1", "mk2", "alb-1"} {
		if _, err := thumbCache.Get(t.Context(), k, "https://example/"+k, fetcher); err != nil {
			t.Fatalf("thumbCache.Get %s: %v", k, err)
		}
	}

	// 1. Copy mode: leaves plaintext, store, and exclusions untouched.
	copyRes, err := MoveLibraryItem(t.Context(), MoveOptions{
		Store:           db,
		Vault:           v,
		Exclusions:      ex,
		Thumbs:          thumbCache,
		PoolDir:         poolDir,
		TempDir:         tempDir,
		PhotosDir:       photosDir,
		MediaKey:        "mk1",
		RemovePlaintext: false,
		Notes:           "copy note",
		Tags:            []string{"private"},
	})
	if err != nil {
		t.Fatalf("MoveLibraryItem (copy): %v", err)
	}
	if len(copyRes.RemovedKeys) != 0 || len(copyRes.RemovedFiles) != 0 {
		t.Fatalf("copy mode unexpectedly removed items: %+v", copyRes)
	}
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("copy mode removed pool file: %v", err)
	}
	if ex.HasMediaKey("mk1") {
		t.Fatal("copy mode must not add exclusion")
	}

	// 2. Move mode: seals while locked, removes both twin rows & files, clears cover & thumbs, rebuilds links.
	moveRes, err := MoveLibraryItem(t.Context(), MoveOptions{
		Store:           db,
		Vault:           v,
		Exclusions:      ex,
		Thumbs:          thumbCache,
		PoolDir:         poolDir,
		TempDir:         tempDir,
		PhotosDir:       photosDir,
		MediaKey:        "mk1",
		RemovePlaintext: true,
		Notes:           "move note",
		Tags:            []string{"moved"},
	})
	if err != nil {
		t.Fatalf("MoveLibraryItem (move): %v", err)
	}
	if len(moveRes.RemovedKeys) != 2 || len(moveRes.RemovedFiles) != 2 {
		t.Fatalf("expected 2 twin rows and 2 pool files removed, got %+v", moveRes)
	}
	for _, path := range []string{p1, p2, partPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted, err=%v", path, err)
		}
	}
	if !ex.HasMediaKey("mk1") || !ex.HasMediaKey("mk2") || !ex.HasSHA256(shaHex) {
		t.Fatal("expected both media keys and sha256 to be excluded")
	}
	alb, err := db.Album("alb-1")
	if err != nil || alb.CoverURL != "" {
		t.Fatalf("expected album cover URL cleared, got %q err=%v", alb.CoverURL, err)
	}
	for _, k := range []string{"mk1", "mk2"} {
		if _, err := db.Item(k); err == nil {
			t.Errorf("expected store row %s to be forgotten", k)
		}
	}
	// Album symlink folder should be empty (no dangling symlinks to removed files).
	albumEntries, err := os.ReadDir(filepath.Join(photosDir, "albums", "Trip"))
	if err == nil && len(albumEntries) != 0 {
		t.Fatalf("expected album symlinks cleared, found %d entries", len(albumEntries))
	}
	// Cached thumbnails for mk1, mk2, and alb-1 must be gone (Verify via miss calling fetcher).
	missFetcher := writerFetcher{body: []byte("refetched")}
	for _, k := range []string{"mk1", "mk2", "alb-1"} {
		got, err := thumbCache.Get(t.Context(), k, "https://example/"+k, missFetcher)
		if err != nil || string(got) != "refetched" {
			t.Errorf("expected thumb cache miss for %s after move, got %q err=%v", k, string(got), err)
		}
	}

	// Verify vaulted item unlocks and decrypts with thumbnail intact.
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()
	entry, err := s.Get(moveRes.ItemID)
	if err != nil {
		t.Fatalf("Session.Get: %v", err)
	}
	if !entry.HasThumb || entry.Kind != vault.KindPhoto || entry.SourceMediaKey != "mk1" {
		t.Fatalf("unexpected vaulted entry: %+v", entry)
	}
	br, err := s.OpenBlob(moveRes.ItemID)
	if err != nil {
		t.Fatalf("OpenBlob: %v", err)
	}
	decrypted, _ := io.ReadAll(br)
	_ = br.Close()
	if !bytes.Equal(decrypted, pngBytes) {
		t.Fatal("decrypted vault payload does not match original PNG")
	}

	// 3. Subsequent syncer run must skip both mk1 and mk2 without re-downloading.
	src := &staticSource{
		albums: []gphotos.Album{{ID: "alb-1", Title: "Trip", ItemCount: 2}},
		items: map[string][]gphotos.MediaItem{
			"alb-1": {
				{MediaKey: "mk1", CapturedAt: at, Width: 100, Height: 50},
				{MediaKey: "mk2", CapturedAt: at, Width: 100, Height: 50},
			},
		},
		bodies: map[string][]byte{"mk1": pngBytes, "mk2": pngBytes},
	}
	opts := syncer.DefaultOptions(poolDir, tempDir)
	opts.MinFreeBytes = 0
	opts.Exclusions = ex
	sy := syncer.New(src, db, opts)
	rep, err := sy.Run(t.Context())
	if err != nil {
		t.Fatalf("subsequent sync Run: %v", err)
	}
	if rep.Downloaded != 0 || rep.Listed != 0 || rep.Failed != 0 {
		t.Fatalf("expected subsequent sync to skip moved items, got %+v", rep)
	}
}

func TestMoveLibraryItemAbortsOnHashMismatch(t *testing.T) {
	root := t.TempDir()
	photosDir := filepath.Join(root, "photos")
	poolDir := filepath.Join(photosDir, "pool")
	tempDir := filepath.Join(photosDir, ".tmp")
	dataDir := filepath.Join(root, "data")
	vaultDir := filepath.Join(photosDir, "vault")
	vaultDataDir := filepath.Join(dataDir, "vault")

	for _, d := range []string{poolDir, tempDir, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	db, err := store.Open(filepath.Join(dataDir, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()

	v, _, _, err := vault.Init(vaultDir, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("vault.Init: %v", err)
	}
	ex := vault.NewExclusions(vaultDataDir)

	pngBytes := makeTestPNG(t)
	sum := sha256.Sum256(pngBytes)
	shaHex := hex.EncodeToString(sum[:])

	at := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	monthDir := filepath.Join(poolDir, "2026", "2026-07")
	if err := os.MkdirAll(monthDir, 0o755); err != nil {
		t.Fatalf("mkdir month: %v", err)
	}

	corruptPath := filepath.Join(monthDir, "mk_corrupt.png")
	twinPath := filepath.Join(monthDir, "mk_intact.png")
	corruptBytes := append([]byte(nil), pngBytes...)
	corruptBytes[len(corruptBytes)-1] ^= 0xff
	if err := os.WriteFile(corruptPath, corruptBytes, 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if err := os.WriteFile(twinPath, pngBytes, 0o644); err != nil {
		t.Fatalf("write intact twin file: %v", err)
	}

	for _, rec := range []struct{ key, path string }{
		{"mk_corrupt", corruptPath},
		{"mk_intact", twinPath},
	} {
		if err := db.UpsertItem(store.MediaItem{MediaKey: rec.key, CapturedAt: at}, at); err != nil {
			t.Fatalf("UpsertItem %s: %v", rec.key, err)
		}
		if err := db.MarkDownloaded(store.MediaItem{
			MediaKey:  rec.key,
			Filename:  filepath.Base(rec.path),
			LocalPath: rec.path,
			SizeBytes: int64(len(pngBytes)),
			SHA256:    shaHex,
		}, at); err != nil {
			t.Fatalf("MarkDownloaded %s: %v", rec.key, err)
		}
	}

	_, err = MoveLibraryItem(t.Context(), MoveOptions{
		Store:           db,
		Vault:           v,
		Exclusions:      ex,
		PoolDir:         poolDir,
		TempDir:         tempDir,
		PhotosDir:       photosDir,
		MediaKey:        "mk_corrupt",
		RemovePlaintext: true,
	})
	if err == nil {
		t.Fatal("expected MoveLibraryItem to fail on hash mismatch")
	}

	// Both files, both store rows, and exclusions must remain untouched.
	for _, p := range []string{corruptPath, twinPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected %s to remain untouched: %v", p, err)
		}
	}
	if got, err := os.ReadFile(twinPath); err != nil || !bytes.Equal(got, pngBytes) {
		t.Fatalf("intact twin file was altered: err=%v", err)
	}
	for _, k := range []string{"mk_corrupt", "mk_intact"} {
		if _, err := db.Item(k); err != nil {
			t.Errorf("expected store row %s to remain intact: %v", k, err)
		}
	}
	if ex.HasMediaKey("mk_corrupt") || ex.HasMediaKey("mk_intact") || ex.HasSHA256(shaHex) {
		t.Fatal("exclusions must remain untouched after hash mismatch abort")
	}
}
