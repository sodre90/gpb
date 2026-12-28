package vault

import (
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	vaultHeaderFile = "vault.json"
	vaultLockFile   = "vault.lock"
	vaultIndexFile  = "index.gpbv"
	blobsDirName    = "blobs"
	inboxDirName    = "inbox"
	quarantineDir   = "quarantine"
	tmpDirName      = ".tmp"
)

type Option func(*options)

type options struct {
	kdfParams     KDFParams
	kdfBounds     kdfBounds
	pinnedVaultID *[vaultIDLen]byte
	guard         *Guard
}

func defaultOptions() options {
	return options{
		kdfParams: DefaultKDFParams(),
		kdfBounds: defaultKDFBounds(),
	}
}

func WithPinnedVaultID(vaultIDHex string) Option {
	return func(o *options) {
		if strings.TrimSpace(vaultIDHex) == "" {
			return
		}
		id, err := parseVaultIDHex(vaultIDHex)
		if err != nil {
			var invalid [vaultIDLen]byte
			copy(invalid[:], []byte{0xff})
			o.pinnedVaultID = &invalid
			return
		}
		o.pinnedVaultID = &id
	}
}

// WithPinnedVaultIDBytes pins operations to a known 32-byte vault ID.
func WithPinnedVaultIDBytes(vaultID [vaultIDLen]byte) Option {
	return func(o *options) {
		id := vaultID
		o.pinnedVaultID = &id
	}
}

func WithGuard(g *Guard) Option {
	return func(o *options) {
		o.guard = g
	}
}

// withTestKDFParams lowers the Argon2id minimum memory bound for unit tests.
func withTestKDFParams(params KDFParams) Option {
	return func(o *options) {
		o.kdfParams = params
		o.kdfBounds = kdfBounds{minMemoryKiB: 1024}
	}
}

type Vault struct {
	dir  string
	mu   sync.Mutex
	opts options
}

type SealedItem struct {
	ID         string
	HeaderHash string
	Filename   string
	Size       uint64
	SHA256     string
	HasThumb   bool
	Path       string
}

type VaultStatus struct {
	Initialized     bool
	HeaderMissing   bool
	VaultID         string
	BlobCount       int
	InboxCount      int
	QuarantineCount int
}

type VerifyIssue struct {
	ItemID string
	Path   string
	Reason string
}

type VerifyReport struct {
	VaultID      string
	CheckedItems int
	CheckedFiles int
	Issues       []VerifyIssue
}

func (r *VerifyReport) OK() bool {
	return len(r.Issues) == 0
}

func Open(dir string, opts ...Option) *Vault {
	o := defaultOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return &Vault{
		dir:  dir,
		opts: o,
	}
}

func (v *Vault) Dir() string           { return v.dir }
func (v *Vault) headerPath() string    { return filepath.Join(v.dir, vaultHeaderFile) }
func (v *Vault) lockPath() string      { return filepath.Join(v.dir, vaultLockFile) }
func (v *Vault) indexPath() string     { return filepath.Join(v.dir, vaultIndexFile) }
func (v *Vault) blobsDir() string      { return filepath.Join(v.dir, blobsDirName) }
func (v *Vault) inboxDir() string      { return filepath.Join(v.dir, inboxDirName) }
func (v *Vault) quarantineDir() string { return filepath.Join(v.dir, quarantineDir) }
func (v *Vault) tmpDir() string        { return filepath.Join(v.dir, tmpDirName) }

func (v *Vault) withLock(fn func() error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := os.MkdirAll(v.dir, 0o700); err != nil {
		return err
	}
	return withFlock(v.lockPath(), fn)
}

func (v *Vault) ensureDirs() error {
	for _, d := range []string{v.dir, v.blobsDir(), v.inboxDir(), v.quarantineDir(), v.tmpDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func (v *Vault) Initialized() bool {
	_, err := os.Stat(v.headerPath())
	return err == nil
}

// HeaderMissing reports true when vault.json does not exist yet encrypted vault
// state (index.gpbv, any .gpbv* file in blobs/inbox/quarantine, or a pinned
// vault ID) is already present.
func (v *Vault) HeaderMissing() bool {
	if v.Initialized() {
		return false
	}
	if v.opts.pinnedVaultID != nil {
		return true
	}
	if _, err := os.Stat(v.indexPath()); err == nil {
		return true
	}
	return countGPBVFiles(v.blobsDir(), false) > 0 ||
		countGPBVFiles(v.inboxDir(), false) > 0 ||
		countGPBVFiles(v.quarantineDir(), true) > 0
}

// Status reports initialization state, vault ID, and .gpbv file counts without
// unlocking or decrypting any data.
func (v *Vault) Status() (VaultStatus, error) {
	st := VaultStatus{
		BlobCount:       countGPBVFiles(v.blobsDir(), false),
		InboxCount:      countGPBVFiles(v.inboxDir(), false),
		QuarantineCount: countGPBVFiles(v.quarantineDir(), true),
	}
	hdr, _, _, err := v.loadHeader()
	if err != nil {
		if errors.Is(err, ErrNotInitialized) {
			st.HeaderMissing = v.HeaderMissing()
			return st, nil
		}
		return st, err
	}
	st.Initialized = true
	st.VaultID = hdr.VaultID
	return st, nil
}

func countGPBVFiles(dir string, allowQuarantineSuffix bool) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	count := 0
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".gpbv") || (allowQuarantineSuffix && strings.Contains(name, ".gpbv.")) {
			count++
		}
	}
	return count
}

func (v *Vault) loadHeader() (*VaultHeader, [vaultIDLen]byte, []byte, error) {
	data, err := os.ReadFile(v.headerPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, [vaultIDLen]byte{}, nil, ErrNotInitialized
		}
		return nil, [vaultIDLen]byte{}, nil, err
	}
	hdr, vaultID, pubKey, err := parseVaultHeader(data, v.opts.kdfBounds)
	if err != nil {
		return nil, [vaultIDLen]byte{}, nil, err
	}
	if v.opts.pinnedVaultID != nil && subtle.ConstantTimeCompare(v.opts.pinnedVaultID[:], vaultID[:]) != 1 {
		return hdr, vaultID, pubKey, ErrVaultIDMismatch
	}
	return hdr, vaultID, pubKey, nil
}

