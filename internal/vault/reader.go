package vault

import (
	"crypto/hpke"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/chacha20poly1305"
)

// BlobReader implements io.ReadSeekCloser over a .gpbv container with O(1)
// seeking and a single-chunk plaintext cache.
type BlobReader struct {
	f          *os.File
	fileSize   int64
	header     *BlobHeader
	meta       *BlobMeta
	footer     *BlobFooter
	fileKey    []byte
	bodyOffset int64
	numChunks  uint64
	pos        int64

	cachedChunk uint64
	cacheValid  bool
	cacheBuf    []byte
	decrypts    int
	closed      bool
}

var _ io.ReadSeekCloser = (*BlobReader)(nil)

func openBlobFile(path string, rootSeed []byte, expectedVaultID [vaultIDLen]byte, expectedHeaderHash *[sha256.Size]byte) (*BlobReader, error) {
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(rootSeed)
	if err != nil {
		return nil, err
	}
	return openBlobFileWithPriv(path, priv, expectedVaultID, expectedHeaderHash)
}

func openBlobFileWithPriv(path string, priv hpke.PrivateKey, expectedVaultID [vaultIDLen]byte, expectedHeaderHash *[sha256.Size]byte) (*BlobReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	br, err := newBlobReaderWithPriv(f, priv, expectedVaultID, expectedHeaderHash)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return br, nil
}

func newBlobReader(f *os.File, rootSeed []byte, expectedVaultID [vaultIDLen]byte, expectedHeaderHash *[sha256.Size]byte) (*BlobReader, error) {
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(rootSeed)
	if err != nil {
		return nil, err
	}
	return newBlobReaderWithPriv(f, priv, expectedVaultID, expectedHeaderHash)
}

func newBlobReaderWithPriv(f *os.File, priv hpke.PrivateKey, expectedVaultID [vaultIDLen]byte, expectedHeaderHash *[sha256.Size]byte) (*BlobReader, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := info.Size()
	minSize := int64(blobHeaderLen) + chacha20poly1305.Overhead + chacha20poly1305.Overhead + footerCipherLen + trailerLen
	if fileSize < minSize {
		return nil, fmt.Errorf("%w: file too small (%d)", ErrCorruptBlob, fileSize)
	}

	hdr, err := readBlobHeader(f)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(hdr.VaultID[:], expectedVaultID[:]) != 1 {
		return nil, ErrVaultIDMismatch
	}
	if expectedHeaderHash != nil && subtle.ConstantTimeCompare(hdr.HeaderHash[:], expectedHeaderHash[:]) != 1 {
		return nil, ErrHeaderMismatch
	}

	bodyOffset := hdr.bodyOffset()
	footerOffset := fileSize - trailerLen - footerCipherLen
	if footerOffset <= bodyOffset {
		return nil, fmt.Errorf("%w: invalid section boundaries", ErrCorruptBlob)
	}
	actualBodyLen := uint64(footerOffset - bodyOffset)
	numChunks, err := numChunksFromBodyLen(actualBodyLen)
	if err != nil {
		return nil, err
	}

	fileKey, err := decapsulateFileKeyWithPriv(priv, hdr)
	if err != nil {
		return nil, err
	}

	footerCT, err := readSectionAt(f, footerOffset, footerCipherLen)
	if err != nil {
		clear(fileKey)
		return nil, err
	}
	footer, err := openFooterBox(fileKey, hdr, numChunks, footerCT)
	if err != nil {
		clear(fileKey)
		return nil, err
	}

	wantBodyLen, ok := expectedBodyCiphertextLen(footer.PlaintextSize)
	if !ok || wantBodyLen != actualBodyLen || expectedNumChunks(footer.PlaintextSize) != numChunks {
		clear(fileKey)
		return nil, fmt.Errorf("%w: body length does not match authenticated footer", ErrCorruptBlob)
	}

	metaCT, err := readSectionAt(f, int64(blobHeaderLen), int(hdr.MetaCTLen))
	if err != nil {
		clear(fileKey)
		return nil, err
	}
	meta, err := openMetaBox(fileKey, hdr, metaCT)
	if err != nil {
		clear(fileKey)
		return nil, err
	}

	return &BlobReader{
		f:          f,
		fileSize:   fileSize,
		header:     hdr,
		meta:       meta,
		footer:     footer,
		fileKey:    fileKey,
		bodyOffset: bodyOffset,
		numChunks:  numChunks,
	}, nil
}

// readBlobThumbFileWithPriv decrypts only the header and thumbnail box,
// skipping EOF seek, footer authentication, and metadata JSON decoding.
func readBlobThumbFileWithPriv(path string, priv hpke.PrivateKey, expectedVaultID [vaultIDLen]byte, expectedHeaderHash *[sha256.Size]byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	hdr, err := readBlobHeader(f)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(hdr.VaultID[:], expectedVaultID[:]) != 1 {
		return nil, ErrVaultIDMismatch
	}
	if expectedHeaderHash != nil && subtle.ConstantTimeCompare(hdr.HeaderHash[:], expectedHeaderHash[:]) != 1 {
		return nil, ErrHeaderMismatch
	}
	if !hdr.HasThumb() || hdr.ThumbCTLen == 0 {
		return nil, nil
	}

	fileKey, err := decapsulateFileKeyWithPriv(priv, hdr)
	if err != nil {
		return nil, err
	}
	defer clear(fileKey)

	ct, err := readSectionAt(f, int64(blobHeaderLen)+int64(hdr.MetaCTLen), int(hdr.ThumbCTLen))
	if err != nil {
		return nil, err
	}
	return openThumbBox(fileKey, hdr, ct)
}

