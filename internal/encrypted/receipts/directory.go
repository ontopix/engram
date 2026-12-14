//go:build darwin && arm64 && !ios

package receipts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	stateName = "state"
	stageName = "next"
)

type directory struct {
	path, identity string
	root           *os.Root
	dir            *os.File
}

func (d *directory) close() {
	d.dir.Close()
	d.root.Close()
}

func private(info os.FileInfo, dir bool) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return info.Mode() == os.ModeDir|0700
	}
	return info.Mode() == 0600 && stat.Nlink == 1
}

// Require physical, protected ancestors all the way to the volume root.
// The host additionally excludes ACL grants and external Git object stores.
func inspect(path string) (string, error) {
	if len(path) > 1024 || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", ErrStorage
	}
	var identity string
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || strings.EqualFold(filepath.Base(p), ".git") {
			return "", ErrStorage
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 && stat.Uid != uint32(os.Geteuid()) ||
			info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return "", ErrStorage
		}
		if p == path {
			if !private(info, true) {
				return "", ErrStorage
			}
			identity = dirID(stat)
		}
		for _, marker := range []string{".git", "HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(p, marker)); !errors.Is(err, os.ErrNotExist) {
				return "", ErrStorage
			}
		}
		if filepath.Dir(p) == p {
			return identity, nil
		}
	}
}

func dirID(stat *syscall.Stat_t) string {
	return fmt.Sprintf("%d/%d/%d/%d", stat.Dev, stat.Ino, stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec)
}

// The lock survives replacement of the state file. Waiting duplicates must
// read the latest generation after acquiring it, even in another process.
func lock(ctx context.Context, path string) (*directory, error) {
	id, err := inspect(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, ErrStorage
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, ErrStorage
	}
	d := &directory{path: path, identity: id, root: root, dir: dir}
	if err = d.acquire(ctx); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

func (d *directory) acquire(ctx context.Context) error {
	const mntLocal = 0x1000 // Darwin MNT_LOCAL
	fd := int(d.dir.Fd())
	var fs syscall.Statfs_t
	var stat syscall.Stat_t
	if syscall.Fstatfs(fd, &fs) != nil || fs.Flags&mntLocal == 0 ||
		syscall.Fstat(fd, &stat) != nil || dirID(&stat) != d.identity {
		return ErrStorage
	}
	for ctx.Err() == nil {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrStorage
		}
		select {
		case <-ctx.Done():
			return ErrCanceled
		case <-time.After(5 * time.Millisecond):
		}
	}
	return ErrCanceled
}

// Recheck the path and enumerate through the pinned directory handle.
// Never clean up unknown files or silently ignore a partial stage.
func (d *directory) files() ([]byte, []byte, error) {
	if id, err := inspect(d.path); err != nil || id != d.identity {
		return nil, nil, ErrStorage
	}
	list, err := d.root.Open(".")
	if err != nil {
		return nil, nil, ErrStorage
	}
	defer list.Close()
	names, err := list.Readdirnames(3)
	if err != nil && err != io.EOF {
		return nil, nil, ErrStorage
	}
	for _, name := range names {
		if name != stateName && name != stageName {
			return nil, nil, ErrStorage
		}
	}
	raw, err := d.read(stateName)
	if err != nil {
		return nil, nil, err
	}
	next, err := d.read(stageName)
	return raw, next, err
}

func (d *directory) read(name string) ([]byte, error) {
	before, err := d.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !private(before, false) {
		return nil, ErrStorage
	}
	if before.Size() <= 0 || before.Size() > maxBytes {
		return nil, ErrState
	}
	file, err := d.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrStorage
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !private(info, false) || !os.SameFile(before, info) {
		return nil, ErrStorage
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(raw)) != before.Size() {
		return nil, ErrStorage
	}
	return raw, nil
}

func (d *directory) stage(raw []byte) error {
	f, err := d.root.OpenFile(stageName, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return ErrStorage
	}
	info, err := f.Stat()
	if err != nil || !private(info, false) {
		f.Close()
		return ErrStorage
	}
	_, err = f.Write(raw)
	if err == nil {
		err = flush(f)
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || flush(d.dir) != nil {
		return ErrStorage
	}
	return nil
}

// File.Sync can fall back to fsync. This laboratory requires F_FULLFSYNC
// on both the staged file and its containing directory.
func flush(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return ErrStorage
	}
	return nil
}
