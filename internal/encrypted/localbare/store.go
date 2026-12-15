//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

type store struct {
	dir     string
	binding outergit.Binding
	pin     Identity
	mode    mode
}

func (s store) repo() string { return filepath.Join(s.dir, "outer.git") }

// Use the conservative ASCII spelling from the lab evidence profile. Leave
// room for the files backend's lock suffix and the macOS path limit.
func validBinding(b outergit.Binding) bool {
	if b.Destination == [32]byte{} || b.Format.RawWidth() == 0 ||
		!strings.HasPrefix(b.Ref, "refs/heads/") || len(b.Ref) > 512 {
		return false
	}
	for part := range strings.SplitSeq(b.Ref, "/") {
		if part == "" || len(part) > 240 || part[0] == '.' || strings.HasSuffix(part, ".") ||
			strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}

func validID(f gitraw.ObjectFormat, id string) bool {
	_, err := gitraw.ParseOID(f, id)
	return err == nil && strings.Trim(id, "0") != ""
}

func owned(info os.FileInfo) bool {
	return host.Owned(info) && info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) == 0
}

func privateDir(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != os.ModeDir|0700 || !owned(info) {
		return nil, outergit.ErrChanged
	}
	return info, nil
}

// Never relax the direct-child rule on the lab entry points. Persistent
// reservations also require a protected chain to the filesystem root.
// A sticky system temp directory protects an already owned child.
func (s store) validLocation() bool {
	if !filepath.IsAbs(s.dir) || filepath.Clean(s.dir) != s.dir || s.dir == "/" {
		return false
	}
	if s.mode == laboratory {
		return filepath.Dir(s.dir) == labRoot
	}
	if s.mode != persistent || !utf8.ValidString(s.dir) || strings.ContainsAny(s.dir, "\x00\r\n") ||
		!host.OutsideRepository(s.dir) {
		return false
	}
	for p := filepath.Dir(s.dir); ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		uid := info.Sys().(*syscall.Stat_t).Uid
		if uid != 0 && uid != uint32(os.Geteuid()) {
			return false
		}
		if p == filepath.Dir(p) {
			return true
		}
	}
}

// Lock the actual reservation, across handles and processes, without
// creating lock files in a destination we have not authenticated yet.
func (s store) lock(ctx context.Context) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validBinding(s.binding) || !s.validLocation() {
		return nil, outergit.ErrInvalid
	}
	info, err := privateDir(s.dir)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, outergit.ErrUnavailable
	}
	if !host.Local(f) {
		f.Close()
		return nil, outergit.ErrUnavailable
	}
	for ctx.Err() == nil {
		err = host.TryLock(f)
		if err == nil {
			current, statErr := f.Stat()
			atPath, pathErr := privateDir(s.dir)
			if statErr == nil && pathErr == nil && os.SameFile(info, current) && os.SameFile(current, atPath) &&
				s.validLocation() && host.Identity(f, current) != "" {
				return f, nil
			}
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Millisecond):
		}
	}
	f.Close()
	return nil, failure(ctx, outergit.ErrUnavailable)
}

// IdentifyPersistent samples a physical pin for a new reader only. The
// reader still needs an independent authenticated commit before trusting
// any history. Bound readers must reopen with the original physical pin.
func IdentifyPersistent(ctx context.Context, dir string, b outergit.Binding) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s := store{dir: dir, binding: b, mode: persistent}
	lock, err := s.lock(ctx)
	if err != nil {
		return Identity{}, err
	}
	defer lock.Close()
	state, err := s.inspect(ctx, lock, nil)
	if err != nil || state.tip == "" {
		return Identity{}, outergit.ErrChanged
	}
	return state.identity, nil
}

func create(ctx context.Context, dir string, b outergit.Binding, m mode) (Identity, error) {
	s := store{dir: dir, binding: b, mode: m}
	lock, err := s.lock(ctx)
	if err != nil {
		return Identity{}, err
	}
	defer lock.Close()
	if _, err := lock.Readdirnames(1); err != io.EOF {
		return Identity{}, outergit.ErrChanged
	}
	if os.Mkdir(s.repo(), 0700) != nil {
		return Identity{}, outergit.ErrUnavailable
	}
	if err := initialize(ctx, s.repo(), b.Format); err != nil {
		return Identity{}, err
	}
	state, err := s.inspect(ctx, lock, nil)
	if err != nil {
		return Identity{}, err
	}
	if state.tip != "" || len(state.files) != 0 {
		return Identity{}, outergit.ErrChanged
	}
	return state.identity, nil
}

func open(ctx context.Context, dir string, b outergit.Binding, pin Identity, m mode) (outergit.Transport, error) {
	s := store{dir: dir, binding: b, pin: pin, mode: m}
	if _, err := s.Advertise(ctx, b); err != nil {
		return nil, err
	}
	return s, nil
}

type catalog struct {
	identity Identity
	tip      string
	files    map[string]os.FileInfo
	disk     int64
}

// Enumerate physical entries, including ones Git ignores. Bound both the
// number of names read at once and the total admitted directory structure.
func entries(ctx context.Context, dir string, visit func(string, os.FileInfo) error) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return outergit.ErrChanged
	}
	defer f.Close()
	parent, err := f.Stat()
	if err != nil || !owned(parent) {
		return outergit.ErrChanged
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(32)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return outergit.ErrUnavailable
		}
		for _, name := range names {
			info, err := os.Lstat(filepath.Join(dir, name))
			if err != nil || !owned(info) || info.Sys().(*syscall.Stat_t).Dev != parent.Sys().(*syscall.Stat_t).Dev {
				return outergit.ErrChanged
			}
			if err := visit(name, info); err != nil {
				return err
			}
		}
	}
}

