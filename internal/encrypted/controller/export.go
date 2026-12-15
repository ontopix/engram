//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/fsatomic"
)

func safeFile(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(strings.TrimRight(part, ". "), ".git") || strings.Contains(part, ":") {
			return false
		}
	}
	return true
}

func (s *session) export(ctx context.Context, h history) (Result, error) {
	dir, err := directory(s.req.Path)
	if err != nil {
		return Result{}, err
	}
	at := len(h) - 1
	if s.req.Revision != "" {
		at = h.index(s.req.Revision)
		if at < 0 {
			return Result{}, ErrConflict
		}
	}
	rs := make(rings)
	defer rs.clear()
	files := map[string][]byte{}
	if hasRoot(h, s.member()) {
		_, m, err := s.full(ctx, h, rs, at)
		if err != nil {
			return Result{}, err
		}
		files = m.files
	} else {
		// Explicit subtree selection prevents an apparently complete export
		// from silently containing just the paths the caller could open.
		if dir == "" {
			return Result{}, ErrAccess
		}
		var selectedRing *ring
		for i := 1; i < len(h.last().boxes); i++ {
			r, err := s.unwrap(ctx, h, i)
			if errors.Is(err, ErrAccess) {
				continue
			}
			if err != nil {
				return Result{}, err
			}
			if rs[r.Scope] != nil {
				return Result{}, ErrTrust
			}
			rs[r.Scope] = r
			if dir != r.Scope && !strings.HasPrefix(dir, r.Scope+"/") {
				continue
			}
			if at < len(h)-len(r.History) {
				continue
			}
			// The chosen chapter already includes its historical descendants.
			if selectedRing == nil || len(r.Scope) > len(selectedRing.Scope) {
				selectedRing = r
			}
		}
		if selectedRing == nil {
			return Result{}, ErrAccess
		}
		files, err = s.projection(ctx, h, selectedRing, at)
		if err != nil {
			return Result{}, err
		}
	}
	selected := make(map[string][]byte)
	for p, data := range files {
		if dir != "" {
			rel, ok := strings.CutPrefix(p, dir+"/")
			if !ok {
				continue
			}
			p = rel
		}
		if !safeFile(p) {
			return Result{}, ErrTrust
		}
		selected[p] = data
	}
	if _, ok := selected["README.md"]; !ok {
		return Result{}, ErrAccess
	}
	if err = s.pin(h.last()); err != nil {
		return Result{}, err
	}
	if err = writeView(ctx, s.req.To, selected); err != nil {
		return Result{}, err
	}
	return s.status("exported"), nil
}

// Build outside Git in a sibling with no pre-existing files. OpenRoot
// contains file operations and O_EXCL rejects aliases on insensitive hosts.
func writeView(ctx context.Context, dst string, files map[string][]byte) error {
	id, err := checkout.DestinationID(dst)
	if err != nil {
		return ErrConflict
	}
	if _, err = os.Lstat(dst); !os.IsNotExist(err) {
		return ErrConflict
	}
	parent := filepath.Dir(dst)
	p, err := os.Open(parent)
	if err != nil {
		return ErrConflict
	}
	defer p.Close()
	if host.TryLock(p) != nil {
		return ErrConflict
	}
	tmp, err := os.MkdirTemp(parent, ".engram-export-")
	if err != nil {
		return ErrCapability
	}
	moved := false
	defer func() {
		if !moved {
			_ = os.RemoveAll(tmp)
		}
	}()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return ErrConflict
	}
	defer root.Close()
	for name, b := range files {
		if !safeFile(name) || ctx.Err() != nil {
			return ErrTrust
		}
		rel := filepath.FromSlash(name)
		if err = root.MkdirAll(filepath.Dir(rel), 0700); err != nil {
			return ErrConflict
		}
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return ErrConflict
		}
		_, err = f.Write(b)
		if f.Close() != nil || err != nil {
			return ErrConflict
		}
	}
	if again, err := checkout.DestinationID(dst); err != nil || again != id || ctx.Err() != nil {
		return ErrConflict
	}
	ok, err := fsatomic.RenameNoReplace(tmp, dst)
	if err != nil || !ok {
		return ErrConflict
	}
	moved = true
	return nil
}
