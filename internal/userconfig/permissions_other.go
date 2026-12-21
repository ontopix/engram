//go:build !windows

package userconfig

import (
	"errors"
	"os"
)

func privateFileMode(mode os.FileMode) bool {
	return mode.Perm()&0o077 == 0
}

func safeDirectoryMode(mode os.FileMode) bool {
	return mode.Perm()&0o022 == 0
}

// syncDirectory makes a rename in directory durable.
func syncDirectory(directory string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return err
	}
	syncErr := handle.Sync()
	closeErr := handle.Close()
	return errors.Join(syncErr, closeErr)
}
