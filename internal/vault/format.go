package vault

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	blobMagic   = "GPBVLT01"
	blobVersion = 1

	flagHasThumb uint16 = 1 << 0

	itemIDLen      = 16
	noncePrefixLen = 12

	ChunkSize     = 65536
	ChunkCTSize   = ChunkSize + chacha20poly1305.Overhead
	metaPadUnit   = 512
	thumbPadUnit  = 4096
	maxMetaCTLen  = 1 << 20
	maxThumbCTLen = 4 << 20

	footerPlainLen  = 8 + sha256.Size // plaintext_size(8) + sha256(32)
	footerCipherLen = footerPlainLen + chacha20poly1305.Overhead
	trailerLen      = sha256.Size

	nonceDomainMeta   uint8 = 0x01
	nonceDomainThumb  uint8 = 0x02
	nonceDomainBody   uint8 = 0x03
	nonceDomainFooter uint8 = 0x04

	// Fixed header layout:
	// magic(8) + version(2) + flags(2) + vault_id(32) + item_id(16) +
	// enc_len(2) + enc(1665) + nonce_prefix(12) + meta_ct_len(4) + thumb_ct_len(4).
	headerPrefixLen = 8 + 2 + 2 + vaultIDLen + itemIDLen + 2
	blobHeaderLen   = headerPrefixLen + expectedEncLen + noncePrefixLen + 4 + 4
)

type BlobMeta struct {
	ID             string    `json:"id"`
	Filename       string    `json:"filename"`
	MIME           string    `json:"mime"`
	CapturedAt     time.Time `json:"captured_at,omitempty"`
	AddedAt        time.Time `json:"added_at"`
	Notes          string    `json:"notes,omitempty"`
	Tags           []string  `json:"tags,omitempty"`
	AlbumIDs       []string  `json:"album_ids,omitempty"`
	AlbumNames     []string  `json:"album_names,omitempty"`
	Kind           string    `json:"kind"`
	SourceMediaKey string    `json:"source_media_key,omitempty"`
}

type BlobHeader struct {
	Version     uint16
	Flags       uint16
	VaultID     [vaultIDLen]byte
	ItemID      [itemIDLen]byte
	Enc         []byte
	NoncePrefix [noncePrefixLen]byte
	MetaCTLen   uint32
	ThumbCTLen  uint32
	HeaderHash  [sha256.Size]byte
}

func (h *BlobHeader) HasThumb() bool {
	return h.Flags&flagHasThumb != 0
}

func (h *BlobHeader) bodyOffset() int64 {
	return int64(blobHeaderLen) + int64(h.MetaCTLen) + int64(h.ThumbCTLen)
}

type BlobFooter struct {
	PlaintextSize uint64
	SHA256        [sha256.Size]byte
}

func blobHPKEInfo(vaultID [vaultIDLen]byte, itemID [itemIDLen]byte) []byte {
	info := make([]byte, 0, len(blobHPKEInfoDomain)+vaultIDLen+itemIDLen)
	info = append(info, blobHPKEInfoDomain...)
	info = append(info, vaultID[:]...)
	info = append(info, itemID[:]...)
	return info
}

func makeBlobNonce(prefix [noncePrefixLen]byte, domain, finalFlag uint8, index uint64) [chacha20poly1305.NonceSizeX]byte {
	var n [chacha20poly1305.NonceSizeX]byte
	copy(n[:noncePrefixLen], prefix[:])
	n[12] = domain
	n[13] = finalFlag
	binary.BigEndian.PutUint64(n[14:22], index)
	n[22] = 0
	n[23] = 0
	return n
}

func boxAAD(domain string, headerHash [sha256.Size]byte) []byte {
	aad := make([]byte, 0, len(domain)+sha256.Size)
	aad = append(aad, domain...)
	aad = append(aad, headerHash[:]...)
	return aad
}

