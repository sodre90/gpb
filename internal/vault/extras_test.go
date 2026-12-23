package vault

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExclusions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault-data")
	ex := NewExclusions(dir)

	// Missing dir/files cleanly report false.
	excluded, err := ex.IsExcluded("AF1Qip_secret_key", strings.Repeat("a", 64))
	if err != nil || excluded {
		t.Fatalf("expected (false, nil) on missing dir, got (%v, %v)", excluded, err)
	}

	sum := sha256.Sum256([]byte("private photo"))
	shaHex := hex.EncodeToString(sum[:])
	if err := ex.Add("AF1Qip_secret_key", shaHex); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Permissions & no plaintext leakage.
	dirInfo, err := os.Stat(dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %v, err=%v", dirInfo.Mode().Perm(), err)
	}
	for _, name := range []string{exclusionKeyFile, exclusionsDatFile} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %v, err=%v", name, fi.Mode().Perm(), err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, exclusionsDatFile))
	if strings.Contains(string(raw), "AF1Qip_secret_key") || strings.Contains(strings.ToLower(string(raw)), shaHex) {
		t.Fatalf("exclusions.dat leaked plaintext token!")
	}

	// Match by mediaKey, match by uppercase sha256, non-match.
	if ok, err := ex.IsExcluded("AF1Qip_secret_key", ""); err != nil || !ok {
		t.Fatalf("expected match by mediaKey, got (%v, %v)", ok, err)
	}
	if ok, err := ex.IsExcluded("", strings.ToUpper(shaHex)); err != nil || !ok {
		t.Fatalf("expected case-insensitive match by sha256, got (%v, %v)", ok, err)
	}
	if ok, err := ex.IsExcluded("other", strings.Repeat("b", 64)); err != nil || ok {
		t.Fatalf("expected non-match, got (%v, %v)", ok, err)
	}

	// Second instance sees updates (auto-reload).
	ex2 := NewExclusions(dir)
	if ok, err := ex2.IsExcluded("AF1Qip_secret_key", ""); err != nil || !ok {
		t.Fatalf("ex2 expected match, got (%v, %v)", ok, err)
	}
	if err := ex2.Add("second_key", ""); err != nil {
		t.Fatalf("ex2.Add: %v", err)
	}
	if ok, err := ex.IsExcluded("second_key", ""); err != nil || !ok {
		t.Fatalf("ex did not auto-reload ex2 addition: (%v, %v)", ok, err)
	}

	// Remove.
	if err := ex.Remove("AF1Qip_secret_key", shaHex); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if ok, err := ex2.IsExcluded("AF1Qip_secret_key", shaHex); err != nil || ok {
		t.Fatalf("expected removed token to be false, got (%v, %v)", ok, err)
	}
}

func TestGuardPersistenceAndLockout(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "vault-data")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration

	g := NewGuard(dataDir,
		WithFailureDelay(1500*time.Millisecond),
		WithMaxFailures(3),
		WithLockoutDuration(15*time.Minute),
		WithClock(func() time.Time { return now }),
		WithSleep(func(d time.Duration) { slept = append(slept, d) }),
	)

	v, _, _, err := Init(filepath.Join(t.TempDir(), "vault"), "right-pass", testKDF(), WithGuard(g))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 2 failures persist.
	for i := 1; i <= 2; i++ {
		if _, err := v.Unlock("wrong"); !errors.Is(err, ErrWrongPassphrase) {
			t.Fatalf("attempt %d: expected ErrWrongPassphrase, got %v", i, err)
		}
	}
	if len(slept) != 2 || slept[0] != 1500*time.Millisecond {
		t.Fatalf("expected delay sleep on wrong passphrase, got %v", slept)
	}

	// Reload from a brand new Guard instance (simulating process restart).
	g2 := NewGuard(dataDir,
		WithFailureDelay(1500*time.Millisecond),
		WithMaxFailures(3),
		WithLockoutDuration(15*time.Minute),
		WithClock(func() time.Time { return now }),
		WithSleep(func(d time.Duration) { slept = append(slept, d) }),
	)
	st, err := g2.State()
	if err != nil || st.ConsecutiveFailures != 2 {
		t.Fatalf("expected persisted failures=2, got err=%v st=%+v", err, st)
	}
	v2 := Open(v.Dir(), testKDF(), WithGuard(g2))
	// 3rd wrong attempt triggers lockout.
	if _, err := v2.Unlock("wrong"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("attempt 3: expected ErrWrongPassphrase, got %v", err)
	}
	// 4th attempt (even with RIGHT password!) is blocked by ErrLockedOut.
	if _, err := v2.Unlock("right-pass"); !errors.Is(err, ErrLockedOut) {
		t.Fatalf("attempt 4: expected ErrLockedOut, got %v", err)
	}

	// Advance clock past lockout -> unlocks and resets state.
	now = now.Add(16 * time.Minute)
	s, err := v2.Unlock("right-pass")
	if err != nil {
		t.Fatalf("Unlock after lockout expired: %v", err)
	}
	s.Lock()
	st, err = g2.State()
	if err != nil || st.ConsecutiveFailures != 0 || !st.LockedUntil.IsZero() {
		t.Fatalf("expected guard reset after unlock, got err=%v st=%+v", err, st)
	}

	// Verify guard.json permissions.
	info, err := os.Stat(filepath.Join(dataDir, guardFileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("guard.json perm = %v err=%v", info.Mode().Perm(), err)
	}

	// Verify WithArgon2Lock serializes concurrent callers.
	var mu sync.Mutex
	active := 0
	maxActive := 0
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = WithArgon2Lock(func() error {
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				active--
				mu.Unlock()
				return nil
			})
		}()
	}
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("WithArgon2Lock allowed %d concurrent executions", maxActive)
	}

	// Corrupt vault.json must NOT reset guard failures.
	if _, err := v2.Unlock("wrong"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected ErrWrongPassphrase, got %v", err)
	}
	badVault := Open(t.TempDir(), WithGuard(g2))
	if _, err := badVault.Unlock("anything"); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("expected ErrNotInitialized, got %v", err)
	}
	st, _ = g2.State()
	if st.ConsecutiveFailures != 1 {
		t.Fatalf("expected structural error not to reset guard, got %d", st.ConsecutiveFailures)
	}
}

