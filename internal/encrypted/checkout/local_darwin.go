//go:build darwin && arm64

package checkout

import (
	"fmt"
	"os"
	"syscall"
)

func local(path string) bool {
	const mntLocal = 0x1000 // Darwin MNT_LOCAL
	var stat syscall.Statfs_t
	return syscall.Statfs(path, &stat) == nil && stat.Flags&mntLocal != 0
}

func lock(dir *os.File) error {
	return syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// Include birth time as well as device and inode across process restarts.
func identity(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || (!info.IsDir() && stat.Nlink != 1) {
		return ""
	}
	return fmt.Sprintf("%d/%d/%d/%d", stat.Dev, stat.Ino, stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec)
}
