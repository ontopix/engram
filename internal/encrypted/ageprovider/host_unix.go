//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package ageprovider

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func safeHost(dir string) bool {
	var core syscall.Rlimit
	return syscall.Getrlimit(syscall.RLIMIT_CORE, &core) == nil && core.Cur == 0 &&
		descriptorsAvailable() && privateDirectory(dir)
}

// Require physical, controller-owned storage outside ordinary worktrees,
// linked worktrees and bare Git storage. Never follow a symlink component.
func privateDirectory(dir string) bool {
	if !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir {
		return false
	}
	uid := uint32(os.Geteuid())
	path := "/"
	for _, part := range strings.Split(dir, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || strings.EqualFold(part, ".git") {
			return false
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != 0 && stat.Uid != uid || info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		if path == dir && (stat.Uid != uid || info.Mode() != os.ModeDir|0700) {
			return false
		}
		for _, name := range []string{".git", "HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(path, name)); !os.IsNotExist(err) {
				return false
			}
		}
	}
	return true
}

func managedExecutable(info os.FileInfo) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1 && info.Mode() == 0500
}

func openExecutable(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
