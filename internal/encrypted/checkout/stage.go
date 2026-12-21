package checkout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
)

const (
	maxEntries = 32768
	maxFile    = 32 << 20
	maxDisk    = 512 << 20
	maxDepth   = 128
)

func absent(path string) error {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		return ErrChanged
	}
	return ErrCapability
}

func privateParent(destination string) (string, error) {
	if !filepath.IsAbs(destination) || filepath.Clean(destination) != destination ||
		!utf8.ValidString(destination) || strings.ContainsAny(destination, "\x00\r\n") ||
		strings.HasPrefix(filepath.Base(destination), ".") || strings.EqualFold(filepath.Base(destination), "HEAD") ||
		filepath.Dir(destination) == destination {
		return "", ErrInvalid
	}
	dir := filepath.Dir(destination)
	if !host.OutsideRepository(dir) {
		return "", ErrCapability
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode() != os.ModeDir|0700 || !host.Owned(info) {
		return "", ErrCapability
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", ErrCapability
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) || current.Mode() != info.Mode() || !host.Local(f) {
		return "", ErrCapability
	}
	id := host.Identity(f, current)
	if id == "" {
		return "", ErrCapability
	}
	return id, nil
}

func syncParent(destination string) error {
	dir, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return ErrCapability
	}
	err = dir.Sync()
	if dir.Close() != nil || err != nil {
		return ErrCapability
	}
	return nil
}

func (s *stage) sameLocation(path string) bool {
	parent, err := privateParent(s.destination)
	if err != nil || parent != s.parent {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != os.ModeDir|0700 || !host.Owned(info) {
		return false
	}
	held, err := s.dir.Stat()
	return err == nil && os.SameFile(info, held)
}

func (s *stage) acquire(create bool) error {
	parent, err := privateParent(s.destination)
	if err != nil || parent != s.parent {
		return ErrChanged
	}
	if create && os.Mkdir(s.path(), 0700) != nil {
		return ErrCapability
	}
	info, err := os.Lstat(s.path())
	if err != nil || info.Mode() != os.ModeDir|0700 || !host.Owned(info) {
		return ErrChanged
	}
	s.dir, err = os.Open(s.path())
	if err != nil {
		return ErrCapability
	}
	if host.TryLock(s.dir) != nil || !s.sameLocation(s.path()) {
		s.close()
		if create {
			return ErrCleanup
		}
		return ErrChanged
	}
	return nil
}

func (s *stage) close() {
	_ = s.dir.Close()
	s.dir = nil
}

type observed struct {
	name string
	info os.FileInfo
}

// Inspect all names, including ignored files and Git administration.
// Bound names across the whole traversal, even on a substituted directory. Digest
// unambiguous frames in lexical order, syncing directories after children.
func (s *stage) inspect(ctx context.Context, plan *inventoryPlan, sync bool) ([32]byte, []observed, error) {
	var zero [32]byte
	if !s.sameLocation(s.path()) {
		return zero, nil, ErrChanged
	}
	root, err := os.OpenRoot(s.path())
	if err != nil {
		return zero, nil, ErrCapability
	}
	defer root.Close()
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %s\n", s.destination, s.receipt.Name, s.parent)
	var nodes []observed
	left := int64(maxDisk)
	limits := bundle.ScopedLimits()
	budget := bundle.HistoryCapacity(ctx, limits)
	packLeft := int64(0)
	if budget.Bytes > limits.ExpandedBytes {
		packLeft = budget.Bytes*2 + int64(budget.Objects)*256
	}
	namesLeft := maxEntries - 1 // root already accounted for
	var visit func(string, int) error
	visit = func(name string, depth int) error {
		if ctx.Err() != nil {
			return failure(ctx, ErrCanceled)
		}
		if depth > maxDepth || len(name) > 1024 {
			return ErrLimit
		}
		info, err := root.Lstat(name)
		if err != nil || !host.Owned(info) ||
			info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
			return ErrChanged
		}
		if plan != nil {
			want, exists := plan.entries[name]
			if !exists || want.dir != info.IsDir() {
				return ErrChanged
			}
		}
		f, err := root.Open(name)
		if err != nil {
			return ErrChanged
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return ErrChanged
		}
		id := host.Identity(f, opened)
		if id == "" {
			return ErrCapability
		}
		fmt.Fprintf(h, "%q %d %s\n", name, info.Mode(), id)
		if info.IsDir() {
			names, err := f.Readdirnames(namesLeft + 1)
			if err != nil && err != io.EOF {
				return ErrCapability
			}
			if len(names) > namesLeft {
				return ErrLimit
			}
			namesLeft -= len(names)
			slices.Sort(names)
			for _, child := range names {
				if err := visit(filepath.Join(name, child), depth+1); err != nil {
					return err
				}
			}
		} else {
			n := info.Size()
			available := &left
			if budget.Bytes > limits.ExpandedBytes && filepath.Dir(name) == ".git/objects/pack" {
				available = &packLeft
			}
			if n < 0 || n > maxFile || n > *available {
				return ErrLimit
			}
			*available -= n
			data, err := io.ReadAll(io.LimitReader(f, n+1))
			if err != nil || int64(len(data)) != n {
				return ErrChanged
			}
			digest := sha256.Sum256(data)
			if plan != nil {
				want := plan.entries[name]
				if want.content != ([32]byte{}) && digest != want.content {
					return ErrChanged
				}
				if (want.exact && !bytes.Equal(data, want.data)) || (want.mode != 0 && info.Mode().Perm() != want.mode) {
					return ErrChanged
				}
			}
			fmt.Fprintf(h, "%x\n", digest)
		}
		if sync && f.Sync() != nil {
			return ErrCapability
		}
		after, err := root.Lstat(name)
		if err != nil || !unchanged(info, after) {
			return ErrChanged
		}
		nodes = append(nodes, observed{name, info})
		return nil
	}
	if err := visit(".", 0); err != nil {
		return zero, nil, err
	}
	if !s.sameLocation(s.path()) || (sync && len(nodes) != len(plan.entries)) {
		return zero, nil, ErrChanged
	}
	return [32]byte(h.Sum(nil)), nodes, nil
}