func bodyAAD(headerHash [sha256.Size]byte, chunkIndex uint64, finalFlag uint8) []byte {
	aad := make([]byte, 0, len(bodyAADDomain)+sha256.Size+8+1)
	aad = append(aad, bodyAADDomain...)
	aad = append(aad, headerHash[:]...)
	var idx [8]byte
	binary.BigEndian.PutUint64(idx[:], chunkIndex)
	aad = append(aad, idx[:]...)
	aad = append(aad, finalFlag)
	return aad
}

func footerAAD(headerHash [sha256.Size]byte, numChunks uint64) []byte {
	aad := make([]byte, 0, len(footerAADDomain)+sha256.Size+8)
	aad = append(aad, footerAADDomain...)
	aad = append(aad, headerHash[:]...)
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], numChunks)
	aad = append(aad, n[:]...)
	return aad
}

func padPayload(payload []byte, unit int) []byte {
	rawLen := 4 + len(payload)
	paddedLen := ((rawLen + unit - 1) / unit) * unit
	buf := make([]byte, paddedLen)
	binary.BigEndian.PutUint32(buf[:4], uint32(len(payload)))
	copy(buf[4:], payload)
	return buf
}

func unpadPayload(padded []byte, unit int) ([]byte, error) {
	if len(padded) < 4 || len(padded)%unit != 0 {
		return nil, ErrCorruptBlob
	}
	payloadLen := int(binary.BigEndian.Uint32(padded[:4]))
	if payloadLen < 0 || payloadLen > len(padded)-4 {
		return nil, ErrCorruptBlob
	}
	for _, b := range padded[4+payloadLen:] {
		if b != 0 {
			return nil, ErrCorruptBlob
		}
	}
	out := make([]byte, payloadLen)
	copy(out, padded[4:4+payloadLen])
	return out, nil
}

func expectedNumChunks(plaintextSize uint64) uint64 {
	if plaintextSize == 0 {
		return 1
	}
	return (plaintextSize + ChunkSize - 1) / ChunkSize
}

func expectedBodyCiphertextLen(plaintextSize uint64) (uint64, bool) {
	chunks := expectedNumChunks(plaintextSize)
	overhead := chunks * chacha20poly1305.Overhead
	if plaintextSize > math.MaxUint64-overhead {
		return 0, false
	}
	return plaintextSize + overhead, true
}

func numChunksFromBodyLen(bodyCTLen uint64) (uint64, error) {
	if bodyCTLen < chacha20poly1305.Overhead {
		return 0, ErrCorruptBlob
	}
	rem := bodyCTLen % ChunkCTSize
	if rem != 0 && rem < chacha20poly1305.Overhead {
		return 0, ErrCorruptBlob
	}
	return (bodyCTLen + ChunkCTSize - 1) / ChunkCTSize, nil
}

func encodeBlobHeader(h *BlobHeader) ([]byte, error) {
	if len(h.Enc) != expectedEncLen {
		return nil, fmt.Errorf("%w: unexpected enc length %d", ErrCorruptBlob, len(h.Enc))
	}
	if h.MetaCTLen < chacha20poly1305.Overhead || h.MetaCTLen > maxMetaCTLen {
		return nil, fmt.Errorf("%w: meta_ct_len out of bounds", ErrCorruptBlob)
	}
	if h.ThumbCTLen != 0 && (h.ThumbCTLen < chacha20poly1305.Overhead || h.ThumbCTLen > maxThumbCTLen) {
		return nil, fmt.Errorf("%w: thumb_ct_len out of bounds", ErrCorruptBlob)
	}
	if h.HasThumb() != (h.ThumbCTLen > 0) {
		return nil, fmt.Errorf("%w: thumbnail flag mismatch", ErrCorruptBlob)
	}

	buf := make([]byte, blobHeaderLen)
	copy(buf[0:8], blobMagic)
	binary.BigEndian.PutUint16(buf[8:10], h.Version)
	binary.BigEndian.PutUint16(buf[10:12], h.Flags)
	copy(buf[12:44], h.VaultID[:])
	copy(buf[44:60], h.ItemID[:])
	binary.BigEndian.PutUint16(buf[60:62], uint16(len(h.Enc)))
	off := headerPrefixLen
	copy(buf[off:off+expectedEncLen], h.Enc)
	off += expectedEncLen
	copy(buf[off:off+noncePrefixLen], h.NoncePrefix[:])
	off += noncePrefixLen
	binary.BigEndian.PutUint32(buf[off:off+4], h.MetaCTLen)
	off += 4
	binary.BigEndian.PutUint32(buf[off:off+4], h.ThumbCTLen)
	return buf, nil
}

