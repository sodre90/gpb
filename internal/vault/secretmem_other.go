//go:build !linux

package vault

import "golang.org/x/sys/unix"

func hardenSecretPage(b []byte) {
	// MADV_DONTDUMP is Linux-only; best-effort mlock is still applied elsewhere.
	_ = unix.Mlock(b)
}
