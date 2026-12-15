//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"syscall"
	"unsafe"
)

// These bindings keep even the exclusive rename relative to the locked
// directory. The frozen syscall package lacks a common *at API for our targets.
func openAt(fd int, name string, flags int) (int, error) {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, errStorage
	}
	n, _, errno := syscall.Syscall6(openTrap, uintptr(fd), uintptr(unsafe.Pointer(p)), uintptr(flags), 0600, 0, 0)
	if errno != 0 {
		return -1, errno
	}
	return int(n), nil
}

func statAt(fd int, name string) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return st, errStorage
	}
	_, _, errno := syscall.Syscall6(statTrap, uintptr(fd), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&st)), statNoFollow, 0, 0)
	if errno != 0 {
		return st, errno
	}
	return st, nil
}

func unlinkAt(fd int, name string) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return errStorage
	}
	_, _, errno := syscall.Syscall(unlinkTrap, uintptr(fd), uintptr(unsafe.Pointer(p)), 0)
	if errno != 0 {
		return errStorage
	}
	return nil
}

// The no-replace flag is mandatory for creation, including exchange files.
// Never fall back to a check followed by an unconditional rename.
func renameAt(fd int, from, to string, create bool) error {
	src, err := syscall.BytePtrFromString(from)
	if err != nil {
		return errStorage
	}
	dst, err := syscall.BytePtrFromString(to)
	if err != nil {
		return errStorage
	}
	var flags uintptr
	if create {
		flags = renameExclusive
	}
	_, _, errno := syscall.Syscall6(renameTrap,
		uintptr(fd), uintptr(unsafe.Pointer(src)),
		uintptr(fd), uintptr(unsafe.Pointer(dst)), flags, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
