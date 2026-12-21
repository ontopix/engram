//go:build !((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package ageprovider

import (
	"os"
	"os/exec"
)

const keyFD = ""

// No reviewed executable or descriptor delivery on this platform yet.
func safeHost(string) bool                     { return false }
func isolate(*exec.Cmd)                        {}
func managedExecutable(os.FileInfo) bool       { return false }
func openExecutable(string) (*os.File, error)  { return nil, ErrCapability }
func bindExecutable(*exec.Cmd, *os.File, bool) {}
