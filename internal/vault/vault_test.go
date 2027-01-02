package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testKDF() Option {
	return withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1})
}

func testVault(t *testing.T) (*Vault, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "vault")
	v, recKey, vaultID, err := Init(dir, "correct-horse-battery-staple", testKDF())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	return v, recKey, vaultID
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if n > 0 {
		if _, err := rand.Read(b); err != nil {
			t.Fatalf("rand.Read: %v", err)
		}
	}
	return b
}

func TestDefaultProductionKDFParams(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault-prod")
	v, _, vaultID, err := Init(dir, "prod-passphrase-123")
	if err != nil {
		t.Fatalf("Init with prod KDF: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, vaultHeaderFile))
	if err != nil {
		t.Fatalf("read vault.json: %v", err)
	}
	var hdr VaultHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		t.Fatalf("unmarshal vault.json: %v", err)
	}
	if hdr.Passphrase.MemoryKiB != 128*1024 || hdr.Passphrase.Time != 3 || hdr.Passphrase.Threads != 1 {
		t.Fatalf("unexpected prod KDF params: %+v", hdr.Passphrase)
	}
	if hdr.VaultID != vaultID {
		t.Fatalf("vault ID mismatch: %s != %s", hdr.VaultID, vaultID)
	}
	s, err := v.Unlock("prod-passphrase-123")
	if err != nil {
		t.Fatalf("Unlock with prod KDF: %v", err)
	}
	s.Lock()
}

func TestInitAndUnlock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault-init-unlock")
	guardDir := filepath.Join(t.TempDir(), "guard")
	guard := NewGuard(guardDir, WithFailureDelay(0))
	if err := guard.beginAttempt(); err != nil {
		t.Fatalf("seeding guard failure: %v", err)
	}

	v, sess, recKey, vaultID, err := InitAndUnlock(dir, "correct-horse-battery-staple", testKDF(), WithGuard(guard))
	if err != nil {
		t.Fatalf("InitAndUnlock: %v", err)
	}
	defer sess.Lock()

	if len(strings.Split(recKey, "-")) != 14 {
		t.Fatalf("expected 14-group recovery key, got %q", recKey)
	}
	if sess.VaultID() != vaultID {
		t.Fatalf("session vault ID %s != %s", sess.VaultID(), vaultID)
	}
	items, err := sess.List()
	if err != nil {
		t.Fatalf("sess.List: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected empty new vault, got %d items", len(items))
	}
	st, err := guard.State()
	if err != nil {
		t.Fatalf("guard.State: %v", err)
	}
	if st.ConsecutiveFailures != 0 || !st.LockedUntil.IsZero() {
		t.Fatalf("expected guard reset after InitAndUnlock, got %+v", st)
	}

	entry, err := sess.Add(context.Background(), bytes.NewReader([]byte("hello vault")), BlobMeta{
		Filename: "hello.txt",
		MIME:     "text/plain",
		AddedAt:  time.Now().UTC(),
	}, nil)
	if err != nil {
		t.Fatalf("sess.Add: %v", err)
	}
	sess.Lock()

	reopened, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("re-unlock after InitAndUnlock: %v", err)
	}
	defer reopened.Lock()
	got, err := reopened.List()
	if err != nil || len(got) != 1 || got[0].ID != entry.ID {
		t.Fatalf("reopened list mismatch: err=%v items=%+v", err, got)
	}
}

