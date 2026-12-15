//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"syscall"
)

// Per-directory operations let tests fail individual persistence steps without
// changing behavior for other stores or processes.
type operations struct {
	write  func(int, []byte) (int, error)
	sync   func(int) error
	close  func(int) error
	rename func(int, string, string, bool) error
}

func diskOperations() operations {
	return operations{syscall.Write, flush, syscall.Close, renameAt}
}

func private(st syscall.Stat_t) bool {
	return st.Uid == uint32(os.Geteuid()) && st.Mode == syscall.S_IFREG|0600 &&
		st.Nlink == 1 && st.Size >= 0
}

type image struct {
	data []byte
	stat syscall.Stat_t
}

func (i image) matches(data []byte) bool {
	return (data == nil) == (i.data == nil) && bytes.Equal(i.data, data)
}

func (i image) stable(st syscall.Stat_t) bool {
	return private(st) && same(i.stat, st) && i.stat.Size == st.Size && changed(i.stat) == changed(st)
}

func (d *directory) read(name string) ([]byte, error) {
	if !d.valid() {
		return nil, errStorage
	}
	i, err := d.load(name)
	if err != nil || !d.valid() {
		return nil, errStorage
	}
	return i.data, nil
}

// Check the directory entry before opening (including special files), the
// opened descriptor before reading, and the entry again after the bounded read.
func (d *directory) load(name string) (image, error) {
	st, err := statAt(d.fd, name)
	if err == syscall.ENOENT {
		return image{}, nil
	}
	if err != nil || !private(st) || st.Size > int64(d.limit) {
		return image{}, errStorage
	}
	fd, err := openAt(d.fd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC)
	if err != nil {
		return image{}, errStorage
	}
	i := image{stat: st}
	var opened syscall.Stat_t
	if syscall.Fstat(fd, &opened) != nil || !i.stable(opened) || !exactName(fd, name) {
		syscall.Close(fd)
		return image{}, errStorage
	}
	f := os.NewFile(uintptr(fd), "private")
	i.data = make([]byte, st.Size)
	_, err = io.ReadFull(f, i.data)
	if f.Close() != nil || err != nil {
		return image{}, errStorage
	}
	after, err := statAt(d.fd, name)
	if err != nil || !i.stable(after) {
		return image{}, errStorage
	}
	return i, nil
}

func (d *directory) replace(name string, old, next []byte) (err error) {
	if next == nil || len(next) > d.limit || len(old) > d.limit || !d.valid() {
		return errStorage
	}
	before, err := d.load(name)
	if err != nil {
		return err
	}
	if !before.matches(old) {
		return ErrConflict
	}

	// '+' cannot occur in a caller-supplied name. Never adopt a leftover
	// stage or remove a different entry substituted under the same name.
	temp := ".securestate+" + rand.Text()
	fd, err := openAt(d.fd, temp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC)
	if err != nil {
		return errStorage
	}
	var created syscall.Stat_t
	if syscall.Fstat(fd, &created) != nil {
		syscall.Close(fd)
		return errStorage
	}
	moved := false
	defer func() {
		if !moved {
			st, e := statAt(d.fd, temp)
			if e != nil || !same(st, created) || unlinkAt(d.fd, temp) != nil {
				err = ErrUncertain
			}
		}
	}()
	if !private(created) || created.Size != 0 {
		syscall.Close(fd)
		return errStorage
	}
	n, err := d.ops.write(fd, next)
	if err == nil && n == len(next) {
		err = d.ops.sync(fd)
	}
	if d.ops.close(fd) != nil || err != nil || n != len(next) {
		return errStorage
	}
	staged, err := d.load(temp)
	if err != nil || !same(created, staged.stat) || !staged.matches(next) || !d.valid() || !outsideGitDir(d.fd, name) {
		return errStorage
	}

	// Compare again after the potentially slow write and flush. Cooperating
	// writers hold the directory lock across this comparison and the rename.
	current, err := d.load(name)
	if err != nil {
		return err
	}
	if !current.matches(old) || old != nil && !before.stable(current.stat) {
		return ErrConflict
	}
	if st, err := statAt(d.fd, temp); err != nil || !staged.stable(st) {
		return errStorage
	}
	if err = d.ops.rename(d.fd, temp, name, old == nil); err != nil {
		if err == syscall.EEXIST {
			return ErrConflict
		}
		return errStorage
	}
	moved = true
	// Once visible, never try to roll the value back on an ambiguous failure.
	if d.ops.sync(d.fd) != nil || !d.valid() {
		return ErrUncertain
	}
	published, err := d.load(name)
	if err != nil || !same(created, published.stat) || !published.matches(next) {
		return ErrUncertain
	}
	return nil
}