func makeSolidRGBA(w, h int, c color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	return img
}

func TestThumbnailer(t *testing.T) {
	// Landscape JPEG 1200x600 -> 400x200.
	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, makeSolidRGBA(1200, 600, color.NRGBA{200, 100, 50, 255}), nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	thumb, err := GenerateThumbnail(bytes.NewReader(jpegBuf.Bytes()))
	if err != nil {
		t.Fatalf("GenerateThumbnail jpeg: %v", err)
	}
	cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || fmtName != "jpeg" || cfg.Width != 400 || cfg.Height != 200 {
		t.Fatalf("jpeg thumb: fmt=%s %dx%d err=%v", fmtName, cfg.Width, cfg.Height, err)
	}

	// Portrait PNG 500x1000 with transparency -> 200x400 JPEG.
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, makeSolidRGBA(500, 1000, color.NRGBA{0, 128, 255, 128})); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	thumb, err = GenerateThumbnailBytes(pngBuf.Bytes())
	if err != nil {
		t.Fatalf("GenerateThumbnailBytes png: %v", err)
	}
	cfg, fmtName, err = image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || fmtName != "jpeg" || cfg.Width != 200 || cfg.Height != 400 {
		t.Fatalf("png thumb: fmt=%s %dx%d err=%v", fmtName, cfg.Width, cfg.Height, err)
	}

	// Small GIF 120x80 -> stays 120x80 JPEG.
	pal := image.NewPaletted(image.Rect(0, 0, 120, 80), color.Palette{color.Black, color.White})
	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, pal, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	thumb, err = GenerateThumbnailBytes(gifBuf.Bytes())
	if err != nil {
		t.Fatalf("GenerateThumbnailBytes gif: %v", err)
	}
	cfg, fmtName, err = image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || fmtName != "jpeg" || cfg.Width != 120 || cfg.Height != 80 {
		t.Fatalf("gif thumb: fmt=%s %dx%d err=%v", fmtName, cfg.Width, cfg.Height, err)
	}

	// Unsupported input.
	if _, err := GenerateThumbnailBytes([]byte("not an image")); !errors.Is(err, ErrUnsupportedImage) {
		t.Fatalf("expected ErrUnsupportedImage, got %v", err)
	}

	// Decompression bomb header (10000x10000 = 100M pixels > 64M limit) rejected before Decode.
	// Craft a minimal valid PNG IHDR chunk with 10000x10000 dimensions.
	bomb := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x27, 0x10, // width = 10000
		0x00, 0x00, 0x27, 0x10, // height = 10000
		8, 2, 0, 0, 0, // 8-bit RGB
		0x00, 0x00, 0x00, 0x00, // filled with valid CRC32 below
	}
	ihdrCRC := crc32.ChecksumIEEE(bomb[12:29])
	bomb[29] = byte(ihdrCRC >> 24)
	bomb[30] = byte(ihdrCRC >> 16)
	bomb[31] = byte(ihdrCRC >> 8)
	bomb[32] = byte(ihdrCRC)
	if _, err := GenerateThumbnailBytes(bomb); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge for bomb header, got %v", err)
	}
}

