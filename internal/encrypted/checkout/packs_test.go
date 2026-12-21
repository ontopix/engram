//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package checkout

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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

func TestObjectStream(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		a, err := gitraw.ParseOID(format, strings.Repeat("a", format.HexWidth()))
		check(t, err)
		b, err := gitraw.ParseOID(format, strings.Repeat("b", format.HexWidth()))
		check(t, err)
		buf := []byte{0, '\n', 255}
		first := a.String() + " blob 0\n\n"
		second := b.String() + " blob 3\n" + string(buf) + "\n"
		frame := first + second
		checkFrame := func(data string, size int) bool {
			w := objectCheck{ctx: t.Context(), seen: map[gitraw.OID]bool{}, want: map[gitraw.OID]gitraw.Object{
				a: {OID: a, Type: gitraw.TypeBlob}, b: {OID: b, Type: gitraw.TypeBlob, Data: buf},
			}}
			for len(data) > 0 {
				step := min(size, len(data))
				if n, e := w.Write([]byte(data[:step])); e != nil || n != step {
					return false
				}
				data = data[step:]
			}
			return w.complete()
		}
		for n := 1; n <= len(frame); n++ {
			if !checkFrame(frame, n) || !checkFrame(second+first, n) {
				t.Fatal("fragmented frame", n)
			}
			for _, bad := range []string{first, second, frame + first, frame + "a", frame[:len(frame)-1],
				first + first, strings.Replace(frame, "blob 3", "blob 4", 1),
				strings.Replace(frame, "blob 0", "tree 0", 1), frame[:len(frame)-2] + "X\n", strings.Repeat("a", 129)} {
				if checkFrame(bad, n) {
					t.Fatal("invalid inventory", n)
				}
			}
		}
	}
}
