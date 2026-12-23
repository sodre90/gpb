//go:build !linux

package vault

import (
	"os"
	"syscall"
)

type fileStatSig struct {
	dev     uint64
	ino     uint64
	mtimeNs int64
	size    int64
}

func statSig(info os.FileInfo) fileStatSig {
	sig := fileStatSig{
		mtimeNs: info.ModTime().UnixNano(),
		size:    info.Size(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		sig.dev = uint64(st.Dev)
		sig.ino = uint64(st.Ino)
	}
	return sig
}
