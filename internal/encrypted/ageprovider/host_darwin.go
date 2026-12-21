//go:build darwin && arm64 && !ios

package ageprovider

import (
	"os"
	"os/exec"
)

const keyFD = "/dev/fd/3"

func descriptorsAvailable() bool {
	info, err := os.Stat("/dev/fd")
	return err == nil && info.IsDir()
}

// Darwin uses the trusted absolute path. Its owner must exclude same-user
// replacement between verification and launch.
func bindExecutable(*exec.Cmd, *os.File, bool) {}
