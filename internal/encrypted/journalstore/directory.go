//go:build darwin && arm64 && !ios

package journalstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	marker  = ".engram-journal"
	timeout = 2 * time.Minute
)

// Keep paths, file names, seals and provider diagnostics private.
var unavailable = errors.New("private journal storage unavailable")

type identity struct {
	device int32
	inode  uint64
	birth  syscall.Timespec
}

func identify(s *syscall.Stat_t) identity {
	return identity{s.Dev, s.Ino, s.Birthtimespec}
}

type storage struct {
	path  string
	id    identity
	kind  string
	limit int64
}

func (storage) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private journal storage]") }

// Walk from the root so even an intermediate symlink fails inspection.
// The host also excludes ACL grants, detached Git storage and unmarked
// journal locations. Reject the known E4/E5 state and staging names.
func inspect(path string) (identity, error) {
	if len(path) > 1024 || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return identity{}, unavailable
	}
	p := "/"
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		for _, name := range []string{marker, "state", "next", ".git", "HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(p, name)); !errors.Is(err, os.ErrNotExist) {
				return identity{}, unavailable
			}
		}
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || strings.EqualFold(part, ".git") {
			return identity{}, unavailable
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != 0 && stat.Uid != uint32(os.Geteuid()) ||
			info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return identity{}, unavailable
		}
		if p == path && stat.Uid == uint32(os.Geteuid()) && info.Mode() == os.ModeDir|0700 {
			return identify(stat), nil
		}
	}
	return identity{}, unavailable
}

type directory struct {
	storage
	ctx  context.Context
	root *os.Root
	dir  *os.File
}

func (d *directory) check() error {
	const (
		local           = 0x1000   // Darwin MNT_LOCAL
		ignoreOwnership = 0x200000 // Darwin MNT_IGNORE_OWNERSHIP
	)
	var fs syscall.Statfs_t
	var stat syscall.Stat_t
	fd := int(d.dir.Fd())
	if d.ctx.Err() != nil || syscall.Fstatfs(fd, &fs) != nil ||
		fs.Flags&(local|ignoreOwnership) != local ||
		syscall.Fstat(fd, &stat) != nil || identify(&stat) != d.id {
		return unavailable
	}
	if id, err := inspect(d.path); err != nil || id != d.id {
		return unavailable
	}
	return nil
}

// Lock the directory itself across handles and processes, including the
// external CAS. Reopen through the constructor's physical identity each time.
func (s storage) locked(ctx context.Context, fn func(*directory) error) error {
	if ctx == nil || ctx.Err() != nil {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if id, err := inspect(s.path); err != nil || id != s.id {
		return unavailable
	}
	root, err := os.OpenRoot(s.path)
	if err != nil {
		return unavailable
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return unavailable
	}
	defer dir.Close()
	d := &directory{s, ctx, root, dir}
	if d.check() != nil {
		return unavailable
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return unavailable
		}
		select {
		case <-ctx.Done():
			return unavailable
		case <-time.After(5 * time.Millisecond):
		}
	}
	if d.check() != nil || fn(d) != nil || ctx.Err() != nil {
		return unavailable
	}
	return nil
}

// File.Sync can silently substitute fsync. Require the full Darwin flush
// for both private files and the directory that acquired their names.
func flush(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return unavailable
	}
	return nil
}
