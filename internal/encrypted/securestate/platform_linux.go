//go:build linux && (amd64 || arm64) && !android

package securestate

import "syscall"

const (
	openTrap        = syscall.SYS_OPENAT
	unlinkTrap      = syscall.SYS_UNLINKAT
	statNoFollow    = 0x100 // AT_SYMLINK_NOFOLLOW
	renameExclusive = 1     // RENAME_NOREPLACE
)

// Reject common remote filesystems. The host must still provision a trusted
// local volume with working advisory locks and durable file and directory sync.
func localVolume(fd int) bool {
	var fs syscall.Statfs_t
	if syscall.Fstatfs(fd, &fs) != nil {
		return false
	}
	switch fs.Type {
	case 0x6969, 0x517b, 0xff534d42, 0xfe534d42, 0x1021997, 0xc36400: // NFS, SMB, CIFS, SMB2, 9P, Ceph
		return false
	}
	return true
}

func flush(fd int) error                         { return syscall.Fsync(fd) }
func changed(st syscall.Stat_t) syscall.Timespec { return st.Ctim }

// Linux deployments require a case-sensitive directory.
func exactName(int, string) bool { return true }
