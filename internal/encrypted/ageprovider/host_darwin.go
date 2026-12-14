package ageprovider

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

func safeHost(dir string) bool {
	var core syscall.Rlimit
	if runtime.GOARCH != "arm64" || !filepath.IsAbs(dir) ||
		syscall.Getrlimit(syscall.RLIMIT_CORE, &core) != nil || core.Cur != 0 {
		return false
	}
	if info, err := os.Stat("/dev/fd"); err != nil || !info.IsDir() {
		return false
	}
	// The controller and OS are trusted. Reject aliases, non-private leaf
	// directories and ancestors that would allow other users to replace them.
	uid := uint32(os.Geteuid())
	for path := dir; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (stat.Uid != uid && stat.Uid != 0) {
			return false
		}
		if path == dir && (stat.Uid != uid || info.Mode().Perm()&0077 != 0) {
			return false
		}
		if info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		if path == "/" {
			return true
		}
	}
}

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
