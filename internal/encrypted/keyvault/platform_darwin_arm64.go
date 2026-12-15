//go:build !ios

package keyvault

import (
	"os"
	"syscall"
)

const (
	renameTrap = 488 // renameatx_np
	exclusive  = 4   // RENAME_EXCL
)

func local(f *os.File) bool {
	const (
		mntLocal        = 0x1000
		ignoreOwnership = 0x200000
	)
	var fs syscall.Statfs_t
	return syscall.Fstatfs(int(f.Fd()), &fs) == nil && fs.Flags&(mntLocal|ignoreOwnership) == mntLocal
}

func flush(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return unavailable
	}
	return nil
}