func readBlobHeader(r io.Reader) (*BlobHeader, error) {
	var prefix [headerPrefixLen]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, fmt.Errorf("%w: short header prefix", ErrCorruptBlob)
	}
	if string(prefix[0:8]) != blobMagic {
		return nil, fmt.Errorf("%w: bad magic", ErrCorruptBlob)
	}
	version := binary.BigEndian.Uint16(prefix[8:10])
	if version != blobVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptBlob, version)
	}
	flags := binary.BigEndian.Uint16(prefix[10:12])
	encLen := int(binary.BigEndian.Uint16(prefix[60:62]))
	// Validate enc_len before allocating for the rest of the header.
	if encLen != expectedEncLen {
		return nil, fmt.Errorf("%w: unexpected enc_len %d", ErrCorruptBlob, encLen)
	}

	raw := make([]byte, blobHeaderLen)
	copy(raw[:headerPrefixLen], prefix[:])
	if _, err := io.ReadFull(r, raw[headerPrefixLen:]); err != nil {
		return nil, fmt.Errorf("%w: short header body", ErrCorruptBlob)
	}

	off := headerPrefixLen
	enc := make([]byte, encLen)
	copy(enc, raw[off:off+encLen])
	off += encLen

	var noncePrefix [noncePrefixLen]byte
	copy(noncePrefix[:], raw[off:off+noncePrefixLen])
	off += noncePrefixLen

	metaCTLen := binary.BigEndian.Uint32(raw[off : off+4])
	off += 4
	thumbCTLen := binary.BigEndian.Uint32(raw[off : off+4])

	if metaCTLen < chacha20poly1305.Overhead || metaCTLen > maxMetaCTLen {
		return nil, fmt.Errorf("%w: meta_ct_len out of bounds (%d)", ErrCorruptBlob, metaCTLen)
	}
	if thumbCTLen != 0 && (thumbCTLen < chacha20poly1305.Overhead || thumbCTLen > maxThumbCTLen) {
		return nil, fmt.Errorf("%w: thumb_ct_len out of bounds (%d)", ErrCorruptBlob, thumbCTLen)
	}
	hasThumb := (flags & flagHasThumb) != 0
	if hasThumb != (thumbCTLen > 0) {
		return nil, fmt.Errorf("%w: thumbnail flag mismatch", ErrCorruptBlob)
	}

	h := &BlobHeader{
		Version:     version,
		Flags:       flags,
		Enc:         enc,
		NoncePrefix: noncePrefix,
		MetaCTLen:   metaCTLen,
		ThumbCTLen:  thumbCTLen,
		HeaderHash:  sha256.Sum256(raw),
	}
	copy(h.VaultID[:], prefix[12:44])
	copy(h.ItemID[:], prefix[44:60])
	return h, nil
}

func decapsulateFileKeyWithPriv(priv hpke.PrivateKey, h *BlobHeader) ([]byte, error) {
	recip, err := hpke.NewRecipient(h.Enc, priv, hpke.HKDFSHA512(), hpke.ExportOnly(), blobHPKEInfo(h.VaultID, h.ItemID))
	if err != nil {
		return nil, fmt.Errorf("%w: hpke decapsulate failed", ErrCorruptBlob)
	}
	fileKey, err := recip.Export(blobFileKeyExport, 32)
	if err != nil {
		return nil, err
	}
	return fileKey, nil
}