// Init creates a new post-quantum vault, returning the formatted recovery key
// once and the new vault's hex ID.
func Init(dir, passphrase string, opts ...Option) (v *Vault, recoveryKey string, vaultIDHex string, err error) {
	v, _, recoveryKey, vaultIDHex, err = initVault(dir, passphrase, false, opts...)
	return v, recoveryKey, vaultIDHex, err
}

// InitAndUnlock creates a new post-quantum vault and directly returns an
// unlocked session from the newly generated root seed, avoiding a redundant
// second Argon2id derivation and extra index read roundtrip.
func InitAndUnlock(dir, passphrase string, opts ...Option) (v *Vault, sess *Session, recoveryKey string, vaultIDHex string, err error) {
	return initVault(dir, passphrase, true, opts...)
}

func initVault(dir, passphrase string, unlock bool, opts ...Option) (v *Vault, sess *Session, recoveryKey string, vaultIDHex string, err error) {
	v = Open(dir, opts...)
	err = v.withLock(func() error {
		if v.Initialized() {
			return ErrAlreadyInitialized
		}
		if v.HeaderMissing() {
			return ErrVaultHeaderMissing
		}
		if err := v.ensureDirs(); err != nil {
			return err
		}
		priv, err := hpke.MLKEM1024P384().GenerateKey()
		if err != nil {
			return err
		}
		rootSeed, err := priv.Bytes()
		if err != nil {
			return err
		}
		defer clear(rootSeed)
		if len(rootSeed) != expectedSeedLen {
			return fmt.Errorf("%w: unexpected root seed length %d", ErrCorruptVault, len(rootSeed))
		}
		pubKey := priv.PublicKey().Bytes()
		vaultID := computeVaultID(pubKey)

		recSecret, err := generateRecoverySecret()
		if err != nil {
			return err
		}
		defer clear(recSecret)
		formatted, err := FormatRecoveryKey(recSecret)
		if err != nil {
			return err
		}

		passSlot, err := makePassphraseSlot(passphrase, rootSeed, vaultID, pubKey, v.opts.kdfParams, v.opts.kdfBounds)
		if err != nil {
			return err
		}
		recSlot, err := makeRecoverySlot(recSecret, rootSeed, vaultID, pubKey)
		if err != nil {
			return err
		}

		hdr := &VaultHeader{
			Version:      vaultHeaderVersion,
			KEM:          vaultKEMName,
			VaultID:      hex.EncodeToString(vaultID[:]),
			PublicKey:    hex.EncodeToString(pubKey),
			Passphrase:   passSlot,
			RecoverySlot: recSlot,
		}
		hdrBytes, err := marshalVaultHeader(hdr)
		if err != nil {
			return err
		}
		idx := &Index{Generation: 0, Items: []Entry{}}
		idxSig, err := saveIndexFileAtomic(v.indexPath(), rootSeed, vaultID, idx)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(v.headerPath(), hdrBytes, 0o600); err != nil {
			return err
		}

		if unlock {
			buf, err := newSecretBuf(rootSeed)
			if err != nil {
				return err
			}
			sessionPriv, err := hpke.MLKEM1024P384().NewPrivateKey(rootSeed)
			if err != nil {
				buf.destroy()
				return err
			}
			v.resetGuard()
			sess = &Session{
				vault:   v,
				vaultID: vaultID,
				seed:    buf,
				priv:    sessionPriv,
				thumbs:  newThumbCache(defaultThumbCacheBytes),
			}
			sess.setIndexLocked(idx, idxSig)
		}

		recoveryKey = formatted
		vaultIDHex = hdr.VaultID
		return nil
	})
	if err != nil {
		if sess != nil {
			sess.Lock()
		}
		return nil, nil, "", "", err
	}
	return v, sess, recoveryKey, vaultIDHex, nil
}

func (v *Vault) VaultID() (string, error) {
	hdr, _, _, err := v.loadHeader()
	if err != nil {
		return "", err
	}
	return hdr.VaultID, nil
}

// Seal encrypts src into a new .gpbv file in inbox/ using only the public key
// from vault.json. It works while the vault is locked and never holds
// vault.lock while streaming data.
func (v *Vault) Seal(ctx context.Context, src io.Reader, meta BlobMeta, thumb []byte) (*SealedItem, error) {
	if err := v.ensureDirs(); err != nil {
		return nil, err
	}
	_, vaultID, pubKey, err := v.loadHeader()
	if err != nil {
		return nil, err
	}

	var itemID [itemIDLen]byte
	if _, err := rand.Read(itemID[:]); err != nil {
		return nil, err
	}
	idHex := hex.EncodeToString(itemID[:])
	var randSuffix [8]byte
	if _, err := rand.Read(randSuffix[:]); err != nil {
		return nil, err
	}
	tmpPath := filepath.Join(v.tmpDir(), fmt.Sprintf("%s-%s.tmp", idHex, hex.EncodeToString(randSuffix[:])))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	res, err := sealStream(ctx, f, src, vaultID, pubKey, v.opts.pinnedVaultID, itemID, meta, thumb)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	dstPath := filepath.Join(v.inboxDir(), idHex+".gpbv")
	if err := v.withLock(func() error {
		if err := os.Rename(tmpPath, dstPath); err != nil {
			return err
		}
		return syncDir(v.inboxDir())
	}); err != nil {
		return nil, err
	}
	cleanup = false

	return &SealedItem{
		ID:         idHex,
		HeaderHash: hex.EncodeToString(res.headerHash[:]),
		Filename:   meta.Filename,
		Size:       res.size,
		SHA256:     res.sha256Hex,
		HasThumb:   res.hasThumb,
		Path:       dstPath,
	}, nil
}

func (v *Vault) beginGuardAttempt() error {
	if v.opts.guard == nil {
		return nil
	}
	return v.opts.guard.beginAttempt()
}

func (v *Vault) resetGuard() {
	if v.opts.guard != nil {
		_ = v.opts.guard.Reset()
	}
}

func (v *Vault) delayGuardFailure(err error) {
	if v.opts.guard != nil && (errors.Is(err, ErrWrongPassphrase) || errors.Is(err, ErrInvalidRecoveryKey)) {
		v.opts.guard.waitFailureDelay()
	}
}

