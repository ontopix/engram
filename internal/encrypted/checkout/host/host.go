//go:build (darwin && arm64) || (linux && (amd64 || arm64))

// Package host contains the local host checks shared by checkout and localbare.
package host

import (
	"fmt"
	"os"
	"syscall"
)

// TryLock holds the directory exclusively until the file is closed.
func TryLock(dir *os.File) error {
	return syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// Owned excludes foreign entries, links and special files.
func Owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) &&
		(info.IsDir() || info.Mode().IsRegular() && stat.Nlink == 1)
}

// Identity binds the open file to its device, inode and birth time. The
// caller supplies the result of f.Stat. Never substitute mutable ctime
// for birth time, even on a filesystem that reuses inodes immediately.
func Identity(f *os.File, info os.FileInfo) string {
	if !Owned(info) {
		return ""
	}
	stat := info.Sys().(*syscall.Stat_t)
	sec, nsec := birthTime(f, stat)
	if stat.Ino == 0 || sec <= 0 || nsec < 0 || nsec >= 1e9 {
		return ""
	}
	return fmt.Sprintf("%d/%d/%d/%d", stat.Dev, stat.Ino, sec, nsec)
}

// SpaceFor admits a large reconstruction only on the actual target
// filesystem, reserving at most a sixteenth of its available space.
func SpaceFor(dir string, n int64) bool {
	var st syscall.Statfs_t
	return n >= 0 && syscall.Statfs(dir, &st) == nil && st.Bsize > 0 && st.Bavail > 0 &&
		uint64(n) <= uint64(st.Bavail)/16*uint64(st.Bsize)
}