func decapsulateFileKey(rootSeed []byte, h *BlobHeader) ([]byte, error) {
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(rootSeed)
	if err != nil {
		return nil, err
	}
	return decapsulateFileKeyWithPriv(priv, h)
}

func openMetaBox(fileKey []byte, h *BlobHeader, ct []byte) (*BlobMeta, error) {
	aead, err := chacha20poly1305.NewX(fileKey)
	if err != nil {
		return nil, err
	}
	nonce := makeBlobNonce(h.NoncePrefix, nonceDomainMeta, 0x01, 0)
	pt, err := aead.Open(nil, nonce[:], ct, boxAAD(metaAADDomain, h.HeaderHash))
	if err != nil {
		return nil, fmt.Errorf("%w: meta authentication failed", ErrCorruptBlob)
	}
	defer clear(pt)
	raw, err := unpadPayload(pt, metaPadUnit)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid meta padding", ErrCorruptBlob)
	}
	var meta BlobMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("%w: invalid meta json", ErrCorruptBlob)
	}
	return &meta, nil
}

func openThumbBox(fileKey []byte, h *BlobHeader, ct []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(fileKey)
	if err != nil {
		return nil, err
	}
	nonce := makeBlobNonce(h.NoncePrefix, nonceDomainThumb, 0x01, 0)
	pt, err := aead.Open(nil, nonce[:], ct, boxAAD(thumbAADDomain, h.HeaderHash))
	if err != nil {
		return nil, fmt.Errorf("%w: thumb authentication failed", ErrCorruptBlob)
	}
	defer clear(pt)
	raw, err := unpadPayload(pt, thumbPadUnit)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid thumb padding", ErrCorruptBlob)
	}
	return raw, nil
}

func openFooterBox(fileKey []byte, h *BlobHeader, numChunks uint64, ct []byte) (*BlobFooter, error) {
	if len(ct) != footerCipherLen {
		return nil, fmt.Errorf("%w: invalid footer length", ErrCorruptBlob)
	}
	aead, err := chacha20poly1305.NewX(fileKey)
	if err != nil {
		return nil, err
	}
	nonce := makeBlobNonce(h.NoncePrefix, nonceDomainFooter, 0x01, numChunks)
	pt, err := aead.Open(nil, nonce[:], ct, footerAAD(h.HeaderHash, numChunks))
	if err != nil {
		return nil, fmt.Errorf("%w: footer authentication failed", ErrCorruptBlob)
	}
	if len(pt) != footerPlainLen {
		return nil, fmt.Errorf("%w: invalid footer plaintext length", ErrCorruptBlob)
	}
	f := &BlobFooter{
		PlaintextSize: binary.BigEndian.Uint64(pt[0:8]),
	}
	copy(f.SHA256[:], pt[8:40])
	return f, nil
}

type sealResult struct {
	itemID     [itemIDLen]byte
	headerHash [sha256.Size]byte
	size       uint64
	sha256Hex  string
	hasThumb   bool
}