func TestInitPermissionsAndRoundTripBoundaries(t *testing.T) {
	v, recKey, vaultID := testVault(t)
	if len(strings.Split(recKey, "-")) != 14 {
		t.Fatalf("expected 14 groups in recovery key, got %q", recKey)
	}
	if len(vaultID) != 64 {
		t.Fatalf("expected 64-char hex vault ID, got %q", vaultID)
	}

	for _, d := range []string{v.dir, v.blobsDir(), v.inboxDir(), v.quarantineDir(), v.tmpDir()} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Fatalf("dir %s perm = %o, want 0700", d, perm)
		}
	}
	for _, f := range []string{v.headerPath(), v.indexPath(), v.lockPath()} {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatalf("stat %s: %v", f, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file %s perm = %o, want 0600", f, perm)
		}
	}

	cases := []struct {
		name       string
		size       int
		wantChunks uint64
		withThumb  bool
	}{
		{"empty", 0, 1, false},
		{"one_byte", 1, 1, false},
		{"exact_chunk", ChunkSize, 1, true},
		{"chunk_plus_one", ChunkSize + 1, 2, false},
		{"two_exact_chunks", 2 * ChunkSize, 2, true},
		{"multi_chunk", 3*ChunkSize + 1234, 4, true},
	}

	type sealedExpect struct {
		id    string
		data  []byte
		thumb []byte
		tc    struct {
			name       string
			size       int
			wantChunks uint64
			withThumb  bool
		}
	}
	var sealed []sealedExpect

	// Seal while LOCKED.
	for _, tc := range cases {
		data := randomBytes(t, tc.size)
		var thumb []byte
		if tc.withThumb {
			thumb = randomBytes(t, 500)
		}
		item, err := v.Seal(context.Background(), bytes.NewReader(data), BlobMeta{
			Filename:   tc.name + ".bin",
			MIME:       "application/octet-stream",
			Kind:       "file",
			Notes:      "secret note for " + tc.name,
			Tags:       []string{"tag1", "tag2"},
			CapturedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}, thumb)
		if err != nil {
			t.Fatalf("Seal(%s): %v", tc.name, err)
		}
		if item.Size != uint64(tc.size) {
			t.Fatalf("Seal(%s) size = %d, want %d", tc.name, item.Size, tc.size)
		}
		sealed = append(sealed, sealedExpect{id: item.ID, data: data, thumb: thumb, tc: tc})
	}

	// Unlock absorbs all pending inbox files.
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()
	if w := s.Warnings(); len(w) != 0 {
		t.Fatalf("unexpected warnings: %v", w)
	}

	entries, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != len(cases) {
		t.Fatalf("List len = %d, want %d", len(entries), len(cases))
	}

	for _, se := range sealed {
		br, err := s.OpenBlob(se.id)
		if err != nil {
			t.Fatalf("OpenBlob(%s): %v", se.tc.name, err)
		}
		if br.numChunks != se.tc.wantChunks {
			t.Fatalf("%s: numChunks = %d, want %d", se.tc.name, br.numChunks, se.tc.wantChunks)
		}
		if br.Header().MetaCTLen%metaPadUnit != 16 {
			t.Fatalf("%s: meta ct len %d not padded to %d + 16", se.tc.name, br.Header().MetaCTLen, metaPadUnit)
		}
		if se.tc.withThumb && br.Header().ThumbCTLen%thumbPadUnit != 16 {
			t.Fatalf("%s: thumb ct len %d not padded to %d + 16", se.tc.name, br.Header().ThumbCTLen, thumbPadUnit)
		}
		if br.Size() != int64(len(se.data)) {
			t.Fatalf("%s: Size = %d, want %d", se.tc.name, br.Size(), len(se.data))
		}
		if br.Meta().Filename != se.tc.name+".bin" {
			t.Fatalf("%s: meta filename = %q", se.tc.name, br.Meta().Filename)
		}

		// Verify 32 KiB reads within a single 64 KiB chunk decrypt it only once.
		if se.tc.size >= ChunkSize {
			buf32 := make([]byte, 32768)
			n1, err := io.ReadFull(br, buf32)
			if err != nil || n1 != 32768 || !bytes.Equal(buf32, se.data[:32768]) {
				t.Fatalf("%s: first 32k read failed: n=%d err=%v", se.tc.name, n1, err)
			}
			n2, err := io.ReadFull(br, buf32)
			if err != nil || n2 != 32768 || !bytes.Equal(buf32, se.data[32768:65536]) {
				t.Fatalf("%s: second 32k read failed: n=%d err=%v", se.tc.name, n2, err)
			}
			if br.decrypts != 1 {
				t.Fatalf("%s: expected 1 chunk decrypt for two 32k reads, got %d", se.tc.name, br.decrypts)
			}
		}

		// Full sequential read from start.
		if _, err := br.Seek(0, io.SeekStart); err != nil {
			t.Fatalf("Seek(0): %v", err)
		}
		got, err := io.ReadAll(br)
		if err != nil {
			t.Fatalf("%s: ReadAll: %v", se.tc.name, err)
		}
		if !bytes.Equal(got, se.data) {
			t.Fatalf("%s: plaintext mismatch", se.tc.name)
		}

		// Random Range-like seeks across boundaries.
		if len(se.data) > 0 {
			for i := 0; i < 16; i++ {
				offBig, _ := rand.Int(rand.Reader, big.NewInt(int64(len(se.data))))
				off := offBig.Int64()
				maxLen := len(se.data) - int(off)
				if maxLen > 70000 {
					maxLen = 70000
				}
				lnBig, _ := rand.Int(rand.Reader, big.NewInt(int64(maxLen)+1))
				ln := int(lnBig.Int64())

				var pos int64
				switch i % 3 {
				case 0:
					pos, err = br.Seek(off, io.SeekStart)
				case 1:
					pos, err = br.Seek(off-int64(len(se.data)), io.SeekEnd)
				case 2:
					if _, err = br.Seek(0, io.SeekStart); err != nil {
						t.Fatalf("Seek reset: %v", err)
					}
					pos, err = br.Seek(off, io.SeekCurrent)
				}
				if err != nil || pos != off {
					t.Fatalf("%s: seek %d failed: pos=%d err=%v", se.tc.name, i, pos, err)
				}
				chunk := make([]byte, ln)
				if ln > 0 {
					if _, err := io.ReadFull(br, chunk); err != nil {
						t.Fatalf("%s: range read [%d:%d]: %v", se.tc.name, off, int(off)+ln, err)
					}
					if !bytes.Equal(chunk, se.data[off:int(off)+ln]) {
						t.Fatalf("%s: range mismatch [%d:%d]", se.tc.name, off, int(off)+ln)
					}
				}
			}
			// Past-EOF seek returns 0, io.EOF on read.
			if _, err := br.Seek(int64(len(se.data))+100, io.SeekStart); err != nil {
				t.Fatalf("Seek past EOF: %v", err)
			}
			var one [1]byte
			if n, err := br.Read(one[:]); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("read past EOF: n=%d err=%v", n, err)
			}
		}

		// Thumb check.
		gotThumb, err := br.ReadThumb()
		if err != nil {
			t.Fatalf("%s: ReadThumb: %v", se.tc.name, err)
		}
		if !bytes.Equal(gotThumb, se.thumb) {
			t.Fatalf("%s: thumb mismatch", se.tc.name)
		}

		// Close clears sensitive state.
		fileKeyRef := br.fileKey
		cacheRef := br.cacheBuf
		if err := br.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		for _, b := range fileKeyRef {
			if b != 0 {
				t.Fatalf("fileKey not cleared on Close")
			}
		}
		for _, b := range cacheRef {
			if b != 0 {
				t.Fatalf("cacheBuf not cleared on Close")
			}
		}
		if _, err := br.Read(make([]byte, 1)); !errors.Is(err, ErrClosed) {
			t.Fatalf("expected ErrClosed after Close, got %v", err)
		}
	}

	// VerifyLocked and VerifyDeep both pass.
	vrLocked, err := v.VerifyLocked(context.Background())
	if err != nil || !vrLocked.OK() || vrLocked.CheckedFiles != len(cases) {
		t.Fatalf("VerifyLocked: err=%v report=%+v", err, vrLocked)
	}
	vrDeep, err := s.VerifyDeep(context.Background())
	if err != nil || !vrDeep.OK() || vrDeep.CheckedItems != len(cases) {
		t.Fatalf("VerifyDeep: err=%v report=%+v", err, vrDeep)
	}

	// Lock clears session and subsequent calls return ErrLocked.
	s.Lock()
	if _, err := s.List(); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked after Lock, got %v", err)
	}
}

