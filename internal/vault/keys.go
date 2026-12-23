package vault

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	vaultHeaderVersion = 1
	vaultKEMName       = "MLKEM1024-P384"

	vaultIDDomain      = "gpb-vault-v1-id"
	keyslotAADDomain   = "gpb-vault-v1-keyslot"
	recoveryChkDomain  = "gpb-vault-v1-recovery-chk"
	recoveryKEKInfo    = "gpb-vault-v1-recovery-kek"
	indexKeyInfo       = "gpb-vault-v1-index-key"
	blobHPKEInfoDomain = "gpb-vault-v1-blob"
	blobFileKeyExport  = "gpb-vault-v1-file-key"
	metaAADDomain      = "gpb-vault-v1-meta"
	thumbAADDomain     = "gpb-vault-v1-thumb"
	bodyAADDomain      = "gpb-vault-v1-body"
	footerAADDomain    = "gpb-vault-v1-footer"
	indexAADDomain     = "gpb-vault-v1-index"

	slotKindPassphrase uint8 = 1
	slotKindRecovery   uint8 = 2

	kdfIDArgon2id   uint8 = 1
	kdfIDHKDFSHA512 uint8 = 2

	defaultArgonTime      uint32 = 3
	defaultArgonMemoryKiB uint32 = 128 * 1024
	defaultArgonThreads   uint8  = 1

	prodMinArgonMemoryKiB uint32 = 64 * 1024
	maxArgonMemoryKiB     uint32 = 512 * 1024
	minArgonTime          uint32 = 1
	maxArgonTime          uint32 = 10
	minArgonThreads       uint8  = 1
	maxArgonThreads       uint8  = 4

	saltLen            = 32
	vaultIDLen         = 32
	recoverySecretLen  = 32
	recoveryChkLen     = 3
	recoveryPayloadLen = recoverySecretLen + recoveryChkLen // 35 bytes -> 56 Crockford base32 chars
	expectedSeedLen    = 32
	p384PointLen       = 97
	expectedPubKeyLen  = mlkem.EncapsulationKeySize1024 + p384PointLen
	expectedEncLen     = mlkem.CiphertextSize1024 + p384PointLen

	crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

type KDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

func DefaultKDFParams() KDFParams {
	return KDFParams{
		Time:      defaultArgonTime,
		MemoryKiB: defaultArgonMemoryKiB,
		Threads:   defaultArgonThreads,
	}
}

type KeySlot struct {
	Kind      uint8  `json:"kind"`
	KDF       uint8  `json:"kdf"`
	Time      uint32 `json:"time"`
	MemoryKiB uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
	Salt      string `json:"salt"`
	Nonce     string `json:"nonce"`
	Wrapped   string `json:"wrapped"`
}

type VaultHeader struct {
	Version      uint16  `json:"version"`
	KEM          string  `json:"kem"`
	VaultID      string  `json:"vault_id"`
	PublicKey    string  `json:"public_key"`
	Passphrase   KeySlot `json:"passphrase_slot"`
	RecoverySlot KeySlot `json:"recovery_slot"`
}

type kdfBounds struct {
	minMemoryKiB uint32
}

func defaultKDFBounds() kdfBounds {
	return kdfBounds{minMemoryKiB: prodMinArgonMemoryKiB}
}

func validateArgonParams(timeCost, memoryKiB uint32, threads uint8, saltLenGot int, bounds kdfBounds) error {
	if threads < minArgonThreads || threads > maxArgonThreads {
		return fmt.Errorf("%w: threads=%d", ErrInvalidKDFParams, threads)
	}
	if timeCost < minArgonTime || timeCost > maxArgonTime {
		return fmt.Errorf("%w: time=%d", ErrInvalidKDFParams, timeCost)
	}
	if memoryKiB < bounds.minMemoryKiB || memoryKiB > maxArgonMemoryKiB {
		return fmt.Errorf("%w: memory_kib=%d", ErrInvalidKDFParams, memoryKiB)
	}
	if saltLenGot != saltLen {
		return fmt.Errorf("%w: salt_len=%d", ErrInvalidKDFParams, saltLenGot)
	}
	return nil
}

