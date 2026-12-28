package vault

import (
	"bytes"
	"context"
	"crypto/hpke"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func TestThumbCacheLRUEvictionAndZeroing(t *testing.T) {
	c := newThumbCache(10)

	a, err := c.getOrLoad("a", "h1", func() ([]byte, error) { return []byte("aaaa"), nil })
	if err != nil || string(a) != "aaaa" {
		t.Fatalf("load a: got %q err=%v", a, err)
	}
	b, err := c.getOrLoad("b", "h1", func() ([]byte, error) { return []byte("bbbb"), nil })
	if err != nil || string(b) != "bbbb" {
		t.Fatalf("load b: got %q err=%v", b, err)
	}

	rawA := c.entries["a"].Value.(*thumbCacheEntry).data
	rawB := c.entries["b"].Value.(*thumbCacheEntry).data

	// Touch "a" so "b" becomes least recently used.
	aHit, err := c.getOrLoad("a", "h1", func() ([]byte, error) {
		t.Fatal("expected cache hit for a")
		return nil, nil
	})
	if err != nil || string(aHit) != "aaaa" {
		t.Fatalf("hit a: got %q err=%v", aHit, err)
	}

	// Inserting "c" (4 bytes) exceeds 10 bytes (12 > 10), evicting "b".
	if _, err := c.getOrLoad("c", "h1", func() ([]byte, error) { return []byte("cccc"), nil }); err != nil {
		t.Fatalf("load c: %v", err)
	}
	if _, ok := c.entries["b"]; ok {
		t.Fatal("expected b to be evicted")
	}
	if !allZero(rawB) {
		t.Fatalf("expected evicted slice for b to be zeroed, got %v", rawB)
	}
	if _, ok := c.entries["a"]; !ok {
		t.Fatal("expected a to remain cached after touch")
	}
	if string(rawA) != "aaaa" {
		t.Fatalf("expected a data intact, got %q", rawA)
	}
	if c.curBytes != 8 {
		t.Fatalf("curBytes = %d, want 8", c.curBytes)
	}

	// Oversized entry is returned without caching or evicting existing items.
	big, err := c.getOrLoad("big", "h1", func() ([]byte, error) { return bytes.Repeat([]byte{9}, 16), nil })
	if err != nil || len(big) != 16 {
		t.Fatalf("load big: len=%d err=%v", len(big), err)
	}
	if _, ok := c.entries["big"]; ok {
		t.Fatal("expected oversized entry not to be cached")
	}
	if c.curBytes != 8 {
		t.Fatalf("curBytes after oversized = %d, want 8", c.curBytes)
	}

	// Remove zeroes and deletes the entry.
	c.remove("a")
	if !allZero(rawA) {
		t.Fatalf("expected removed slice for a to be zeroed, got %v", rawA)
	}
	if _, ok := c.entries["a"]; ok {
		t.Fatal("expected a removed")
	}
	if c.curBytes != 4 {
		t.Fatalf("curBytes after remove = %d, want 4", c.curBytes)
	}

	// Clear zeroes all remaining entries and locks the cache.
	rawC := c.entries["c"].Value.(*thumbCacheEntry).data
	c.clear()
	if !allZero(rawC) {
		t.Fatalf("expected cleared slice for c to be zeroed, got %v", rawC)
	}
	if c.curBytes != 0 || len(c.entries) != 0 || c.order.Len() != 0 {
		t.Fatalf("expected empty cache after clear, curBytes=%d entries=%d order=%d", c.curBytes, len(c.entries), c.order.Len())
	}
	if _, err := c.getOrLoad("c", "h1", func() ([]byte, error) { return []byte("x"), nil }); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked after clear, got %v", err)
	}
}