// Unlock opens the vault using the passphrase slot, verifies the root keypair,
// and absorbs any valid pending items from inbox/.
func (v *Vault) Unlock(passphrase string) (*Session, error) {
	hdr, vaultID, _, err := v.loadHeader()
	if err != nil {
		return nil, err
	}
	if err := v.beginGuardAttempt(); err != nil {
		return nil, err
	}
	seed, err := hdr.openWithPassphrase(passphrase, v.opts.kdfBounds)
	if err != nil {
		v.delayGuardFailure(err)
		return nil, err
	}
	v.resetGuard()
	return v.openSession(seed, vaultID)
}

// UnlockWithRecovery opens the vault using the formatted Crockford Base32
// recovery key and absorbs pending inbox items.
func (v *Vault) UnlockWithRecovery(recoveryKey string) (*Session, error) {
	hdr, vaultID, _, err := v.loadHeader()
	if err != nil {
		return nil, err
	}
	if err := v.beginGuardAttempt(); err != nil {
		return nil, err
	}
	seed, err := hdr.openWithRecovery(recoveryKey, v.opts.kdfBounds)
	if err != nil {
		v.delayGuardFailure(err)
		return nil, err
	}
	v.resetGuard()
	return v.openSession(seed, vaultID)
}

func (v *Vault) openSession(seed []byte, vaultID [vaultIDLen]byte) (*Session, error) {
	defer clear(seed)
	priv, err := hpke.MLKEM1024P384().NewPrivateKey(seed)
	if err != nil {
		return nil, err
	}
	buf, err := newSecretBuf(seed)
	if err != nil {
		return nil, err
	}
	s := &Session{
		vault:   v,
		vaultID: vaultID,
		seed:    buf,
		priv:    priv,
		thumbs:  newThumbCache(defaultThumbCacheBytes),
	}
	if err := v.withLock(func() error {
		if err := v.ensureDirs(); err != nil {
			return err
		}
		if err := s.reloadIndexLocked(true); err != nil {
			return err
		}
		_, warnings, err := s.absorbInboxLocked()
		if err != nil {
			return err
		}
		s.warnings = warnings
		return nil
	}); err != nil {
		s.thumbs.clear()
		buf.destroy()
		return nil, err
	}
	return s, nil
}

// ChangePassphrase re-wraps the root seed under a new passphrase keyslot.
func (v *Vault) ChangePassphrase(oldPassphrase, newPassphrase string) error {
	return v.ChangePassphraseChecked(oldPassphrase, newPassphrase, nil)
}

// ChangePassphraseChecked authenticates oldPassphrase under the guard first,
// and only then runs checkNew (if non-nil) before replacing the passphrase slot.
func (v *Vault) ChangePassphraseChecked(oldPassphrase, newPassphrase string, checkNew func(string) error) error {
	return v.withLock(func() error {
		hdr, vaultID, pubKey, err := v.loadHeader()
		if err != nil {
			return err
		}
		if err := v.beginGuardAttempt(); err != nil {
			return err
		}
		seed, err := hdr.openWithPassphrase(oldPassphrase, v.opts.kdfBounds)
		if err != nil {
			v.delayGuardFailure(err)
			return err
		}
		defer clear(seed)
		if checkNew != nil {
			if err := checkNew(newPassphrase); err != nil {
				v.resetGuard()
				return err
			}
		}
		if err := v.replacePassphraseSlotLocked(hdr, vaultID, pubKey, seed, newPassphrase); err != nil {
			return err
		}
		v.resetGuard()
		return nil
	})
}

// ResetPassphraseWithRecovery re-wraps the passphrase keyslot after validating
// the recovery key.
func (v *Vault) ResetPassphraseWithRecovery(recoveryKey, newPassphrase string) error {
	return v.ResetPassphraseWithRecoveryChecked(recoveryKey, newPassphrase, nil)
}

// ResetPassphraseWithRecoveryChecked validates recoveryKey under the guard first,
// and only then runs checkNew (if non-nil) before replacing the passphrase slot.
func (v *Vault) ResetPassphraseWithRecoveryChecked(recoveryKey, newPassphrase string, checkNew func(string) error) error {
	return v.withLock(func() error {
		hdr, vaultID, pubKey, err := v.loadHeader()
		if err != nil {
			return err
		}
		if err := v.beginGuardAttempt(); err != nil {
			return err
		}
		seed, err := hdr.openWithRecovery(recoveryKey, v.opts.kdfBounds)
		if err != nil {
			v.delayGuardFailure(err)
			return err
		}
		defer clear(seed)
		if checkNew != nil {
			if err := checkNew(newPassphrase); err != nil {
				v.resetGuard()
				return err
			}
		}
		if err := v.replacePassphraseSlotLocked(hdr, vaultID, pubKey, seed, newPassphrase); err != nil {
			return err
		}
		v.resetGuard()
		return nil
	})
}

// RotateRecoveryKey generates a fresh recovery key and replaces the recovery
// keyslot after authenticating with the passphrase.
func (v *Vault) RotateRecoveryKey(passphrase string) (string, error) {
	var newKey string
	err := v.withLock(func() error {
		hdr, vaultID, pubKey, err := v.loadHeader()
		if err != nil {
			return err
		}
		if err := v.beginGuardAttempt(); err != nil {
			return err
		}
		seed, err := hdr.openWithPassphrase(passphrase, v.opts.kdfBounds)
		if err != nil {
			v.delayGuardFailure(err)
			return err
		}
		defer clear(seed)
		k, err := v.replaceRecoverySlotLocked(hdr, vaultID, pubKey, seed)
		if err != nil {
			return err
		}
		v.resetGuard()
		newKey = k
		return nil
	})
	return newKey, err
}

func (v *Vault) replacePassphraseSlotLocked(hdr *VaultHeader, vaultID [vaultIDLen]byte, pubKey, rootSeed []byte, newPassphrase string) error {
	slot, err := makePassphraseSlot(newPassphrase, rootSeed, vaultID, pubKey, v.opts.kdfParams, v.opts.kdfBounds)
	if err != nil {
		return err
	}
	hdr.Passphrase = slot
	data, err := marshalVaultHeader(hdr)
	if err != nil {
		return err
	}
	return writeFileAtomic(v.headerPath(), data, 0o600)
}