func TestStatusSessionAddAndPinnedVaultID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	v := Open(dir, WithPinnedVaultID(""), testKDF())
	st, err := v.Status()
	if err != nil {
		t.Fatalf("Status before init: %v", err)
	}
	if st.Initialized || st.VaultID != "" || st.BlobCount != 0 || st.InboxCount != 0 || st.QuarantineCount != 0 {
		t.Fatalf("unexpected uninitialized status: %+v", st)
	}

	// Empty pinned ID is a no-op; invalid non-empty still fails.
	v, _, vaultID, err := Init(dir, "correct-horse-battery-staple", WithPinnedVaultID("   "), testKDF())
	if err != nil {
		t.Fatalf("Init with empty pin: %v", err)
	}
	badPin := Open(dir, WithPinnedVaultID("not-hex"), testKDF())
	if _, err := badPin.Status(); !errors.Is(err, ErrVaultIDMismatch) {
		t.Fatalf("expected ErrVaultIDMismatch for invalid non-empty pin, got %v", err)
	}

	// Seal one item while locked -> inbox count 1.
	if _, err := v.Seal(t.Context(), bytes.NewReader([]byte("locked")), BlobMeta{Filename: "locked.txt", Kind: "file"}, nil); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	st, err = v.Status()
	if err != nil || !st.Initialized || st.VaultID != vaultID || st.InboxCount != 1 || st.BlobCount != 0 {
		t.Fatalf("unexpected locked status: %+v err=%v", st, err)
	}

	// Drop a fake quarantined file matching absorbInboxLocked's naming.
	_ = os.WriteFile(filepath.Join(v.quarantineDir(), "bad.gpbv.deadbeef"), []byte("x"), 0o600)

	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()

	// Session.Add seals + absorbs + returns Entry.
	entry, err := s.Add(t.Context(), bytes.NewReader([]byte("added-while-open")), BlobMeta{Filename: "open.txt", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Session.Add: %v", err)
	}
	if entry.Filename != "open.txt" || entry.Size != uint64(len("added-while-open")) {
		t.Fatalf("unexpected entry from Session.Add: %+v", entry)
	}

	st, err = v.Status()
	if err != nil || st.BlobCount != 2 || st.InboxCount != 0 || st.QuarantineCount != 1 {
		t.Fatalf("unexpected status after Session.Add: %+v err=%v", st, err)
	}
}

