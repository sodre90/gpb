package web

import (
	"context"
	"sync"
	"time"

	"gpb/internal/vault"
)

const vaultSweepInterval = 30 * time.Second

// vaultSessionEntry holds one web session's unlocked vault handle and, briefly, a freshly
// generated recovery key waiting for the user to confirm they copied it offline.
type vaultSessionEntry struct {
	session     *vault.Session
	recoveryKey string
	lastUsed    time.Time
	expiresAt   time.Time
}

// vaultSessions keeps unlocked vault handles in memory only, keyed by the SHA-256 fingerprint of
// the web session cookie rather than the cookie itself. Nothing here is ever written to disk.
type vaultSessions struct {
	mu      sync.Mutex
	entries map[string]*vaultSessionEntry
	now     func() time.Time
}

func newVaultSessions() *vaultSessions {
	return &vaultSessions{
		entries: make(map[string]*vaultSessionEntry),
		now:     time.Now,
	}
}

// put replaces any existing unlocked vault for webSessionID and starts its idle timer.
func (vs *vaultSessions) put(webSessionID string, sess *vault.Session, idleTTL time.Duration, recoveryKey string) {
	if webSessionID == "" || sess == nil {
		if sess != nil {
			sess.Lock()
		}
		return
	}

	key := fingerprint(webSessionID)
	now := vs.now()

	vs.mu.Lock()
	var prev *vault.Session
	if old, ok := vs.entries[key]; ok {
		prev = old.session
		old.recoveryKey = ""
	}
	vs.entries[key] = &vaultSessionEntry{
		session:     sess,
		recoveryKey: recoveryKey,
		lastUsed:    now,
		expiresAt:   now.Add(idleTTL),
	}
	vs.mu.Unlock()

	if prev != nil && prev != sess {
		prev.Lock()
	}
}

// get returns the unlocked session and any pending one-time recovery key for webSessionID,
// extending the idle window. Callers MUST invoke this only from explicit /vault/* handlers so
// background traffic such as /ws or /live/* never keeps a vault unlocked.
func (vs *vaultSessions) get(webSessionID string, idleTTL time.Duration) (sess *vault.Session, recoveryKey string, expiresAt time.Time, ok bool) {
	if webSessionID == "" {
		return nil, "", time.Time{}, false
	}

	key := fingerprint(webSessionID)
	now := vs.now()

	vs.mu.Lock()
	entry, exists := vs.entries[key]
	if !exists {
		vs.mu.Unlock()
		return nil, "", time.Time{}, false
	}
	if !now.Before(entry.expiresAt) {
		expired := entry.session
		entry.recoveryKey = ""
		delete(vs.entries, key)
		vs.mu.Unlock()
		if expired != nil {
			expired.Lock()
		}
		return nil, "", time.Time{}, false
	}

	entry.lastUsed = now
	entry.expiresAt = now.Add(idleTTL)
	sess = entry.session
	recoveryKey = entry.recoveryKey
	expiresAt = entry.expiresAt
	vs.mu.Unlock()
	return sess, recoveryKey, expiresAt, true
}

// peekUnlocked reports whether webSessionID currently holds an unexpired unlocked vault session
// without extending its idle timer. Safe to call from overview or background render paths.
func (vs *vaultSessions) peekUnlocked(webSessionID string) bool {
	unlocked, _ := vs.peekRemaining(webSessionID)
	return unlocked
}

// peekRemaining reports whether webSessionID currently holds an unexpired unlocked vault session
// and how much time remains before auto-lock, without extending its idle timer.
func (vs *vaultSessions) peekRemaining(webSessionID string) (bool, time.Duration) {
	if webSessionID == "" {
		return false, 0
	}
	key := fingerprint(webSessionID)
	now := vs.now()

	vs.mu.Lock()
	defer vs.mu.Unlock()
	entry, exists := vs.entries[key]
	if !exists || !now.Before(entry.expiresAt) {
		return false, 0
	}
	return true, entry.expiresAt.Sub(now)
}

// setRecoveryKey stores a newly rotated one-time recovery key on an active vault session until
// the user acknowledges it, locks the vault, logs out, or the session expires.
func (vs *vaultSessions) setRecoveryKey(webSessionID, recoveryKey string, idleTTL time.Duration) bool {
	if webSessionID == "" {
		return false
	}

	key := fingerprint(webSessionID)
	now := vs.now()

	vs.mu.Lock()
	defer vs.mu.Unlock()
	entry, exists := vs.entries[key]
	if !exists || !now.Before(entry.expiresAt) {
		return false
	}
	entry.recoveryKey = recoveryKey
	entry.lastUsed = now
	entry.expiresAt = now.Add(idleTTL)
	return true
}

// ackRecovery clears any pending one-time recovery key tied to webSessionID.
func (vs *vaultSessions) ackRecovery(webSessionID string) {
	if webSessionID == "" {
		return
	}

	key := fingerprint(webSessionID)
	vs.mu.Lock()
	if entry, exists := vs.entries[key]; exists {
		entry.recoveryKey = ""
	}
	vs.mu.Unlock()
}

// lock closes and removes the vault session belonging to webSessionID.
func (vs *vaultSessions) lock(webSessionID string) {
	if webSessionID == "" {
		return
	}

	key := fingerprint(webSessionID)
	vs.mu.Lock()
	entry, exists := vs.entries[key]
	var sess *vault.Session
	if exists {
		sess = entry.session
		entry.recoveryKey = ""
		delete(vs.entries, key)
	}
	vs.mu.Unlock()

	if sess != nil {
		sess.Lock()
	}
}

// lockAll closes and removes every unlocked vault session in memory.
func (vs *vaultSessions) lockAll() {
	vs.mu.Lock()
	toLock := make([]*vault.Session, 0, len(vs.entries))
	for key, entry := range vs.entries {
		if entry.session != nil {
			toLock = append(toLock, entry.session)
		}
		entry.recoveryKey = ""
		delete(vs.entries, key)
	}
	vs.mu.Unlock()

	for _, sess := range toLock {
		sess.Lock()
	}
}

// lockOthers closes and removes every unlocked vault session except the one
// belonging to keepWebSessionID.
func (vs *vaultSessions) lockOthers(keepWebSessionID string) {
	keepKey := ""
	if keepWebSessionID != "" {
		keepKey = fingerprint(keepWebSessionID)
	}

	vs.mu.Lock()
	var toLock []*vault.Session
	for key, entry := range vs.entries {
		if keepKey != "" && key == keepKey {
			continue
		}
		if entry.session != nil {
			toLock = append(toLock, entry.session)
		}
		entry.recoveryKey = ""
		delete(vs.entries, key)
	}
	vs.mu.Unlock()

	for _, sess := range toLock {
		sess.Lock()
	}
}

// sweep locks and removes every vault session whose idle window has elapsed.
func (vs *vaultSessions) sweep(now time.Time) int {
	vs.mu.Lock()
	var expired []*vault.Session
	for key, entry := range vs.entries {
		if !now.Before(entry.expiresAt) {
			if entry.session != nil {
				expired = append(expired, entry.session)
			}
			entry.recoveryKey = ""
			delete(vs.entries, key)
		}
	}
	vs.mu.Unlock()

	for _, sess := range expired {
		sess.Lock()
	}
	return len(expired)
}

func (s *Server) LockAllVaults() {
	if s.vaultSessions != nil {
		s.vaultSessions.lockAll()
	}
}

func (s *Server) sweepVaultSessions(ctx context.Context) {
	ticker := time.NewTicker(vaultSweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.vaultSessions.sweep(s.vaultSessions.now())
		}
	}
}
