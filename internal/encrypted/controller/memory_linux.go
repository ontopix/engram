//go:build linux && !android && (amd64 || arm64)

package controller

import (
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func historyMemory() uint64 {
	var sys syscall.Sysinfo_t
	if syscall.Sysinfo(&sys) != nil {
		return 0
	}
	total := sys.Totalram * uint64(sys.Unit)
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(f, 64))
		f.Close()
		if err != nil {
			return 0
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil {
			total = min(total, n)
		}
	}
	return total
}
