//go:build linux && (amd64 || arm64) && !android

package clonejournal

import "os"

// Linux requires fsync on the staged file and on the directory for each
// namespace change. An unsupported directory barrier must fail closed.
func flush(f *os.File) error {
	if err := f.Sync(); err != nil {
		return ErrStorage
	}
	return nil
}