func sealStream(ctx context.Context, w io.Writer, src io.Reader, vaultID [vaultIDLen]byte, pubKey []byte, pinnedVaultID *[vaultIDLen]byte, itemID [itemIDLen]byte, meta BlobMeta, thumb []byte) (*sealResult, error) {
	if len(pubKey) != expectedPubKeyLen {
		return nil, fmt.Errorf("%w: invalid public key length", ErrCorruptVault)
	}
	derivedID := computeVaultID(pubKey)
	if subtle.ConstantTimeCompare(derivedID[:], vaultID[:]) != 1 {
		return nil, ErrVaultIDMismatch
	}
	if pinnedVaultID != nil && subtle.ConstantTimeCompare(pinnedVaultID[:], vaultID[:]) != 1 {
		return nil, ErrVaultIDMismatch
	}
	pk, err := hpke.MLKEM1024P384().NewPublicKey(pubKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptVault, err)
	}

	enc, sender, err := hpke.NewSender(pk, hpke.HKDFSHA512(), hpke.ExportOnly(), blobHPKEInfo(vaultID, itemID))
	if err != nil {
		return nil, err
	}
	fileKey, err := sender.Export(blobFileKeyExport, 32)
	if err != nil {
		return nil, err
	}
	defer clear(fileKey)

	aead, err := chacha20poly1305.NewX(fileKey)
	if err != nil {
		return nil, err
	}

	idHex := hex.EncodeToString(itemID[:])
	meta.ID = idHex
	if meta.AddedAt.IsZero() {
		meta.AddedAt = time.Now().UTC()
	}
	metaJSON, err := json.Marshal(&meta)
	if err != nil {
		return nil, err
	}
	metaPadded := padPayload(metaJSON, metaPadUnit)
	if len(metaPadded)+chacha20poly1305.Overhead > maxMetaCTLen {
		return nil, fmt.Errorf("%w: metadata exceeds maximum size", ErrCorruptBlob)
	}

	var thumbPadded []byte
	var thumbCTLen uint32
	var flags uint16
	if len(thumb) > 0 {
		thumbPadded = padPayload(thumb, thumbPadUnit)
		if len(thumbPadded)+chacha20poly1305.Overhead > maxThumbCTLen {
			return nil, fmt.Errorf("%w: thumbnail exceeds maximum size", ErrCorruptBlob)
		}
		thumbCTLen = uint32(len(thumbPadded) + chacha20poly1305.Overhead)
		flags |= flagHasThumb
	}

	var noncePrefix [noncePrefixLen]byte
	if _, err := rand.Read(noncePrefix[:]); err != nil {
		return nil, err
	}

	hdr := &BlobHeader{
		Version:     blobVersion,
		Flags:       flags,
		VaultID:     vaultID,
		ItemID:      itemID,
		Enc:         enc,
		NoncePrefix: noncePrefix,
		MetaCTLen:   uint32(len(metaPadded) + chacha20poly1305.Overhead),
		ThumbCTLen:  thumbCTLen,
	}
	hdrBytes, err := encodeBlobHeader(hdr)
	if err != nil {
		return nil, err
	}
	hdr.HeaderHash = sha256.Sum256(hdrBytes)

	trailerHasher := sha256.New()
	mw := io.MultiWriter(w, trailerHasher)

	if _, err := mw.Write(hdrBytes); err != nil {
		return nil, err
	}

	metaNonce := makeBlobNonce(noncePrefix, nonceDomainMeta, 0x01, 0)
	metaCT := aead.Seal(nil, metaNonce[:], metaPadded, boxAAD(metaAADDomain, hdr.HeaderHash))
	clear(metaPadded)
	if _, err := mw.Write(metaCT); err != nil {
		return nil, err
	}

	if len(thumbPadded) > 0 {
		thumbNonce := makeBlobNonce(noncePrefix, nonceDomainThumb, 0x01, 0)
		thumbCT := aead.Seal(nil, thumbNonce[:], thumbPadded, boxAAD(thumbAADDomain, hdr.HeaderHash))
		clear(thumbPadded)
		if _, err := mw.Write(thumbCT); err != nil {
			return nil, err
		}
	}

	// 1-byte lookahead ensures a 0-byte chunk is emitted iff the input itself is empty.
	plainHasher := sha256.New()
	buf := make([]byte, ChunkSize+1)
	ctBuf := make([]byte, 0, ChunkCTSize)
	var chunkIndex uint64
	var plainSize uint64
	carry := 0

	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				clear(buf)
				return nil, err
			}
		}
		n, readErr := io.ReadFull(src, buf[carry:])
		total := carry + n
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			clear(buf)
			return nil, readErr
		}

		if total == 0 && chunkIndex == 0 {
			nonce := makeBlobNonce(noncePrefix, nonceDomainBody, 0x01, 0)
			ctBuf = aead.Seal(ctBuf[:0], nonce[:], nil, bodyAAD(hdr.HeaderHash, 0, 0x01))
			if _, err := mw.Write(ctBuf); err != nil {
				clear(buf)
				return nil, err
			}
			chunkIndex = 1
			break
		}

		if total <= ChunkSize {
			plain := buf[:total]
			plainHasher.Write(plain)
			plainSize += uint64(total)
			nonce := makeBlobNonce(noncePrefix, nonceDomainBody, 0x01, chunkIndex)
			ctBuf = aead.Seal(ctBuf[:0], nonce[:], plain, bodyAAD(hdr.HeaderHash, chunkIndex, 0x01))
			if _, err := mw.Write(ctBuf); err != nil {
				clear(buf)
				return nil, err
			}
			chunkIndex++
			break
		}

		// total == ChunkSize + 1: another chunk definitely follows.
		plain := buf[:ChunkSize]
		plainHasher.Write(plain)
		plainSize += uint64(ChunkSize)
		nonce := makeBlobNonce(noncePrefix, nonceDomainBody, 0x00, chunkIndex)
		ctBuf = aead.Seal(ctBuf[:0], nonce[:], plain, bodyAAD(hdr.HeaderHash, chunkIndex, 0x00))
		if _, err := mw.Write(ctBuf); err != nil {
			clear(buf)
			return nil, err
		}
		chunkIndex++
		buf[0] = buf[ChunkSize]
		carry = 1
	}
	clear(buf)

	var footerPlain [footerPlainLen]byte
	binary.BigEndian.PutUint64(footerPlain[0:8], plainSize)
	plainSum := plainHasher.Sum(nil)
	copy(footerPlain[8:40], plainSum)

	footerNonce := makeBlobNonce(noncePrefix, nonceDomainFooter, 0x01, chunkIndex)
	footerCT := aead.Seal(nil, footerNonce[:], footerPlain[:], footerAAD(hdr.HeaderHash, chunkIndex))
	if _, err := mw.Write(footerCT); err != nil {
		return nil, err
	}

	trailer := trailerHasher.Sum(nil)
	if _, err := w.Write(trailer); err != nil {
		return nil, err
	}

	return &sealResult{
		itemID:     itemID,
		headerHash: hdr.HeaderHash,
		size:       plainSize,
		sha256Hex:  hex.EncodeToString(plainSum),
		hasThumb:   len(thumbPadded) > 0,
	}, nil
}