func TestThumbCacheMutatingReturnedSliceDoesNotCorrupt(t *testing.T) {
	c := newThumbCache(1024)
	orig := []byte("secret-thumb")

	first, err := c.getOrLoad("x", "h1", func() ([]byte, error) { return append([]byte(nil), orig...), nil })
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	first[0] = 'X'

	second, err := c.getOrLoad("x", "h1", func() ([]byte, error) {
		t.Fatal("unexpected reload")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if !bytes.Equal(second, orig) {
		t.Fatalf("cached entry corrupted by mutating first return: got %q want %q", second, orig)
	}
	second[1] = 'Y'

	third, err := c.getOrLoad("x", "h1", func() ([]byte, error) {
		t.Fatal("unexpected reload")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("third load: %v", err)
	}
	if !bytes.Equal(third, orig) {
		t.Fatalf("cached entry corrupted by mutating hit return: got %q want %q", third, orig)
	}
}

func TestThumbCacheInflightAfterClearAndSingleflight(t *testing.T) {
	t.Run("singleflight collapses concurrent loads", func(t *testing.T) {
		c := newThumbCache(1024)
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})

		const n = 12
		var wg sync.WaitGroup
		results := make([][]byte, n)
		errs := make([]error, n)

		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				b, err := c.getOrLoad("same", "h1", func() ([]byte, error) {
					if calls.Add(1) == 1 {
						close(started)
					}
					<-release
					return []byte("shared-thumb"), nil
				})
				results[idx] = b
				errs[idx] = err
			}(i)
		}

		<-started
		time.Sleep(10 * time.Millisecond)
		close(release)
		wg.Wait()

		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 load call, got %d", got)
		}
		for i := 0; i < n; i++ {
			if errs[i] != nil || string(results[i]) != "shared-thumb" {
				t.Fatalf("waiter %d: got %q err=%v", i, results[i], errs[i])
			}
		}
		// Mutate every returned slice to confirm none alias each other or the cache.
		for i := 0; i < n; i++ {
			results[i][0] = byte('A' + i)
		}
		hit, err := c.getOrLoad("same", "h1", func() ([]byte, error) {
			t.Fatal("unexpected reload")
			return nil, nil
		})
		if err != nil || string(hit) != "shared-thumb" {
			t.Fatalf("cache corrupted after mutating singleflight results: %q err=%v", hit, err)
		}
	})

	t.Run("in-flight load completing after clear returns ErrLocked and does not repopulate", func(t *testing.T) {
		c := newThumbCache(1024)
		started := make(chan struct{})
		release := make(chan struct{})
		loaded := []byte("sensitive-thumb")

		var (
			wg      sync.WaitGroup
			err1    error
			err2    error
			got1    []byte
			got2    []byte
			waiterS = make(chan struct{})
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			got1, err1 = c.getOrLoad("k", "h1", func() ([]byte, error) {
				close(started)
				<-release
				return loaded, nil
			})
		}()

		<-started
		wg.Add(1)
		go func() {
			defer wg.Done()
			close(waiterS)
			got2, err2 = c.getOrLoad("k", "h1", func() ([]byte, error) {
				return []byte("should-not-run"), nil
			})
		}()
		<-waiterS
		time.Sleep(10 * time.Millisecond)
		c.clear()
		close(release)
		wg.Wait()

		if !errors.Is(err1, ErrLocked) || got1 != nil {
			t.Fatalf("leader: got %v err=%v, want nil ErrLocked", got1, err1)
		}
		if !errors.Is(err2, ErrLocked) || got2 != nil {
			t.Fatalf("waiter: got %v err=%v, want nil ErrLocked", got2, err2)
		}
		if !allZero(loaded) {
			t.Fatalf("expected loaded slice zeroed after clear, got %v", loaded)
		}
		if c.curBytes != 0 || len(c.entries) != 0 || len(c.inflight) != 0 {
			t.Fatalf("cache not empty after clear+inflight: curBytes=%d entries=%d inflight=%d", c.curBytes, len(c.entries), len(c.inflight))
		}
	})

	t.Run("panic in load cleans up inflight and unblocks waiter", func(t *testing.T) {
		c := newThumbCache(1024)
		started := make(chan struct{})
		release := make(chan struct{})
		panicked := make(chan struct{})

		go func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("expected panic from load")
				}
				close(panicked)
			}()
			_, _ = c.getOrLoad("boom", "h1", func() ([]byte, error) {
				close(started)
				<-release
				panic("kaboom")
			})
		}()

		<-started
		waiterErr := make(chan error, 1)
		waiterStarted := make(chan struct{})
		go func() {
			close(waiterStarted)
			_, err := c.getOrLoad("boom", "h1", func() ([]byte, error) {
				return []byte("unexpected"), nil
			})
			waiterErr <- err
		}()
		<-waiterStarted
		time.Sleep(10 * time.Millisecond)
		close(release)
		<-panicked
		if err := <-waiterErr; !errors.Is(err, errThumbLoadPanicked) {
			t.Fatalf("expected errThumbLoadPanicked for waiter after leader panic, got %v", err)
		}
		if len(c.inflight) != 0 {
			t.Fatalf("expected inflight cleared after panic, got %d", len(c.inflight))
		}
	})

	t.Run("pruneMissing removes and zeroes stale entries", func(t *testing.T) {
		c := newThumbCache(1024)
		_, _ = c.getOrLoad("keep", "h1", func() ([]byte, error) { return []byte("kept-bytes"), nil })
		_, _ = c.getOrLoad("gone", "h2", func() ([]byte, error) { return []byte("gone-bytes"), nil })
		rawGone := c.entries["gone"].Value.(*thumbCacheEntry).data

		c.pruneMissing(map[string]int{"keep": 0})
		if !allZero(rawGone) {
			t.Fatal("expected pruned entry bytes to be zeroed")
		}
		if _, ok := c.entries["gone"]; ok {
			t.Fatal("expected pruned entry removed from cache")
		}
		if _, ok := c.entries["keep"]; !ok {
			t.Fatal("expected kept entry to remain in cache")
		}
	})

	t.Run("singleflight zeroes transient flight.data after last waiter finishes", func(t *testing.T) {
		c := newThumbCache(4) // smaller than payload so it is not stored in entries
		started := make(chan struct{})
		release := make(chan struct{})
		var rawLoaded []byte

		leaderDone := make(chan []byte, 1)
		go func() {
			got, _ := c.getOrLoad("oversize", "h1", func() ([]byte, error) {
				rawLoaded = []byte("secret-oversize-thumb")
				close(started)
				<-release
				return rawLoaded, nil
			})
			leaderDone <- got
		}()
		<-started

		waiterDone := make(chan []byte, 1)
		go func() {
			got, _ := c.getOrLoad("oversize", "h1", func() ([]byte, error) {
				return nil, errors.New("unexpected")
			})
			waiterDone <- got
		}()
		// Wait until waiter registers on the flight.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			c.mu.Lock()
			f := c.inflight["oversize"]
			ready := f != nil && f.waiters == 1
			c.mu.Unlock()
			if ready {
				break
			}
			time.Sleep(time.Millisecond)
		}
		close(release)
		gotL := <-leaderDone
		gotW := <-waiterDone
		if string(gotL) != "secret-oversize-thumb" || string(gotW) != "secret-oversize-thumb" {
			t.Fatalf("unexpected outputs: leader=%q waiter=%q", gotL, gotW)
		}
		if !allZero(rawLoaded) {
			t.Fatal("expected transient flight.data to be zeroed after last waiter finished")
		}
	})
}