func TestTamperDetection(t *testing.T) {
	v, _, vaultID := testVault(t)
	data1 := randomBytes(t, 2*ChunkSize+500)
	thumb1 := randomBytes(t, 300)
	data2 := randomBytes(t, 1024)

	item1, err := v.Seal(context.Background(), bytes.NewReader(data1), BlobMeta{Filename: "one.bin", Kind: "file"}, thumb1)
	if err != nil {
		t.Fatalf("Seal 1: %v", err)
	}
	item2, err := v.Seal(context.Background(), bytes.NewReader(data2), BlobMeta{Filename: "two.bin", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Seal 2: %v", err)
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

	origPath := filepath.Join(v.blobsDir(), item1.ID+".gpbv")
	origBytes, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	hdr, err := readBlobHeader(bytes.NewReader(origBytes))
	if err != nil {
		t.Fatalf("readBlobHeader: %v", err)
	}
	bodyOff := int(hdr.bodyOffset())

	writeTemp := func(name string, b []byte) string {
		p := filepath.Join(t.TempDir(), name+".gpbv")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}
	flip := func(name string, pos int) string {
		b := append([]byte(nil), origBytes...)
		b[pos] ^= 0x01
		return writeTemp(name, b)
	}

	// 1. Flip in header flags.
	pHdr := flip("hdr", 10)
	if br, err := openBlobFile(pHdr, seed, s.vaultID, nil); err == nil {
		_ = br.Close()
		t.Fatalf("expected header flip to fail Open")
	}

	// 2. Flip in enc (PQ+ECDH ciphertext).
	pEnc := flip("enc", headerPrefixLen+10)
	if br, err := openBlobFile(pEnc, seed, s.vaultID, nil); err == nil {
		_ = br.Close()
		t.Fatalf("expected enc flip to fail Open")
	}

	// 3. Flip in meta box.
	pMeta := flip("meta", blobHeaderLen+5)
	if br, err := openBlobFile(pMeta, seed, s.vaultID, nil); err == nil {
		_ = br.Close()
		t.Fatalf("expected meta flip to fail Open")
	}

	// 4. Flip in thumb box (caught by ReadThumb and VerifyAll).
	pThumb := flip("thumb", blobHeaderLen+int(hdr.MetaCTLen)+5)
	if br, err := openBlobFile(pThumb, seed, s.vaultID, nil); err != nil {
		t.Fatalf("unexpected Open error on thumb flip: %v", err)
	} else {
		if _, err := br.ReadThumb(); !errors.Is(err, ErrCorruptBlob) {
			t.Fatalf("expected ErrCorruptBlob from ReadThumb on flipped thumb, got %v", err)
		}
		if err := br.VerifyAll(); !errors.Is(err, ErrCorruptBlob) {
			t.Fatalf("expected ErrCorruptBlob from VerifyAll on flipped thumb, got %v", err)
		}
		_ = br.Close()
	}

	// 5. Flip in body chunk 1.
	pBody := flip("body", bodyOff+ChunkCTSize+10)
	br, err := openBlobFile(pBody, seed, s.vaultID, nil)
	if err != nil {
		t.Fatalf("unexpected Open error on body flip: %v", err)
	}
	if _, err := io.ReadAll(br); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob reading flipped chunk, got %v", err)
	}
	_ = br.Close()

	// 6. Swap chunk 0 and chunk 1.
	swapped := append([]byte(nil), origBytes...)
	c0 := append([]byte(nil), swapped[bodyOff:bodyOff+ChunkCTSize]...)
	c1 := append([]byte(nil), swapped[bodyOff+ChunkCTSize:bodyOff+2*ChunkCTSize]...)
	copy(swapped[bodyOff:bodyOff+ChunkCTSize], c1)
	copy(swapped[bodyOff+ChunkCTSize:bodyOff+2*ChunkCTSize], c0)
	pSwap := writeTemp("swap", swapped)
	br, err = openBlobFile(pSwap, seed, s.vaultID, nil)
	if err != nil {
		t.Fatalf("unexpected Open error on chunk swap: %v", err)
	}
	if _, err := io.ReadAll(br); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob on swapped chunks, got %v", err)
	}
	_ = br.Close()

	// 7. Truncate one chunk before footer (caught immediately on Open!).
	trunc := append([]byte(nil), origBytes[:bodyOff]...)
	trunc = append(trunc, origBytes[bodyOff+ChunkCTSize:]...)
	pTrunc := writeTemp("trunc", trunc)
	if br, err := openBlobFile(pTrunc, seed, s.vaultID, nil); err == nil {
		_ = br.Close()
		t.Fatalf("expected body truncation before footer to fail Open")
	}

	// 8. Trailing garbage appended after trailer.
	garbage := append(append([]byte(nil), origBytes...), 0xde, 0xad, 0xbe, 0xef)
	pGarbage := writeTemp("garbage", garbage)
	if br, err := openBlobFile(pGarbage, seed, s.vaultID, nil); err == nil {
		_ = br.Close()
		t.Fatalf("expected trailing garbage to fail Open")
	}

	// 9. Huge enc_len rejected before allocation.
	badEnc := make([]byte, headerPrefixLen)
	copy(badEnc[:8], blobMagic)
	binary.BigEndian.PutUint16(badEnc[8:10], blobVersion)
	binary.BigEndian.PutUint16(badEnc[60:62], 65000)
	if _, err := readBlobHeader(bytes.NewReader(badEnc)); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob on bogus enc_len, got %v", err)
	}

	// 10. Swapped blob file between two absorbed items caught by header_hash check!
	b1Path := filepath.Join(v.blobsDir(), item1.ID+".gpbv")
	b2Path := filepath.Join(v.blobsDir(), item2.ID+".gpbv")
	b2Bytes, _ := os.ReadFile(b2Path)
	if err := os.WriteFile(b1Path, b2Bytes, 0o600); err != nil {
		t.Fatalf("swap blob1 <- blob2: %v", err)
	}
	if _, err := s.OpenBlob(item1.ID); !errors.Is(err, ErrHeaderMismatch) {
		t.Fatalf("expected ErrHeaderMismatch on swapped blob, got %v", err)
	}
	if _, err := s.ReadThumbnail(item1.ID); !errors.Is(err, ErrHeaderMismatch) {
		t.Fatalf("expected ErrHeaderMismatch on ReadThumbnail of swapped blob, got %v", err)
	}
	// Restore blob1.
	if err := os.WriteFile(b1Path, origBytes, 0o600); err != nil {
		t.Fatalf("restore blob1: %v", err)
	}

	// 11. Forged public-key .gpbv dropped as index.gpbv fails immediately.
	origIdx, _ := os.ReadFile(v.indexPath())
	if err := os.WriteFile(v.indexPath(), origBytes, 0o600); err != nil {
		t.Fatalf("overwrite index with .gpbv: %v", err)
	}
	if _, err := v.Unlock("correct-horse-battery-staple"); !errors.Is(err, ErrCorruptIndex) {
		t.Fatalf("expected ErrCorruptIndex for .gpbv dropped as index.gpbv, got %v", err)
	}
	vr, err := v.VerifyLocked(context.Background())
	if err != nil || vr.OK() {
		t.Fatalf("expected VerifyLocked to flag forged index, got err=%v report=%+v", err, vr)
	}
	// Also test wrong key with valid GPBVIX01 envelope.
	wrongSeed := randomBytes(t, expectedSeedLen)
	if _, err := saveIndexFileAtomic(v.indexPath(), wrongSeed, s.vaultID, &Index{Generation: 99}); err != nil {
		t.Fatalf("save forged index: %v", err)
	}
	if _, err := v.Unlock("correct-horse-battery-staple"); !errors.Is(err, ErrCorruptIndex) {
		t.Fatalf("expected ErrCorruptIndex for wrong-key GPBVIX01, got %v", err)
	}
	_ = os.WriteFile(v.indexPath(), origIdx, 0o600)

	// 12. Pinned vault_id mismatch on Seal and Unlock.
	wrongPin := hex.EncodeToString(bytes.Repeat([]byte{0xab}, vaultIDLen))
	vPinned := Open(v.Dir(), testKDF(), WithPinnedVaultID(wrongPin))
	if _, err := vPinned.Seal(context.Background(), bytes.NewReader([]byte("hi")), BlobMeta{Filename: "x", Kind: "file"}, nil); !errors.Is(err, ErrVaultIDMismatch) {
		t.Fatalf("expected ErrVaultIDMismatch on Seal, got %v", err)
	}
	if _, err := vPinned.Unlock("correct-horse-battery-staple"); !errors.Is(err, ErrVaultIDMismatch) {
		t.Fatalf("expected ErrVaultIDMismatch on Unlock, got %v", err)
	}
	// Matching pin succeeds.
	vGoodPin := Open(v.Dir(), testKDF(), WithPinnedVaultID(vaultID))
	if _, err := vGoodPin.Seal(context.Background(), bytes.NewReader([]byte("ok")), BlobMeta{Filename: "ok", Kind: "file"}, nil); err != nil {
		t.Fatalf("Seal with matching pin failed: %v", err)
	}
}

