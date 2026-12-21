//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func openDirectory(path string) (*directory, error) {
	fd, err := walk(path)
	if err != nil {
		return nil, err
	}
	return &directory{path: path, fd: fd, ops: diskOperations(), limit: maxSize}, nil
}

// Rewalk after waiting and around file operations. A moved directory must
// never silently redirect an operation to a new directory at the old path.
func (d *directory) valid() bool {
	if d.fd < 0 {
		return false
	}
	fd, err := walk(d.path)
	if err != nil {
		return false
	}
	var held, current syscall.Stat_t
	ok := syscall.Fstat(d.fd, &held) == nil && syscall.Fstat(fd, &current) == nil && same(held, current)
	return syscall.Close(fd) == nil && ok
}

func same(a, b syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino
}

// Resolve one component at a time from the filesystem root. Every lookup is
// relative to an open directory, with no symlink traversal or path cleaning.
func walk(path string) (int, error) {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return -1, errStorage
	}
	const flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open("/", flags, 0)
	if err != nil {
		return -1, errStorage
	}
	for part := range strings.SplitSeq(path[1:], "/") {
		if strings.EqualFold(part, ".git") || !safeDirectory(fd, false) {
			syscall.Close(fd)
			return -1, errStorage
		}
		child, err := openAt(fd, part, flags)
		closeErr := syscall.Close(fd)
		if err != nil {
			return -1, errStorage
		}
		fd = child
		if closeErr != nil {
			syscall.Close(fd)
			return -1, errStorage
		}
	}
	if !safeDirectory(fd, true) || !localVolume(fd) {
		syscall.Close(fd)
		return -1, errStorage
	}
	return fd, nil
}

func safeDirectory(fd int, private bool) bool {
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil {
		return false
	}
	owner := st.Uid == uint32(os.Geteuid())
	if private {
		if !owner || st.Mode != syscall.S_IFDIR|0700 {
			return false
		}
	} else if !owner && st.Uid != 0 || st.Mode&0022 != 0 && st.Mode&syscall.S_ISVTX == 0 {
		return false
	}
	// A .git entry (including a gitfile or dangling link) marks a worktree.
	if _, err := statAt(fd, ".git"); err != syscall.ENOENT {
		return false
	}
	return outsideGitDir(fd, "")
}

// Recognize bare and linked Git directories without reserving unrelated
// home entries named "objects", "refs" or "HEAD" on their own. Also check
// the prospective layout so a write cannot make the home unusable.
func outsideGitDir(fd int, adding string) bool {
	if !strings.EqualFold(adding, "HEAD") {
		_, err := statAt(fd, "HEAD")
		if err != nil {
			return err == syscall.ENOENT
		}
	}
	for _, name := range []string{"objects", "refs", "commondir"} {
		if _, err := statAt(fd, name); err != syscall.ENOENT || strings.EqualFold(adding, name) {
			return false
		}
	}
	return true
}
