//go:build (amd64 || arm64) && !android

package keyvault

import (
	"os"
	"runtime"
	"syscall"
)

const exclusive = 1 // RENAME_NOREPLACE

var renameTrap = map[string]uintptr{"amd64": 316, "arm64": 276}[runtime.GOARCH] // renameat2

func local(f *os.File) bool {
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &fs) != nil {
		return false
	}
	// The host must also verify the backing store of any layered mount.
	switch fs.Type {
	case 0xef53, 0x58465342, 0x9123683e, 0x794c7630, 0x01021994: // ext, XFS, Btrfs, overlay, tmpfs
		return true
	}
	return false
}

func flush(f *os.File) error { return f.Sync() }
