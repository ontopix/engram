//go:build linux && arm64 && !android

package securestate

import "syscall"

const (
	statTrap   = syscall.SYS_FSTATAT
	renameTrap = 276 // renameat2
)
