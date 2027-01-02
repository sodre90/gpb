package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	indexMagic      = "GPBVIX01"
	indexVersion    = 1
	indexPadUnit    = 4096
	maxIndexCTLen   = 64 << 20
	indexHeaderLen  = 8 + 2 + vaultIDLen + 8 + chacha20poly1305.NonceSizeX + 4
	indexTrailerLen = sha256.Size
)

type VaultAlbum struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type Entry struct {
	ID             string    `json:"id"`
	HeaderHash     string    `json:"header_hash"`
	Filename       string    `json:"filename"`
	MIME           string    `json:"mime"`
	Size           uint64    `json:"size"`
	SHA256         string    `json:"sha256"`
	CapturedAt     time.Time `json:"captured_at,omitempty"`
	AddedAt        time.Time `json:"added_at"`
	Notes          string    `json:"notes,omitempty"`
	Tags           []string  `json:"tags,omitempty"`
	AlbumIDs       []string  `json:"album_ids,omitempty"`
	Kind           string    `json:"kind"`
	HasThumb       bool      `json:"has_thumb"`
	SourceMediaKey string    `json:"source_media_key,omitempty"`
	Favourite      bool      `json:"favourite,omitempty"`
}

type Index struct {
	Generation uint64       `json:"generation"`
	Items      []Entry      `json:"items"`
	Albums     []VaultAlbum `json:"albums,omitempty"`
}

func indexAAD(vaultID [vaultIDLen]byte, generation uint64) []byte {
	aad := make([]byte, 0, len(indexAADDomain)+vaultIDLen+8)
	aad = append(aad, indexAADDomain...)
	aad = append(aad, vaultID[:]...)
	var g [8]byte
	binary.BigEndian.PutUint64(g[:], generation)
	aad = append(aad, g[:]...)
	return aad
}

type parsedIndexEnvelope struct {
	vaultID    [vaultIDLen]byte
	generation uint64
	nonce      [chacha20poly1305.NonceSizeX]byte
	ciphertext []byte
}

func parseIndexEnvelope(data []byte, expectedVaultID [vaultIDLen]byte) (*parsedIndexEnvelope, error) {
	minSize := indexHeaderLen + chacha20poly1305.Overhead + indexTrailerLen
	if len(data) < minSize {
		return nil, fmt.Errorf("%w: index too short", ErrCorruptIndex)
	}
	if string(data[0:8]) != indexMagic {
		return nil, fmt.Errorf("%w: bad index magic", ErrCorruptIndex)
	}
	version := binary.BigEndian.Uint16(data[8:10])
	if version != indexVersion {
		return nil, fmt.Errorf("%w: unsupported index version %d", ErrCorruptIndex, version)
	}

	var env parsedIndexEnvelope
	copy(env.vaultID[:], data[10:42])
	if subtle.ConstantTimeCompare(env.vaultID[:], expectedVaultID[:]) != 1 {
		return nil, fmt.Errorf("%w: index vault_id mismatch", ErrCorruptIndex)
	}
	env.generation = binary.BigEndian.Uint64(data[42:50])
	copy(env.nonce[:], data[50:74])
	ctLen := binary.BigEndian.Uint32(data[74:78])
	if ctLen < chacha20poly1305.Overhead || ctLen > maxIndexCTLen {
		return nil, fmt.Errorf("%w: index ct_len out of bounds", ErrCorruptIndex)
	}
	expectedTotal := indexHeaderLen + int(ctLen) + indexTrailerLen
	if len(data) != expectedTotal {
		return nil, fmt.Errorf("%w: index size mismatch", ErrCorruptIndex)
	}

	sum := sha256.Sum256(data[:len(data)-indexTrailerLen])
	if subtle.ConstantTimeCompare(sum[:], data[len(data)-indexTrailerLen:]) != 1 {
		return nil, fmt.Errorf("%w: index trailer mismatch", ErrCorruptIndex)
	}
	env.ciphertext = data[indexHeaderLen : indexHeaderLen+int(ctLen)]
	return &env, nil
}

