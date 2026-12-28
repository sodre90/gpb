package syncer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/store"
)

func (s *Syncer) nextBatchID() int64 {
	return s.batchSeq.Add(1)
}

// batchMeter wraps a batch download writer so gphotos.Fetch updates total bytes on the live board
// without replacing the batch label with "Photos.zip".
type batchMeter struct {
	item  *inFlightItem
	inner io.Writer
}

func (m *batchMeter) Write(p []byte) (int, error) {
	written, err := m.inner.Write(p)
	m.item.advance(int64(written))
	return written, err
}

func (m *batchMeter) Announce(_ string, total int64) {
	m.item.announced("", total)
}

var _ gphotos.Announcer = (*batchMeter)(nil)

func (s *Syncer) downloadBatch(
	ctx context.Context,
	items []store.MediaItem,
	vg *videoGuard,
	photoBatchDisabled *atomic.Bool,
	videoBatchDisabled *atomic.Bool,
	runSingle func(store.MediaItem),
	recordOutcome func(store.MediaItem, int64, error),
) {
	batchSrc, canBatch := s.source.(BatchSource)
	if !canBatch {
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			runSingle(item)
		}
		return
	}

	isVideo := items[0].IsVideo
	kind := "photos"
	if isVideo {
		kind = "videos"
	}

	eligible, firstAlbumID := s.filterBatchItems(ctx, items, isVideo, vg, recordOutcome)
	if len(eligible) == 0 {
		return
	}
	if len(eligible) == 1 {
		runSingle(eligible[0])
		return
	}

	fallbackSingles := func(remainder []store.MediaItem) {
		for _, rest := range remainder {
			s.revertToDiscovered(rest.MediaKey)
		}
		for i, item := range remainder {
			if ctx.Err() != nil {
				return
			}
			if isVideo && vg != nil {
				if vg.isInCooldown() || vg.hitByteCap() {
					return
				}
				if i > 0 {
					if pause := vg.pauseDuration(); pause > 0 {
						if err := s.pauseVideo(ctx, pause, vg); err != nil {
							return
						}
						if vg.isInCooldown() || vg.hitByteCap() {
							return
						}
					}
				}
			}
			runSingle(item)
		}
	}

	// Avoid hitting pLFTfd if a sibling worker disabled batching or entered cooldown while
	// this batch was already in transit from the feeder.
	if isVideo {
		if vg != nil && vg.isInCooldown() {
			for _, item := range eligible {
				s.revertToDiscovered(item.MediaKey)
			}
			return
		}
		if videoBatchDisabled.Load() {
			fallbackSingles(eligible)
			return
		}
	} else if photoBatchDisabled.Load() || (vg != nil && vg.isInCooldown()) {
		fallbackSingles(eligible)
		return
	}

	var marked []store.MediaItem
	for _, item := range eligible {
		if err := s.store.SetItemState(item.MediaKey, store.StateDownloading); err != nil {
			recordOutcome(item, 0, s.recordFailure(ctx, item.MediaKey, err))
			continue
		}
		marked = append(marked, item)
	}
	if len(marked) == 0 {
		return
	}
	if len(marked) == 1 {
		s.revertToDiscovered(marked[0].MediaKey)
		runSingle(marked[0])
		return
	}
	eligible = marked

	if isVideo && vg != nil && vg.isInCooldown() {
		for _, item := range eligible {
			s.revertToDiscovered(item.MediaKey)
		}
		return
	}

	if err := os.MkdirAll(s.tempDir, 0o755); err != nil {
		log.Printf("syncer: preparing staging directory for batch of %d %s: %v", len(eligible), kind, err)
		fallbackSingles(eligible)
		return
	}

	zipPath := filepath.Join(s.tempDir, fmt.Sprintf("batch-%d%s", s.nextBatchID(), batchZipExtension))
	defer os.Remove(zipPath)

	zipFile, err := os.OpenFile(zipPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		log.Printf("syncer: creating staging archive for batch of %d %s: %v", len(eligible), kind, err)
		fallbackSingles(eligible)
		return
	}

	keys := make([]string, len(eligible))
	for i, item := range eligible {
		keys[i] = item.MediaKey
	}

	flight := s.inFlight.start(store.MediaItem{
		MediaKey: "batch:" + eligible[0].MediaKey,
		Filename: fmt.Sprintf("batch of %d %s", len(eligible), kind),
	}, firstAlbumID)

	var inner io.Writer = zipFile
	if isVideo && vg != nil {
		inner = &countingWriter{inner: zipFile, add: vg.addBytes}
	}
	writer := &batchMeter{item: flight, inner: inner}

	_, dlErr := batchSrc.DownloadBatch(ctx, keys, writer)
	closeErr := zipFile.Close()
	flight.done()

	if dlErr != nil {
		_ = os.Remove(zipPath)
		if ctx.Err() != nil {
			return
		}
		if isVideo && vg != nil && isVideoRestrictionError(dlErr) && retryAfterOf(dlErr) >= time.Hour {
			_, _ = vg.noteRestrictionFailure(dlErr)
			for _, item := range eligible {
				s.revertToDiscovered(item.MediaKey)
			}
			log.Printf("syncer: video cooldown tripped on batch download of %d videos: %v", len(eligible), dlErr)
			return
		}
		if isPermanentBatchFailure(dlErr) {
			if isVideo {
				videoBatchDisabled.Store(true)
			} else {
				photoBatchDisabled.Store(true)
			}
		} else if !isVideo && isPhotoBatchRestrictionError(dlErr) {
			photoBatchDisabled.Store(true)
		}
		log.Printf("syncer: batch download of %d %s failed, falling back to single downloads: %v", len(eligible), kind, dlErr)
		fallbackSingles(eligible)
		return
	}
	if closeErr != nil {
		_ = os.Remove(zipPath)
		log.Printf("syncer: closing batch archive of %d %s failed, falling back to single downloads: %v", len(eligible), kind, closeErr)
		fallbackSingles(eligible)
		return
	}

	archive, err := zip.OpenReader(zipPath)
	if err != nil {
		_ = os.Remove(zipPath)
		log.Printf("syncer: batch archive of %d %s could not be opened, falling back to single downloads: %v", len(eligible), kind, err)
		fallbackSingles(eligible)
		return
	}

	if reason := validateBatchArchive(archive.File, eligible); reason != "" {
		_ = archive.Close()
		_ = os.Remove(zipPath)
		log.Printf("syncer: batch archive of %d %s rejected (%s), falling back to single downloads", len(eligible), kind, reason)
		fallbackSingles(eligible)
		return
	}

	for i, item := range eligible {
		entry := archive.File[i]
		entryName := sanitizeZipFilename(entry.Name)
		part := partPath(s.tempDir, item.MediaKey)

		result, extractErr := extractZipEntry(entry, entryName, part)
		if extractErr != nil {
			_ = os.Remove(part)
			if isCorruptZipError(extractErr) {
				_ = archive.Close()
				_ = os.Remove(zipPath)
				log.Printf("syncer: corrupt entry %d in batch of %d %s (%v), falling back for remaining %d item(s)",
					i, len(eligible), kind, extractErr, len(eligible)-i)
				fallbackSingles(eligible[i:])
				return
			}
			_ = archive.Close()
			_ = os.Remove(zipPath)
			recordOutcome(item, 0, s.recordFailure(ctx, item.MediaKey, extractErr))
			for _, rest := range eligible[i+1:] {
				s.revertToDiscovered(rest.MediaKey)
			}
			return
		}

		if s.isExcludedSHA256(result.SHA256) {
			if removeErr := os.Remove(part); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				log.Printf("syncer: discarding an excluded batch partial: %v", removeErr)
			}
			if addErr := s.options.Exclusions.Add(item.MediaKey, ""); addErr != nil {
				log.Printf("syncer: recording an excluded media key: %v", addErr)
			}
			if forgetErr := s.store.Forget(item.MediaKey); forgetErr != nil {
				log.Printf("syncer: forgetting an excluded item: %v", forgetErr)
			}
			recordOutcome(item, 0, errExcludedByVault)
			continue
		}

		final := poolPath(s.poolDir, withFilename(item, result.Filename))
		if !s.commitSharingAHeldCopy(item, result, part, final) {
			if err := commit(part, final); err != nil {
				_ = os.Remove(part)
				_ = archive.Close()
				_ = os.Remove(zipPath)
				recordOutcome(item, 0, s.recordFailure(ctx, item.MediaKey, err))
				for _, rest := range eligible[i+1:] {
					s.revertToDiscovered(rest.MediaKey)
				}
				return
			}
		}

		result.Path = final
		if err := s.recordSuccess(item, result); err != nil {
			_ = archive.Close()
			_ = os.Remove(zipPath)
			// Match downloadOneWithGuard: do not call MarkFailed after MarkDownloaded may have
			// already committed the item as done.
			recordOutcome(item, 0, err)
			for _, rest := range eligible[i+1:] {
				s.revertToDiscovered(rest.MediaKey)
			}
			return
		}

		if isVideo && vg != nil {
			vg.noteSuccess()
		}
		recordOutcome(item, result.Size, nil)
	}

	_ = archive.Close()
}

