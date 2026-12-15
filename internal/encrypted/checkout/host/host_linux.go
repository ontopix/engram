//go:build linux && (amd64 || arm64)

package host

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Git is the trusted system executable.
const Git = "/usr/bin/git"

// Local admits known local filesystem types, including private tmpfs and
// container overlay mounts. The operator must trust the backing storage.
func Local(dir *os.File) bool {
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(dir.Fd()), &fs) != nil {
		return false
	}
	switch fs.Type {
	case 0xef53, 0x58465342, 0x9123683e, 0x01021994, 0x794c7630: // ext, XFS, Btrfs, tmpfs, overlayfs
		return true
	}
	return false
}

// The frozen syscall package lacks statx. Both supported Linux ABIs use
// the same 256-byte struct statx (linux/stat.h), with stx_btime at byte 80.
// Query the open descriptor, never a second lookup of its pathname.
func birthTime(f *os.File, stat *syscall.Stat_t) (int64, int64) {
	const (
		atEmptyPath = 0x1000
		want        = 0x100 | 0x800 // STATX_INO | STATX_BTIME
	)
	var result struct {
		mask uint32
		_    [28]byte
		ino  uint64
		_    [40]byte
		sec  int64
		nsec uint32
		_    [164]byte
	}
	trap := uintptr(332) // amd64
	if runtime.GOARCH == "arm64" {
		trap = 291
	}
	var empty byte
	_, _, errno := syscall.Syscall6(trap, f.Fd(), uintptr(unsafe.Pointer(&empty)),
		atEmptyPath, want, uintptr(unsafe.Pointer(&result)), 0)
	runtime.KeepAlive(f)
	if errno != 0 || result.mask&want != want || stat.Ino != result.ino {
		return 0, 0
	}
	return result.sec, int64(result.nsec)
}