func TestMalformedKDFBoundsNoPanic(t *testing.T) {
	v, _, _ := testVault(t)
	raw, err := os.ReadFile(v.headerPath())
	if err != nil {
		t.Fatalf("read header: %v", err)
	}
	var base map[string]any
	if err := json.Unmarshal(raw, &base); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(slot map[string]any)
	}{
		{"threads_zero", func(s map[string]any) { s["threads"] = 0 }},
		{"threads_five", func(s map[string]any) { s["threads"] = 5 }},
		{"time_zero", func(s map[string]any) { s["time"] = 0 }},
		{"time_eleven", func(s map[string]any) { s["time"] = 11 }},
		{"huge_memory", func(s map[string]any) { s["memory_kib"] = 999999999 }},
		{"tiny_memory", func(s map[string]any) { s["memory_kib"] = 16 }},
		{"short_salt", func(s map[string]any) { s["salt"] = "abcd" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			cloned, _ := json.Marshal(base)
			var m map[string]any
			_ = json.Unmarshal(cloned, &m)
			slot := m["passphrase_slot"].(map[string]any)
			tc.mutate(slot)
			badBytes, _ := json.Marshal(m)
			if err := os.WriteFile(filepath.Join(d, vaultHeaderFile), badBytes, 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			bv := Open(d) // production bounds (minMem = 64 MiB)
			if _, err := bv.Unlock("anything"); !errors.Is(err, ErrInvalidKDFParams) {
				t.Fatalf("%s: expected ErrInvalidKDFParams, got %v", tc.name, err)
			}
		})
	}
}

func TestKeyslotLifecycleAndRecoveryCrockford(t *testing.T) {
	v, recKey, _ := testVault(t)
	payload := randomBytes(t, 4096)
	item, err := v.Seal(context.Background(), bytes.NewReader(payload), BlobMeta{Filename: "secret.dat", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	// Wrong passphrase.
	if _, err := v.Unlock("wrong-password"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected ErrWrongPassphrase, got %v", err)
	}

	// Recovery key parser: lowercase, spaces, O->0, I/L->1.
	normalized, err := ParseRecoveryKey(recKey)
	if err != nil {
		t.Fatalf("ParseRecoveryKey: %v", err)
	}
	fuzzy := strings.ToLower(strings.ReplaceAll(recKey, "-", " "))
	fuzzy = strings.ReplaceAll(fuzzy, "0", "o")
	fuzzy = strings.ReplaceAll(fuzzy, "1", "l")
	parsedFuzzy, err := ParseRecoveryKey(fuzzy)
	if err != nil || !bytes.Equal(parsedFuzzy, normalized) {
		t.Fatalf("fuzzy ParseRecoveryKey failed: err=%v", err)
	}

	// Typo in recovery key -> ErrInvalidRecoveryKey.
	typo := []byte(recKey)
	if typo[0] == '2' {
		typo[0] = '3'
	} else {
		typo[0] = '2'
	}
	if _, err := v.UnlockWithRecovery(string(typo)); !errors.Is(err, ErrInvalidRecoveryKey) {
		t.Fatalf("expected ErrInvalidRecoveryKey on typo, got %v", err)
	}

	// Valid checksum but wrong recovery key -> ErrWrongPassphrase.
	otherSecret := randomBytes(t, recoverySecretLen)
	otherRecKey, _ := FormatRecoveryKey(otherSecret)
	if _, err := v.UnlockWithRecovery(otherRecKey); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected ErrWrongPassphrase on valid wrong recovery key, got %v", err)
	}

	// ChangePassphrase: old fails, new works, blob still readable.
	if err := v.ChangePassphrase("wrong", "new-pass"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected ErrWrongPassphrase on bad old pass, got %v", err)
	}
	if err := v.ChangePassphrase("correct-horse-battery-staple", "new-passphrase-1"); err != nil {
		t.Fatalf("ChangePassphrase: %v", err)
	}
	if _, err := v.Unlock("correct-horse-battery-staple"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected old passphrase to fail, got %v", err)
	}
	s, err := v.Unlock("new-passphrase-1")
	if err != nil {
		t.Fatalf("Unlock new pass: %v", err)
	}
	br, err := s.OpenBlob(item.ID)
	if err != nil {
		t.Fatalf("OpenBlob after ChangePassphrase: %v", err)
	}
	got, _ := io.ReadAll(br)
	_ = br.Close()
	s.Lock()
	if !bytes.Equal(got, payload) {
		t.Fatalf("blob content mismatch after ChangePassphrase")
	}

	// ResetPassphraseWithRecovery.
	if err := v.ResetPassphraseWithRecovery(recKey, "recovered-passphrase"); err != nil {
		t.Fatalf("ResetPassphraseWithRecovery: %v", err)
	}
	if _, err := v.Unlock("new-passphrase-1"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected previous passphrase to fail after reset, got %v", err)
	}

	// RotateRecoveryKey.
	newRecKey, err := v.RotateRecoveryKey("recovered-passphrase")
	if err != nil {
		t.Fatalf("RotateRecoveryKey: %v", err)
	}
	if _, err := v.UnlockWithRecovery(recKey); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("expected old recovery key to fail after rotation, got %v", err)
	}
	s, err = v.UnlockWithRecovery(newRecKey)
	if err != nil {
		t.Fatalf("UnlockWithRecovery new key: %v", err)
	}
	s.Lock()
}

