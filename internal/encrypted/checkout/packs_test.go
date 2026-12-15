//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package checkout

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestScopedPacks(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			f := example(t, format, true)
			v := f.received
			dst := filepath.Join(privateDir(t), "review")
			p, err := StageScoped(ctx, v, v.Range(), dst, branch)
			check(t, err)
			check(t, p.Install(ctx))
			check(t, VerifyInstalled(ctx, dst, branch, v.Range(), p.Receipt()))
			files, err := filepath.Glob(filepath.Join(dst, ".git/objects/pack/*.pack"))
			check(t, err)
			loose, err := filepath.Glob(filepath.Join(dst, ".git/objects/??/*"))
			check(t, err)
			if len(files) != 1 || len(loose) != 0 {
				t.Fatal("unexpected object layout")
			}
			if !bytes.Equal(git(t, dst, "rev-list", "--objects", "HEAD"), git(t, f.root, "rev-list", "--objects", "HEAD")) {
				t.Fatal("different closure")
			}
			git(t, dst, "fsck", "--strict", "--full")
			missing(t, f.marker)
			// A replacement or change to the pack invalidates the receipt.
			check(t, os.Chmod(files[0], 0600))
			check(t, os.Truncate(files[0], 10))
			if VerifyInstalled(ctx, dst, branch, v.Range(), p.Receipt()) == nil {
				t.Fatal("altered pack accepted")
			}
			other := filepath.Join(privateDir(t), "second")
			prepared, err := StageScoped(ctx, v, v.Range(), other, branch)
			check(t, err)
			indexes, err := filepath.Glob(filepath.Join(prepared.state.path(), ".git/objects/pack/*.idx"))
			check(t, err)
			if len(indexes) != 1 {
				t.Fatal("missing index")
			}
			check(t, os.Chmod(indexes[0], 0600))
			check(t, os.Truncate(indexes[0], 0))
			if prepared.Install(ctx) == nil {
				t.Fatal("modified index installed")
			}
			missing(t, other)
			_ = prepared.Abort(ctx)
		})
	}
}

func TestScopedPlanRetainsLimits(t *testing.T) {
	ctx := t.Context()
	f := example(t, gitraw.SHA1, false)
	v := f.received
	l := bundle.ScopedLimits()
	p, err := inventoryLayout(ctx, v, v.Range(), l, true)
	check(t, err)
	loose, err := inventory(ctx, v, v.Range(), l)
	check(t, err)
	if p.reserve >= loose.reserve || len(p.entries) >= len(loose.entries) {
		t.Fatal("still accounting one file per object")
	}
	l.DiskBytes = p.reserve - 1
	if _, err := inventoryLayout(ctx, v, v.Range(), l, true); err != ErrLimit {
		t.Fatal("disk limit", err)
	}
	l = bundle.ScopedLimits()
	l.Objects = len(p.objects) - 1
	l.Commits = min(l.Commits, l.Objects)
	if _, err := inventoryLayout(ctx, v, v.Range(), l, true); err != ErrLimit {
		t.Fatal("object limit", err)
	}
}
