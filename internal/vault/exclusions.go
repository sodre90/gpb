package vault

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	exclusionKeyFile  = "exclusion.key"
	exclusionsDatFile = "exclusions.dat"
	exclusionLockFile = "exclusions.lock"
	exclusionKeyLen   = 32
)

// Exclusions tracks opaque HMAC-SHA256 tokens for items moved into the vault so
// sync skips re-downloading them without storing plaintext media keys or hashes.
type Exclusions struct {
	mu     sync.Mutex
	dir    string
	key    []byte
	keySig fileStatSig
	datSig fileStatSig
	tokens map[string]struct{}
	loaded bool
}

func NewExclusions(vaultDataDir string) *Exclusions {
	return &Exclusions{
		dir:    vaultDataDir,
		tokens: make(map[string]struct{}),
	}
}

func (e *Exclusions) keyPath() string  { return filepath.Join(e.dir, exclusionKeyFile) }
func (e *Exclusions) datPath() string  { return filepath.Join(e.dir, exclusionsDatFile) }
func (e *Exclusions) lockPath() string { return filepath.Join(e.dir, exclusionLockFile) }

func (e *Exclusions) reloadLocked() (exists bool, err error) {
	keyInfo, err := os.Stat(e.keyPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			e.loaded = false
			e.key = nil
			e.tokens = make(map[string]struct{})
			if _, datErr := os.Stat(e.datPath()); datErr == nil {
				return false, fmt.Errorf("%w: %s exists without %s", ErrCorruptExclusions, exclusionsDatFile, exclusionKeyFile)
			} else if !errors.Is(datErr, os.ErrNotExist) {
				return false, datErr
			}
			return false, nil
		}
		return false, err
	}
	keySig := statSig(keyInfo)

	datInfo, datErr := os.Stat(e.datPath())
	datExists := datErr == nil
	if datErr != nil && !errors.Is(datErr, os.ErrNotExist) {
		return false, datErr
	}
	var datSig fileStatSig
	if datExists {
		datSig = statSig(datInfo)
	}

	if e.loaded && e.keySig == keySig && ((!datExists && e.datSig == fileStatSig{}) || (datExists && e.datSig == datSig)) {
		return true, nil
	}

	keyBytes, err := os.ReadFile(e.keyPath())
	if err != nil {
		return false, err
	}
	if len(keyBytes) != exclusionKeyLen {
		return false, fmt.Errorf("%w: invalid %s length", ErrCorruptExclusions, exclusionKeyFile)
	}

	tokens := make(map[string]struct{})
	if datExists {
		raw, err := os.ReadFile(e.datPath())
		if err != nil {
			return false, err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			t := strings.TrimSpace(line)
			if t != "" {
				tokens[t] = struct{}{}
			}
		}
	}

	e.key = keyBytes
	e.keySig = keySig
	e.datSig = datSig
	e.tokens = tokens
	e.loaded = true
	return true, nil
}

func (e *Exclusions) ensureKeyLocked() error {
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(e.dir, 0o700); err != nil {
		return err
	}
	exists, err := e.reloadLocked()
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	key := make([]byte, exclusionKeyLen)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := writeFileAtomic(e.keyPath(), key, 0o600); err != nil {
		return err
	}
	info, err := os.Stat(e.keyPath())
	if err != nil {
		return err
	}
	e.key = key
	e.keySig = statSig(info)
	e.tokens = make(map[string]struct{})
	e.datSig = fileStatSig{}
	e.loaded = true
	return nil
}

func exclusionHMAC(key []byte, tag string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(tag))
	return hex.EncodeToString(mac.Sum(nil))
}

