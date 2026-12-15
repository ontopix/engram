//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package keyvault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	staged  = ".pending"
	current = "identity"
)

func privateDir(info os.FileInfo) bool {
	return info.Mode() == os.ModeDir|0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func privateFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode() == 0600 && st.Nlink == 1 && st.Uid == uint32(os.Geteuid())
}

// Reject ordinary, linked and bare Git layouts and standalone Engram stores.
// The host also excludes detached object stores, ACL grants and untrusted mounts.
func protected(root *os.Root, info os.FileInfo, next string) bool {
	uid := info.Sys().(*syscall.Stat_t).Uid
	if !info.IsDir() || uid != 0 && uid != uint32(os.Geteuid()) ||
		info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
		return false
	}
	for _, marker := range []string{".git", "HEAD", "objects", "refs"} {
		if strings.EqualFold(next, marker) {
			return false
		}
		if _, err := root.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	metadata, err := root.Lstat(".engram")
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || !metadata.IsDir() {
		return false
	}
	_, err = root.Lstat(".engram/root.yaml")
	return errors.Is(err, os.ErrNotExist)
}

// Descend one physical directory at a time. Pin the parent before mkdir and
// compare the opened child against its no-follow metadata on every step.
func locate(path string, create bool) (*os.Root, error) {
	if len(path) > 1024 || !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, unavailable
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, unavailable
	}
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	info, err := root.Stat(".")
	parts := strings.Split(path[1:], "/")
	for i, part := range parts {
		if err != nil || !protected(root, info, part) {
			return nil, unavailable
		}
		before, statErr := root.Lstat(part)
		if errors.Is(statErr, os.ErrNotExist) && create && i == len(parts)-1 && privateDir(info) {
			parent, openErr := root.Open(".")
			if openErr != nil {
				return nil, unavailable
			}
			defer parent.Close()
			if !local(parent) || root.Mkdir(part, 0700) != nil || flush(parent) != nil {
				return nil, unavailable
			}
			before, statErr = root.Lstat(part)
		}
		if statErr != nil || !before.IsDir() {
			return nil, unavailable
		}
		child, openErr := root.OpenRoot(part)
		if openErr != nil {
			return nil, unavailable
		}
		root.Close()
		root = child
		info, err = root.Stat(".")
		if err != nil || !os.SameFile(info, before) {
			return nil, unavailable
		}
	}
	if !privateDir(info) {
		return nil, unavailable
	}
	result := root
	root = nil
	return result, nil
}

type directory struct {
	root *os.Root
	dir  *os.File
}

func (d directory) close() {
	d.dir.Close()
	d.root.Close()
}

func lock(path string, create bool) (directory, error) {
	root, err := locate(path, create)
	if err != nil {
		return directory{}, unavailable
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return directory{}, unavailable
	}
	d := directory{root, dir}
	mode := syscall.LOCK_SH
	if create {
		mode = syscall.LOCK_EX
	}
	if !local(dir) || syscall.Flock(int(dir.Fd()), mode|syscall.LOCK_NB) != nil {
		d.close()
		return directory{}, unavailable
	}
	return d, nil
}

// Revalidate the path and the complete, bounded inventory under the lock.
// Unknown entries, including a stage left by an interrupted write, block use.
func (d directory) only(ctx context.Context, want string) bool {
	if ctx.Err() != nil {
		return false
	}
	check, err := locate(d.root.Name(), false)
	if err != nil {
		return false
	}
	defer check.Close()
	info, err := check.Stat(".")
	held, statErr := d.dir.Stat()
	if err != nil || statErr != nil || !os.SameFile(held, info) {
		return false
	}
	f, err := d.root.Open(".")
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(2)
	if err != nil && err != io.EOF {
		return false
	}
	return want == "" && len(names) == 0 || len(names) == 1 && names[0] == want
}

func (d directory) matches(name string, before os.FileInfo) bool {
	info, err := d.root.Lstat(name)
	return err == nil && privateFile(info) && os.SameFile(before, info) && info.Size() == imageSize
}

func (d directory) read(ctx context.Context) ([]byte, error) {
	if !d.only(ctx, current) {
		return nil, unavailable
	}
	before, err := d.root.Lstat(current)
	if err != nil || !privateFile(before) || before.Size() != imageSize {
		return nil, unavailable
	}
	f, err := d.root.OpenFile(current, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !privateFile(info) || !os.SameFile(info, before) {
		return nil, unavailable
	}
	image, err := io.ReadAll(io.LimitReader(f, imageSize+1))
	if err != nil || len(image) != imageSize || !d.matches(current, before) || !d.only(ctx, current) {
		return nil, unavailable
	}
	return image, nil
}

func readImage(ctx context.Context, path string) ([]byte, error) {
	d, err := lock(path, false)
	if err != nil {
		return nil, unavailable
	}
	defer d.close()
	return d.read(ctx)
}

func publish(ctx context.Context, path string, image []byte) error {
	if ctx.Err() != nil || len(image) != imageSize {
		return unavailable
	}
	d, err := lock(path, true)
	if err != nil {
		return unavailable
	}
	defer d.close()
	if !d.only(ctx, "") {
		return unavailable
	}
	f, err := d.root.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return unavailable
	}
	info, err := f.Stat()
	if err != nil || !privateFile(info) {
		f.Close()
		return unavailable
	}
	_, err = f.Write(image)
	if err == nil {
		err = flush(f)
	}
	if f.Close() != nil || err != nil || !d.only(ctx, staged) || !d.matches(staged, info) {
		return unavailable
	}
	// A failure after the rename has an uncertain outcome. Preserve both
	// occupied names and interrupted stages for explicit reconciliation.
	if ctx.Err() != nil || !install(d.dir) || flush(d.dir) != nil {
		return unavailable
	}
	got, err := d.read(ctx)
	if err != nil || !bytes.Equal(got, image) {
		return unavailable
	}
	return nil
}

// Use the same exclusive rename primitives as internal/fsatomic, relative to
// the locked descriptor for both names. Never fall back to replacing rename.
func install(dir *os.File) bool {
	from, _ := syscall.BytePtrFromString(staged)
	to, _ := syscall.BytePtrFromString(current)
	fd := dir.Fd()
	_, _, errno := syscall.Syscall6(renameTrap, fd, uintptr(unsafe.Pointer(from)),
		fd, uintptr(unsafe.Pointer(to)), exclusive, 0)
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	runtime.KeepAlive(dir)
	return errno == 0
}
