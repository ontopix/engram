//go:build !darwin

package ageprovider

import "os/exec"

// No reviewed executable or descriptor delivery on this platform yet.
func safeHost(string) bool { return false }
func isolate(*exec.Cmd)    {}
