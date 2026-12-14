//go:build darwin && arm64

package clonejournal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

const (
	version  = "clone-journal/e4-1/" + wire.Profile
	maxBytes = 1 << 20
	current  = "state"
	staged   = "next"
)

// Only the private persistence path may serialize State.
type snapshot State
type image struct {
	Version string
	Pin     Pin
	State   snapshot
}

type transaction struct {
	Journal
	ctx   context.Context
	root  *os.Root
	dir   *os.File
	seal  Seal
	state State
}

func (j Journal) run(ctx context.Context, generation uint64, apply func(*transaction) error) (State, error) {
	if ctx == nil || j.Anchor == nil || j.Now == nil {
		return State{}, ErrCapability
	}
	if !j.Pin.valid() {
		return State{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	t := &transaction{Journal: j, ctx: ctx}
	if err := t.lock(); err != nil {
		return State{}, err
	}
	defer t.root.Close()
	defer t.dir.Close()
	create := apply != nil && generation == 0
	err := t.load(create)
	if err == nil && apply != nil {
		switch {
		case t.state.Generation != generation:
			err = ErrChanged
		case t.state.Receiving:
			err = ErrBlocked
		default:
			if err = t.advanceClock(); err == nil {
				err = apply(t)
			}
		}
	}
	if ctx.Err() != nil {
		return State{}, ctx.Err()
	}
	if err != nil {
		return State{}, err
	}
	return t.state, nil
}

// Even a failed validation must not allow reuse of an earlier clock.
func (t *transaction) advanceClock() error {
	previous := t.state.TimeFloor
	if err := t.tick(); err != nil {
		return err
	}
	if t.seal.Generation != 0 && t.state.TimeFloor > previous {
		return t.commit()
	}
	return nil
}

func (t *transaction) tick() error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	now, err := t.Now(t.ctx)
	if err != nil || now <= 0 || now < t.state.TimeFloor {
		return ErrTime
	}
	t.state.TimeFloor = now
	return t.ctx.Err()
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

// Reject symlinked ancestors and ordinary, linked and bare Git layouts.
// The host must also exclude non-discoverable external object stores.
func (t *transaction) checkDir() error {
	path := t.Dir
	if len(path) > 1024 || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrStorage
	}
	for {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || strings.EqualFold(filepath.Base(path), ".git") {
			return ErrStorage
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 && stat.Uid != uint32(os.Geteuid()) ||
			info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return ErrStorage
		}
		if path == t.Dir {
			if !private(info, true) {
				return ErrStorage
			}
			if t.dir != nil {
				got, err := t.dir.Stat()
				if err != nil || !os.SameFile(info, got) {
					return ErrStorage
				}
			}
		}
		for _, marker := range []string{".git", "HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(path, marker)); !errors.Is(err, os.ErrNotExist) {
				return ErrStorage
			}
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}

// Lock the directory itself. A replacement of state must not release the lock.
// A busy writer fails immediately and must reread the entire generation.
func (t *transaction) lock() error {
	if err := t.checkDir(); err != nil {
		return err
	}
	root, err := os.OpenRoot(t.Dir)
	if err != nil {
		return ErrStorage
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return ErrStorage
	}
	t.root, t.dir = root, dir
	err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		err = t.checkDir()
	}
	if err != nil {
		dir.Close()
		root.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrChanged
		}
		return ErrStorage
	}
	return nil
}

