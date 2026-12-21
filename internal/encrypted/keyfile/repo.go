package keyfile

import (
	"errors"
	"os"
	"path/filepath"
)

var (
	// ErrUnsafeFile means the key file has unsafe permissions, links or
	// ownership.
	ErrUnsafeFile = errors.New("private key file must be a regular file owned by you, with mode 0600 or 0400 and one link")
	// ErrInsideRepository means the key file sits inside a Git worktree or
	// repository, where a commit could carry it.
	ErrInsideRepository = errors.New("private key file must not be inside a Git worktree or repository")
)

// InsideRepository reports whether dir, or any ancestor, is a Git worktree
// (holds a .git entry) or a Git directory.
func InsideRepository(dir string) bool {
	dir = filepath.Clean(dir)
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		head, errHead := os.Lstat(filepath.Join(dir, "HEAD"))
		objects, errObjects := os.Lstat(filepath.Join(dir, "objects"))
		refs, errRefs := os.Lstat(filepath.Join(dir, "refs"))
		if errHead == nil && errObjects == nil && errRefs == nil && !head.IsDir() && objects.IsDir() && refs.IsDir() {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}