func TestPoisonPillQuarantineCrashSafetyDeleteAndReload(t *testing.T) {
	v, _, _ := testVault(t)

	goodData := randomBytes(t, 5000)
	good, err := v.Seal(context.Background(), bytes.NewReader(goodData), BlobMeta{Filename: "good.bin", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Seal good: %v", err)
	}

	// Poison-pill corrupt file in inbox/.
	poisonID := strings.Repeat("a", 32)
	poisonPath := filepath.Join(v.inboxDir(), poisonID+".gpbv")
	if err := os.WriteFile(poisonPath, []byte("not a valid gpbv container"), 0o600); err != nil {
		t.Fatalf("write poison: %v", err)
	}

	// Valid blob renamed to wrong filename (item_id != filename).
	mismatchData := randomBytes(t, 200)
	mismatchItem, err := v.Seal(context.Background(), bytes.NewReader(mismatchData), BlobMeta{Filename: "m.bin", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Seal mismatch: %v", err)
	}
	mismatchNewName := strings.Repeat("b", 32) + ".gpbv"
	if err := os.Rename(mismatchItem.Path, filepath.Join(v.inboxDir(), mismatchNewName)); err != nil {
		t.Fatalf("rename mismatch: %v", err)
	}

	// Unlock MUST succeed despite poison pills, quarantining them and absorbing good.
	s1, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock with poison pills: %v", err)
	}
	defer s1.Lock()
	if len(s1.Warnings()) != 2 {
		t.Fatalf("expected 2 quarantine warnings, got %v", s1.Warnings())
	}
	qEntries, _ := os.ReadDir(v.quarantineDir())
	if len(qEntries) != 2 {
		t.Fatalf("expected 2 quarantined files, got %d", len(qEntries))
	}
	entries, err := s1.List()
	if err != nil || len(entries) != 1 || entries[0].ID != good.ID {
		t.Fatalf("expected only good item absorbed, got err=%v entries=%+v", err, entries)
	}

	// Simulate crash after index commit before rename out of inbox/: copy blob back to inbox.
	goodBlobPath := filepath.Join(v.blobsDir(), good.ID+".gpbv")
	goodInboxPath := filepath.Join(v.inboxDir(), good.ID+".gpbv")
	blobBytes, _ := os.ReadFile(goodBlobPath)
	if err := os.WriteFile(goodInboxPath, blobBytes, 0o600); err != nil {
		t.Fatalf("copy back to inbox: %v", err)
	}
	_ = os.Remove(goodBlobPath)
	// Still readable via inbox fallback!
	br, err := s1.OpenBlob(good.ID)
	if err != nil {
		t.Fatalf("OpenBlob inbox fallback failed: %v", err)
	}
	_ = br.Close()
	// Next SyncInbox finishes the move idempotently without duplicating index entry.
	if absorbed, warns, err := s1.SyncInbox(); err != nil || absorbed != 0 || len(warns) != 0 {
		t.Fatalf("SyncInbox crash-recovery: absorbed=%d warns=%v err=%v", absorbed, warns, err)
	}
	if _, err := os.Stat(goodBlobPath); err != nil {
		t.Fatalf("expected blob moved back to blobs/: %v", err)
	}

	// External-mutation index reload: open a second session representing CLI.
	s2, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock s2: %v", err)
	}
	defer s2.Lock()

	if err := s2.UpdateMeta(good.ID, func(e *Entry) {
		e.Notes = "updated from CLI"
	}); err != nil {
		t.Fatalf("s2.UpdateMeta: %v", err)
	}
	gotEntry, err := s1.Get(good.ID)
	if err != nil {
		t.Fatalf("s1.Get: %v", err)
	}
	if gotEntry.Notes != "updated from CLI" {
		t.Fatalf("s1 did not reload external index mutation: got %q", gotEntry.Notes)
	}

	// Resurrection-safe Delete: even if a copy exists in inbox/, Delete removes both.
	if err := os.WriteFile(goodInboxPath, blobBytes, 0o600); err != nil {
		t.Fatalf("write inbox copy: %v", err)
	}
	if err := s1.Delete(good.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(goodInboxPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected inbox copy deleted")
	}
	if _, err := os.Stat(goodBlobPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected blob deleted")
	}
	if entries, err := s2.List(); err != nil || len(entries) != 0 {
		t.Fatalf("expected empty list after delete, got err=%v len=%d", err, len(entries))
	}

	// VerifyDeep flags an orphan blob placed directly in blobs/.
	orphanID := strings.Repeat("c", 32)
	if err := os.WriteFile(filepath.Join(v.blobsDir(), orphanID+".gpbv"), blobBytes, 0o600); err != nil {
		t.Fatalf("write orphan: %v", err)
	}
	vr, err := s1.VerifyDeep(context.Background())
	if err != nil || vr.OK() {
		t.Fatalf("expected VerifyDeep to report orphan blob, got err=%v report=%+v", err, vr)
	}
}

func TestConcurrentSeals(t *testing.T) {
	v, _, _ := testVault(t)
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			data := randomBytes(t, 4096+idx*100)
			_, err := v.Seal(context.Background(), bytes.NewReader(data), BlobMeta{Filename: "concurrent.bin", Kind: "file"}, nil)
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Seal error: %v", err)
	}
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()
	items, err := s.List()
	if err != nil || len(items) != n {
		t.Fatalf("expected %d items, got err=%v len=%d", n, err, len(items))
	}
	vr, err := s.VerifyDeep(context.Background())
	if err != nil || !vr.OK() {
		t.Fatalf("VerifyDeep failed: err=%v report=%+v", err, vr)
	}
	_ = sha256.Sum256(nil)
}

func TestBlobReaderCorruptChunkDoesNotReturnZerosAfterSeek(t *testing.T) {
	v, _, _ := testVault(t)
	payload := randomBytes(t, ChunkSize*2+1234)
	item, err := v.Seal(context.Background(), bytes.NewReader(payload), BlobMeta{Filename: "three.bin", Kind: "file"}, nil)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer s.Lock()

	// Locate chunk 1's ciphertext offset and flip 1 bit.
	blobPath := filepath.Join(v.blobsDir(), item.ID+".gpbv")
	f, err := os.Open(blobPath)
	if err != nil {
		t.Fatalf("open blob: %v", err)
	}
	hdr, err := readBlobHeader(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("readBlobHeader: %v", err)
	}
	raw, err := os.ReadFile(blobPath)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	flipAt := int(hdr.bodyOffset()) + ChunkCTSize + 10
	raw[flipAt] ^= 0x01
	if err := os.WriteFile(blobPath, raw, 0o600); err != nil {
		t.Fatalf("write corrupted blob: %v", err)
	}

	br, err := s.OpenBlob(item.ID)
	if err != nil {
		t.Fatalf("OpenBlob: %v", err)
	}
	defer br.Close()

	// Read chunk 0 (succeeds and populates cache).
	got0 := make([]byte, ChunkSize)
	if _, err := io.ReadFull(br, got0); err != nil {
		t.Fatalf("read chunk 0: %v", err)
	}
	if !bytes.Equal(got0, payload[:ChunkSize]) {
		t.Fatal("initial chunk 0 mismatch")
	}

	// Read chunk 1 (must fail authentication).
	got1 := make([]byte, ChunkSize)
	if _, err := io.ReadFull(br, got1); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob on chunk 1, got %v", err)
	}

	// Seek back to 0: chunk 0 must return authentic bytes (never zeros), and
	// chunk 1 must still fail authentication.
	if _, err := br.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("Seek(0): %v", err)
	}
	got0Again := make([]byte, ChunkSize)
	if _, err := io.ReadFull(br, got0Again); err != nil {
		t.Fatalf("re-read chunk 0 after seek: %v", err)
	}
	if !bytes.Equal(got0Again, payload[:ChunkSize]) {
		t.Fatal("chunk 0 returned corrupted/zeroed bytes after failed chunk 1 read and seek")
	}
	got1Again := make([]byte, ChunkSize)
	if _, err := io.ReadFull(br, got1Again); !errors.Is(err, ErrCorruptBlob) {
		t.Fatalf("expected ErrCorruptBlob on re-read of chunk 1, got %v", err)
	}
}