func (t *transaction) readFile(name string) ([]byte, error) {
	before, err := t.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !private(before, false) {
		return nil, ErrStorage
	}
	if before.Size() > maxBytes {
		return nil, ErrLimit
	}
	file, err := t.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrStorage
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !private(info, false) || !os.SameFile(before, info) {
		return nil, ErrStorage
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(raw) > maxBytes || int64(len(raw)) != before.Size() {
		return nil, ErrStorage
	}
	if len(raw) == 0 {
		return nil, ErrState
	}
	return raw, nil
}

func (t *transaction) load(create bool) error {
	names, err := t.dir.ReadDir(3)
	if err != nil && err != io.EOF {
		return ErrStorage
	}
	for _, e := range names {
		if e.Name() != current && e.Name() != staged {
			return ErrStorage
		}
	}
	seal, err := t.Anchor.Load(t.ctx)
	if err != nil {
		return ErrState
	}
	raw, err := t.readFile(current)
	if err != nil {
		return err
	}
	next, err := t.readFile(staged)
	if err != nil {
		return err
	}
	if create {
		if raw != nil || next != nil || seal != (Seal{}) {
			return ErrState
		}
		return nil
	}
	if next != nil {
		raw = next
	}
	if raw == nil || seal.Generation == 0 || sha256.Sum256(raw) != seal.Digest {
		return ErrState
	}
	var doc image
	if json.Unmarshal(raw, &doc) != nil || doc.Version != version || doc.Pin != t.Pin || doc.State.Generation != seal.Generation {
		return ErrState
	}
	canonical, err := json.Marshal(doc)
	if err != nil || !bytes.Equal(raw, canonical) {
		return ErrState
	}
	t.seal, t.state = seal, State(doc.State)
	if next != nil {
		// The anchor already accepted exactly these bytes. Finish only this
		// rename. An unanchored or partial stage is an uncertain obligation.
		return t.publish(raw)
	}
	return nil
}

func (t *transaction) commit() error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if t.seal.Generation == math.MaxUint64 {
		return ErrLimit
	}
	t.state.Generation = t.seal.Generation + 1
	raw, err := json.Marshal(image{version, t.Pin, snapshot(t.state)})
	if err != nil || len(raw) > maxBytes {
		return ErrLimit
	}
	if err = t.checkDir(); err != nil {
		return err
	}
	// A callback may run for a long time. Refuse replacement or loss of
	// the local image even when the external slot has not yet changed.
	before, err := t.readFile(current)
	if err != nil {
		return err
	}
	if t.seal.Generation == 0 && before != nil || t.seal.Generation != 0 && (before == nil || sha256.Sum256(before) != t.seal.Digest) {
		return ErrState
	}
	file, err := t.root.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ErrStorage
	}
	info, err := file.Stat()
	if err != nil || !private(info, false) {
		file.Close()
		return ErrStorage
	}
	_, err = file.Write(raw)
	if err == nil {
		err = flush(file)
	}
	if closeErr := file.Close(); err != nil || closeErr != nil || flush(t.dir) != nil {
		return ErrStorage
	}
	if check, err := t.readFile(staged); err != nil || !bytes.Equal(check, raw) {
		return ErrStorage
	}
	next := Seal{Generation: t.state.Generation, Digest: sha256.Sum256(raw)}
	if err = t.Anchor.CompareAndSwap(t.ctx, t.seal, next); err != nil {
		return ErrState
	}
	t.seal = next
	return t.publish(raw)
}

func (t *transaction) publish(raw []byte) error {
	if err := t.checkDir(); err != nil {
		return err
	}
	if got, err := t.Anchor.Load(t.ctx); err != nil || got != t.seal {
		return ErrState
	}
	if check, err := t.readFile(staged); err != nil || !bytes.Equal(check, raw) {
		return ErrStorage
	}
	if t.root.Rename(staged, current) != nil || flush(t.dir) != nil {
		return ErrStorage
	}
	if check, err := t.readFile(current); err != nil || !bytes.Equal(check, raw) {
		return ErrStorage
	}
	return t.ctx.Err()
}

// Require the Darwin full flush on both file and directory. File.Sync may
// silently substitute fsync on a filesystem without this capability.
func flush(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_FULLFSYNC, 0)
	if errno != 0 {
		return ErrStorage
	}
	return nil
}

// If persisting a newer floor crosses a second boundary, sample again
// after that write. Never return an unpersisted time or spin indefinitely
// on a clock and storage pair that cannot stabilize.
func (t *transaction) protectedTime(until int64) error {
	for range 3 {
		before := t.state.TimeFloor
		if err := t.advanceClock(); err != nil {
			return err
		}
		if t.state.TimeFloor >= until {
			return ErrTime
		}
		if t.state.TimeFloor == before {
			return nil
		}
	}
	return ErrTime
}
