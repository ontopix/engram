package outergit

import (
	"context"
	"os"
	"path/filepath"
)

const ErrScratch Failure = "outer Git private workspace unavailable"

type scratchKey struct{}

type workspace struct {
	path string
	info os.FileInfo
}

// WithScratch binds both directions of an operation to a fresh directory
// created by the controller under its locked private home. The controller
// retains ownership and must keep it in place until the operation ends.
func WithScratch(ctx context.Context, path string) (context.Context, error) {
	info, err := privateRoot(path)
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, scratchKey{}, workspace{path, info}), nil
}

func privateRoot(path string) (os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrScratch
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || physical != path {
		return nil, ErrScratch
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, ErrScratch
	}
	return info, nil
}

// NewScratchDir creates one independent Git database. Standalone callers
// without a controller retain their existing temporary directory policy.
// Never fall back if an explicitly bound workspace changes or disappears.
func NewScratchDir(ctx context.Context, standaloneRoot string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root := standaloneRoot
	if w, ok := ctx.Value(scratchKey{}).(workspace); ok {
		info, err := privateRoot(w.path)
		if err != nil || !os.SameFile(w.info, info) {
			return "", ErrScratch
		}
		root = w.path
	}
	dir, err := os.MkdirTemp(root, "engram-outer-")
	if err != nil {
		return "", ErrScratch
	}
	return dir, nil
}