func computeVaultID(pubKey []byte) [vaultIDLen]byte {
	h := sha256.New()
	h.Write([]byte(vaultIDDomain))
	h.Write(pubKey)
	var out [vaultIDLen]byte
	h.Sum(out[:0])
	return out
}

func buildKeyslotAAD(vaultID [vaultIDLen]byte, slotKind, kdfID uint8, timeCost, memoryKiB uint32, threads uint8, salt, pubKey []byte) []byte {
	aad := make([]byte, 0, len(keyslotAADDomain)+vaultIDLen+1+1+4+4+1+len(salt)+len(pubKey))
	aad = append(aad, keyslotAADDomain...)
	aad = append(aad, vaultID[:]...)
	aad = append(aad, slotKind, kdfID)
	var num4 [4]byte
	binary.BigEndian.PutUint32(num4[:], timeCost)
	aad = append(aad, num4[:]...)
	binary.BigEndian.PutUint32(num4[:], memoryKiB)
	aad = append(aad, num4[:]...)
	aad = append(aad, threads)
	aad = append(aad, salt...)
	aad = append(aad, pubKey...)
	return aad
}

func wrapRootSeed(kek, rootSeed []byte, aad []byte) (nonce, wrapped []byte, err error) {
	aead, err := chacha20poly1305.NewX(kek)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	wrapped = aead.Seal(nil, nonce, rootSeed, aad)
	return nonce, wrapped, nil
}

func unwrapRootSeed(kek, nonce, wrapped, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(kek)
	if err != nil {
		return nil, err
	}
	seed, err := aead.Open(nil, nonce, wrapped, aad)
	if err != nil {
		return nil, ErrWrongPassphrase
	}
	return seed, nil
}

func makePassphraseSlot(passphrase string, rootSeed []byte, vaultID [vaultIDLen]byte, pubKey []byte, params KDFParams, bounds kdfBounds) (KeySlot, error) {
	if err := validateArgonParams(params.Time, params.MemoryKiB, params.Threads, saltLen, bounds); err != nil {
		return KeySlot{}, err
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return KeySlot{}, err
	}
	var kek []byte
	err := WithArgon2Lock(func() error {
		kek = argon2.IDKey([]byte(passphrase), salt, params.Time, params.MemoryKiB, params.Threads, 32)
		return nil
	})
	if err != nil {
		return KeySlot{}, err
	}
	defer func() {
		clear(kek)
		debug.FreeOSMemory()
	}()

	aad := buildKeyslotAAD(vaultID, slotKindPassphrase, kdfIDArgon2id, params.Time, params.MemoryKiB, params.Threads, salt, pubKey)
	nonce, wrapped, err := wrapRootSeed(kek, rootSeed, aad)
	if err != nil {
		return KeySlot{}, err
	}
	return KeySlot{
		Kind:      slotKindPassphrase,
		KDF:       kdfIDArgon2id,
		Time:      params.Time,
		MemoryKiB: params.MemoryKiB,
		Threads:   params.Threads,
		Salt:      hex.EncodeToString(salt),
		Nonce:     hex.EncodeToString(nonce),
		Wrapped:   hex.EncodeToString(wrapped),
	}, nil
}

func makeRecoverySlot(recoverySecret, rootSeed []byte, vaultID [vaultIDLen]byte, pubKey []byte) (KeySlot, error) {
	if len(recoverySecret) != recoverySecretLen {
		return KeySlot{}, ErrInvalidRecoveryKey
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return KeySlot{}, err
	}
	kek, err := hkdf.Key(sha512.New, recoverySecret, salt, recoveryKEKInfo, 32)
	if err != nil {
		return KeySlot{}, err
	}
	defer clear(kek)

	aad := buildKeyslotAAD(vaultID, slotKindRecovery, kdfIDHKDFSHA512, 0, 0, 0, salt, pubKey)
	nonce, wrapped, err := wrapRootSeed(kek, rootSeed, aad)
	if err != nil {
		return KeySlot{}, err
	}
	return KeySlot{
		Kind:    slotKindRecovery,
		KDF:     kdfIDHKDFSHA512,
		Salt:    hex.EncodeToString(salt),
		Nonce:   hex.EncodeToString(nonce),
		Wrapped: hex.EncodeToString(wrapped),
	}, nil
}

