package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	guardFileName          = "guard.json"
	defaultFailureDelay    = time.Second
	defaultMaxFailures     = 10
	defaultLockoutDuration = 15 * time.Minute
)

var argon2Mu sync.Mutex

// Argon2Lock serializes memory-heavy Argon2id operations process-wide so web
// login and vault unlock never spike RAM concurrently.
func Argon2Lock() {
	argon2Mu.Lock()
}

func Argon2Unlock() {
	argon2Mu.Unlock()
}

func WithArgon2Lock(fn func() error) error {
	argon2Mu.Lock()
	defer argon2Mu.Unlock()
	return fn()
}

type GuardOption func(*Guard)

func WithFailureDelay(d time.Duration) GuardOption {
	return func(g *Guard) { g.failureDelay = d }
}

func WithMaxFailures(n int) GuardOption {
	return func(g *Guard) { g.maxFailures = n }
}

func WithLockoutDuration(d time.Duration) GuardOption {
	return func(g *Guard) { g.lockoutDuration = d }
}

func WithClock(now func() time.Time) GuardOption {
	return func(g *Guard) { g.now = now }
}

func WithSleep(sleep func(time.Duration)) GuardOption {
	return func(g *Guard) { g.sleep = sleep }
}

type GuardState struct {
	ConsecutiveFailures int       `json:"consecutive_failures"`
	LockedUntil         time.Time `json:"locked_until,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// Guard persists consecutive unlock failures to disk before running the KDF so
// restarting or killing the process mid-attempt cannot bypass lockout.
type Guard struct {
	mu              sync.Mutex
	dir             string
	failureDelay    time.Duration
	maxFailures     int
	lockoutDuration time.Duration
	now             func() time.Time
	sleep           func(time.Duration)
}

func NewGuard(vaultDataDir string, opts ...GuardOption) *Guard {
	g := &Guard{
		dir:             vaultDataDir,
		failureDelay:    defaultFailureDelay,
		maxFailures:     defaultMaxFailures,
		lockoutDuration: defaultLockoutDuration,
		now:             time.Now,
		sleep:           time.Sleep,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

func (g *Guard) path() string { return filepath.Join(g.dir, guardFileName) }

func (g *Guard) loadLocked() (GuardState, error) {
	data, err := os.ReadFile(g.path())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GuardState{}, nil
		}
		return GuardState{}, err
	}
	var st GuardState
	if err := json.Unmarshal(data, &st); err != nil {
		return GuardState{}, err
	}
	return st, nil
}

func (g *Guard) saveLocked(st GuardState) error {
	if err := os.MkdirAll(g.dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(g.dir, 0o700); err != nil {
		return err
	}
	st.UpdatedAt = g.now().UTC()
	data, err := json.MarshalIndent(&st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(g.path(), data, 0o600)
}

func (g *Guard) State() (GuardState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.loadLocked()
}

func (g *Guard) CheckAllowed() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	st, err := g.loadLocked()
	if err != nil {
		return err
	}
	now := g.now()
	if !st.LockedUntil.IsZero() && now.Before(st.LockedUntil) {
		return fmt.Errorf("%w: retry in %s", ErrLockedOut, st.LockedUntil.Sub(now).Round(time.Second))
	}
	return nil
}

// beginAttempt checks lockout and flushes an incremented failure count to disk
// BEFORE the KDF runs. Call Reset() if the attempt succeeds.
func (g *Guard) beginAttempt() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	st, err := g.loadLocked()
	if err != nil {
		return err
	}
	now := g.now()
	if !st.LockedUntil.IsZero() && now.Before(st.LockedUntil) {
		return fmt.Errorf("%w: retry in %s", ErrLockedOut, st.LockedUntil.Sub(now).Round(time.Second))
	}
	if !st.LockedUntil.IsZero() && !now.Before(st.LockedUntil) {
		st.ConsecutiveFailures = 0
		st.LockedUntil = time.Time{}
	}
	st.ConsecutiveFailures++
	if g.maxFailures > 0 && st.ConsecutiveFailures >= g.maxFailures {
		st.LockedUntil = now.Add(g.lockoutDuration)
	}
	return g.saveLocked(st)
}

func (g *Guard) waitFailureDelay() {
	if g.failureDelay > 0 && g.sleep != nil {
		g.sleep(g.failureDelay)
	}
}

func (g *Guard) Reset() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.saveLocked(GuardState{})
}