func (v *Vault) replaceRecoverySlotLocked(hdr *VaultHeader, vaultID [vaultIDLen]byte, pubKey, rootSeed []byte) (string, error) {
	recSecret, err := generateRecoverySecret()
	if err != nil {
		return "", err
	}
	defer clear(recSecret)
	formatted, err := FormatRecoveryKey(recSecret)
	if err != nil {
		return "", err
	}
	slot, err := makeRecoverySlot(recSecret, rootSeed, vaultID, pubKey)
	if err != nil {
		return "", err
	}
	hdr.RecoverySlot = slot
	data, err := marshalVaultHeader(hdr)
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(v.headerPath(), data, 0o600); err != nil {
		return "", err
	}
	return formatted, nil
}

// VerifyLocked checks vault.json, index.gpbv, and every .gpbv file in blobs/
// and inbox/ structurally and by SHA-256 trailer without unlocking.
func (v *Vault) VerifyLocked(ctx context.Context) (*VerifyReport, error) {
	hdr, vaultID, _, err := v.loadHeader()
	if err != nil {
		return nil, err
	}
	report := &VerifyReport{VaultID: hdr.VaultID}
	if err := verifyIndexFileLocked(v.indexPath(), vaultID); err != nil {
		report.Issues = append(report.Issues, VerifyIssue{
			Path:   v.indexPath(),
			Reason: err.Error(),
		})
	}

	for _, dir := range []string{v.blobsDir(), v.inboxDir()} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return report, err
		}
		for _, de := range entries {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return report, err
				}
			}
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".gpbv") {
				continue
			}
			path := filepath.Join(dir, de.Name())
			idHex := strings.TrimSuffix(de.Name(), ".gpbv")
			report.CheckedFiles++
			if err := verifyBlobLocked(path, idHex, vaultID); err != nil {
				report.Issues = append(report.Issues, VerifyIssue{
					ItemID: idHex,
					Path:   path,
					Reason: err.Error(),
				})
			}
		}
	}
	return report, nil
}

func verifyBlobLocked(path, expectedIDHex string, expectedVaultID [vaultIDLen]byte) error {
	expectedID, err := parseItemIDHex(expectedIDHex)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr, err := readBlobHeader(f)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(hdr.VaultID[:], expectedVaultID[:]) != 1 {
		return ErrVaultIDMismatch
	}
	if subtle.ConstantTimeCompare(hdr.ItemID[:], expectedID[:]) != 1 {
		return fmt.Errorf("%w: item_id does not match filename", ErrCorruptBlob)
	}
	bodyOffset := hdr.bodyOffset()
	footerOffset := info.Size() - trailerLen - footerCipherLen
	if footerOffset <= bodyOffset {
		return fmt.Errorf("%w: invalid section boundaries", ErrCorruptBlob)
	}
	if _, err := numChunksFromBodyLen(uint64(footerOffset - bodyOffset)); err != nil {
		return err
	}
	return verifyFileTrailer(f, info.Size())
}

// Session represents an unlocked vault with the root seed held in secretBuf.
// Locking zeroes and unmaps the seed.
type Session struct {
	mu        sync.Mutex
	vault     *Vault
	vaultID   [vaultIDLen]byte
	seed      *secretBuf
	priv      hpke.PrivateKey
	index     *Index
	indexSig  fileStatSig
	entryByID map[string]int
	thumbs    *thumbCache
	warnings  []string
	locked    bool
}

func (s *Session) VaultID() string {
	return hex.EncodeToString(s.vaultID[:])
}

func (s *Session) Warnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.warnings)
}

func (s *Session) Lock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked {
		return
	}
	s.locked = true
	if s.seed != nil {
		s.seed.destroy()
		s.seed = nil
	}
	if s.thumbs != nil {
		s.thumbs.clear()
		s.thumbs = nil
	}
	s.priv = nil
	s.index = nil
	s.entryByID = nil
}

func (s *Session) ensureUnlocked() error {
	if s.locked || s.seed == nil || s.priv == nil {
		return ErrLocked
	}
	return nil
}

func (s *Session) setIndexLocked(idx *Index, sig fileStatSig) {
	s.index = idx
	s.indexSig = sig
	if idx == nil {
		s.entryByID = nil
		return
	}
	byID := make(map[string]int, len(idx.Items))
	for i, e := range idx.Items {
		byID[e.ID] = i
	}
	s.entryByID = byID
	if s.thumbs != nil {
		s.thumbs.pruneMissing(byID)
	}
}

func (s *Session) ensureIndexFreshLocked() error {
	info, err := os.Stat(s.vault.indexPath())
	if err == nil && s.index != nil && statSig(info) == s.indexSig {
		return nil
	}
	return s.vault.withLock(func() error {
		return s.reloadIndexLocked(false)
	})
}

func (s *Session) reloadIndexLocked(force bool) error {
	info, err := os.Stat(s.vault.indexPath())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptIndex, err)
	}
	sig := statSig(info)
	if !force && s.index != nil && sig == s.indexSig {
		return nil
	}
	seed, err := s.seed.copyBytes()
	if err != nil {
		return err
	}
	defer clear(seed)
	idx, loadedSig, err := loadIndexFile(s.vault.indexPath(), seed, s.vaultID)
	if err != nil {
		return err
	}
	s.setIndexLocked(idx, loadedSig)
	return nil
}

func (s *Session) blobPath(id string) (string, error) {
	if !isValidItemID(id) {
		return "", ErrInvalidID
	}
	name := id + ".gpbv"
	inBlobs := filepath.Join(s.vault.blobsDir(), name)
	if _, err := os.Stat(inBlobs); err == nil {
		return inBlobs, nil
	}
	inInbox := filepath.Join(s.vault.inboxDir(), name)
	if _, err := os.Stat(inInbox); err == nil {
		return inInbox, nil
	}
	return "", ErrItemNotFound
}

func (s *Session) findEntryLocked(id string) (int, Entry, error) {
	if s.index == nil || s.entryByID == nil {
		return -1, Entry{}, ErrItemNotFound
	}
	idx, ok := s.entryByID[id]
	if !ok {
		return -1, Entry{}, ErrItemNotFound
	}
	return idx, s.index.Items[idx], nil
}