func readFile(path string, info os.FileInfo, limit int64) ([]byte, error) {
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return nil, outergit.ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, outergit.ErrChanged
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !owned(current) || !os.SameFile(current, info) {
		return nil, outergit.ErrChanged
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, outergit.ErrChanged
	}
	return data, nil
}

func physicalID(path string, info os.FileInfo) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) || !owned(current) {
		return ""
	}
	return host.Identity(f, current)
}

// The only mutable entries are loose objects and one exact loose branch.
// Pin Git's original config bytes and the physical files and directories that
// Git created. No configuration is interpreted from an unverified repository.
func (s store) inspect(ctx context.Context, lock *os.File, incoming os.FileInfo) (catalog, error) {
	var state catalog
	info, err := privateDir(s.dir)
	held, statErr := lock.Stat()
	if err != nil || statErr != nil || !os.SameFile(info, held) || !s.validLocation() {
		return catalog{}, outergit.ErrChanged
	}
	found := false
	if err := entries(ctx, s.dir, func(name string, entry os.FileInfo) error {
		if incoming != nil && name == incoming.Name() && os.SameFile(incoming, entry) && entry.Mode() == os.ModeDir|0700 {
			found = true
		} else if name != "outer.git" {
			return outergit.ErrChanged
		}
		return nil
	}); err != nil {
		return catalog{}, err
	}
	if incoming != nil && !found {
		return catalog{}, outergit.ErrChanged
	}
	h := sha256.New()
	b := s.binding
	if s.mode == persistent {
		// Keep the original Darwin lab pin byte-for-byte compatible.
		h.Write([]byte("persistent\x00"))
	}
	fmt.Fprintf(h, "engram-localbare\x00%s\x00%x\x00%s\x00%s\x00", s.dir, b.Destination, b.Format, b.Ref)
	id := host.Identity(lock, held)
	if id == "" {
		return catalog{}, outergit.ErrUnavailable
	}
	fmt.Fprintf(h, "%s\x00", id)
	root := s.repo()
	if _, err := privateDir(root); err != nil {
		return catalog{}, err
	}
	for _, name := range []string{".", "objects", "objects/info", "objects/pack", "refs", "refs/heads", "refs/tags", "HEAD", "config"} {
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !owned(info) || info.Sys().(*syscall.Stat_t).Dev != held.Sys().(*syscall.Stat_t).Dev {
			return catalog{}, outergit.ErrChanged
		}
		id := physicalID(path, info)
		if id == "" {
			return catalog{}, outergit.ErrChanged
		}
		fmt.Fprintf(h, "%s\x00", id)
		if name == "HEAD" || name == "config" {
			data, err := readFile(path, info, 4096)
			if err != nil || name == "HEAD" && string(data) != "ref: refs/heads/unused\n" {
				return catalog{}, outergit.ErrChanged
			}
			h.Write(data)
		} else if !info.IsDir() {
			return catalog{}, outergit.ErrChanged
		}
	}
	copy(state.identity[:], h.Sum(nil))
	if s.pin != (Identity{}) && s.pin != state.identity {
		return catalog{}, outergit.ErrChanged
	}
	for _, dir := range []string{".", "refs", "refs/tags", "objects/info", "objects/pack"} {
		if err := entries(ctx, filepath.Join(root, dir), func(name string, _ os.FileInfo) error {
			switch filepath.Join(dir, name) {
			case "config", "HEAD", "objects", "refs", "refs/heads", "refs/tags":
				return nil
			}
			return outergit.ErrChanged
		}); err != nil {
			return catalog{}, err
		}
	}
	state.tip, err = s.branch(ctx)
	if err != nil {
		return catalog{}, err
	}
	if err := state.scan(ctx, root, b.Format, s.mode == persistent); err != nil {
		return catalog{}, err
	}
	if state.tip != "" && state.files[state.tip] == nil {
		return catalog{}, outergit.ErrChanged
	}
	return state, ctx.Err()
}

func (s store) branch(ctx context.Context) (string, error) {
	b, root := s.binding, s.repo()
	var tip string
	dir := "refs/heads"
	for component := range strings.SplitSeq(strings.TrimPrefix(b.Ref, "refs/heads/"), "/") {
		next := filepath.Join(dir, component)
		found := false
		err := entries(ctx, filepath.Join(root, dir), func(name string, info os.FileInfo) error {
			if name != component || info.IsDir() != (next != b.Ref) {
				return outergit.ErrChanged
			}
			found = true
			if next == b.Ref {
				data, err := readFile(filepath.Join(root, next), info, int64(b.Format.HexWidth()+1))
				if err != nil || !strings.HasSuffix(string(data), "\n") {
					return outergit.ErrChanged
				}
				tip = strings.TrimSuffix(string(data), "\n")
				if !validID(b.Format, tip) {
					return outergit.ErrChanged
				}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if !found {
			if dir != "refs/heads" {
				return "", outergit.ErrChanged
			}
			break
		}
		dir = next
	}
	return tip, nil
}
