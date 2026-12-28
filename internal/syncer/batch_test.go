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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gpb/internal/gphotos"
	"gpb/internal/store"
	"gpb/internal/vault"
)

type fakeBatchSource struct {
	*fakeSource

	mu            sync.Mutex
	batchCalls    [][]string
	singleCalls   []string
	batchHandler  func(ctx context.Context, mediaKeys []string, w io.Writer) (gphotos.Download, error)
	singleHandler func(ctx context.Context, mediaKey, albumID string, offset int64, w io.Writer) (gphotos.Download, error)
}

func newFakeBatchSource(base *fakeSource) *fakeBatchSource {
	return &fakeBatchSource{fakeSource: base}
}

func (f *fakeBatchSource) DownloadOriginal(ctx context.Context, mediaKey, albumID string, offset int64, w io.Writer) (gphotos.Download, error) {
	f.mu.Lock()
	f.singleCalls = append(f.singleCalls, mediaKey)
	handler := f.singleHandler
	f.mu.Unlock()

	if handler != nil {
		return handler(ctx, mediaKey, albumID, offset, w)
	}
	return f.fakeSource.DownloadOriginal(ctx, mediaKey, albumID, offset, w)
}

func (f *fakeBatchSource) DownloadBatch(ctx context.Context, mediaKeys []string, w io.Writer) (gphotos.Download, error) {
	copied := append([]string(nil), mediaKeys...)
	f.mu.Lock()
	f.batchCalls = append(f.batchCalls, copied)
	handler := f.batchHandler
	f.mu.Unlock()

	if handler != nil {
		return handler(ctx, copied, w)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, key := range copied {
		item := f.findItem(key)
		name := key + ".jpg"
		if item.IsVideo {
			name = key + ".mp4"
		}
		ew, err := zw.Create(name)
		if err != nil {
			return gphotos.Download{}, err
		}
		if _, err := ew.Write(f.bodies[key]); err != nil {
			return gphotos.Download{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return gphotos.Download{}, err
	}
	if ann, ok := w.(gphotos.Announcer); ok {
		ann.Announce("Photos.zip", 0)
	}
	n, err := w.Write(buf.Bytes())
	if err != nil {
		return gphotos.Download{}, err
	}
	return gphotos.Download{
		Filename:      "Photos.zip",
		ContentType:   "application/zip",
		Size:          int64(n),
		ContentLength: -1,
		AcceptRanges:  "none",
	}, nil
}

func (f *fakeBatchSource) findItem(key string) gphotos.MediaItem {
	for _, items := range f.items {
		for _, item := range items {
			if item.MediaKey == key {
				return item
			}
		}
	}
	return gphotos.MediaItem{MediaKey: key}
}

func (f *fakeBatchSource) batches() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.batchCalls))
	for i, c := range f.batchCalls {
		out[i] = append([]string(nil), c...)
	}
	return out
}

func (f *fakeBatchSource) singles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.singleCalls...)
}