// Seal encrypts src into inbox/ using the vault public key after verifying this
// session is still unlocked. Call SyncInbox once after sealing a batch to commit
// all items and any auto-created albums atomically.
func (s *Session) Seal(ctx context.Context, src io.Reader, meta BlobMeta, thumb []byte) (*SealedItem, error) {
	s.mu.Lock()
	err := s.ensureUnlocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.vault.Seal(ctx, src, meta, thumb)
}

// Add seals src into the vault, absorbs it from inbox/ into the index and blobs/,
// and returns the absorbed Entry.
func (s *Session) Add(ctx context.Context, src io.Reader, meta BlobMeta, thumb []byte) (Entry, error) {
	sealed, err := s.Seal(ctx, src, meta, thumb)
	if err != nil {
		return Entry{}, err
	}
	if _, _, err := s.SyncInbox(); err != nil {
		return Entry{}, err
	}
	return s.Get(sealed.ID)
}

func (v *Vault) hasPendingInboxFiles() bool {
	entries, err := os.ReadDir(v.inboxDir())
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	for _, de := range entries {
		if !de.IsDir() && strings.HasSuffix(de.Name(), ".gpbv") {
			return true
		}
	}
	return false
}

// SyncInbox reloads the index and absorbs any pending .gpbv files in inbox/.
func (s *Session) SyncInbox() (absorbed int, warnings []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return 0, nil, err
	}
	if s.index != nil && !s.vault.hasPendingInboxFiles() {
		if info, statErr := os.Stat(s.vault.indexPath()); statErr == nil && statSig(info) == s.indexSig {
			return 0, nil, nil
		}
	}
	err = s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		absorbed, warnings, err = s.absorbInboxLocked()
		if err != nil {
			return err
		}
		s.warnings = append(s.warnings, warnings...)
		return nil
	})
	return absorbed, warnings, err
}

// ListQuarantine returns sorted filenames currently held in quarantine/.
func (v *Vault) ListQuarantine() ([]string, error) {
	entries, err := os.ReadDir(v.quarantineDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".gpbv") || strings.Contains(name, ".gpbv.") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// RestoreQuarantine moves quarantined .gpbv.* files back to inbox/<id>.gpbv
// under vault.lock, refusing to overwrite if a matching file already exists in
// inbox/ or blobs/.
func (v *Vault) RestoreQuarantine() (int, error) {
	var restored int
	err := v.withLock(func() error {
		names, err := v.ListQuarantine()
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return nil
		}
		if err := v.ensureDirs(); err != nil {
			return err
		}
		for _, name := range names {
			idx := strings.Index(name, ".gpbv")
			if idx <= 0 {
				continue
			}
			idHex := name[:idx]
			if !isValidItemID(idHex) {
				continue
			}
			baseName := idHex + ".gpbv"
			dstInbox := filepath.Join(v.inboxDir(), baseName)
			dstBlobs := filepath.Join(v.blobsDir(), baseName)
			if _, err := os.Stat(dstInbox); err == nil {
				return fmt.Errorf("refusing to overwrite %s: already exists in inbox", baseName)
			}
			if _, err := os.Stat(dstBlobs); err == nil {
				return fmt.Errorf("refusing to overwrite %s: already exists in blobs", baseName)
			}
			src := filepath.Join(v.quarantineDir(), name)
			if err := os.Rename(src, dstInbox); err != nil {
				return err
			}
			restored++
		}
		if restored > 0 {
			if err := syncDir(v.inboxDir()); err != nil {
				return err
			}
			if err := syncDir(v.quarantineDir()); err != nil {
				return err
			}
		}
		return nil
	})
	return restored, err
}

func isQuarantinableErr(err error) bool {
	return errors.Is(err, ErrCorruptBlob) || errors.Is(err, ErrVaultIDMismatch) || errors.Is(err, ErrInvalidID)
}

