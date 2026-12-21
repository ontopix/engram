//go:build darwin && arm64 && !ios

package securestate

import (
	"bytes"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	openTrap        = 463  // openat
	statTrap        = 470  // fstatat64
	unlinkTrap      = 472  // unlinkat
	renameTrap      = 488  // renameatx_np
	statNoFollow    = 0x20 // AT_SYMLINK_NOFOLLOW
	renameExclusive = 0x4  // RENAME_EXCL
)

func localVolume(fd int) bool {
	const local, ignoreOwnership = 0x1000, 0x200000
	var fs syscall.Statfs_t
	return syscall.Fstatfs(fd, &fs) == nil && fs.Flags&(local|ignoreOwnership) == local
}

// Require the full flush on both the staged file and its directory. File.Sync
// can silently substitute a weaker flush.
func flush(fd int) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return errStorage
	}
	return nil
}

func changed(st syscall.Stat_t) syscall.Timespec { return st.Ctimespec }

// Case-insensitive APFS may resolve a different name in the shared home.
// Check the opened file's actual spelling before consuming any bytes.
func exactName(fd int, name string) bool {
	var path [1024]byte // Darwin MAXPATHLEN
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETPATH, uintptr(unsafe.Pointer(&path[0])))
	n := bytes.IndexByte(path[:], 0)
	return errno == 0 && n > 0 && filepath.Base(string(path[:n])) == name
}