func verifyFileTrailer(r io.ReadSeeker, fileSize int64) error {
	if fileSize < trailerLen {
		return fmt.Errorf("%w: file shorter than trailer", ErrCorruptBlob)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, r, fileSize-trailerLen); err != nil {
		return fmt.Errorf("%w: failed reading body for trailer", ErrCorruptBlob)
	}
	var got [trailerLen]byte
	if _, err := io.ReadFull(r, got[:]); err != nil {
		return fmt.Errorf("%w: failed reading trailer", ErrCorruptBlob)
	}
	want := h.Sum(nil)
	if subtle.ConstantTimeCompare(got[:], want) != 1 {
		return fmt.Errorf("%w: trailer sha256 mismatch", ErrCorruptBlob)
	}
	return nil
}

func readSectionAt(r io.ReadSeeker, offset int64, length int) ([]byte, error) {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, fmt.Errorf("%w: short read at offset %d", ErrCorruptBlob, offset)
	}
	return buf, nil
}

func isValidItemID(id string) bool {
	if len(id) != itemIDLen*2 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func parseItemIDHex(id string) ([itemIDLen]byte, error) {
	var out [itemIDLen]byte
	if !isValidItemID(id) {
		return out, ErrInvalidID
	}
	b, err := hex.DecodeString(id)
	if err != nil || len(b) != itemIDLen {
		return out, ErrInvalidID
	}
	copy(out[:], b)
	return out, nil
}

func isZeroHash(h [sha256.Size]byte) bool {
	var zero [sha256.Size]byte
	return bytes.Equal(h[:], zero[:])
}