func (s *Session) absorbInboxLocked() (int, []string, error) {
	entries, err := os.ReadDir(s.vault.inboxDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	seed, err := s.seed.copyBytes()
	if err != nil {
		return 0, nil, err
	}
	defer clear(seed)

	var warnings []string
	var pendingMove []string
	var newEntries []Entry
	existingByID := make(map[string]Entry, len(s.index.Items))
	for _, e := range s.index.Items {
		existingByID[e.ID] = e
	}
	albums := slices.Clone(s.index.Albums)
	albumByLowerName := make(map[string]string, len(albums))
	for _, a := range albums {
		key := strings.ToLower(strings.TrimSpace(a.Name))
		if key != "" {
			if _, exists := albumByLowerName[key]; !exists {
				albumByLowerName[key] = a.ID
			}
		}
	}

	quarantineFile := func(srcPath, name, reason string) {
		var suffix [4]byte
		_, _ = rand.Read(suffix[:])
		dstName := fmt.Sprintf("%s.%s", name, hex.EncodeToString(suffix[:]))
		dstPath := filepath.Join(s.vault.quarantineDir(), dstName)
		if err := os.Rename(srcPath, dstPath); err == nil {
			_ = syncDir(s.vault.quarantineDir())
			_ = syncDir(s.vault.inboxDir())
		}
		warnings = append(warnings, fmt.Sprintf("quarantined %s: %s", name, reason))
	}

	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".gpbv") {
			continue
		}
		srcPath := filepath.Join(s.vault.inboxDir(), de.Name())
		idHex := strings.TrimSuffix(de.Name(), ".gpbv")
		expectedID, err := parseItemIDHex(idHex)
		if err != nil {
			quarantineFile(srcPath, de.Name(), "invalid item ID filename")
			continue
		}

		br, err := openBlobFile(srcPath, seed, s.vaultID, nil)
		if err != nil {
			if isQuarantinableErr(err) {
				quarantineFile(srcPath, de.Name(), err.Error())
			} else {
				warnings = append(warnings, fmt.Sprintf("skipped %s (leaving in inbox to retry): %s", de.Name(), err.Error()))
			}
			continue
		}
		if subtle.ConstantTimeCompare(br.Header().ItemID[:], expectedID[:]) != 1 {
			_ = br.Close()
			quarantineFile(srcPath, de.Name(), "item_id does not match filename")
			continue
		}
		if err := verifyFileTrailer(br.f, br.fileSize); err != nil {
			_ = br.Close()
			if isQuarantinableErr(err) {
				quarantineFile(srcPath, de.Name(), err.Error())
			} else {
				warnings = append(warnings, fmt.Sprintf("skipped %s (leaving in inbox to retry): %s", de.Name(), err.Error()))
			}
			continue
		}

		hdrHashHex := hex.EncodeToString(br.Header().HeaderHash[:])
		meta := br.Meta()
		footer := br.Footer()
		hasThumb := br.Header().HasThumb()
		_ = br.Close()

		if prev, exists := existingByID[idHex]; exists {
			if prev.HeaderHash == hdrHashHex {
				// Previous absorb crashed after committing index before moving to blobs/.
				pendingMove = append(pendingMove, idHex)
			} else {
				quarantineFile(srcPath, de.Name(), "conflicting duplicate item ID")
			}
			continue
		}

		addedAt := meta.AddedAt
		if addedAt.IsZero() {
			addedAt = time.Now().UTC()
		}
		entryAlbumIDs := filterExistingAlbumIDs(meta.AlbumIDs, albums)
		for _, rawName := range meta.AlbumNames {
			name := truncateAlbumName(rawName)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			aid, exists := albumByLowerName[key]
			if !exists {
				var rawID [itemIDLen]byte
				if _, err := rand.Read(rawID[:]); err != nil {
					return 0, warnings, err
				}
				aid = hex.EncodeToString(rawID[:])
				albums = append(albums, VaultAlbum{
					ID:        aid,
					Name:      name,
					CreatedAt: time.Now().UTC(),
				})
				albumByLowerName[key] = aid
			}
			if !slices.Contains(entryAlbumIDs, aid) {
				entryAlbumIDs = append(entryAlbumIDs, aid)
			}
		}
		entry := Entry{
			ID:             idHex,
			HeaderHash:     hdrHashHex,
			Filename:       meta.Filename,
			MIME:           meta.MIME,
			Size:           footer.PlaintextSize,
			SHA256:         hex.EncodeToString(footer.SHA256[:]),
			CapturedAt:     meta.CapturedAt,
			AddedAt:        addedAt,
			Notes:          meta.Notes,
			Tags:           meta.Tags,
			AlbumIDs:       entryAlbumIDs,
			Kind:           meta.Kind,
			HasThumb:       hasThumb,
			SourceMediaKey: meta.SourceMediaKey,
		}
		newEntries = append(newEntries, entry)
		existingByID[idHex] = entry
		pendingMove = append(pendingMove, idHex)
	}

	if len(newEntries) > 0 {
		// Crash-safe order: commit updated index.gpbv (including any auto-created albums)
		// BEFORE moving blobs out of inbox/.
		updated := &Index{
			Generation: s.index.Generation,
			Items:      make([]Entry, 0, len(s.index.Items)+len(newEntries)),
			Albums:     albums,
		}
		updated.Items = append(updated.Items, s.index.Items...)
		updated.Items = append(updated.Items, newEntries...)
		sig, err := saveIndexFileAtomic(s.vault.indexPath(), seed, s.vaultID, updated)
		if err != nil {
			return 0, warnings, err
		}
		s.setIndexLocked(updated, sig)
	}

	if len(pendingMove) > 0 {
		for _, idHex := range pendingMove {
			src := filepath.Join(s.vault.inboxDir(), idHex+".gpbv")
			dst := filepath.Join(s.vault.blobsDir(), idHex+".gpbv")
			if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return len(newEntries), warnings, err
			}
		}
		if err := syncDir(s.vault.blobsDir()); err != nil {
			return len(newEntries), warnings, err
		}
		if err := syncDir(s.vault.inboxDir()); err != nil {
			return len(newEntries), warnings, err
		}
	}

	return len(newEntries), warnings, nil
}

func (s *Session) List() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return nil, err
	}
	if err := s.ensureIndexFreshLocked(); err != nil {
		return nil, err
	}
	out := make([]Entry, len(s.index.Items))
	copy(out, s.index.Items)
	return out, nil
}

func (s *Session) Get(id string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return Entry{}, err
	}
	if err := s.ensureIndexFreshLocked(); err != nil {
		return Entry{}, err
	}
	_, e, err := s.findEntryLocked(id)
	return e, err
}

func (s *Session) OpenBlob(id string) (*BlobReader, error) {
	if !isValidItemID(id) {
		return nil, ErrInvalidID
	}
	s.mu.Lock()
	if err := s.ensureUnlocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if err := s.ensureIndexFreshLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	_, e, err := s.findEntryLocked(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var headerHash [sha256.Size]byte
	hb, err := hex.DecodeString(e.HeaderHash)
	if err != nil || len(hb) != sha256.Size {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: invalid stored header_hash", ErrCorruptIndex)
	}
	copy(headerHash[:], hb)
	priv := s.priv
	s.mu.Unlock()

	path, err := s.blobPath(id)
	if err != nil {
		return nil, err
	}
	br, err := openBlobFileWithPriv(path, priv, s.vaultID, &headerHash)
	if errors.Is(err, os.ErrNotExist) {
		if retryPath, pathErr := s.blobPath(id); pathErr == nil && retryPath != path {
			br, err = openBlobFileWithPriv(retryPath, priv, s.vaultID, &headerHash)
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrItemNotFound
		}
	}
	return br, err
}

func (s *Session) ReadThumbnail(id string) ([]byte, error) {
	if !isValidItemID(id) {
		return nil, ErrInvalidID
	}
	s.mu.Lock()
	if err := s.ensureUnlocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if err := s.ensureIndexFreshLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	_, e, err := s.findEntryLocked(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var headerHash [sha256.Size]byte
	hb, err := hex.DecodeString(e.HeaderHash)
	if err != nil || len(hb) != sha256.Size {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: invalid stored header_hash", ErrCorruptIndex)
	}
	copy(headerHash[:], hb)
	hasThumb := e.HasThumb
	hdrHashHex := e.HeaderHash
	priv := s.priv
	thumbs := s.thumbs
	s.mu.Unlock()

	if !hasThumb {
		return nil, nil
	}
	return thumbs.getOrLoad(id, hdrHashHex, func() ([]byte, error) {
		path, err := s.blobPath(id)
		if err != nil {
			return nil, err
		}
		data, err := readBlobThumbFileWithPriv(path, priv, s.vaultID, &headerHash)
		if errors.Is(err, os.ErrNotExist) {
			if retryPath, pathErr := s.blobPath(id); pathErr == nil && retryPath != path {
				data, err = readBlobThumbFileWithPriv(retryPath, priv, s.vaultID, &headerHash)
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil, ErrItemNotFound
			}
		}
		return data, err
	})
}

func (s *Session) UpdateMeta(id string, fn func(*Entry)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return err
	}
	return s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		idx, _, err := s.findEntryLocked(id)
		if err != nil {
			return err
		}
		updated := &Index{
			Generation: s.index.Generation,
			Items:      slices.Clone(s.index.Items),
			Albums:     slices.Clone(s.index.Albums),
		}
		fn(&updated.Items[idx])
		// Keep immutable identity fields intact.
		updated.Items[idx].ID = s.index.Items[idx].ID
		updated.Items[idx].HeaderHash = s.index.Items[idx].HeaderHash
		updated.Items[idx].Size = s.index.Items[idx].Size
		updated.Items[idx].SHA256 = s.index.Items[idx].SHA256
		updated.Items[idx].HasThumb = s.index.Items[idx].HasThumb
		updated.Items[idx].AlbumIDs = filterExistingAlbumIDs(updated.Items[idx].AlbumIDs, updated.Albums)

		seed, err := s.seed.copyBytes()
		if err != nil {
			return err
		}
		defer clear(seed)
		sig, err := saveIndexFileAtomic(s.vault.indexPath(), seed, s.vaultID, updated)
		if err != nil {
			return err
		}
		s.setIndexLocked(updated, sig)
		return nil
	})
}

