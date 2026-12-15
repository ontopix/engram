//go:build linux && !android && (amd64 || arm64)

package ageprovider

import (
	"os"
	"os/exec"
	"syscall"
)

const keyFD = "/proc/self/fd/3"

func descriptorsAvailable() bool {
	const procSuperMagic = 0x9fa0
	var fs syscall.Statfs_t
	return syscall.Statfs("/proc/self/fd", &fs) == nil && fs.Type == procSuperMagic
}

// Execute the verified descriptor even if the source path is subsequently
// renamed. invoke prepends the private key pipe at fd 3 when needed.
func bindExecutable(cmd *exec.Cmd, image *os.File, withPipe bool) {
	cmd.Path = "/proc/self/fd/3"
	if withPipe {
		cmd.Path = "/proc/self/fd/4"
	}
	cmd.ExtraFiles = []*os.File{image}
}