func makeZipBytes(t *testing.T, entries []struct {
	name string
	body []byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		ew, err := zw.Create(e.name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", e.name, err)
		}
		if _, err := ew.Write(e.body); err != nil {
			t.Fatalf("write zip entry %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func useBatchSource(h *harness) *fakeBatchSource {
	bs := newFakeBatchSource(h.source)
	h.syncer.source = bs
	return bs
}

func TestPhotoBatchDownloadsAllInOneZipWithExactSHA256(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.PhotoBatchSize = 5
	h.syncer.options.Workers = 1
	bs := useBatchSource(h)

	keys := []string{"p1", "p2", "p3", "p4", "p5"}
	seedVideoAndPhotos(h, nil, keys, func(key string) string { return "photo-bytes-" + key })

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 5 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 5/0", report.Downloaded, report.Failed)
	}
	if got := bs.batches(); len(got) != 1 || len(got[0]) != 5 {
		t.Fatalf("batch calls = %v, want 1 batch of 5", got)
	}
	if got := bs.singles(); len(got) != 0 {
		t.Fatalf("single calls = %v, want none", got)
	}

	for _, key := range keys {
		item, err := h.store.Item(key)
		if err != nil {
			t.Fatalf("Item(%s): %v", key, err)
		}
		if item.State != store.StateDone {
			t.Errorf("%s state = %s, want done", key, item.State)
		}
		if want := key + ".jpg"; item.Filename != want {
			t.Errorf("%s filename = %q, want %q", key, item.Filename, want)
		}
		disk, err := os.ReadFile(item.LocalPath)
		if err != nil {
			t.Fatalf("reading %s: %v", item.LocalPath, err)
		}
		wantBytes := []byte("photo-bytes-" + key)
		if !bytes.Equal(disk, wantBytes) || item.SHA256 != sha256Hex(wantBytes) {
			t.Errorf("%s content or sha256 mismatch", key)
		}
	}
}

func TestVideoBatchRespectsBatchSizeWorkersPauseBytesAndVideoCap(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 2
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoBatchSize = 2
	h.syncer.options.MaxVideosPerRun = 3
	h.syncer.options.VideoPause = 20 * time.Millisecond
	h.syncer.options.MaxVideoBytesPerRun = 10 << 20
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, []string{"v1", "v2", "v3", "v4"}, nil, func(key string) string { return "video-bytes-" + key })

	var mu sync.Mutex
	var inFlight, maxInFlight int
	var batchWireBytes int64
	bs.batchHandler = func(ctx context.Context, mediaKeys []string, w io.Writer) (gphotos.Download, error) {
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()

		var entries []struct {
			name string
			body []byte
		}
		for _, k := range mediaKeys {
			entries = append(entries, struct {
				name string
				body []byte
			}{name: k + ".mp4", body: h.source.bodies[k]})
		}
		z := makeZipBytes(t, entries)
		n, err := w.Write(z)
		if err != nil {
			return gphotos.Download{}, err
		}
		mu.Lock()
		batchWireBytes += int64(n)
		mu.Unlock()
		return gphotos.Download{Filename: "Photos.zip", Size: int64(n), ContentLength: -1, AcceptRanges: "none"}, nil
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.VideosDownloaded != 3 || report.Downloaded != 3 {
		t.Fatalf("report = downloaded:%d videos:%d, want 3/3", report.Downloaded, report.VideosDownloaded)
	}
	if !report.VideosCapped {
		t.Error("expected VideosCapped to be true with 1 pending video remaining")
	}
	if maxInFlight != 1 {
		t.Errorf("max concurrent video batches = %d, want 1", maxInFlight)
	}
	wantVideoBytes := batchWireBytes + int64(len(h.source.bodies["v3"]))
	if report.VideoBytes != wantVideoBytes || batchWireBytes == 0 {
		t.Errorf("VideoBytes = %d, want wire bytes %d (batch %d + single v3 %d)",
			report.VideoBytes, wantVideoBytes, batchWireBytes, len(h.source.bodies["v3"]))
	}
	got := bs.batches()
	if len(got) != 1 || len(got[0]) != 2 {
		t.Fatalf("batch calls = %v, want 1 batch of 2 (and 1 single for the 3rd video)", got)
	}
	if singles := bs.singles(); len(singles) != 1 {
		t.Fatalf("single calls = %v, want 1 single for the capped 3rd video", singles)
	}
}

func TestMaxItemsPerRunCapsPhotoBatchExactly(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	h.syncer.options.MaxItemsPerRun = 3
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2", "p3", "p4", "p5"}, func(key string) string { return "b-" + key })

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 3 {
		t.Fatalf("downloaded = %d, want 3", report.Downloaded)
	}
	if got := bs.batches(); len(got) != 1 || len(got[0]) != 3 {
		t.Fatalf("batch calls = %v, want 1 batch of 3", got)
	}
}

func TestExistingPartFileStaysOnSingleItemResumePath(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	bs := useBatchSource(h)

	keys := []string{"p1", "p2", "p3", "p4"}
	seedVideoAndPhotos(h, nil, keys, func(key string) string { return "full-content-" + key })

	// Stage a partial file for p2 before running.
	part := partPath(h.temp, "p2")
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, []byte("full-"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 4 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 4/0", report.Downloaded, report.Failed)
	}
	if got := bs.batches(); len(got) != 1 || len(got[0]) != 2 || got[0][0] != "p3" || got[0][1] != "p4" {
		t.Fatalf("batch calls = %v, want [[p3 p4]]", got)
	}
	if singles := bs.singles(); len(singles) != 2 || singles[0] != "p1" || singles[1] != "p2" {
		t.Fatalf("single calls = %v, want [p1 p2]", singles)
	}
	if offsets := h.source.offsets(); len(offsets) != 2 || offsets[0] != 0 || offsets[1] != 5 {
		t.Errorf("range offsets = %v, want [0 5]", offsets)
	}
	for _, key := range keys {
		item, _ := h.store.Item(key)
		disk, err := os.ReadFile(item.LocalPath)
		if err != nil {
			t.Fatalf("reading %s: %v", key, err)
		}
		if want := "full-content-" + key; string(disk) != want {
			t.Errorf("%s bytes = %q, want %q", key, string(disk), want)
		}
	}
}

func TestLivePhotoCountMismatchFallsBackToSingleDownloads(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2"}, func(key string) string { return "photo-" + key })
	bs.batchHandler = func(_ context.Context, _ []string, w io.Writer) (gphotos.Download, error) {
		z := makeZipBytes(t, []struct {
			name string
			body []byte
		}{
			{name: "IMG_0138.jpg", body: []byte("photo-p1")},
			{name: "IMG_0138.mov", body: []byte("live-video-p1")},
			{name: "IMG_0139.jpg", body: []byte("photo-p2")},
		})
		n, err := w.Write(z)
		return gphotos.Download{Filename: "Photos.zip", Size: int64(n)}, err
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 2 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 2/0", report.Downloaded, report.Failed)
	}
	if singles := bs.singles(); len(singles) != 2 {
		t.Fatalf("single fallback calls = %v, want 2", singles)
	}
}

func TestKindMismatchInBatchZipFallsBackToSingleDownloads(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2"}, func(key string) string { return "photo-" + key })
	bs.batchHandler = func(_ context.Context, _ []string, w io.Writer) (gphotos.Download, error) {
		z := makeZipBytes(t, []struct {
			name string
			body []byte
		}{
			{name: "IMG_0001.mp4", body: []byte("wrong-kind")},
			{name: "IMG_0002.jpg", body: []byte("photo-p2")},
		})
		n, err := w.Write(z)
		return gphotos.Download{Filename: "Photos.zip", Size: int64(n)}, err
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 2 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 2/0", report.Downloaded, report.Failed)
	}
	if singles := bs.singles(); len(singles) != 2 {
		t.Fatalf("single fallback calls = %v, want 2", singles)
	}
}

func TestTruncatedAndCorruptBatchZipFallsBackWithoutCommittingPartials(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2"}, func(key string) string { return "photo-" + key })
	goodZip := makeZipBytes(t, []struct {
		name string
		body []byte
	}{
		{name: "p1.jpg", body: []byte("photo-p1")},
		{name: "p2.jpg", body: []byte("photo-p2")},
	})
	bs.batchHandler = func(_ context.Context, _ []string, w io.Writer) (gphotos.Download, error) {
		n, err := w.Write(goodZip[:len(goodZip)/2])
		return gphotos.Download{Filename: "Photos.zip", Size: int64(n)}, err
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 2 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 2/0", report.Downloaded, report.Failed)
	}
	if singles := bs.singles(); len(singles) != 2 {
		t.Fatalf("single fallback calls = %v, want 2", singles)
	}

	// Corrupt CRC inside entry 1 after entry 0 is committed must fall back only for entry 1.
	h2 := newHarness(t, store.SyncAll, nil)
	h2.syncer.options.Workers = 1
	h2.syncer.options.PhotoBatchSize = 5
	bs2 := useBatchSource(h2)
	seedVideoAndPhotos(h2, nil, []string{"p1", "p2"}, func(key string) string { return "photo-" + key })
	var corruptBuf bytes.Buffer
	zw := zip.NewWriter(&corruptBuf)
	for _, e := range []struct {
		name string
		body []byte
	}{
		{name: "p1.jpg", body: []byte("photo-p1")},
		{name: "p2.jpg", body: []byte("photo-p2")},
	} {
		ew, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Store})
		if err != nil {
			t.Fatalf("create stored zip entry %q: %v", e.name, err)
		}
		if _, err := ew.Write(e.body); err != nil {
			t.Fatalf("write stored zip entry %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close stored zip: %v", err)
	}
	corruptZip := corruptBuf.Bytes()
	idx := bytes.Index(corruptZip, []byte("photo-p2"))
	if idx < 0 {
		t.Fatal("could not locate p2 payload in stored zip fixture")
	}
	corruptZip[idx] ^= 0xFF
	bs2.batchHandler = func(_ context.Context, _ []string, w io.Writer) (gphotos.Download, error) {
		n, err := w.Write(corruptZip)
		return gphotos.Download{Filename: "Photos.zip", Size: int64(n)}, err
	}

	report2, err := h2.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	if report2.Downloaded != 2 || report2.Failed != 0 {
		t.Fatalf("second report = downloaded:%d failed:%d, want 2/0", report2.Downloaded, report2.Failed)
	}
	if singles := bs2.singles(); len(singles) != 1 || singles[0] != "p2" {
		t.Fatalf("corrupt entry fallback calls = %v, want [p2]", singles)
	}
	p2, _ := h2.store.Item("p2")
	disk, _ := os.ReadFile(p2.LocalPath)
	if string(disk) != "photo-p2" {
		t.Errorf("p2 bytes = %q, want photo-p2", string(disk))
	}
}

func TestVaultExclusionAndDuplicateHardlinkWorkInsideBatchZip(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 5
	excl := vault.NewExclusions(t.TempDir())
	h.syncer.options.Exclusions = excl
	useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2", "p3"}, func(key string) string {
		if key == "p2" {
			return "excluded-bytes"
		}
		return "shared-bytes"
	})
	if err := excl.Add("", sha256Hex([]byte("excluded-bytes"))); err != nil {
		t.Fatalf("excl.Add: %v", err)
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 2 || report.Skipped != 1 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d skipped:%d failed:%d, want 2/1/0",
			report.Downloaded, report.Skipped, report.Failed)
	}
	if !excl.HasMediaKey("p2") {
		t.Error("expected p2 to be recorded in exclusions")
	}
	if _, err := h.store.Item("p2"); err == nil {
		t.Error("expected excluded p2 to be forgotten from store")
	}

	p1, err := h.store.Item("p1")
	if err != nil {
		t.Fatalf("Item(p1): %v", err)
	}
	p3, err := h.store.Item("p3")
	if err != nil {
		t.Fatalf("Item(p3): %v", err)
	}
	info1, err := os.Stat(p1.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	info3, err := os.Stat(p3.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info1, info3) {
		t.Error("expected duplicate photo p3 in the same batch to share an inode with p1")
	}
}