func unchanged(before, after os.FileInfo) bool {
	return os.SameFile(before, after) && before.Mode() == after.Mode() &&
		before.Size() == after.Size() && before.ModTime().Equal(after.ModTime()) && host.Owned(after)
}

func (s *stage) match(ctx context.Context, partial *inventoryPlan) ([]observed, error) {
	sum, nodes, err := s.inspect(ctx, partial, false)
	if err != nil {
		return nil, err
	}
	// A partial plan is available only within the original Stage call.
	if (partial == nil || s.receipt.Digest != ([32]byte{})) && s.receipt.Digest != sum {
		return nil, ErrChanged
	}
	return nodes, nil
}

// No recursive sweep. A late new entry will keep its directory nonempty.
func (s *stage) remove(ctx context.Context, partial *inventoryPlan) error {
	if s.installed {
		return ErrChanged
	}
	nodes, err := s.match(ctx, partial)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.path())
	if err != nil {
		return ErrCleanup
	}
	defer root.Close()
	for _, node := range nodes {
		if ctx.Err() != nil {
			return ErrCleanup
		}
		info, err := root.Lstat(node.name)
		if err != nil || !os.SameFile(info, node.info) || (!info.IsDir() && !unchanged(node.info, info)) {
			return ErrCleanup
		}
		if node.name == "." {
			if !s.sameLocation(s.path()) || os.Remove(s.path()) != nil || syncParent(s.destination) != nil {
				return ErrCleanup
			}
		} else if root.Remove(node.name) != nil {
			return ErrCleanup
		}
	}
	return nil
}