func (s *Syncer) filterBatchItems(
	ctx context.Context,
	items []store.MediaItem,
	isVideo bool,
	vg *videoGuard,
	recordOutcome func(store.MediaItem, int64, error),
) (eligible []store.MediaItem, firstAlbumID string) {
	for _, item := range items {
		if store.IsLocalKey(item.MediaKey) {
			recordOutcome(item, 0, errLocalItem)
			continue
		}
		if isVideo && vg != nil && vg.isInCooldown() {
			s.revertToDiscovered(item.MediaKey)
			continue
		}
		albumID, err := s.store.AlbumForItem(item.MediaKey)
		if err != nil {
			recordOutcome(item, 0, s.recordFailure(ctx, item.MediaKey, err))
			continue
		}
		if albumID == "" {
			recordOutcome(item, 0, errNoFollowedAlbum)
			continue
		}
		if firstAlbumID == "" {
			firstAlbumID = albumID
		}
		eligible = append(eligible, item)
	}
	return eligible, firstAlbumID
}

func isPhotoBatchRestrictionError(err error) bool {
	if isVideoRestrictionError(err) {
		return true
	}
	var httpErr *gphotos.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusForbidden
}

func isPermanentBatchFailure(err error) bool {
	if errors.Is(err, gphotos.ErrProtocolDrift) || errors.Is(err, gphotos.ErrUnknownContentHost) {
		return true
	}
	var httpErr *gphotos.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 && !httpErr.Retryable() &&
		httpErr.StatusCode != http.StatusUnauthorized && httpErr.StatusCode != http.StatusForbidden
}