func (r *BlobReader) Header() *BlobHeader { return r.header }
func (r *BlobReader) Meta() *BlobMeta     { return r.meta }
func (r *BlobReader) Footer() *BlobFooter { return r.footer }
func (r *BlobReader) Size() int64         { return int64(r.footer.PlaintextSize) }

func (r *BlobReader) HeaderHash() [sha256.Size]byte { return r.header.HeaderHash }

func (r *BlobReader) ReadThumb() ([]byte, error) {
	if r.closed {
		return nil, ErrClosed
	}
	if !r.header.HasThumb() || r.header.ThumbCTLen == 0 {
		return nil, nil
	}
	ct, err := readSectionAt(r.f, int64(blobHeaderLen)+int64(r.header.MetaCTLen), int(r.header.ThumbCTLen))
	if err != nil {
		return nil, err
	}
	return openThumbBox(r.fileKey, r.header, ct)
}

func (r *BlobReader) Seek(offset int64, whence int) (int64, error) {
	if r.closed {
		return 0, ErrClosed
	}
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = r.pos + offset
	case io.SeekEnd:
		target = int64(r.footer.PlaintextSize) + offset
	default:
		return 0, errors.New("vault: invalid whence")
	}
	if target < 0 {
		return 0, errors.New("vault: negative seek position")
	}
	r.pos = target
	return target, nil
}

func (r *BlobReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	size := int64(r.footer.PlaintextSize)
	if r.pos >= size {
		return 0, io.EOF
	}

	total := 0
	for len(p) > 0 && r.pos < size {
		chunkIdx := uint64(r.pos / ChunkSize)
		offsetInChunk := int(r.pos % ChunkSize)
		if err := r.ensureChunk(chunkIdx); err != nil {
			if total > 0 {
				return total, err
			}
			return 0, err
		}
		n := copy(p, r.cacheBuf[offsetInChunk:])
		r.pos += int64(n)
		total += n
		p = p[n:]
	}
	return total, nil
}

func (r *BlobReader) ensureChunk(chunkIdx uint64) error {
	if r.cacheValid && r.cachedChunk == chunkIdx {
		return nil
	}
	if chunkIdx >= r.numChunks {
		return io.EOF
	}
	var finalFlag uint8
	if chunkIdx == r.numChunks-1 {
		finalFlag = 0x01
	}

	chunkPlainLen := uint64(ChunkSize)
	if finalFlag == 0x01 {
		rem := r.footer.PlaintextSize % ChunkSize
		if r.footer.PlaintextSize == 0 {
			chunkPlainLen = 0
		} else if rem != 0 {
			chunkPlainLen = rem
		}
	}
	ctLen := int(chunkPlainLen) + chacha20poly1305.Overhead
	ctOffset := r.bodyOffset + int64(chunkIdx)*ChunkCTSize
	ct, err := readSectionAt(r.f, ctOffset, ctLen)
	if err != nil {
		return err
	}

	aead, err := chacha20poly1305.NewX(r.fileKey)
	if err != nil {
		return err
	}
	nonce := makeBlobNonce(r.header.NoncePrefix, nonceDomainBody, finalFlag, chunkIdx)
	r.cacheValid = false
	clear(r.cacheBuf)
	// Decrypt into a fresh slice rather than r.cacheBuf[:0]: x/crypto zeroes the
	// destination buffer in place on authentication failure.
	plain, err := aead.Open(make([]byte, 0, chunkPlainLen), nonce[:], ct, bodyAAD(r.header.HeaderHash, chunkIdx, finalFlag))
	if err != nil {
		return fmt.Errorf("%w: chunk %d authentication failed", ErrCorruptBlob, chunkIdx)
	}
	if uint64(len(plain)) != chunkPlainLen {
		clear(plain)
		return fmt.Errorf("%w: chunk %d length mismatch", ErrCorruptBlob, chunkIdx)
	}
	r.cacheBuf = plain
	r.cachedChunk = chunkIdx
	r.cacheValid = true
	r.decrypts++
	return nil
}

func (r *BlobReader) VerifyAll() error {
	if r.closed {
		return ErrClosed
	}
	if err := verifyFileTrailer(r.f, r.fileSize); err != nil {
		return err
	}
	if r.header.HasThumb() {
		if _, err := r.ReadThumb(); err != nil {
			return err
		}
	}
	h := sha256.New()
	var total uint64
	for i := uint64(0); i < r.numChunks; i++ {
		if err := r.ensureChunk(i); err != nil {
			return err
		}
		h.Write(r.cacheBuf)
		total += uint64(len(r.cacheBuf))
	}
	if total != r.footer.PlaintextSize {
		return fmt.Errorf("%w: verified plaintext size mismatch", ErrCorruptBlob)
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), r.footer.SHA256[:]) != 1 {
		return fmt.Errorf("%w: verified plaintext sha256 mismatch", ErrCorruptBlob)
	}
	return nil
}

func (r *BlobReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	clear(r.cacheBuf)
	r.cacheBuf = nil
	r.cacheValid = false
	clear(r.fileKey)
	r.fileKey = nil
	return r.f.Close()
}
