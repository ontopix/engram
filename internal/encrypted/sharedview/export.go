//go:build darwin && arm64 && !ios && ed25519lab

package sharedview

import (
	"context"
	"os"
	"path/filepath"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/fsatomic"
	"github.com/ontopix/engram/internal/treeimage"
)

// Reuse E4's physical parent check (local, canonical, owned, private,
// outside Git). Also exclude the controller journal and checkout target.
// The host reserves the parent and excludes all other private stores,
// extended permissions and concurrent writers until this call returns.
func (v View) target(path string) (destination, error) {
	if v.tree == nil {
		return destination{}, ErrData
	}
	id, err := checkout.DestinationID(path)
	if err != nil || id == v.controller.journal.Pin.Checkout {
		return destination{}, ErrExport
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return destination{}, ErrExport
	}
	log, err := os.Lstat(v.controller.journal.Dir)
	if err != nil {
		return destination{}, ErrState
	}
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || os.SameFile(info, log) {
			return destination{}, ErrExport
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	return destination{path, id}, nil
}

// Export is the sole plaintext filesystem release. Prepare private,
// non-executable files in an isolated sibling, recheck authority and the
// exact destination, then publish the whole tree once without replacement.
// The host must inspect abandoned private staging after a crash.
func (v View) Export(ctx context.Context, path string) (err error) {
	target, err := v.target(path)
	if err != nil {
		return err
	}
	first, _, err := v.check(ctx, Export, target)
	if err != nil {
		return err
	}
	image, err := treeimage.FromSnapshot(v.tree, nil)
	if err != nil {
		return ErrData
	}
	for name, entry := range image {
		if entry.Kind == treeimage.Regular {
			entry.Mode = 0600
			image[name] = entry
		}
	}
	parent := filepath.Dir(path)
	root, err := os.OpenRoot(parent)
	if err != nil {
		return ErrExport
	}
	defer root.Close()
	if actual, e := v.target(path); e != nil || actual != target {
		return ErrExport
	}
	stage, err := os.MkdirTemp(parent, ".engram-e7-")
	if err != nil {
		return ErrExport
	}
	defer func() {
		if root.RemoveAll(filepath.Base(stage)) != nil {
			err = ErrCleanup
		}
	}()
	prepared := filepath.Join(stage, "snapshot")
	if treeimage.Materialize(prepared, image, false) != nil {
		return ErrExport
	}
	last, _, err := v.check(ctx, Export, target)
	if err != nil {
		return err
	}
	if actual, e := v.target(path); e != nil || actual != target {
		return ErrExport
	}
	actual, err := treeimage.Capture(prepared, false)
	if err != nil || !treeimage.Equal(image, actual) {
		return ErrExport
	}
	for _, entry := range actual {
		if entry.Mode.Perm()&0077 != 0 || entry.Kind == treeimage.Regular && entry.Mode.Perm() != 0600 {
			return ErrExport
		}
	}
	current, err := v.controller.load(ctx)
	if err != nil || current.Generation != v.report.Generation {
		return ErrState
	}
	now, err := v.controller.journal.Now(ctx)
	if err != nil || now < current.TimeFloor || now >= min(first.Expires, last.Expires, current.Observed.PolicyExpires) {
		return ErrTime
	}
	if ctx.Err() != nil {
		return ErrExport
	}
	moved, err := fsatomic.RenameNoReplace(prepared, path)
	if err != nil || !moved {
		return ErrExport
	}
	return nil
}
