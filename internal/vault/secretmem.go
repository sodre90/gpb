package vault

import (
	"errors"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// secretBuf holds sensitive bytes inside an anonymous mmap page so they can be
// locked in RAM (best-effort) and explicitly wiped before unmapping.
type secretBuf struct {
	mu  sync.Mutex
	raw []byte
	n   int
}

func newSecretBuf(src []byte) (*secretBuf, error) {
	if len(src) == 0 {
		return nil, errors.New("vault: empty secret buffer")
	}
	pageSize := os.Getpagesize()
	allocLen := ((len(src) + pageSize - 1) / pageSize) * pageSize
	raw, err := unix.Mmap(-1, 0, allocLen, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return nil, err
	}
	copy(raw, src)
	hardenSecretPage(raw)
	return &secretBuf{
		raw: raw,
		n:   len(src),
	}, nil
}

func (s *secretBuf) withBytes(fn func([]byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raw == nil {
		return ErrLocked
	}
	return fn(s.raw[:s.n])
}

func (s *secretBuf) copyBytes() ([]byte, error) {
	var out []byte
	err := s.withBytes(func(b []byte) error {
		out = make([]byte, len(b))
		copy(out, b)
		return nil
	})
	return out, err
}

func (s *secretBuf) destroy() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raw == nil {
		return
	}
	clear(s.raw)
	_ = unix.Munlock(s.raw)
	_ = unix.Munmap(s.raw)
	s.raw = nil
	s.n = 0
}