func TestInitRefusesMissingHeader(t *testing.T) {
	t.Run("existing index.gpbv", func(t *testing.T) {
		dir := t.TempDir()
		indexPath := filepath.Join(dir, vaultIndexFile)
		sentinel := []byte("existing-encrypted-index")
		if err := os.WriteFile(indexPath, sentinel, 0o600); err != nil {
			t.Fatalf("write index: %v", err)
		}
		v := Open(dir, withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1}))
		if !v.HeaderMissing() {
			t.Fatal("expected HeaderMissing() to be true when index.gpbv exists")
		}
		st, err := v.Status()
		if err != nil || !st.HeaderMissing || st.Initialized {
			t.Fatalf("unexpected status: %+v err=%v", st, err)
		}
		if _, _, _, err := Init(dir, "correct-horse-battery-staple", withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1})); !errors.Is(err, ErrVaultHeaderMissing) {
			t.Fatalf("expected ErrVaultHeaderMissing, got %v", err)
		}
		after, err := os.ReadFile(indexPath)
		if err != nil || !bytes.Equal(after, sentinel) {
			t.Fatalf("index.gpbv was modified or removed: err=%v", err)
		}
	})

	t.Run("existing blob file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, blobsDirName), 0o700); err != nil {
			t.Fatalf("mkdir blobs: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, blobsDirName, strings.Repeat("a", 32)+".gpbv"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write blob: %v", err)
		}
		if _, _, _, err := Init(dir, "correct-horse-battery-staple", withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1})); !errors.Is(err, ErrVaultHeaderMissing) {
			t.Fatalf("expected ErrVaultHeaderMissing, got %v", err)
		}
	})

	t.Run("pinned vault ID", func(t *testing.T) {
		dir := t.TempDir()
		pin := WithPinnedVaultID(strings.Repeat("b", 64))
		v := Open(dir, pin, withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1}))
		if !v.HeaderMissing() {
			t.Fatal("expected HeaderMissing() to be true when pinnedVaultID is set")
		}
		if _, _, _, err := Init(dir, "correct-horse-battery-staple", pin, withTestKDFParams(KDFParams{Time: 1, MemoryKiB: 4 * 1024, Threads: 1})); !errors.Is(err, ErrVaultHeaderMissing) {
			t.Fatalf("expected ErrVaultHeaderMissing, got %v", err)
		}
	})
}

func TestQuarantineListAndRestore(t *testing.T) {
	v, _, _ := testVault(t)
	if err := v.ensureDirs(); err != nil {
		t.Fatalf("ensureDirs: %v", err)
	}
	itemID := strings.Repeat("d", 32)
	qName := itemID + ".gpbv.deadbeef"
	qPath := filepath.Join(v.quarantineDir(), qName)
	if err := os.WriteFile(qPath, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write quarantine file: %v", err)
	}

	listed, err := v.ListQuarantine()
	if err != nil || len(listed) != 1 || listed[0] != qName {
		t.Fatalf("ListQuarantine = %v, err=%v", listed, err)
	}

	// Refuse overwrite if file already exists in blobs/.
	blobPath := filepath.Join(v.blobsDir(), itemID+".gpbv")
	if err := os.WriteFile(blobPath, []byte("existing"), 0o600); err != nil {
		t.Fatalf("write existing blob: %v", err)
	}
	if _, err := v.RestoreQuarantine(); err == nil {
		t.Fatal("expected RestoreQuarantine to refuse overwriting existing blob")
	}
	_ = os.Remove(blobPath)

	// Restore succeeds when target does not exist in inbox/ or blobs/.
	restored, err := v.RestoreQuarantine()
	if err != nil || restored != 1 {
		t.Fatalf("RestoreQuarantine = %d, err=%v", restored, err)
	}
	if _, err := os.Stat(filepath.Join(v.inboxDir(), itemID+".gpbv")); err != nil {
		t.Fatalf("expected restored file in inbox/: %v", err)
	}
	if _, err := os.Stat(qPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected quarantined file moved out, err=%v", err)
	}
}

