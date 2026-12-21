package bundle

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
)

// A localImage can save redundant decompression inside a single operation.
// Only Resume can create one, after checking the sealed inventory and the
// actual database on both sides of the read. It never survives the command.
// The caller still checks repository identity, authority and presentation.
type localImage struct {
	root      string
	sum       [32]byte
	tip       gitraw.OID
	inventory string
	all       objects
}

// Hash the complete compressed representation including local config,
// loose files, indexes and names. No timestamp-only cache hits. Restrict
// this optimization to cheap, closed layouts. For everything else keep
// the exact object-by-object checks.
func localDigest(ctx context.Context, root string, format gitraw.ObjectFormat) (zero [32]byte) {
	if ctx.Err() != nil || !filepath.IsAbs(root) || filepath.Clean(root) != root || format.RawWidth() == 0 {
		return zero
	}
	admin := filepath.Join(root, ".git")
	if info, err := os.Lstat(admin); err != nil || !info.IsDir() {
		return zero
	}
	r, err := os.OpenRoot(admin)
	if err != nil {
		return zero
	}
	defer r.Close()
	for _, name := range []string{"commondir", "gitdir", "config.worktree", "shallow", "info/grafts", "refs/replace", "packed-refs"} {
		if _, err := r.Lstat(name); !os.IsNotExist(err) {
			return zero
		}
	}
	const maxNames = 1024
	namesLeft := maxNames
	names := func(path string) ([]string, bool) {
		st, err := r.Lstat(path)
		if err != nil || !st.IsDir() {
			return nil, false
		}
		f, err := r.Open(path)
		if err != nil {
			return nil, false
		}
		items, err := f.Readdirnames(namesLeft + 1)
		namesLeft -= len(items)
		if f.Close() != nil || namesLeft < 0 || (err != nil && err != io.EOF) {
			return nil, false
		}
		slices.Sort(items)
		return items, true
	}
	top, ok := names("objects")
	if !ok || !slices.Contains(top, "pack") || !slices.Contains(top, "info") {
		return zero
	}
	paths := []string{"config"}
	for _, dir := range top {
		if dir != "info" && dir != "pack" && !lowerHex(dir, 2) {
			return zero
		}
		files, ok := names("objects/" + dir)
		if !ok || (dir == "info" && len(files) > 0) {
			return zero
		}
		for _, file := range files {
			if dir == "pack" {
				stem, ext, ok := strings.Cut(file, ".")
				id, pack := strings.CutPrefix(stem, "pack-")
				if !ok || !pack || !lowerHex(id, format.HexWidth()) || (ext != "pack" && ext != "idx" && ext != "rev") {
					return zero
				}
			} else if !lowerHex(file, format.HexWidth()-2) {
				return zero
			}
			paths = append(paths, "objects/"+dir+"/"+file)
		}
	}
	h := sha256.New()
	fmt.Fprintf(h, "engram-db-image/v1\x00%s\x00", format)
	left := int64(64 << 20)
	buf := make([]byte, 64<<10)
	for _, path := range paths {
		st, err := r.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() < 0 || st.Size() > left || ctx.Err() != nil {
			return zero
		}
		left -= st.Size()
		f, err := r.Open(path)
		if err != nil {
			return zero
		}
		fmt.Fprintf(h, "%s %d\x00", path, st.Size())
		n, err := io.CopyBuffer(h, io.LimitReader(f, st.Size()+1), buf)
		after, e := f.Stat()
		if f.Close() != nil || err != nil || e != nil || n != st.Size() || !os.SameFile(st, after) || after.Size() != st.Size() {
			return zero
		}
	}
	return [32]byte(h.Sum(nil))
}

func (all objects) confirmedLocal(ctx context.Context, root string) bool {
	s := storage(ctx, ScopedLimits())
	if s == nil || s.local == nil || s.local.root != root || len(all) == 0 || len(s.local.all) < len(all) {
		return false
	}
	v := s.local
	for id, obj := range all {
		if !same(obj, v.all[id]) {
			return false
		}
	}
	return v.sum != ([32]byte{}) && v.sum == localDigest(ctx, root, v.tip.Format()) && ctx.Err() == nil
}

// ConfirmedLocal never treats the presence of the tip alone as proof that
// the complete authenticated history is installed.
func (line *Line) ConfirmedLocal(ctx context.Context, r *gitraw.Repository) bool {
	return r != nil && r.GitDir == filepath.Join(r.Root, ".git") && r.CommonGitDir == r.GitDir && r.Format == line.Tip().Format() && line.all.confirmedLocal(ctx, r.Root)
}
