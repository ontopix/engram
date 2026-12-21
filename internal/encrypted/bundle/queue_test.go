package bundle

import (
	"context"
	"maps"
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
			q, err := c.PlanData(ctx, f.root, one, tip, keys)
			check(t, err)
			if q.Count() != 2 {
				t.Fatal("data plan did not cover the whole suffix")
			}
			whole, end, err := q.Next(ctx, 0)
			check(t, err)
			if end != 2 || whole.Range().Tip != tip || whole.Range().Base != base {
				t.Fatal("split a queue that fits")
			}
			// A small framing budget forces the same boundary as a large
			// queue without building a 128 MiB fixture in each unit test.
			q.codec.Limits.PackageBytes = 32 << 10
			left, next, err := q.Next(ctx, 0)
			check(t, err)
			right, last, err := q.Next(ctx, next)
			check(t, err)
			if next != 1 || last != 2 || left.Range().Base != base || left.Range().Tip != first ||
				right.Range().Base != first || right.Range().Tip != tip || f.head(t) != tip {
				t.Fatal("queue boundary or checkout changed")
			}
			review := roundTrip(t, c, right, roundTrip(t, c, left, one))
			if !review.IncludesBase(ctx, one) || len(review.objects) != len(whole.objects) || review.Receipt().Inventory != whole.Receipt().Inventory {
				t.Fatal("partial closure")
			}
			for _, invalid := range []int{-1, q.Count(), q.Count() + 1} {
				if v, n, err := q.Next(ctx, invalid); err != ErrInvalid || v != nil || n != 0 {
					t.Fatal("invalid offset accepted")
				}
			}
			q.codec.Limits.PackageBytes = 1
			if v, n, err := q.Next(ctx, 0); err != ErrLimit || v != nil || n != 0 {
				t.Fatal("split an oversized single commit", err)
			}
			q.codec = c
			outgoing, err := c.ExportAfter(ctx, f.root, one, tip)
			check(t, err)
			two := roundTrip(t, c, outgoing, one)
			if !two.IncludesBase(ctx, one) || !one.IncludesBase(ctx, one) || one.IncludesBase(ctx, two) || two.IncludesBase(ctx, nil) || two.IncludesBase(ctx, outgoing) {
				t.Fatal("bad prefix comparison")
			}
			altered := *one
			altered.source.Channel = "invalid"
			if two.IncludesBase(ctx, &altered) {
				t.Fatal("cross-channel base")
			}
			altered = *one
			altered.operations = maps.Clone(one.operations)
			altered.operations["other"] = true
			if two.IncludesBase(ctx, &altered) {
				t.Fatal("extra operation")
			}
			altered = *one
			altered.objects = maps.Clone(one.objects)
			o := altered.objects[base]
			o.Data = []byte("tamper")
			altered.objects[base] = o
			if two.IncludesBase(ctx, &altered) {
				t.Fatal("modified object")
			}
			if !outgoing.UnchangedKeys(ctx, keys) || outgoing.DataCommits(ctx, keys) != 2 || two.DataCommits(ctx, keys) != 2 {
				t.Fatal("ordinary data blocked")
			}
			check(t, os.Remove(filepath.Join(f.root, child)))
			f.commit(t, "withdraw child")
			f.write(t, child, keys[child])
			tip = f.commit(t, "restore child")
			if v, n, err := q.Next(ctx, 0); err == nil || v != nil || n != 0 {
				t.Fatal("reused a plan after the branch advanced")
			}
			if unsafe, err := c.PlanData(ctx, f.root, one, tip, keys); err != ErrDeclarations || unsafe != nil {
				t.Fatal("transient declaration authorized an earlier prefix", err)
			}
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