func TestVaultAlbumsCRUDSealedAndBackwardCompat(t *testing.T) {
	v, _, _ := testVault(t)
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}

	// Backward compatibility: an index written without the "albums" field loads cleanly.
	seed, err := s.seed.copyBytes()
	if err != nil {
		t.Fatalf("copyBytes: %v", err)
	}
	legacyJSON, err := json.Marshal(struct {
		Generation uint64  `json:"generation"`
		Items      []Entry `json:"items"`
	}{Generation: 5, Items: []Entry{}})
	if err != nil {
		t.Fatalf("marshal legacy index: %v", err)
	}
	if bytes.Contains(legacyJSON, []byte(`"albums"`)) {
		t.Fatal("legacy test payload unexpectedly contains albums key")
	}
	if _, err := saveIndexFileAtomic(v.indexPath(), seed, s.vaultID, &Index{Generation: 4, Items: []Entry{}}); err != nil {
		t.Fatalf("saveIndexFileAtomic: %v", err)
	}
	clear(seed)

	// Force reload from disk on a fresh session.
	s.Lock()
	s, err = v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("re-unlock after legacy index write: %v", err)
	}

	albums, err := s.ListAlbums()
	if err != nil {
		t.Fatalf("ListAlbums on legacy index: %v", err)
	}
	if len(albums) != 0 {
		t.Fatalf("expected 0 albums, got %d", len(albums))
	}

	// Empty name rejected.
	if _, err := s.CreateAlbum("   "); err == nil {
		t.Fatal("expected empty album name error")
	}

	// Create two albums and verify sorted order.
	aZ, err := s.CreateAlbum("Zebra Scans")
	if err != nil {
		t.Fatalf("CreateAlbum Zebra: %v", err)
	}
	aA, err := s.CreateAlbum("Alpha Docs")
	if err != nil {
		t.Fatalf("CreateAlbum Alpha: %v", err)
	}
	albums, err = s.ListAlbums()
	if err != nil || len(albums) != 2 {
		t.Fatalf("ListAlbums = %+v, err=%v", albums, err)
	}
	if albums[0].ID != aA.ID || albums[1].ID != aZ.ID {
		t.Fatalf("expected alphabetical order, got %+v", albums)
	}

	// Rename album.
	renamed, err := s.RenameAlbum(aZ.ID, "Beta Scans")
	if err != nil || renamed.Name != "Beta Scans" {
		t.Fatalf("RenameAlbum = %+v, err=%v", renamed, err)
	}
	if _, err := s.RenameAlbum("nonexistent", "X"); !errors.Is(err, ErrAlbumNotFound) {
		t.Fatalf("expected ErrAlbumNotFound on rename, got %v", err)
	}

	// Add item directly while unlocked and assign/deduplicate/remove.
	entry, err := s.Add(context.Background(), bytes.NewReader([]byte("secret-one")), BlobMeta{
		Filename: "one.txt",
		MIME:     "text/plain",
		Kind:     KindFile,
		AlbumIDs: []string{aA.ID, aA.ID, "bogus-id"},
	}, nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if len(entry.AlbumIDs) != 1 || entry.AlbumIDs[0] != aA.ID {
		t.Fatalf("expected filtered/deduped AlbumIDs=[%s], got %v", aA.ID, entry.AlbumIDs)
	}
	if err := s.AddItemsToAlbum(renamed.ID, []string{entry.ID, entry.ID}); err != nil {
		t.Fatalf("AddItemsToAlbum: %v", err)
	}
	entry, err = s.Get(entry.ID)
	if err != nil || len(entry.AlbumIDs) != 2 {
		t.Fatalf("expected 2 album IDs, got %v (err=%v)", entry.AlbumIDs, err)
	}
	if err := s.RemoveItemFromAlbum(aA.ID, entry.ID); err != nil {
		t.Fatalf("RemoveItemFromAlbum: %v", err)
	}
	entry, err = s.Get(entry.ID)
	if err != nil || len(entry.AlbumIDs) != 1 || entry.AlbumIDs[0] != renamed.ID {
		t.Fatalf("expected only %s after remove, got %v (err=%v)", renamed.ID, entry.AlbumIDs, err)
	}

	// Lock, seal into renamed album while locked, unlock and verify absorption kept membership.
	s.Lock()
	sealed, err := v.Seal(context.Background(), bytes.NewReader([]byte("while-locked")), BlobMeta{
		Filename: "locked.txt",
		MIME:     "text/plain",
		Kind:     KindFile,
		AlbumIDs: []string{renamed.ID, "stale-id"},
	}, nil)
	if err != nil {
		t.Fatalf("Seal while locked: %v", err)
	}

	s2, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock s2: %v", err)
	}
	defer s2.Lock()

	absorbed, err := s2.Get(sealed.ID)
	if err != nil {
		t.Fatalf("Get absorbed item: %v", err)
	}
	if len(absorbed.AlbumIDs) != 1 || absorbed.AlbumIDs[0] != renamed.ID {
		t.Fatalf("expected absorbed item in album %s, got %v", renamed.ID, absorbed.AlbumIDs)
	}

	// Delete album strips ID from entries but NEVER deletes encrypted items.
	if err := s2.DeleteAlbum(renamed.ID); err != nil {
		t.Fatalf("DeleteAlbum: %v", err)
	}
	if _, err := s2.Get(entry.ID); err != nil {
		t.Fatalf("item 1 disappeared after deleting album: %v", err)
	}
	absorbedAfter, err := s2.Get(sealed.ID)
	if err != nil {
		t.Fatalf("item 2 disappeared after deleting album: %v", err)
	}
	if len(absorbedAfter.AlbumIDs) != 0 {
		t.Fatalf("expected AlbumIDs stripped after DeleteAlbum, got %v", absorbedAfter.AlbumIDs)
	}
}