func validateBatchArchive(entries []*zip.File, items []store.MediaItem) string {
	if len(entries) != len(items) {
		return fmt.Sprintf("expected %d entries, got %d", len(items), len(entries))
	}
	for i, entry := range entries {
		if entry.FileInfo().IsDir() {
			return fmt.Sprintf("entry %d is a directory", i)
		}
		name := sanitizeZipFilename(entry.Name)
		if name == "" || safeName(name) == "" {
			return fmt.Sprintf("entry %d has an unusable filename", i)
		}
		if !zipEntryKindCompatible(entry, items[i].IsVideo) {
			if items[i].IsVideo {
				return fmt.Sprintf("entry %d (%q) does not look like a video", i, name)
			}
			return fmt.Sprintf("entry %d (%q) looks like a video in a photo slot", i, name)
		}
	}
	return ""
}

func zipEntryKindCompatible(entry *zip.File, expectVideo bool) bool {
	ext := strings.ToLower(path.Ext(sanitizeZipFilename(entry.Name)))
	if expectVideo {
		if isStillImageExtension(ext) {
			return false
		}
		head, ok := peekZipEntry(entry, 16)
		if !ok {
			return true
		}
		return !looksLikeStillImageHeader(head)
	}
	if isVideoExtension(ext) {
		return false
	}
	head, ok := peekZipEntry(entry, 16)
	if !ok {
		// Let extraction catch corrupt or unreadable entries and fall back for that remainder.
		return true
	}
	return !looksLikeVideoHeader(head)
}

func peekZipEntry(entry *zip.File, n int) ([]byte, bool) {
	rc, err := entry.Open()
	if err != nil {
		return nil, false
	}
	defer rc.Close()

	buf := make([]byte, n)
	read, err := io.ReadFull(rc, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false
	}
	return buf[:read], true
}

func isVideoExtension(ext string) bool {
	switch ext {
	case ".mp4", ".mov", ".m4v", ".mkv", ".webm", ".avi", ".3gp", ".3g2", ".mts", ".m2ts", ".wmv", ".flv", ".mpg", ".mpeg", ".ogv", ".m2v", ".asf":
		return true
	default:
		return false
	}
}

func isStillImageExtension(ext string) bool {
	switch ext {
	case ".jpg", ".jpeg", ".png", ".heic", ".heif", ".gif", ".webp", ".bmp", ".tif", ".tiff", ".dng", ".cr2", ".cr3", ".nef", ".arw", ".raf", ".orf", ".rw2", ".avif", ".jxl":
		return true
	default:
		return false
	}
}

func looksLikeStillImageHeader(head []byte) bool {
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return true
	case bytes.HasPrefix(head, []byte("\x89PNG")):
		return true
	case bytes.HasPrefix(head, []byte("GIF8")):
		return true
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return true
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		switch string(head[8:12]) {
		case "heic", "heix", "mif1", "msf1", "heim", "heis", "avif", "avis":
			return true
		}
	}
	return false
}

func looksLikeVideoHeader(head []byte) bool {
	if bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3}) {
		return true
	}
	if len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "AVI " {
		return true
	}
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		switch string(head[8:12]) {
		case "isom", "iso2", "mp41", "mp42", "avc1", "qt  ", "M4V ", "M4VP",
			"3gp4", "3gp5", "3gp6", "3g2a", "MSNV", "f4v ", "dash":
			return true
		}
	}
	return false
}

func extractZipEntry(entry *zip.File, entryName, part string) (downloaded, error) {
	rc, err := entry.Open()
	if err != nil {
		return downloaded{}, err
	}
	defer rc.Close()

	file, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return downloaded{}, fmt.Errorf("opening the staging file: %w", err)
	}

	digest := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(file, digest), rc)
	if copyErr != nil {
		_ = file.Close()
		return downloaded{}, copyErr
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return downloaded{}, fmt.Errorf("flushing the staging file: %w", err)
	}
	if err := file.Close(); err != nil {
		return downloaded{}, fmt.Errorf("closing the staging file: %w", err)
	}

	return downloaded{
		Size:     written,
		SHA256:   hex.EncodeToString(digest.Sum(nil)),
		Filename: entryName,
	}, nil
}

func isCorruptZipError(err error) bool {
	return errors.Is(err, zip.ErrChecksum) ||
		errors.Is(err, zip.ErrFormat) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF)
}

func sanitizeZipFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(path.Clean("/" + name))
	if name == "/" || name == "." {
		return ""
	}
	return name
}
