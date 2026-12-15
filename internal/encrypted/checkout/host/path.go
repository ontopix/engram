package host

import (
	"os"
	"os/exec"
	"path/filepath"
)

// OutsideRepository rejects aliases and any Git marker, including broken
// symlinks, in the directory or its ancestors. Never ask Git to discover
// or interpret configuration in an untrusted location.
func OutsideRepository(dir string) bool {
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || dir != canonical || !filepath.IsAbs(dir) {
		return false
	}
	for p := dir; ; p = filepath.Dir(p) {
		for _, name := range []string{".git", "HEAD"} {
			if _, err := os.Lstat(filepath.Join(p, name)); !os.IsNotExist(err) {
				return false
			}
		}
		if p == filepath.Dir(p) {
			return true
		}
	}
}

// TrustedGit checks the lookup performed independently by gitpresent,
// gitraw, managedread and the outergit pack producer. The host must keep
// PATH and the system installation stable throughout the operation.
func TrustedGit() bool {
	git, err := exec.LookPath("git")
	return err == nil && Git != "" && (git == Git || git == "/usr/bin/git")
}
