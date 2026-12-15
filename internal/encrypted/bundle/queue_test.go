package bundle

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestPendingRange(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			c, f := codec(t), setup(t, format)
			c.Limits = ScopedLimits()
			root, child := ".engram/pubkeys/alice.pub", "topics/.engram/pubkeys/bob.pub"
			keys := make(map[string][]byte)
			for _, p := range []string{root, child} {
				raw, err := os.ReadFile(filepath.Join("..", "..", "snapshot", "testdata", filepath.Base(p)))
				check(t, err)
				keys[p] = raw
				check(t, os.MkdirAll(filepath.Join(f.root, filepath.Dir(p)), 0700))
				f.write(t, p, raw)
			}
			old := f.head(t)
			base := f.commit(t, "seed declarations")
			x, err := c.Export(ctx, f.root, gitraw.OID{}, base)
			check(t, err)
			one := roundTrip(t, c, x, nil)
			if _, _, err = one.PendingRange(ctx, f.root, old, keys); err == nil {
				t.Fatal("rewind admitted")
			}
			n, changed, err := one.PendingRange(ctx, f.root, base, keys)
			if err != nil || n != 0 || changed {
				t.Fatal("empty", err)
			}
			first := f.advance(t)
			f.write(t, "more.bin", []byte("synthetic"))
			tip := f.commit(t, "more")
			n, changed, err = one.PendingRange(ctx, f.root, tip, keys)
			if err != nil || n != 2 || changed {
				t.Fatal("ordinary suffix", n, changed, err)
			}
			outgoing, err := c.ExportAfter(ctx, f.root, one, tip)
			check(t, err)
			if !outgoing.UnchangedKeys(ctx, keys) {
				t.Fatal("ordinary data blocked")
			}
			check(t, os.Remove(filepath.Join(f.root, child)))
			f.commit(t, "withdraw child")
			f.write(t, child, keys[child])
			tip = f.commit(t, "restore child")
			n, changed, err = one.PendingRange(ctx, f.root, tip, keys)
			if err != nil || n != 4 || !changed {
				t.Fatal("transient change missed", n, changed, err)
			}
			outgoing, err = c.ExportAfter(ctx, f.root, one, tip)
			check(t, err)
			if outgoing.UnchangedKeys(ctx, keys) {
				t.Fatal("late check missed withdrawal")
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if _, _, err = one.PendingRange(canceled, f.root, first, keys); err == nil {
				t.Fatal("ignored cancellation")
			}
			check(t, os.Remove(filepath.Join(f.root, ".git", "objects", first.String()[:2], first.String()[2:])))
			if _, _, err = one.PendingRange(ctx, f.root, tip, keys); err == nil {
				t.Fatal("missing commit admitted")
			}
		})
	}
}
