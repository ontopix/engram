//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package securestate stores opaque, already sealed bytes in a private local
// directory. Callers provide encryption, authentication and rollback protection.
package securestate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const maxSize = 9 << 20

// Keep ordinary exchange files and the journal at their existing limit.
// A pending archive can also carry one encrypted scoped data packet.
const MaxArchiveSize = maxSize + 64<<20

var (
	// ErrConflict means the expected bytes or required absence did not match.
	ErrConflict = errors.New("private state changed")
	// ErrUncertain means publication may have happened. Reconcile before retry.
	ErrUncertain = errors.New("private state persistence uncertain")
	errStorage   = errors.New("private storage unavailable")
)

// Store holds an exclusive advisory directory lock until Close. Copies share
// the same lock and lifetime. Use a single handle across a read/modify cycle.
type Store struct{ d *directory }

type directory struct {
	mu    sync.Mutex
	path  string
	fd    int
	ops   operations
	limit int
}

func (Store) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private storage]") }

// Open waits for exclusive use of an existing private directory. The context
// governs acquisition only. Always close a successful result.
func Open(ctx context.Context, dir string) (*Store, error) {
	if ctx == nil {
		return nil, errStorage
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d, err := openDirectory(dir)
	if err != nil {
		return nil, err
	}
	if err = d.lock(ctx); err != nil {
		d.close()
		return nil, err
	}
	return &Store{d}, nil
}

func (d *directory) lock(ctx context.Context) error {
	for ctx.Err() == nil {
		err := syscall.Flock(d.fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if !d.valid() {
				return errStorage
			}
			return ctx.Err()
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			return errStorage
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return ctx.Err()
}

// Root returns the original physical directory path, including after Close.
func (s *Store) Root() string {
	if s == nil || s.d == nil {
		return ""
	}
	return s.d.path
}

// Close releases the directory lock. Repeated calls are safe.
func (s *Store) Close() error {
	if s == nil || s.d == nil {
		return nil
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return s.d.close()
}

func (d *directory) close() error {
	if d.fd < 0 {
		return nil
	}
	err := syscall.Close(d.fd)
	d.fd = -1
	if err != nil {
		return errStorage
	}
	return nil
}

// Read returns a fresh slice, or (nil, nil) for an absent name.
func (s *Store) Read(name string) ([]byte, error) {
	if s == nil || s.d == nil || !validName(name) {
		return nil, errStorage
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return s.d.read(name)
}

// Replace compares the current bytes under the lock and atomically publishes
// next. A nil old requires absence. A non-nil empty slice denotes an empty file.
func (s *Store) Replace(name string, old, next []byte) error {
	if s == nil || s.d == nil || !validName(name) {
		return errStorage
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return s.d.replace(name, old, next)
}

func validName(name string) bool {
	if len(name) == 0 || len(name) > 80 || name == "." || name == ".." || strings.EqualFold(name, ".git") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func parent(path string) (*directory, string, error) {
	if filepath.Clean(path) != path || !validName(filepath.Base(path)) {
		return nil, "", errStorage
	}
	d, err := openDirectory(filepath.Dir(path))
	return d, filepath.Base(path), err
}

// ReadPrivate reads an existing private exchange file without taking the
// directory lock. A missing file is an error.
func ReadPrivate(path string) ([]byte, error) {
	return readPrivate(path, maxSize)
}

// ReadArchive is reserved for sealed pending work, outside the private home.
func ReadArchive(path string) ([]byte, error) {
	return readPrivate(path, MaxArchiveSize)
}

func readPrivate(path string, limit int) ([]byte, error) {
	d, name, err := parent(path)
	if err != nil {
		return nil, err
	}
	d.limit = limit
	data, err := d.read(name)
	if d.close() != nil || err != nil || data == nil {
		return nil, errStorage
	}
	return data, nil
}

// WritePrivate publishes an exchange file only if absent. It never acquires
// the Store lock. Reserve distinct names for state and exchange files.
func WritePrivate(path string, data []byte) error {
	return writePrivate(path, data, maxSize)
}

// WriteArchive publishes a sealed pending archive without replacing a file.
func WriteArchive(path string, data []byte) error {
	return writePrivate(path, data, MaxArchiveSize)
}

func writePrivate(path string, data []byte, limit int) error {
	d, name, err := parent(path)
	if err != nil {
		return err
	}
	d.limit = limit
	err = d.replace(name, nil, data)
	if d.close() != nil && err == nil {
		return ErrUncertain
	}
	return err
}
