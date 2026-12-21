//go:build darwin && arm64 && !ios

package localrepo

import "syscall"

func local(path string) bool {
	const mntLocal = 0x1000 // MNT_LOCAL
	var fs syscall.Statfs_t
	return syscall.Statfs(path, &fs) == nil && fs.Flags&mntLocal != 0
}