func (e *Exclusions) saveLocked() error {
	lines := make([]string, 0, len(e.tokens))
	for tok := range e.tokens {
		lines = append(lines, tok)
	}
	sort.Strings(lines)
	var payload []byte
	if len(lines) > 0 {
		payload = []byte(strings.Join(lines, "\n") + "\n")
	}
	if err := writeFileAtomic(e.datPath(), payload, 0o600); err != nil {
		return err
	}
	info, err := os.Stat(e.datPath())
	if err != nil {
		return err
	}
	e.datSig = statSig(info)
	return nil
}

// Validate checks that either neither exclusion file exists or both load cleanly.
func (e *Exclusions) Validate() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, err := e.reloadLocked()
	return err
}

func (e *Exclusions) IsExcluded(mediaKey, sha256Hex string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	exists, err := e.reloadLocked()
	if err != nil || !exists {
		return false, err
	}
	if mediaKey != "" {
		if _, ok := e.tokens[exclusionHMAC(e.key, "mk:"+mediaKey)]; ok {
			return true, nil
		}
	}
	if sha256Hex != "" {
		if _, ok := e.tokens[exclusionHMAC(e.key, "sha256:"+strings.ToLower(sha256Hex))]; ok {
			return true, nil
		}
	}
	return false, nil
}

// HasMediaKey reports whether mediaKey is excluded. On a read error it logs the
// failure without the key value and returns true (fail closed).
func (e *Exclusions) HasMediaKey(mediaKey string) bool {
	if mediaKey == "" {
		return false
	}
	ok, err := e.IsExcluded(mediaKey, "")
	if err != nil {
		log.Printf("vault: checking exclusion list by media key: %v", err)
		return true
	}
	return ok
}

// HasSHA256 reports whether sha256Hex is excluded. On a read error it logs the
// failure without the digest value and returns true (fail closed).
func (e *Exclusions) HasSHA256(sha256Hex string) bool {
	if sha256Hex == "" {
		return false
	}
	ok, err := e.IsExcluded("", sha256Hex)
	if err != nil {
		log.Printf("vault: checking exclusion list by content hash: %v", err)
		return true
	}
	return ok
}

func (e *Exclusions) ensureDirLocked() error {
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(e.dir, 0o700)
}

func (e *Exclusions) Add(mediaKey, sha256Hex string) error {
	if mediaKey == "" && sha256Hex == "" {
		return nil
	}
	return e.AddBatch([]string{mediaKey}, sha256Hex)
}

// AddBatch atomically adds any non-empty mediaKeys and optional sha256Hex under
// an exclusive file lock so concurrent CLI and daemon updates never race.
func (e *Exclusions) AddBatch(mediaKeys []string, sha256Hex string) error {
	hasAny := sha256Hex != ""
	for _, mk := range mediaKeys {
		if mk != "" {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureDirLocked(); err != nil {
		return err
	}
	return withFlock(e.lockPath(), func() error {
		if err := e.ensureKeyLocked(); err != nil {
			return err
		}
		for _, mk := range mediaKeys {
			if mk != "" {
				e.tokens[exclusionHMAC(e.key, "mk:"+mk)] = struct{}{}
			}
		}
		if sha256Hex != "" {
			e.tokens[exclusionHMAC(e.key, "sha256:"+strings.ToLower(sha256Hex))] = struct{}{}
		}
		return e.saveLocked()
	})
}

func (e *Exclusions) Remove(mediaKey, sha256Hex string) error {
	if mediaKey == "" && sha256Hex == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := os.Stat(e.dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return withFlock(e.lockPath(), func() error {
		exists, err := e.reloadLocked()
		if err != nil || !exists {
			return err
		}
		changed := false
		if mediaKey != "" {
			tok := exclusionHMAC(e.key, "mk:"+mediaKey)
			if _, ok := e.tokens[tok]; ok {
				delete(e.tokens, tok)
				changed = true
			}
		}
		if sha256Hex != "" {
			tok := exclusionHMAC(e.key, "sha256:"+strings.ToLower(sha256Hex))
			if _, ok := e.tokens[tok]; ok {
				delete(e.tokens, tok)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return e.saveLocked()
	})
}
