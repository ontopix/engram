//go:build windows

package advisorylock

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	errorSharingViolation   = syscall.Errno(32)
	errorLockViolation      = syscall.Errno(33)
)

var (
	kernel32LockFileEx   = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")
	kernel32UnlockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("UnlockFileEx")
)

// The lock covers one byte far past any owner record, so writing the record
// through the locked handle never touches the locked range.
const lockOffsetHigh = 0x7fffffff

func lockFile(file *os.File) error {
	overlapped := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	result, _, callErr := kernel32LockFileEx.Call(
		file.Fd(), uintptr(lockfileExclusiveLock|lockfileFailImmediately), 0,
		1, 0, uintptr(unsafe.Pointer(&overlapped)),
	)
	if result != 0 {
		return nil
	}
	if errors.Is(callErr, errorLockViolation) || errors.Is(callErr, errorSharingViolation) {
		return ErrBusy
	}
	return callErr
}

func unlockFile(file *os.File) error {
	overlapped := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	result, _, callErr := kernel32UnlockFileEx.Call(
		file.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)),
	)
	if result == 0 {
		return callErr
	}
	return nil
}
