package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gpb/internal/links"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/thumbs"
	"gpb/internal/vault"
)

// MoveOptions configures copying or moving a backed-up library item into the vault.
type MoveOptions struct {
	Store           *store.Store
	Vault           *vault.Vault
	Session         *vault.Session
	Exclusions      *vault.Exclusions
	Thumbs          *thumbs.Cache
	PoolDir         string
	TempDir         string
	PhotosDir       string
	MediaKey        string
	RemovePlaintext bool
	Notes           string
	Tags            []string
	AlbumIDs        []string
}

// MoveResult summarizes what MoveLibraryItem sealed and (when moving) removed.
type MoveResult struct {
	ItemID       string
	RemovedKeys  []string
	RemovedFiles []string
}

// MoveLibraryItem seals a backed-up pool file into the vault. When
// RemovePlaintext is false it leaves the pool, store, and exclusions untouched.
// When RemovePlaintext is true it seals FIRST, then persists exclusions, deletes
// pool files (including same-SHA256 twin rows) and cached item/cover
// thumbnails, forgets the store rows, and rebuilds album symlinks.
func MoveLibraryItem(ctx context.Context, opts MoveOptions) (MoveResult, error) {
	if opts.Store == nil {
		return MoveResult{}, errors.New("move requires a store")
	}
	if opts.Vault == nil && opts.Session == nil {
		return MoveResult{}, errors.New("move requires a vault or unlocked session")
	}
	if opts.PoolDir == "" {
		return MoveResult{}, errors.New("move requires a pool directory")
	}
	if opts.RemovePlaintext && opts.Exclusions == nil {
		return MoveResult{}, errors.New("move with plaintext removal requires exclusions")
	}

	item, err := opts.Store.Item(opts.MediaKey)
	if err != nil {
		return MoveResult{}, err
	}
	if item.LocalPath == "" {
		return MoveResult{}, fmt.Errorf("item %s has no local file in the pool", opts.MediaKey)
	}

	poolRoot, err := os.OpenRoot(opts.PoolDir)
	if err != nil {
		return MoveResult{}, fmt.Errorf("opening pool directory: %w", err)
	}
	defer poolRoot.Close()

	rel, err := relInPool(opts.PoolDir, item.LocalPath)
	if err != nil {
		return MoveResult{}, fmt.Errorf("item path is outside pool: %w", err)
	}
	file, err := poolRoot.Open(rel)
	if err != nil {
		return MoveResult{}, fmt.Errorf("opening pool file: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return MoveResult{}, err
	}

	var sniffBuf [512]byte
	n, readErr := io.ReadFull(file, sniffBuf[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return MoveResult{}, readErr
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return MoveResult{}, err
	}

	filename := item.Filename
	if filename == "" {
		filename = filepath.Base(item.LocalPath)
	}
	mimeType, kind := vault.ClassifyMedia(filename, sniffBuf[:n])

	var thumb []byte
	if kind == vault.KindPhoto && info.Size() <= vault.MaxThumbSourceBytes {
		thumb, err = vault.GenerateThumbIfImage(file, kind)
		if err != nil {
			return MoveResult{}, fmt.Errorf("generating vault thumbnail: %w", err)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return MoveResult{}, err
		}
	}

	meta := vault.BlobMeta{
		Filename:       filename,
		MIME:           mimeType,
		CapturedAt:     item.CapturedAt,
		AddedAt:        time.Now().UTC(),
		Notes:          opts.Notes,
		Tags:           opts.Tags,
		AlbumIDs:       opts.AlbumIDs,
		Kind:           kind,
		SourceMediaKey: item.MediaKey,
	}

	var itemID string
	var sealedSHA256 string
	if opts.Session != nil {
		entry, err := opts.Session.Add(ctx, file, meta, thumb)
		if err != nil {
			return MoveResult{}, err
		}
		itemID = entry.ID
		sealedSHA256 = entry.SHA256
	} else {
		sealed, err := opts.Vault.Seal(ctx, file, meta, thumb)
		if err != nil {
			return MoveResult{}, err
		}
		itemID = sealed.ID
		sealedSHA256 = sealed.SHA256
	}
	_ = file.Close()

	result := MoveResult{ItemID: itemID}
	if !opts.RemovePlaintext {
		return result, nil
	}

	if item.SHA256 != "" && !strings.EqualFold(sealedSHA256, item.SHA256) {
		return result, errors.New("file on disk does not match recorded hash; refusing to delete plaintext copies")
	}

	// Gather the item plus any twin rows sharing the same SHA-256 so moving a
	// deduplicated photo removes every plaintext copy and prevents re-download.
	matching := []store.MediaItem{item}
	seenKeys := map[string]bool{item.MediaKey: true}
	if item.SHA256 != "" {
		twins, err := opts.Store.ItemsBySHA256(item.SHA256)
		if err != nil {
			return result, fmt.Errorf("finding matching copies by sha256: %w", err)
		}
		for _, tw := range twins {
			if !seenKeys[tw.MediaKey] {
				seenKeys[tw.MediaKey] = true
				matching = append(matching, tw)
			}
		}
	}

	mediaKeys := make([]string, 0, len(matching))
	seenPaths := make(map[string]bool, len(matching))
	var localPaths []string
	seenURLs := make(map[string]bool, len(matching))
	var thumbURLs []string
	for _, m := range matching {
		mediaKeys = append(mediaKeys, m.MediaKey)
		if m.LocalPath != "" && !seenPaths[m.LocalPath] {
			seenPaths[m.LocalPath] = true
			localPaths = append(localPaths, m.LocalPath)
		}
		if m.ThumbnailURL != "" && !seenURLs[m.ThumbnailURL] {
			seenURLs[m.ThumbnailURL] = true
			thumbURLs = append(thumbURLs, m.ThumbnailURL)
		}
	}

	// Persist exclusions BEFORE deleting plaintext or forgetting store rows so a
	// crash mid-cleanup never causes the next sync to re-download the secret.
	if err := opts.Exclusions.AddBatch(mediaKeys, sealedSHA256); err != nil {
		return result, fmt.Errorf("recording vault exclusions: %w", err)
	}

	for _, localPath := range localPaths {
		pRel, err := relInPool(opts.PoolDir, localPath)
		if err != nil {
			continue
		}
		if err := poolRoot.Remove(pRel); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return result, fmt.Errorf("removing pool file: %w", err)
			}
			continue
		}
		result.RemovedFiles = append(result.RemovedFiles, localPath)
	}

	if opts.TempDir != "" {
		for _, mk := range mediaKeys {
			if safe := syncer.SafeName(mk); safe != "" {
				part := filepath.Join(opts.TempDir, safe+".part")
				if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
					return result, fmt.Errorf("removing staging file: %w", err)
				}
			}
		}
	}

	if opts.Thumbs != nil {
		for _, mk := range mediaKeys {
			_ = opts.Thumbs.Delete(mk)
		}
	}

	clearedAlbums := make(map[string]bool)
	for _, url := range thumbURLs {
		albumIDs, err := opts.Store.AlbumsByCoverURL(url)
		if err != nil {
			return result, fmt.Errorf("looking up album covers: %w", err)
		}
		for _, albumID := range albumIDs {
			if clearedAlbums[albumID] {
				continue
			}
			clearedAlbums[albumID] = true
			if opts.Thumbs != nil {
				_ = opts.Thumbs.Delete(albumID)
			}
			if err := opts.Store.ClearAlbumCover(albumID); err != nil {
				return result, err
			}
		}
	}

	for _, mk := range mediaKeys {
		if err := opts.Store.Forget(mk); err != nil {
			return result, fmt.Errorf("forgetting library row: %w", err)
		}
	}
	result.RemovedKeys = mediaKeys

	if opts.PhotosDir != "" {
		if _, err := links.Rebuild(opts.Store, opts.PhotosDir); err != nil {
			return result, fmt.Errorf("rebuilding album symlinks: %w", err)
		}
	}

	if err := opts.Store.ScrubWAL(); err != nil {
		return result, fmt.Errorf("scrubbing database WAL: %w", err)
	}

	return result, nil
}

// relInPool computes localPath relative to poolDir and rejects anything that
// escapes or names the pool directory itself.
func relInPool(poolDir, localPath string) (string, error) {
	rel, err := filepath.Rel(poolDir, localPath)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", os.ErrNotExist
	}
	return rel, nil
}
