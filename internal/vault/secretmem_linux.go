//go:build linux

package vault

import "golang.org/x/sys/unix"

func hardenSecretPage(b []byte) {
	_ = unix.Mlock(b)
	_ = unix.Madvise(b, unix.MADV_DONTDUMP)
}