func decodePassphraseSlot(slot KeySlot, bounds kdfBounds) (salt, nonce, wrapped []byte, err error) {
	if slot.Kind != slotKindPassphrase || slot.KDF != kdfIDArgon2id {
		return nil, nil, nil, fmt.Errorf("%w: invalid passphrase slot kind or kdf", ErrCorruptVault)
	}
	salt, err = hex.DecodeString(slot.Salt)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: bad passphrase salt", ErrCorruptVault)
	}
	if err := validateArgonParams(slot.Time, slot.MemoryKiB, slot.Threads, len(salt), bounds); err != nil {
		return nil, nil, nil, err
	}
	nonce, err = hex.DecodeString(slot.Nonce)
	if err != nil || len(nonce) != chacha20poly1305.NonceSizeX {
		return nil, nil, nil, fmt.Errorf("%w: bad passphrase nonce", ErrCorruptVault)
	}
	wrapped, err = hex.DecodeString(slot.Wrapped)
	if err != nil || len(wrapped) < chacha20poly1305.Overhead {
		return nil, nil, nil, fmt.Errorf("%w: bad passphrase ciphertext", ErrCorruptVault)
	}
	return salt, nonce, wrapped, nil
}

func decodeRecoverySlot(slot KeySlot) (salt, nonce, wrapped []byte, err error) {
	if slot.Kind != slotKindRecovery || slot.KDF != kdfIDHKDFSHA512 {
		return nil, nil, nil, fmt.Errorf("%w: invalid recovery slot kind or kdf", ErrCorruptVault)
	}
	salt, err = hex.DecodeString(slot.Salt)
	if err != nil || len(salt) != saltLen {
		return nil, nil, nil, fmt.Errorf("%w: bad recovery salt", ErrCorruptVault)
	}
	nonce, err = hex.DecodeString(slot.Nonce)
	if err != nil || len(nonce) != chacha20poly1305.NonceSizeX {
		return nil, nil, nil, fmt.Errorf("%w: bad recovery nonce", ErrCorruptVault)
	}
	wrapped, err = hex.DecodeString(slot.Wrapped)
	if err != nil || len(wrapped) < chacha20poly1305.Overhead {
		return nil, nil, nil, fmt.Errorf("%w: bad recovery ciphertext", ErrCorruptVault)
	}
	return salt, nonce, wrapped, nil
}

func (h *VaultHeader) parseAndValidate(bounds kdfBounds) (vaultID [vaultIDLen]byte, pubKey []byte, err error) {
	if h.Version != vaultHeaderVersion {
		return vaultID, nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptVault, h.Version)
	}
	if h.KEM != vaultKEMName {
		return vaultID, nil, fmt.Errorf("%w: unsupported KEM %q", ErrCorruptVault, h.KEM)
	}
	idBytes, err := hex.DecodeString(h.VaultID)
	if err != nil || len(idBytes) != vaultIDLen {
		return vaultID, nil, fmt.Errorf("%w: invalid vault_id", ErrCorruptVault)
	}
	copy(vaultID[:], idBytes)

	pubKey, err = hex.DecodeString(h.PublicKey)
	if err != nil || len(pubKey) != expectedPubKeyLen {
		return vaultID, nil, fmt.Errorf("%w: invalid public_key length", ErrCorruptVault)
	}
	derivedID := computeVaultID(pubKey)
	if subtle.ConstantTimeCompare(derivedID[:], vaultID[:]) != 1 {
		return vaultID, nil, fmt.Errorf("%w: vault_id does not match public_key", ErrCorruptVault)
	}
	if _, err := hpke.MLKEM1024P384().NewPublicKey(pubKey); err != nil {
		return vaultID, nil, fmt.Errorf("%w: invalid MLKEM1024-P384 public key: %v", ErrCorruptVault, err)
	}
	if _, _, _, err := decodePassphraseSlot(h.Passphrase, bounds); err != nil {
		return vaultID, nil, err
	}
	if _, _, _, err := decodeRecoverySlot(h.RecoverySlot); err != nil {
		return vaultID, nil, err
	}
	return vaultID, pubKey, nil
}

