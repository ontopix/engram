package bundle

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestScopedPrefixAndBounds(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			c.Limits = ScopedLimits()
			c.Limits.ObjectBytes = 192 << 10
			c.Limits.SnapshotBytes = 256 << 10
			c.Limits.ExpandedBytes = 256 << 10
			ctx := t.Context()
			base := f.head(t)
			x, err := c.Export(ctx, f.root, gitraw.OID{}, base)
			check(t, err)
			one := roundTrip(t, c, x, nil)
			receipt, err := x.OutgoingReceipt(sourceBinding, one.OperationID(), nil)
			check(t, err)
			if !reflect.DeepEqual(receipt, one.Receipt()) {
				t.Fatal("different sender and reader commitments")
			}
			for _, change := range []func(*Proof){
				func(p *Proof) { p.Rules = "old" },
				func(p *Proof) { p.Source = newBinding },
				func(p *Proof) { p.Inventory = strings.Repeat("a", 64) },
				func(p *Proof) { p.Operations = append(p.Operations, p.Operation) },
				func(p *Proof) { p.Tip = p.Base },
			} {
				bad := receipt
				change(&bad)
				if v, e := c.Resume(ctx, f.root, bad, sourceBinding); e == nil || v != nil {
					t.Fatal("accepted wrong proof")
				}
			}
			f.write(t, "tiny.txt", []byte("only a handful of bytes"))
			tip := f.commit(t, "unchanged large file")
			previous, err := c.Resume(ctx, f.root, receipt, sourceBinding)
			check(t, err)
			increment, err := c.ExportAfter(ctx, f.root, previous, tip)
			check(t, err)
			two := roundTrip(t, c, increment, previous)
			if _, err := increment.OutgoingReceipt(sourceBinding, one.OperationID(), previous); err == nil {
				t.Fatal("duplicate operation")
			}
			proof, err := increment.OutgoingReceipt(sourceBinding, two.OperationID(), previous)
			check(t, err)
			if !reflect.DeepEqual(proof, two.Receipt()) {
				t.Fatal("lost prior operations")
			}
			// Both snapshots use the file. Only a single unique copy is charged.
			_, err = c.Export(ctx, f.root, gitraw.OID{}, tip)
			check(t, err)
			// Two references in the SAME snapshot still exhaust the bound.
			f.write(t, "copy.bin", bytes.Repeat([]byte{0, 1, 2, 3, 0xff}, 32768))
			next := f.commit(t, "same object twice")
			if v, err := c.ExportAfter(ctx, f.root, two, next); v != nil || err != ErrLimit {
				t.Fatalf("expansion within a snapshot: %v", err)
			}
			id := base.String()
			check(t, os.Remove(filepath.Join(f.root, ".git", "objects", id[:2], id[2:])))
			if v, err := c.Resume(ctx, f.root, proof, sourceBinding); err == nil || v != nil {
				t.Fatal("accepted missing historical commit")
			}
			clean(t, c)
		})
	}
}

func TestScopedPrefixChecksIntermediateTransitions(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	c.Limits = ScopedLimits()
	ctx := t.Context()
	base := f.head(t)
	first, err := c.Export(ctx, f.root, gitraw.OID{}, base)
	check(t, err)
	prior := roundTrip(t, c, first, nil)
	f.git(t, nil, "rm", "-q", "README.md")
	f.commit(t, "invalid intermediate state")
	f.git(t, nil, "checkout", base.String(), "--", "README.md")
	tip := f.commit(t, "restore original")
	if v, err := c.ExportAfter(ctx, f.root, prior, tip); err != ErrHistory || v != nil {
		t.Fatal("invalid transition after checkpoint", err)
	}
	if v, err := c.Verify(ctx, f.native(t, c, base, secondOp), prior, nil); err != ErrHistory || v != nil {
		t.Fatal("received invalid intermediate", err)
	}
	if v, err := c.Export(ctx, f.root, gitraw.OID{}, tip); err != ErrHistory || v != nil {
		t.Fatal("invalid cold load", err)
	}
	clean(t, c)
}

func TestScopedThinPackAndClosure(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			c.Limits = ScopedLimits()
			ctx := t.Context()
			base := f.head(t)
			one, err := c.Verify(ctx, f.native(t, c, gitraw.OID{}, firstOp), nil, nil)
			check(t, err)
			f.advance(t)
			two, err := c.Verify(ctx, f.native(t, c, base, secondOp), one, nil)
			check(t, err)
			check(t, two.CheckLocal(ctx, f.root))
			f.compare(t, two)
			clean(t, c)
			id := base.String()
			check(t, os.Remove(filepath.Join(f.root, ".git", "objects", id[:2], id[2:])))
			if err := two.CheckLocal(ctx, f.root); err == nil {
				t.Fatal("no-op accepted partial local history")
			}
		})
	}
}
