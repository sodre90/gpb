package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gpb/internal/geo"
	"gpb/internal/links"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/thumbs"
	"gpb/internal/vault"
)

// LocalUploadOptions configures streaming a photo, video, or file into a local-only album.
type LocalUploadOptions struct {
	Store      *store.Store
	Thumbs     *thumbs.Cache
	PoolDir    string
	TempDir    string
	PhotosDir  string
	AlbumID    string
	Filename   string
	CapturedAt time.Time
	Now        time.Time
}

// UploadToLocalAlbum streams src directly into the local pool, hashes SHA-256, records GPS
// metadata when present, caches a thumbnail for images, inserts a done local media_items row
// linked to opts.AlbumID, and rebuilds album symlinks.
func UploadToLocalAlbum(ctx context.Context, src io.Reader, opts LocalUploadOptions) (store.MediaItem, error) {
	if opts.Store == nil {
		return store.MediaItem{}, errors.New("local upload requires a store")
	}
	if opts.PoolDir == "" || opts.TempDir == "" {
		return store.MediaItem{}, errors.New("local upload requires pool and temp directories")
	}
	if src == nil {
		return store.MediaItem{}, errors.New("local upload requires a source reader")
	}

	album, err := opts.Store.Album(opts.AlbumID)
	if err != nil {
		return store.MediaItem{}, err
	}
	if album.Kind != store.AlbumLocal {
		return store.MediaItem{}, fmt.Errorf("album %s is not a local album", opts.AlbumID)
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	captured := opts.CapturedAt
	if captured.IsZero() {
		captured = now
	} else {
		captured = captured.UTC()
	}

	var idRaw [8]byte
	if _, err := rand.Read(idRaw[:]); err != nil {
		return store.MediaItem{}, err
	}
	idHex := hex.EncodeToString(idRaw[:])
	mediaKey := store.LocalPrefix + idHex

	var partRaw [8]byte
	if _, err := rand.Read(partRaw[:]); err != nil {
		return store.MediaItem{}, err
	}
	if err := os.MkdirAll(opts.TempDir, 0o700); err != nil {
		return store.MediaItem{}, fmt.Errorf("creating temp directory: %w", err)
	}
	partPath := filepath.Join(opts.TempDir, "local_"+hex.EncodeToString(partRaw[:])+".localupload")
	partFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return store.MediaItem{}, fmt.Errorf("creating staging file: %w", err)
	}
	cleanupPart := true
	defer func() {
		if cleanupPart {
			_ = os.Remove(partPath)
		}
	}()

	hasher := sha256.New()
	var sniff [512]byte
	sniffLen := 0
	var totalBytes int64
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			_ = partFile.Close()
			return store.MediaItem{}, err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if sniffLen < len(sniff) {
				copied := copy(sniff[sniffLen:], buf[:n])
				sniffLen += copied
			}
			if _, wErr := partFile.Write(buf[:n]); wErr != nil {
				_ = partFile.Close()
				return store.MediaItem{}, fmt.Errorf("writing staging file: %w", wErr)
			}
			_, _ = hasher.Write(buf[:n])
			totalBytes += int64(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = partFile.Close()
			return store.MediaItem{}, fmt.Errorf("reading upload stream: %w", readErr)
		}
	}
	if err := partFile.Sync(); err != nil {
		_ = partFile.Close()
		return store.MediaItem{}, fmt.Errorf("syncing staging file: %w", err)
	}
	if err := partFile.Close(); err != nil {
		return store.MediaItem{}, fmt.Errorf("closing staging file: %w", err)
	}

	safeName := safeLocalFilename(opts.Filename, idHex)
	_, kind := vault.ClassifyMedia(safeName, sniff[:sniffLen])
	shaHex := hex.EncodeToString(hasher.Sum(nil))

	finalDir := filepath.Join(opts.PoolDir, "local", captured.Format("2006"), captured.Format("2006-01"))
	if err := os.MkdirAll(finalDir, 0o755); err != nil {
		return store.MediaItem{}, fmt.Errorf("creating local pool directory: %w", err)
	}
	finalName := fmt.Sprintf("local_%s_%s", idHex, safeName)
	finalPath := filepath.Join(finalDir, finalName)
	if err := os.Rename(partPath, finalPath); err != nil {
		return store.MediaItem{}, fmt.Errorf("committing local file into pool: %w", err)
	}
	cleanupPart = false
	_ = os.Chmod(finalPath, 0o644)
	if err := syncDirPath(finalDir); err != nil {
		_ = os.Remove(finalPath)
		return store.MediaItem{}, fmt.Errorf("syncing local pool directory: %w", err)
	}

	item := store.MediaItem{
		MediaKey:     mediaKey,
		Filename:     safeName,
		CapturedAt:   captured,
		SizeBytes:    totalBytes,
		SHA256:       shaHex,
		State:        store.StateDone,
		LocalPath:    finalPath,
		FirstSeenAt:  now,
		DownloadedAt: now,
		IsVideo:      kind == vault.KindVideo,
	}
	if err := opts.Store.InsertLocalItem(item, opts.AlbumID, now); err != nil {
		_ = os.Remove(finalPath)
		return store.MediaItem{}, err
	}

	if coords, found, geoErr := readFileLocation(finalPath); geoErr == nil && found {
		_ = opts.Store.MarkLocated([]store.Location{{
			MediaKey:  mediaKey,
			Latitude:  coords.Latitude,
			Longitude: coords.Longitude,
			Known:     true,
		}}, now)
	}

	if opts.Thumbs != nil && kind == vault.KindPhoto {
		if thumb, thumbErr := vault.GenerateThumbIfImageFile(finalPath, kind); thumbErr == nil && len(thumb) > 0 {
			_ = opts.Thumbs.Put(mediaKey, thumb)
		}
	}

	if opts.PhotosDir != "" {
		_, _ = links.Rebuild(opts.Store, opts.PhotosDir)
	}

	return opts.Store.Item(mediaKey)
}

func safeLocalFilename(raw, fallbackID string) string {
	base := strings.ReplaceAll(raw, `\`, "/")
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	cleaned := syncer.SafeName(strings.TrimSpace(base))
	if cleaned == "" || cleaned == "." {
		return fallbackID
	}
	return cleaned
}

func readFileLocation(path string) (geo.Coordinates, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return geo.Coordinates{}, false, err
	}
	defer f.Close()
	return geo.Read(f)
}

func syncDirPath(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