func TestAlbumNameForRelPath(t *testing.T) {
	longSeg := strings.Repeat("é", 220)
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"photo.jpg", ""},
		{"./photo.jpg", ""},
		{"/etc/passwd", ""},
		{" /etc/passwd", ""},
		{"/Trip/photo.jpg", ""},
		{`C:\Users\photo.jpg`, ""},
		{` C:\Users\photo.jpg`, ""},
		{` \\server\share\a.jpg`, ""},
		{"c:/Trip/photo.jpg", ""},
		{"../secret.txt", ""},
		{"Trip/../secret.txt", ""},
		{"Trip/..", ""},
		{"Trip/.", ""},
		{"Trip/", ""},
		{"Trip/photo.jpg", "Trip"},
		{"Trip/Day 1/photo.jpg", "Trip / Day 1"},
		{`Trip\Day 1\photo.jpg`, "Trip / Day 1"},
		{"Trip/./Day 1//photo.jpg", "Trip / Day 1"},
		{"  Trip  /  Day 1  /photo.jpg", "Trip / Day 1"},
		{"Trip\x00/\x1fDay 1\x7f/photo.jpg", "Trip / Day 1"},
		{"Reise/München/日本語/bild.jpg", "Reise / München / 日本語"},
		{longSeg + "/photo.jpg", strings.Repeat("é", 200)},
	}
	for _, tc := range cases {
		if got := AlbumNameForRelPath(tc.in); got != tc.want {
			t.Errorf("AlbumNameForRelPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOSJunkHelpers(t *testing.T) {
	for _, name := range []string{".DS_Store", ".ds_store", "Thumbs.db", "THUMBS.DB", "desktop.ini", "Desktop.INI", "._photo.jpg", `Trip\._meta`, "Trip/.DS_Store"} {
		if !IsOSJunkFile(name) {
			t.Errorf("expected IsOSJunkFile(%q) = true", name)
		}
	}
	for _, name := range []string{"photo.jpg", "notes.txt", ".gitignore", "my_thumbs.db.bak"} {
		if IsOSJunkFile(name) {
			t.Errorf("expected IsOSJunkFile(%q) = false", name)
		}
	}
	for _, name := range []string{"__MACOSX", "__macosx", "__MacOSX"} {
		if !IsOSJunkDir(name) {
			t.Errorf("expected IsOSJunkDir(%q) = true", name)
		}
	}
	if IsOSJunkDir("Trip") || IsOSJunkDir("MACOSX") {
		t.Errorf("unexpected IsOSJunkDir match")
	}
	for _, rel := range []string{"Trip/.DS_Store", "Trip/Day 1/._a.jpg", "__MACOSX/Trip/a.jpg", `Trip\__macosx\a.jpg`, "Trip/Thumbs.db"} {
		if !IsOSJunkPath(rel) {
			t.Errorf("expected IsOSJunkPath(%q) = true", rel)
		}
	}
	for _, rel := range []string{"Trip/Day 1/a.jpg", "Trip/photo.jpg"} {
		if IsOSJunkPath(rel) {
			t.Errorf("expected IsOSJunkPath(%q) = false", rel)
		}
	}
}

func TestAlbumNamesAutoCreatedReusedMergedAndBatched(t *testing.T) {
	v, _, _ := testVault(t)
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	existing, err := s.CreateAlbum("Trip")
	if err != nil {
		t.Fatalf("CreateAlbum: %v", err)
	}
	manual, err := s.CreateAlbum("Favorites")
	if err != nil {
		t.Fatalf("CreateAlbum manual: %v", err)
	}
	s.Lock()

	// Session.Seal must refuse a locked session.
	if _, err := s.Seal(context.Background(), bytes.NewReader([]byte("nope")), BlobMeta{Filename: "nope.txt", MIME: "text/plain", Kind: KindFile}, nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked from Session.Seal when locked, got %v", err)
	}

	// Seal while locked: one item reuses "Trip" case-insensitively and merges explicit AlbumIDs,
	// another creates "Trip / Day 1", and another creates "Trip / Day 2" with control chars stripped.
	sealed1, err := v.Seal(context.Background(), bytes.NewReader([]byte("one")), BlobMeta{
		Filename:   "one.txt",
		MIME:       "text/plain",
		Kind:       KindFile,
		AlbumIDs:   []string{manual.ID},
		AlbumNames: []string{"trip", "   ", "\x00\x7f"},
	}, nil)
	if err != nil {
		t.Fatalf("Seal one: %v", err)
	}
	sealed2, err := v.Seal(context.Background(), bytes.NewReader([]byte("two")), BlobMeta{
		Filename:   "two.txt",
		MIME:       "text/plain",
		Kind:       KindFile,
		AlbumNames: []string{"Trip / Day 1", "trip / day 1"},
	}, nil)
	if err != nil {
		t.Fatalf("Seal two: %v", err)
	}

	s2, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock s2: %v", err)
	}
	defer s2.Lock()

	albums, err := s2.ListAlbums()
	if err != nil {
		t.Fatalf("ListAlbums: %v", err)
	}
	if len(albums) != 3 {
		t.Fatalf("expected 3 albums (Favorites, Trip, Trip / Day 1), got %+v", albums)
	}
	var day1 VaultAlbum
	for _, a := range albums {
		if a.Name == "Trip / Day 1" {
			day1 = a
		}
	}
	if day1.ID == "" {
		t.Fatalf("expected auto-created album 'Trip / Day 1', got %+v", albums)
	}

	e1, err := s2.Get(sealed1.ID)
	if err != nil {
		t.Fatalf("Get e1: %v", err)
	}
	if len(e1.AlbumIDs) != 2 || e1.AlbumIDs[0] != manual.ID || e1.AlbumIDs[1] != existing.ID {
		t.Fatalf("expected e1 AlbumIDs=[%s %s], got %v", manual.ID, existing.ID, e1.AlbumIDs)
	}
	e2, err := s2.Get(sealed2.ID)
	if err != nil {
		t.Fatalf("Get e2: %v", err)
	}
	if len(e2.AlbumIDs) != 1 || e2.AlbumIDs[0] != day1.ID {
		t.Fatalf("expected e2 AlbumIDs=[%s], got %v", day1.ID, e2.AlbumIDs)
	}

	// Unlocked batching via Session.Seal + single SyncInbox creates nested albums in one commit.
	sealed3, err := s2.Seal(context.Background(), bytes.NewReader([]byte("three")), BlobMeta{
		Filename:   "three.txt",
		MIME:       "text/plain",
		Kind:       KindFile,
		AlbumNames: []string{"Batch / A"},
	}, nil)
	if err != nil {
		t.Fatalf("Session.Seal 3: %v", err)
	}
	sealed4, err := s2.Seal(context.Background(), bytes.NewReader([]byte("four")), BlobMeta{
		Filename:   "four.txt",
		MIME:       "text/plain",
		Kind:       KindFile,
		AlbumNames: []string{"batch / a", "Batch / B\x07"},
	}, nil)
	if err != nil {
		t.Fatalf("Session.Seal 4: %v", err)
	}
	absorbed, _, err := s2.SyncInbox()
	if err != nil {
		t.Fatalf("SyncInbox: %v", err)
	}
	if absorbed != 2 {
		t.Fatalf("expected 2 absorbed items in batch, got %d", absorbed)
	}
	albumsAfter, err := s2.ListAlbums()
	if err != nil {
		t.Fatalf("ListAlbums after batch: %v", err)
	}
	if len(albumsAfter) != 5 {
		t.Fatalf("expected 5 total albums after batch, got %+v", albumsAfter)
	}
	e3, err := s2.Get(sealed3.ID)
	if err != nil {
		t.Fatalf("Get e3: %v", err)
	}
	e4, err := s2.Get(sealed4.ID)
	if err != nil {
		t.Fatalf("Get e4: %v", err)
	}
	if len(e3.AlbumIDs) != 1 || len(e4.AlbumIDs) != 2 || e4.AlbumIDs[0] != e3.AlbumIDs[0] {
		t.Fatalf("expected shared Batch / A ID and second Batch / B ID, got e3=%v e4=%v", e3.AlbumIDs, e4.AlbumIDs)
	}
}

func TestFavouriteSurvivesUpdateMetaAndIndexRoundTrip(t *testing.T) {
	v, _, _ := testVault(t)
	s, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	item, err := s.Add(context.Background(), bytes.NewReader([]byte("photo-bytes")), BlobMeta{
		Filename: "photo.jpg", MIME: "image/jpeg", Kind: KindPhoto,
	}, nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := s.UpdateMeta(item.ID, func(e *Entry) { e.Favourite = true }); err != nil {
		t.Fatalf("UpdateMeta favourite: %v", err)
	}
	got, err := s.Get(item.ID)
	if err != nil {
		t.Fatalf("Get after starring: %v", err)
	}
	if !got.Favourite {
		t.Fatal("UpdateMeta did not record the favourite")
	}
	if err := s.UpdateMeta(item.ID, func(e *Entry) { e.Notes = "kept" }); err != nil {
		t.Fatalf("UpdateMeta notes: %v", err)
	}
	got, err = s.Get(item.ID)
	if err != nil {
		t.Fatalf("Get after notes: %v", err)
	}
	if !got.Favourite || got.Notes != "kept" {
		t.Fatalf("updating notes lost the star or the note: %+v", got)
	}

	s.Lock()
	reopened, err := v.Unlock("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Unlock reopened vault: %v", err)
	}
	defer reopened.Lock()
	persisted, err := reopened.Get(item.ID)
	if err != nil {
		t.Fatalf("Get after reopening: %v", err)
	}
	if !persisted.Favourite {
		t.Fatal("the favourite did not survive saving and reloading the index")
	}

	starredJSON, err := json.Marshal(Entry{ID: "x", Kind: KindPhoto, Favourite: true})
	if err != nil {
		t.Fatalf("marshalling starred entry: %v", err)
	}
	if !strings.Contains(string(starredJSON), `"favourite":true`) {
		t.Errorf("a starred entry marshalled as %s", starredJSON)
	}
	plainJSON, err := json.Marshal(Entry{ID: "x", Kind: KindPhoto})
	if err != nil {
		t.Fatalf("marshalling plain entry: %v", err)
	}
	if strings.Contains(string(plainJSON), `"favourite"`) {
		t.Errorf("an unstarred entry carried the favourite field: %s", plainJSON)
	}
	var legacy Entry
	if err := json.Unmarshal([]byte(`{"id":"x","kind":"photo"}`), &legacy); err != nil {
		t.Fatalf("unmarshalling a legacy entry: %v", err)
	}
	if legacy.Favourite {
		t.Fatal("a legacy entry without a favourite field read as starred")
	}
}