func parseAndVerifyRootSeed(seed []byte, expectedVaultID [vaultIDLen]byte, expectedPubKey []byte) error {
	if len(seed) != expectedSeedLen {
		return fmt.Errorf("%w: unexpected root seed length %d", ErrCorruptVault, len(seed))
	}
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(seed)
	if err != nil {
		return fmt.Errorf("%w: invalid root private key: %v", ErrCorruptVault, err)
	}
	pub := priv.PublicKey().Bytes()
	if subtle.ConstantTimeCompare(pub, expectedPubKey) != 1 {
		return fmt.Errorf("%w: derived public key mismatch", ErrCorruptVault)
	}
	derivedID := computeVaultID(pub)
	if subtle.ConstantTimeCompare(derivedID[:], expectedVaultID[:]) != 1 {
		return fmt.Errorf("%w: derived vault_id mismatch", ErrCorruptVault)
	}
	return nil
}

func (h *VaultHeader) openWithPassphrase(passphrase string, bounds kdfBounds) ([]byte, error) {
	vaultID, pubKey, err := h.parseAndValidate(bounds)
	if err != nil {
		return nil, err
	}
	salt, nonce, wrapped, err := decodePassphraseSlot(h.Passphrase, bounds)
	if err != nil {
		return nil, err
	}
	var kek []byte
	err = WithArgon2Lock(func() error {
		kek = argon2.IDKey([]byte(passphrase), salt, h.Passphrase.Time, h.Passphrase.MemoryKiB, h.Passphrase.Threads, 32)
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		clear(kek)
		debug.FreeOSMemory()
	}()

	aad := buildKeyslotAAD(vaultID, slotKindPassphrase, kdfIDArgon2id, h.Passphrase.Time, h.Passphrase.MemoryKiB, h.Passphrase.Threads, salt, pubKey)
	seed, err := unwrapRootSeed(kek, nonce, wrapped, aad)
	if err != nil {
		return nil, err
	}
	if err := parseAndVerifyRootSeed(seed, vaultID, pubKey); err != nil {
		clear(seed)
		return nil, err
	}
	return seed, nil
}

func (h *VaultHeader) openWithRecovery(formattedKey string, bounds kdfBounds) ([]byte, error) {
	recoverySecret, err := ParseRecoveryKey(formattedKey)
	if err != nil {
		return nil, err
	}
	defer clear(recoverySecret)

	vaultID, pubKey, err := h.parseAndValidate(bounds)
	if err != nil {
		return nil, err
	}
	salt, nonce, wrapped, err := decodeRecoverySlot(h.RecoverySlot)
	if err != nil {
		return nil, err
	}
	kek, err := hkdf.Key(sha512.New, recoverySecret, salt, recoveryKEKInfo, 32)
	if err != nil {
		return nil, err
	}
	defer clear(kek)

	aad := buildKeyslotAAD(vaultID, slotKindRecovery, kdfIDHKDFSHA512, 0, 0, 0, salt, pubKey)
	seed, err := unwrapRootSeed(kek, nonce, wrapped, aad)
	if err != nil {
		return nil, err
	}
	if err := parseAndVerifyRootSeed(seed, vaultID, pubKey); err != nil {
		clear(seed)
		return nil, err
	}
	return seed, nil
}

func generateRecoverySecret() ([]byte, error) {
	secret := make([]byte, recoverySecretLen)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, nil
}

func recoveryChecksum(secret []byte) [recoveryChkLen]byte {
	h := sha256.New()
	h.Write([]byte(recoveryChkDomain))
	h.Write(secret)
	sum := h.Sum(nil)
	var chk [recoveryChkLen]byte
	copy(chk[:], sum[:recoveryChkLen])
	return chk
}

func FormatRecoveryKey(secret []byte) (string, error) {
	if len(secret) != recoverySecretLen {
		return "", ErrInvalidRecoveryKey
	}
	var payload [recoveryPayloadLen]byte
	copy(payload[:recoverySecretLen], secret)
	chk := recoveryChecksum(secret)
	copy(payload[recoverySecretLen:], chk[:])

	encoded := encodeCrockford32(payload[:])
	// 35 bytes * 8 = 280 bits = exactly 56 5-bit symbols -> 14 groups of 4.
	var b strings.Builder
	b.Grow(len(encoded) + 13)
	for i := 0; i < len(encoded); i += 4 {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(encoded[i : i+4])
	}
	return b.String(), nil
}

func ParseRecoveryKey(formatted string) ([]byte, error) {
	cleaned := make([]byte, 0, 56)
	for i := 0; i < len(formatted); i++ {
		c := formatted[i]
		if c == '-' || c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		switch c {
		case 'O':
			c = '0'
		case 'I', 'L':
			c = '1'
		}
		cleaned = append(cleaned, c)
	}
	if len(cleaned) != 56 {
		return nil, ErrInvalidRecoveryKey
	}
	raw, err := decodeCrockford32(string(cleaned))
	if err != nil || len(raw) != recoveryPayloadLen {
		return nil, ErrInvalidRecoveryKey
	}
	secret := raw[:recoverySecretLen]
	gotChk := raw[recoverySecretLen:]
	wantChk := recoveryChecksum(secret)
	if subtle.ConstantTimeCompare(gotChk, wantChk[:]) != 1 {
		clear(raw)
		return nil, ErrInvalidRecoveryKey
	}
	out := make([]byte, recoverySecretLen)
	copy(out, secret)
	clear(raw)
	return out, nil
}

func encodeCrockford32(src []byte) string {
	var out strings.Builder
	out.Grow((len(src)*8 + 4) / 5)
	var acc uint64
	var bits uint
	for _, b := range src {
		acc = (acc << 8) | uint64(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out.WriteByte(crockfordAlphabet[(acc>>bits)&0x1f])
		}
	}
	if bits > 0 {
		out.WriteByte(crockfordAlphabet[(acc<<(5-bits))&0x1f])
	}
	return out.String()
}

func decodeCrockford32(s string) ([]byte, error) {
	var out []byte
	out = make([]byte, 0, len(s)*5/8)
	var acc uint64
	var bits uint
	for i := 0; i < len(s); i++ {
		idx := strings.IndexByte(crockfordAlphabet, s[i])
		if idx < 0 {
			return nil, ErrInvalidRecoveryKey
		}
		acc = (acc << 5) | uint64(idx)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
			acc &= (1 << bits) - 1
		}
	}
	if bits > 0 && acc != 0 {
		return nil, ErrInvalidRecoveryKey
	}
	return out, nil
}

func marshalVaultHeader(h *VaultHeader) ([]byte, error) {
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func parseVaultHeader(data []byte, bounds kdfBounds) (*VaultHeader, [vaultIDLen]byte, []byte, error) {
	var h VaultHeader
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return nil, [vaultIDLen]byte{}, nil, fmt.Errorf("%w: %v", ErrCorruptVault, err)
	}
	id, pub, err := h.parseAndValidate(bounds)
	if err != nil {
		return nil, [vaultIDLen]byte{}, nil, err
	}
	return &h, id, pub, nil
}

func deriveIndexKey(rootSeed []byte, vaultID [vaultIDLen]byte) ([]byte, error) {
	return hkdf.Key(sha512.New, rootSeed, vaultID[:], indexKeyInfo, 32)
}

func parseVaultIDHex(hexStr string) ([vaultIDLen]byte, error) {
	var id [vaultIDLen]byte
	b, err := hex.DecodeString(strings.TrimSpace(hexStr))
	if err != nil || len(b) != vaultIDLen {
		return id, fmt.Errorf("%w: invalid vault_id hex", ErrVaultIDMismatch)
	}
	copy(id[:], b)
	return id, nil
}