func verifyIndexFileLocked(path string, expectedVaultID [vaultIDLen]byte) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptIndex, err)
	}
	_, err = parseIndexEnvelope(data, expectedVaultID)
	return err
}

func loadIndexFile(path string, rootSeed []byte, expectedVaultID [vaultIDLen]byte) (*Index, fileStatSig, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fileStatSig{}, fmt.Errorf("%w: %v", ErrCorruptIndex, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fileStatSig{}, fmt.Errorf("%w: %v", ErrCorruptIndex, err)
	}
	env, err := parseIndexEnvelope(data, expectedVaultID)
	if err != nil {
		return nil, fileStatSig{}, err
	}

	indexKey, err := deriveIndexKey(rootSeed, expectedVaultID)
	if err != nil {
		return nil, fileStatSig{}, err
	}
	defer clear(indexKey)

	aead, err := chacha20poly1305.NewX(indexKey)
	if err != nil {
		return nil, fileStatSig{}, err
	}
	pt, err := aead.Open(nil, env.nonce[:], env.ciphertext, indexAAD(expectedVaultID, env.generation))
	if err != nil {
		return nil, fileStatSig{}, fmt.Errorf("%w: index authentication failed", ErrCorruptIndex)
	}
	defer clear(pt)

	rawJSON, err := unpadPayload(pt, indexPadUnit)
	if err != nil {
		return nil, fileStatSig{}, fmt.Errorf("%w: invalid index padding", ErrCorruptIndex)
	}
	var idx Index
	if err := json.Unmarshal(rawJSON, &idx); err != nil {
		return nil, fileStatSig{}, fmt.Errorf("%w: invalid index json", ErrCorruptIndex)
	}
	if idx.Generation != env.generation {
		return nil, fileStatSig{}, fmt.Errorf("%w: index generation mismatch", ErrCorruptIndex)
	}
	return &idx, statSig(info), nil
}

func saveIndexFileAtomic(path string, rootSeed []byte, vaultID [vaultIDLen]byte, idx *Index) (fileStatSig, error) {
	idx.Generation++
	rawJSON, err := json.Marshal(idx)
	if err != nil {
		return fileStatSig{}, err
	}
	padded := padPayload(rawJSON, indexPadUnit)
	defer clear(padded)
	if len(padded)+chacha20poly1305.Overhead > maxIndexCTLen {
		return fileStatSig{}, fmt.Errorf("%w: index exceeds maximum size", ErrCorruptIndex)
	}

	indexKey, err := deriveIndexKey(rootSeed, vaultID)
	if err != nil {
		return fileStatSig{}, err
	}
	defer clear(indexKey)

	aead, err := chacha20poly1305.NewX(indexKey)
	if err != nil {
		return fileStatSig{}, err
	}
	var nonce [chacha20poly1305.NonceSizeX]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fileStatSig{}, err
	}
	ct := aead.Seal(nil, nonce[:], padded, indexAAD(vaultID, idx.Generation))

	out := make([]byte, indexHeaderLen+len(ct)+indexTrailerLen)
	copy(out[0:8], indexMagic)
	binary.BigEndian.PutUint16(out[8:10], indexVersion)
	copy(out[10:42], vaultID[:])
	binary.BigEndian.PutUint64(out[42:50], idx.Generation)
	copy(out[50:74], nonce[:])
	binary.BigEndian.PutUint32(out[74:78], uint32(len(ct)))
	copy(out[78:78+len(ct)], ct)
	sum := sha256.Sum256(out[:len(out)-indexTrailerLen])
	copy(out[len(out)-indexTrailerLen:], sum[:])

	if err := writeFileAtomic(path, out, 0o600); err != nil {
		return fileStatSig{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return fileStatSig{}, err
	}
	return statSig(info), nil
}
