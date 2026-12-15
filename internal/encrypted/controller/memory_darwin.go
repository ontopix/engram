//go:build darwin && arm64 && !ios

package controller

import (
	"encoding/binary"
	"syscall"
)

func historyMemory() uint64 {
	raw, err := syscall.Sysctl("hw.memsize")
	// Sysctl drops a trailing NUL even for binary values.
	if err != nil || len(raw) < 7 || len(raw) > 8 {
		return 0
	}
	var b [8]byte
	copy(b[:], raw)
	return binary.LittleEndian.Uint64(b[:])
}
