//go:build !windows

package syncgrant

import "os"

// syncDirectory makes the rename durable where the platform supports it.
// Failure leaves the visible file correct, so it is not an error.
func syncDirectory(directory string) {
	handle, err := os.Open(directory)
	if err != nil {
		return
	}
	_ = handle.Sync()
	_ = handle.Close()
}
