//go:build linux && amd64 && !android

package securestate

import "syscall"

const (
	statTrap   = syscall.SYS_NEWFSTATAT
	renameTrap = 316 // renameat2
)