func TestPhotoBatchRestrictionDisablesBatchingForRestOfRun(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.PhotoBatchSize = 2
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, nil, []string{"p1", "p2", "p3", "p4"}, func(key string) string { return "photo-" + key })
	bs.batchHandler = func(_ context.Context, _ []string, _ io.Writer) (gphotos.Download, error) {
		return gphotos.Download{}, fmt.Errorf("%w: %w", gphotos.ErrSessionRejected, &gphotos.HTTPError{StatusCode: http.StatusForbidden})
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 4 || report.Failed != 0 || report.VideoCooldownTripped {
		t.Fatalf("unexpected report: %+v", report)
	}
	if got := bs.batches(); len(got) != 1 {
		t.Fatalf("expected only 1 batch attempt before disabling photo batching, got %d", len(got))
	}
	if singles := bs.singles(); len(singles) != 4 {
		t.Fatalf("expected 4 single downloads after fallback, got %v", singles)
	}
}

func TestVideoBatchLongRetryAfterTripsCooldownWithoutFallback(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoBatchSize = 3
	h.syncer.options.VideoCooldown = 24 * time.Hour
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, []string{"v1", "v2", "v3"}, []string{"p1"}, func(key string) string { return "b-" + key })
	bs.batchHandler = func(_ context.Context, _ []string, _ io.Writer) (gphotos.Download, error) {
		return gphotos.Download{}, fmt.Errorf("%w: %w",
			gphotos.ErrSignedURLRejected,
			&gphotos.HTTPError{StatusCode: http.StatusForbidden, RetryAfter: 2 * time.Hour})
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !report.VideoCooldownTripped {
		t.Fatal("expected VideoCooldownTripped to be true")
	}
	if report.Downloaded != 1 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 1 photo and 0 failures", report.Downloaded, report.Failed)
	}
	if singles := bs.singles(); len(singles) != 1 || singles[0] != "p1" {
		t.Fatalf("expected 0 video fallback requests (only p1), got %v", singles)
	}
	for _, key := range []string{"v1", "v2", "v3"} {
		item, _ := h.store.Item(key)
		if item.State != store.StateDiscovered || item.FailCount != 0 {
			t.Errorf("%s = state:%s fail_count:%d, want discovered/0", key, item.State, item.FailCount)
		}
	}
}