func TestSessionReadThumbnailCachingLockDeleteAndConcurrency(t *testing.T) {
	v, _, _ := testVault(t)
	thumb1 := randomBytes(t, 1200)
	data1 := randomBytes(t, ChunkSize+200)
	item1, err := v.Seal(context.Background(), bytes.NewReader(data1), BlobMeta{Filename: "img1.jpg", Kind: KindPhoto}, thumb1)
	if err != nil {
		t.Fatalf("Seal item1: %v", err)
	}
	thumb2 := randomBytes(t, 800)
	data2 := randomBytes(t, 4096)
	item2, err := v.Seal(context.Background(), bytes.NewReader(data2), BlobMeta{Filename: "img2.jpg", Kind: KindPhoto}, thumb2)
	if err != nil {
		t.Fatalf("Seal item2: %v", err)
	}
	noThumb, err := v.Seal(context.Background(), bytes.NewReader([]byte("plain")), BlobMeta{Filename: "plain.txt", Kind: KindFile}, nil)
	if err != nil {
		t.Fatalf("Seal noThumb: %v", err)
	}

	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}

	// ReadThumbnail caches item1 and item2 in RAM.
	got1, err := s.ReadThumbnail(item1.ID)
	if err != nil || !bytes.Equal(got1, thumb1) {
		t.Fatalf("ReadThumbnail item1: err=%v mismatch=%v", err, !bytes.Equal(got1, thumb1))
	}
	got2, err := s.ReadThumbnail(item2.ID)
	if err != nil || !bytes.Equal(got2, thumb2) {
		t.Fatalf("ReadThumbnail item2: err=%v mismatch=%v", err, !bytes.Equal(got2, thumb2))
	}
	gotNone, err := s.ReadThumbnail(noThumb.ID)
	if err != nil || gotNone != nil {
		t.Fatalf("ReadThumbnail noThumb: got %v err=%v, want nil nil", gotNone, err)
	}

	// Prove item1 is served from RAM by removing its blob file temporarily.
	blob1Path := filepath.Join(v.blobsDir(), item1.ID+".gpbv")
	blob1Bytes, err := os.ReadFile(blob1Path)
	if err != nil {
		t.Fatalf("read blob1: %v", err)
	}
	if err := os.Remove(blob1Path); err != nil {
		t.Fatalf("remove blob1: %v", err)
	}
	got1Cached, err := s.ReadThumbnail(item1.ID)
	if err != nil || !bytes.Equal(got1Cached, thumb1) {
		t.Fatalf("expected cached thumbnail for item1 without disk file, err=%v", err)
	}
	if err := os.WriteFile(blob1Path, blob1Bytes, 0o600); err != nil {
		t.Fatalf("restore blob1: %v", err)
	}

	// Concurrent ReadThumbnail and OpenBlob calls run safely under -race.
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			b, err := s.ReadThumbnail(item1.ID)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(b, thumb1) {
				errs <- errors.New("concurrent ReadThumbnail mismatch")
			}
		}()
		go func() {
			defer wg.Done()
			br, err := s.OpenBlob(item1.ID)
			if err != nil {
				errs <- err
				return
			}
			defer br.Close()
			got, err := io.ReadAll(br)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, data1) {
				errs <- errors.New("concurrent OpenBlob mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent access error: %v", err)
	}

	// Delete removes and zeroes cached entry.
	cacheRef := s.thumbs
	raw2 := cacheRef.entries[item2.ID].Value.(*thumbCacheEntry).data
	if err := s.Delete(item2.ID); err != nil {
		t.Fatalf("Delete item2: %v", err)
	}
	if !allZero(raw2) {
		t.Fatal("expected deleted item2 cached thumbnail to be zeroed")
	}
	if _, ok := cacheRef.entries[item2.ID]; ok {
		t.Fatal("expected item2 removed from thumbnail cache")
	}

	// Lock wipes cache and causes ReadThumbnail to return ErrLocked.
	raw1 := cacheRef.entries[item1.ID].Value.(*thumbCacheEntry).data
	s.Lock()
	if !allZero(raw1) {
		t.Fatal("expected item1 cached thumbnail to be zeroed on Lock")
	}
	if cacheRef.curBytes != 0 || len(cacheRef.entries) != 0 {
		t.Fatalf("expected cache empty after Lock, curBytes=%d entries=%d", cacheRef.curBytes, len(cacheRef.entries))
	}
	if _, err := s.ReadThumbnail(item1.ID); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked from ReadThumbnail after Lock, got %v", err)
	}
}

