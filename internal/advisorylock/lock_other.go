//go:build !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd && !windows

package advisorylock

import (
	"errors"
	"os"
)

func lockFile(_ *os.File) error {
	return errors.New("advisory locks are unavailable on this platform")
}

func unlockFile(_ *os.File) error { return nil }