func TestGuardCoversAllKeyslotOperations(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	makeVault := func(t *testing.T) (*Vault, string, *Guard) {
		t.Helper()
		g := NewGuard(filepath.Join(t.TempDir(), "guard"),
			WithFailureDelay(0),
			WithMaxFailures(2),
			WithLockoutDuration(15*time.Minute),
			WithClock(func() time.Time { return now }),
		)
		v, rec, _, err := Init(filepath.Join(t.TempDir(), "vault"), "right-pass-1234", testKDF(), WithGuard(g))
		if err != nil {
			t.Fatalf("Init: %v", err)
		}
		return v, rec, g
	}

	t.Run("UnlockWithRecovery", func(t *testing.T) {
		v, rec, g := makeVault(t)
		otherRec, _ := FormatRecoveryKey(bytes.Repeat([]byte{7}, recoverySecretLen))
		if _, err := v.UnlockWithRecovery(otherRec); !errors.Is(err, ErrWrongPassphrase) {
			t.Fatalf("expected ErrWrongPassphrase, got %v", err)
		}
		if _, err := v.UnlockWithRecovery("INVALID-KEY"); !errors.Is(err, ErrInvalidRecoveryKey) {
			t.Fatalf("expected ErrInvalidRecoveryKey, got %v", err)
		}
		if _, err := v.UnlockWithRecovery(rec); !errors.Is(err, ErrLockedOut) {
			t.Fatalf("expected ErrLockedOut after 2 failures, got %v", err)
		}
		now = now.Add(16 * time.Minute)
		s, err := v.UnlockWithRecovery(rec)
		if err != nil {
			t.Fatalf("UnlockWithRecovery after lockout: %v", err)
		}
		s.Lock()
		if st, _ := g.State(); st.ConsecutiveFailures != 0 {
			t.Fatalf("expected guard reset, got %+v", st)
		}
	})

	t.Run("ChangePassphrase", func(t *testing.T) {
		v, _, g := makeVault(t)
		_ = v.ChangePassphrase("wrong", "new-pass-1234")
		_ = v.ChangePassphrase("wrong", "new-pass-1234")
		if err := v.ChangePassphrase("right-pass-1234", "new-pass-1234"); !errors.Is(err, ErrLockedOut) {
			t.Fatalf("expected ErrLockedOut, got %v", err)
		}
		now = now.Add(16 * time.Minute)
		if err := v.ChangePassphrase("right-pass-1234", "new-pass-1234"); err != nil {
			t.Fatalf("ChangePassphrase after lockout: %v", err)
		}
		if st, _ := g.State(); st.ConsecutiveFailures != 0 {
			t.Fatalf("expected guard reset, got %+v", st)
		}
	})

	t.Run("ResetPassphraseWithRecovery", func(t *testing.T) {
		v, rec, _ := makeVault(t)
		_ = v.ResetPassphraseWithRecovery("BAD", "new-pass-1234")
		_ = v.ResetPassphraseWithRecovery("BAD", "new-pass-1234")
		if err := v.ResetPassphraseWithRecovery(rec, "new-pass-1234"); !errors.Is(err, ErrLockedOut) {
			t.Fatalf("expected ErrLockedOut, got %v", err)
		}
		now = now.Add(16 * time.Minute)
		if err := v.ResetPassphraseWithRecovery(rec, "new-pass-1234"); err != nil {
			t.Fatalf("ResetPassphraseWithRecovery after lockout: %v", err)
		}
	})

	t.Run("RotateRecoveryKey", func(t *testing.T) {
		v, _, g := makeVault(t)
		_, _ = v.RotateRecoveryKey("wrong")
		_, _ = v.RotateRecoveryKey("wrong")
		if _, err := v.RotateRecoveryKey("right-pass-1234"); !errors.Is(err, ErrLockedOut) {
			t.Fatalf("expected ErrLockedOut, got %v", err)
		}
		now = now.Add(16 * time.Minute)
		if _, err := v.RotateRecoveryKey("right-pass-1234"); err != nil {
			t.Fatalf("RotateRecoveryKey after lockout: %v", err)
		}
		if st, _ := g.State(); st.ConsecutiveFailures != 0 {
			t.Fatalf("expected guard reset, got %+v", st)
		}
	})
}