func TestVideoBatchPlain403FallsBackAndTripsBreakerOnThirdVideo(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoBatchSize = 5
	h.syncer.options.VideoBreakerThreshold = 3
	h.syncer.options.VideoCooldown = 24 * time.Hour
	bs := useBatchSource(h)

	keys := []string{"v1", "v2", "v3", "v4", "v5"}
	seedVideoAndPhotos(h, keys, nil, func(key string) string { return "b-" + key })
	plain403 := fmt.Errorf("%w: %w", gphotos.ErrSignedURLRejected, &gphotos.HTTPError{StatusCode: http.StatusForbidden})
	bs.batchHandler = func(_ context.Context, _ []string, _ io.Writer) (gphotos.Download, error) {
		return gphotos.Download{}, plain403
	}
	for _, key := range keys {
		h.source.failWith[key] = plain403
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !report.VideoCooldownTripped {
		t.Fatal("expected VideoCooldownTripped to be true")
	}
	if report.Failed != 2 {
		t.Errorf("failed = %d, want 2 (v3 trips cooldown and v4/v5 stay unattempted)", report.Failed)
	}
	// Each ErrSignedURLRejected retries at most once (2 attempts per video) before tripping on v3.
	if singles := bs.singles(); len(singles) != 6 {
		t.Fatalf("single fallback calls = %v, want 6 (2 attempts each for v1, v2, v3)", singles)
	}
	for _, key := range []string{"v3", "v4", "v5"} {
		item, _ := h.store.Item(key)
		if item.State != store.StateDiscovered || item.FailCount != 0 {
			t.Errorf("%s = state:%s fail_count:%d, want discovered/0", key, item.State, item.FailCount)
		}
	}
}

func TestDiscardStalePartsRemovesBatchZips(t *testing.T) {
	temp := t.TempDir()
	staleZip := filepath.Join(temp, "batch-1"+batchZipExtension)
	keptPart := filepath.Join(temp, "keepme.part")
	stalePart := filepath.Join(temp, "dropme.part")
	for _, p := range []string{staleZip, keptPart, stalePart} {
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	discarded, err := discardStaleParts(temp, map[string]bool{"keepme": true})
	if err != nil {
		t.Fatalf("discardStaleParts: %v", err)
	}
	if discarded != 2 {
		t.Errorf("discarded = %d, want 2", discarded)
	}
	if _, err := os.Stat(staleZip); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale batch zip still exists: %v", err)
	}
	if _, err := os.Stat(keptPart); err != nil {
		t.Errorf("kept part was deleted: %v", err)
	}
}

func TestSanitizeZipFilenameStripsDirectories(t *testing.T) {
	cases := map[string]string{
		"IMG_0001.JPG":          "IMG_0001.JPG",
		"sub/dir/IMG_0001.JPG":  "IMG_0001.JPG",
		`../../evil\escape.jpg`: "escape.jpg",
		"/":                     "",
		".":                     "",
		"..":                    "",
		"":                      "",
	}
	for in, want := range cases {
		if got := sanitizeZipFilename(in); got != want {
			t.Errorf("sanitizeZipFilename(%q) = %q, want %q", in, got, want)
		}
	}
	if !strings.HasSuffix(batchZipExtension, ".batchzip") {
		t.Errorf("unexpected batchZipExtension %q", batchZipExtension)
	}
}

func TestVideoBatchFallbackHonorsByteCapAndPause(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.VideoBatchSize = 3
	h.syncer.options.MaxVideoBytesPerRun = 50
	h.syncer.options.VideoPause = 30 * time.Millisecond
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, []string{"v1", "v2", "v3"}, nil, func(string) string {
		return strings.Repeat("v", 30)
	})
	bs.batchHandler = func(_ context.Context, _ []string, w io.Writer) (gphotos.Download, error) {
		// Write 25 wire bytes before failing so v1 fallback (30 bytes) pushes total to 55 >= 50.
		_, _ = w.Write(bytes.Repeat([]byte("z"), 25))
		return gphotos.Download{}, gphotos.ErrTruncated
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.VideosDownloaded != 1 {
		t.Errorf("VideosDownloaded = %d, want 1 (fallback should stop once MaxVideoBytesPerRun is crossed)", report.VideosDownloaded)
	}
	if singles := bs.singles(); len(singles) != 1 || singles[0] != "v1" {
		t.Errorf("fallback singles = %v, want only [v1]", singles)
	}
	for _, key := range []string{"v2", "v3"} {
		item, err := h.store.Item(key)
		if err != nil || item.State != store.StateDiscovered || item.FailCount != 0 {
			t.Errorf("%s = state:%s fail_count:%d (err %v), want discovered/0", key, item.State, item.FailCount, err)
		}
	}
}

func TestPermanentBatchErrorDisablesVideoAndPhotoBatchingForRun(t *testing.T) {
	h := newHarness(t, store.SyncAll, nil)
	h.syncer.options.Workers = 1
	h.syncer.options.VideoWorkers = 1
	h.syncer.options.PhotoBatchSize = 2
	h.syncer.options.VideoBatchSize = 2
	bs := useBatchSource(h)

	seedVideoAndPhotos(h, []string{"v1", "v2", "v3", "v4"}, []string{"p1", "p2", "p3", "p4"}, func(key string) string {
		return "bytes-" + key
	})
	bs.batchHandler = func(_ context.Context, _ []string, _ io.Writer) (gphotos.Download, error) {
		return gphotos.Download{}, gphotos.ErrProtocolDrift
	}

	report, err := h.syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Downloaded != 8 || report.Failed != 0 {
		t.Fatalf("report = downloaded:%d failed:%d, want 8/0", report.Downloaded, report.Failed)
	}
	// At most 1 video batch attempt + 1 photo batch attempt before both are disabled for the run.
	if got := bs.batches(); len(got) != 2 {
		t.Fatalf("expected 2 batch attempts total (1 video, 1 photo), got %d: %v", len(got), got)
	}
}

func TestValidateBatchArchiveRejectsExtensionlessJPEGInVideoSlotAndBlankName(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("clip_no_ext")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 16, 'J', 'F', 'I', 'F'})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if reason := validateBatchArchive(zr.File, []store.MediaItem{{MediaKey: "v1", IsVideo: true}}); reason == "" {
		t.Error("expected extensionless JPEG in a video slot to be rejected")
	}

	var blankBuf bytes.Buffer
	zw2 := zip.NewWriter(&blankBuf)
	w2, err := zw2.Create("   ")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("photo"))
	if err := zw2.Close(); err != nil {
		t.Fatal(err)
	}
	zr2, err := zip.NewReader(bytes.NewReader(blankBuf.Bytes()), int64(blankBuf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if reason := validateBatchArchive(zr2.File, []store.MediaItem{{MediaKey: "p1", IsVideo: false}}); reason == "" {
		t.Error("expected whitespace-only ZIP filename to be rejected")
	}
}
