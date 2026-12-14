//go:build !darwin || !arm64

package checkout

import "os"

func local(string) bool           { return false }
func lock(*os.File) error         { return ErrCapability }
func identity(os.FileInfo) string { return "" }