func TestExclusionsConvenienceAndConcurrency(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault-data")
	ex := NewExclusions(dir)
	sha := strings.Repeat("c", 64)
	if err := ex.AddBatch([]string{"k1", "k2", ""}, sha); err != nil {
		t.Fatalf("AddBatch: %v", err)
	}
	if !ex.HasMediaKey("k1") || !ex.HasMediaKey("k2") || ex.HasMediaKey("k3") {
		t.Fatalf("HasMediaKey mismatch")
	}
	if !ex.HasSHA256(strings.ToUpper(sha)) || ex.HasSHA256(strings.Repeat("d", 64)) {
		t.Fatalf("HasSHA256 mismatch")
	}

	// Concurrent updates across separate Exclusions handles sharing the flock file.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			h := NewExclusions(dir)
			for j := 0; j < 5; j++ {
				key := strings.Repeat(string(rune('a'+n)), 3) + string(rune('0'+j))
				if err := h.Add(key, ""); err != nil {
					t.Errorf("concurrent Add: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()

	for i := 0; i < 8; i++ {
		for j := 0; j < 5; j++ {
			key := strings.Repeat(string(rune('a'+i)), 3) + string(rune('0'+j))
			if !ex.HasMediaKey(key) {
				t.Fatalf("lost concurrent exclusion key %q", key)
			}
		}
	}
}

func TestClassifyMediaAndGenerateThumbIfImage(t *testing.T) {
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, makeSolidRGBA(600, 300, color.NRGBA{10, 200, 30, 255})); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	cases := []struct {
		name     string
		sniff    []byte
		wantMIME string
		wantKind string
	}{
		{"photo.JPG", nil, "image/jpeg", KindPhoto},
		{"unknown", pngBuf.Bytes(), "image/png", KindPhoto},
		{"clip.mov", nil, "video/quicktime", KindVideo},
		{"clip.mp4", nil, "video/mp4", KindVideo},
		{"notes.pdf", nil, "application/pdf", KindFile},
		{"blob.bin", []byte{0x01, 0x02, 0x03}, "application/octet-stream", KindFile},
		{"pic.heic", nil, "image/heic", KindPhoto},
	}
	for _, tc := range cases {
		gotMIME, gotKind := ClassifyMedia(tc.name, tc.sniff)
		if gotMIME != tc.wantMIME || gotKind != tc.wantKind {
			t.Errorf("ClassifyMedia(%q) = (%q, %q), want (%q, %q)", tc.name, gotMIME, gotKind, tc.wantMIME, tc.wantKind)
		}
	}

	// Valid photo produces a thumbnail.
	thumb, err := GenerateThumbIfImage(bytes.NewReader(pngBuf.Bytes()), KindPhoto)
	if err != nil || len(thumb) == 0 {
		t.Fatalf("expected thumbnail for png, got len=%d err=%v", len(thumb), err)
	}
	// Non-photo returns nil, nil.
	if thumb, err := GenerateThumbIfImage(bytes.NewReader(pngBuf.Bytes()), KindVideo); err != nil || thumb != nil {
		t.Fatalf("expected (nil, nil) for video, got len=%d err=%v", len(thumb), err)
	}
	// Unsupported image bytes return nil, nil gracefully.
	if thumb, err := GenerateThumbIfImage(bytes.NewReader([]byte("not-a-heic")), KindPhoto); err != nil || thumb != nil {
		t.Fatalf("expected (nil, nil) for unsupported photo, got len=%d err=%v", len(thumb), err)
	}

	// File helper.
	imgPath := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(imgPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	thumb, err = GenerateThumbIfImageFile(imgPath, KindPhoto)
	if err != nil || len(thumb) == 0 {
		t.Fatalf("GenerateThumbIfImageFile: len=%d err=%v", len(thumb), err)
	}
}

func TestExclusionsFailClosedWhenKeyMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault-data")
	ex := NewExclusions(dir)
	sha := strings.Repeat("e", 64)
	if err := ex.Add("secret-key", sha); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := ex.Validate(); err != nil {
		t.Fatalf("Validate with intact files: %v", err)
	}

	// Delete exclusion.key while exclusions.dat still exists.
	if err := os.Remove(filepath.Join(dir, exclusionKeyFile)); err != nil {
		t.Fatalf("remove exclusion.key: %v", err)
	}

	// Fresh handle and existing handle must both fail closed.
	for _, h := range []*Exclusions{ex, NewExclusions(dir)} {
		if err := h.Validate(); !errors.Is(err, ErrCorruptExclusions) {
			t.Fatalf("expected ErrCorruptExclusions from Validate, got %v", err)
		}
		if !h.HasMediaKey("any-key") {
			t.Fatal("HasMediaKey must fail closed (return true) when exclusion.key is missing")
		}
		if !h.HasSHA256(sha) {
			t.Fatal("HasSHA256 must fail closed (return true) when exclusion.key is missing")
		}
	}
}

func TestThumb16BitLimitAndTypedResizePaths(t *testing.T) {
	// 4000x3100 = 12.4M pixels: under 24M for 8-bit, over 12M for 16-bit.
	img16 := image.NewNRGBA64(image.Rect(0, 0, 100, 100))
	var hdr16 bytes.Buffer
	if err := png.Encode(&hdr16, img16); err != nil {
		t.Fatalf("encode 16-bit png: %v", err)
	}
	raw := hdr16.Bytes()
	// Patch IHDR width/height to 4000x3100 (12.4M pixels) and fix its CRC so DecodeConfig sees it.
	if len(raw) >= 33 {
		w, h := uint32(4000), uint32(3100)
		binary.BigEndian.PutUint32(raw[16:20], w)
		binary.BigEndian.PutUint32(raw[20:24], h)
		binary.BigEndian.PutUint32(raw[29:33], crc32.ChecksumIEEE(raw[12:29]))
		if _, err := GenerateThumbnailBytes(raw); !errors.Is(err, ErrImageTooLarge) {
			t.Fatalf("expected ErrImageTooLarge for 16-bit 12.4M px image, got %v", err)
		}
	}

	// Verify typed paths produce valid opaque white-composited results.
	rgba := image.NewRGBA(image.Rect(0, 0, 800, 400))
	nrgba := image.NewNRGBA(image.Rect(0, 0, 800, 400))
	ycbcr := image.NewYCbCr(image.Rect(0, 0, 800, 400), image.YCbCrSubsampleRatio420)
	for i := range ycbcr.Y {
		ycbcr.Y[i] = 128
	}
	for i := range ycbcr.Cb {
		ycbcr.Cb[i] = 128
		ycbcr.Cr[i] = 128
	}
	for _, src := range []image.Image{rgba, nrgba, ycbcr} {
		out := resizeAreaAverage(src, 400, 200)
		if out.Bounds().Dx() != 400 || out.Bounds().Dy() != 200 {
			t.Fatalf("unexpected resized bounds %v", out.Bounds())
		}
	}
}
