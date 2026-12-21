//go:build darwin && arm64

package host

import (
	"os"
	"syscall"
)

// Git is the system binary, bypassing the xcrun launcher and its cache.
const Git = "/Library/Developer/CommandLineTools/usr/bin/git"

// Local requires a local mount with ownership enforcement.
func Local(dir *os.File) bool {
	const mntLocal, ignoreOwnership = 0x1000, 0x200000
	var fs syscall.Statfs_t
	return syscall.Fstatfs(int(dir.Fd()), &fs) == nil && fs.Flags&(mntLocal|ignoreOwnership) == mntLocal
}

func birthTime(_ *os.File, stat *syscall.Stat_t) (int64, int64) {
	return stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec
}
