//go:build linux && (amd64 || arm64) && !android

package localrepo

import "syscall"

func local(path string) bool {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil {
		return false
	}
	// Linux has no MNT_LOCAL. Admit only the local filesystem profiles
	// below. The host must also ensure any backing layers are local.
	switch fs.Type {
	case 0xef53, 0x58465342, 0x9123683e, 0x01021994, 0x794c7630: // ext, XFS, Btrfs, tmpfs, overlayfs
		return true
	}
	return false
}