// Delete removes an item in resurrection-safe order:
// 1. unlink inbox/<id>.gpbv (ignore ENOENT)
// 2. commit updated index.gpbv atomically
// 3. unlink blobs/<id>.gpbv + dir fsync
func (s *Session) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return err
	}
	if !isValidItemID(id) {
		return ErrInvalidID
	}
	return s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		idx, _, err := s.findEntryLocked(id)
		if err != nil {
			return err
		}
		name := id + ".gpbv"
		inboxPath := filepath.Join(s.vault.inboxDir(), name)
		if err := os.Remove(inboxPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}

		updated := &Index{
			Generation: s.index.Generation,
			Items:      make([]Entry, 0, len(s.index.Items)-1),
			Albums:     slices.Clone(s.index.Albums),
		}
		updated.Items = append(updated.Items, s.index.Items[:idx]...)
		updated.Items = append(updated.Items, s.index.Items[idx+1:]...)

		seed, err := s.seed.copyBytes()
		if err != nil {
			return err
		}
		defer clear(seed)
		sig, err := saveIndexFileAtomic(s.vault.indexPath(), seed, s.vaultID, updated)
		if err != nil {
			return err
		}
		s.setIndexLocked(updated, sig)

		blobPath := filepath.Join(s.vault.blobsDir(), name)
		if err := os.Remove(blobPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if s.thumbs != nil {
			s.thumbs.remove(id)
		}
		if err := syncDir(s.vault.blobsDir()); err != nil {
			return err
		}
		return syncDir(s.vault.inboxDir())
	})
}

// VerifyDeep decrypts and authenticates every AEAD box (metadata, thumbnail,
// all body chunks, footer), trailer SHA-256, and plaintext SHA-256 for all items.
func (s *Session) VerifyDeep(ctx context.Context) (*VerifyReport, error) {
	s.mu.Lock()
	if err := s.ensureUnlocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var entries []Entry
	if err := s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(true); err != nil {
			return err
		}
		entries = slices.Clone(s.index.Items)
		return nil
	}); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	seed, err := s.seed.copyBytes()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer clear(seed)

	report := &VerifyReport{VaultID: hex.EncodeToString(s.vaultID[:])}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	indexed := make(map[string]bool, len(entries))

	for _, e := range entries {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return report, err
			}
		}
		indexed[e.ID] = true
		report.CheckedItems++

		path := filepath.Join(s.vault.blobsDir(), e.ID+".gpbv")
		if _, err := os.Stat(path); err != nil {
			inboxPath := filepath.Join(s.vault.inboxDir(), e.ID+".gpbv")
			if _, err2 := os.Stat(inboxPath); err2 == nil {
				path = inboxPath
			} else {
				report.Issues = append(report.Issues, VerifyIssue{
					ItemID: e.ID,
					Path:   path,
					Reason: "blob file missing",
				})
				continue
			}
		}

		var wantHash [sha256.Size]byte
		hb, err := hex.DecodeString(e.HeaderHash)
		if err != nil || len(hb) != sha256.Size {
			report.Issues = append(report.Issues, VerifyIssue{
				ItemID: e.ID,
				Path:   path,
				Reason: "invalid header_hash in index",
			})
			continue
		}
		copy(wantHash[:], hb)

		br, err := openBlobFile(path, seed, s.vaultID, &wantHash)
		if err != nil {
			report.Issues = append(report.Issues, VerifyIssue{
				ItemID: e.ID,
				Path:   path,
				Reason: err.Error(),
			})
			continue
		}
		err = br.VerifyAll()
		size := br.Footer().PlaintextSize
		shaHex := hex.EncodeToString(br.Footer().SHA256[:])
		_ = br.Close()
		if err != nil {
			report.Issues = append(report.Issues, VerifyIssue{
				ItemID: e.ID,
				Path:   path,
				Reason: err.Error(),
			})
			continue
		}
		if size != e.Size || shaHex != e.SHA256 {
			report.Issues = append(report.Issues, VerifyIssue{
				ItemID: e.ID,
				Path:   path,
				Reason: "footer size or sha256 does not match index",
			})
		}
		report.CheckedFiles++
	}

	// Flag orphaned blobs not present in the index.
	dirEntries, err := os.ReadDir(s.vault.blobsDir())
	if err == nil {
		for _, de := range dirEntries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".gpbv") {
				continue
			}
			id := strings.TrimSuffix(de.Name(), ".gpbv")
			if !indexed[id] {
				report.Issues = append(report.Issues, VerifyIssue{
					ItemID: id,
					Path:   filepath.Join(s.vault.blobsDir(), de.Name()),
					Reason: "orphan blob not referenced by index",
				})
			}
		}
	}
	return report, nil
}

