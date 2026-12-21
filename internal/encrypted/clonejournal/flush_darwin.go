//go:build darwin && arm64 && !ios

package clonejournal

import (
	"os"
	"syscall"
)

// Require the Darwin full flush on both file and directory. File.Sync may
// silently substitute fsync on a filesystem without this capability.
func flush(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return ErrStorage
	}
	return nil
}