func TestReadBlobThumbFileWithPrivVerificationAndFastPath(t *testing.T) {
	v, _, _ := testVault(t)
	thumb := randomBytes(t, 600)
	itemThumb, err := v.Seal(context.Background(), bytes.NewReader(randomBytes(t, 1024)), BlobMeta{Filename: "t.jpg", Kind: KindPhoto}, thumb)
	if err != nil {
		t.Fatalf("Seal thumb: %v", err)
	}
	itemNoThumb, err := v.Seal(context.Background(), bytes.NewReader(randomBytes(t, 1024)), BlobMeta{Filename: "n.txt", Kind: KindFile}, nil)
	if err != nil {
		t.Fatalf("Seal noThumb: %v", err)
	}

	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()

	seed, err := s.seed.copyBytes()
	if err != nil {
		t.Fatalf("copyBytes: %v", err)
	}
	defer clear(seed)
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(seed)
	if err != nil {
		t.Fatalf("NewPrivateKey: %v", err)
	}

	origPath := filepath.Join(v.blobsDir(), itemThumb.ID+".gpbv")
	origBytes, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	hdr, err := readBlobHeader(bytes.NewReader(origBytes))
	if err != nil {
		t.Fatalf("readBlobHeader: %v", err)
	}

	// Non-thumbnail blob returns nil, nil.
	noThumbPath := filepath.Join(v.blobsDir(), itemNoThumb.ID+".gpbv")
	gotNone, err := readBlobThumbFileWithPriv(noThumbPath, priv, s.vaultID, nil)
	if err != nil || gotNone != nil {
		t.Fatalf("non-thumb blob: got %v err=%v, want nil nil", gotNone, err)
	}

	// Tampered expected header hash rejected.
	badHash := hdr.HeaderHash
	badHash[0] ^= 0xff
	if _, err := readBlobThumbFileWithPriv(origPath, priv, s.vaultID, &badHash); !errors.Is(err, ErrHeaderMismatch) {
		t.Fatalf("expected ErrHeaderMismatch, got %v", err)
	}

	// Tampered thumbnail ciphertext rejected.
	badThumb := append([]byte(nil), origBytes...)
	badThumb[blobHeaderLen+int(hdr.MetaCTLen)+5] ^= 0x01
	badThumbPath := filepath.Join(t.TempDir(), "bad_thumb.gpbv")
	if err := os.WriteFile(badThumbPath, badThumb, 0o600); err != nil {
		t.Fatalf("write badThumb: %v", err)
	}
	if _, err := readBlobThumbFileWithPriv(badThumbPath, priv, s.vaultID, &hdr.HeaderHash); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob on tampered thumb, got %v", err)
	}

	// Fast path skips metadata box and footer: corrupting both still decrypts thumbnail.
	skipCheck := append([]byte(nil), origBytes[:int(hdr.bodyOffset())]...)
	skipCheck[blobHeaderLen+5] ^= 0x01 // corrupt metadata ciphertext
	skipPath := filepath.Join(t.TempDir(), "thumb_only.gpbv")
	if err := os.WriteFile(skipPath, skipCheck, 0o600); err != nil {
		t.Fatalf("write skipPath: %v", err)
	}
	gotThumb, err := readBlobThumbFileWithPriv(skipPath, priv, s.vaultID, &hdr.HeaderHash)
	if err != nil || !bytes.Equal(gotThumb, thumb) {
		t.Fatalf("fast path thumb read failed: err=%v mismatch=%v", err, !bytes.Equal(gotThumb, thumb))
	}
}