func (s *Session) commitIndexLocked(updated *Index) error {
	seed, err := s.seed.copyBytes()
	if err != nil {
		return err
	}
	defer clear(seed)
	sig, err := saveIndexFileAtomic(s.vault.indexPath(), seed, s.vaultID, updated)
	if err != nil {
		return err
	}
	s.setIndexLocked(updated, sig)
	return nil
}

func findAlbumIndex(albums []VaultAlbum, id string) int {
	for i, a := range albums {
		if a.ID == id {
			return i
		}
	}
	return -1
}

func filterExistingAlbumIDs(candidate []string, albums []VaultAlbum) []string {
	if len(candidate) == 0 || len(albums) == 0 {
		return nil
	}
	valid := make(map[string]bool, len(albums))
	for _, a := range albums {
		valid[a.ID] = true
	}
	seen := make(map[string]bool, len(candidate))
	var out []string
	for _, id := range candidate {
		id = strings.TrimSpace(id)
		if id == "" || !valid[id] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (s *Session) ListAlbums() ([]VaultAlbum, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return nil, err
	}
	if err := s.ensureIndexFreshLocked(); err != nil {
		return nil, err
	}
	out := slices.Clone(s.index.Albums)
	sort.Slice(out, func(i, j int) bool {
		ni, nj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if ni != nj {
			return ni < nj
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Session) CreateAlbum(name string) (VaultAlbum, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return VaultAlbum{}, errors.New("album name cannot be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return VaultAlbum{}, err
	}
	var created VaultAlbum
	err := s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		var rawID [itemIDLen]byte
		if _, err := rand.Read(rawID[:]); err != nil {
			return err
		}
		created = VaultAlbum{
			ID:        hex.EncodeToString(rawID[:]),
			Name:      name,
			CreatedAt: time.Now().UTC(),
		}
		updated := &Index{
			Generation: s.index.Generation,
			Items:      slices.Clone(s.index.Items),
			Albums:     append(slices.Clone(s.index.Albums), created),
		}
		return s.commitIndexLocked(updated)
	})
	return created, err
}

func (s *Session) RenameAlbum(id, name string) (VaultAlbum, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return VaultAlbum{}, errors.New("album name cannot be empty")
	}
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return VaultAlbum{}, err
	}
	var renamed VaultAlbum
	err := s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		idx := findAlbumIndex(s.index.Albums, id)
		if idx < 0 {
			return ErrAlbumNotFound
		}
		albums := slices.Clone(s.index.Albums)
		albums[idx].Name = name
		renamed = albums[idx]
		updated := &Index{
			Generation: s.index.Generation,
			Items:      slices.Clone(s.index.Items),
			Albums:     albums,
		}
		return s.commitIndexLocked(updated)
	})
	return renamed, err
}

func (s *Session) DeleteAlbum(id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return err
	}
	return s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		idx := findAlbumIndex(s.index.Albums, id)
		if idx < 0 {
			return ErrAlbumNotFound
		}
		albums := make([]VaultAlbum, 0, len(s.index.Albums)-1)
		albums = append(albums, s.index.Albums[:idx]...)
		albums = append(albums, s.index.Albums[idx+1:]...)

		items := make([]Entry, len(s.index.Items))
		for i, item := range s.index.Items {
			itemCopy := item
			if slices.Contains(item.AlbumIDs, id) {
				filtered := make([]string, 0, len(item.AlbumIDs)-1)
				for _, aid := range item.AlbumIDs {
					if aid != id {
						filtered = append(filtered, aid)
					}
				}
				if len(filtered) == 0 {
					itemCopy.AlbumIDs = nil
				} else {
					itemCopy.AlbumIDs = filtered
				}
			} else {
				itemCopy.AlbumIDs = slices.Clone(item.AlbumIDs)
			}
			items[i] = itemCopy
		}
		updated := &Index{
			Generation: s.index.Generation,
			Items:      items,
			Albums:     albums,
		}
		return s.commitIndexLocked(updated)
	})
}

func (s *Session) AddItemsToAlbum(albumID string, itemIDs []string) error {
	albumID = strings.TrimSpace(albumID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return err
	}
	return s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		if findAlbumIndex(s.index.Albums, albumID) < 0 {
			return ErrAlbumNotFound
		}
		if len(itemIDs) == 0 {
			return nil
		}
		wanted := make(map[string]bool, len(itemIDs))
		for _, id := range itemIDs {
			id = strings.TrimSpace(id)
			if id != "" {
				wanted[id] = true
			}
		}
		items := slices.Clone(s.index.Items)
		changed := false
		for i := range items {
			if !wanted[items[i].ID] {
				continue
			}
			if !slices.Contains(items[i].AlbumIDs, albumID) {
				items[i].AlbumIDs = append(slices.Clone(items[i].AlbumIDs), albumID)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		updated := &Index{
			Generation: s.index.Generation,
			Items:      items,
			Albums:     slices.Clone(s.index.Albums),
		}
		return s.commitIndexLocked(updated)
	})
}

func (s *Session) RemoveItemFromAlbum(albumID, itemID string) error {
	albumID = strings.TrimSpace(albumID)
	itemID = strings.TrimSpace(itemID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureUnlocked(); err != nil {
		return err
	}
	return s.vault.withLock(func() error {
		if err := s.reloadIndexLocked(false); err != nil {
			return err
		}
		if findAlbumIndex(s.index.Albums, albumID) < 0 {
			return ErrAlbumNotFound
		}
		idx, item, err := s.findEntryLocked(itemID)
		if err != nil {
			return err
		}
		if !slices.Contains(item.AlbumIDs, albumID) {
			return nil
		}
		filtered := make([]string, 0, len(item.AlbumIDs)-1)
		for _, aid := range item.AlbumIDs {
			if aid != albumID {
				filtered = append(filtered, aid)
			}
		}
		items := slices.Clone(s.index.Items)
		if len(filtered) == 0 {
			items[idx].AlbumIDs = nil
		} else {
			items[idx].AlbumIDs = filtered
		}
		updated := &Index{
			Generation: s.index.Generation,
			Items:      items,
			Albums:     slices.Clone(s.index.Albums),
		}
		return s.commitIndexLocked(updated)
	})
}
