package bundle

import (
	"bytes"
	"context"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

// PendingRange counts accepted descendants of a previously authenticated
// checkpoint. No Git revision selectors, replacement refs or network access
// are involved. A divergent branch cannot be represented as an empty queue.
func (v *Verified) PendingRange(ctx context.Context, root string, tip gitraw.OID, keys map[string][]byte) (int, bool, error) {
	if v == nil || !v.span.Tip.Valid() || v.operation == "" || !tip.Valid() ||
		v.span.Format() != tip.Format() || len(v.objects) == 0 || len(keys) == 0 {
		return 0, false, ErrInvalid
	}
	if v.span.Tip == tip {
		return 0, false, nil
	}
	l := ScopedLimits()
	all, err := databaseGraph(ctx, database(root), tip, v.objects, l, false)
	if err != nil {
		return 0, false, err
	}
	line, err := all.line(ctx, tip, v.span.Tip, commitCapacity(ctx, l))
	if err != nil {
		return 0, false, err
	}
	changed := false
	err = all.validateEach(ctx, line, true, l, func(tree *snapshot.Tree) {
		if !matchesDeclarations(tree, keys) {
			changed = true
		}
	})
	if err != nil {
		return 0, false, err
	}
	return len(line) - 1, changed, nil
}

// UnchangedKeys checks every snapshot in an already verified increment.
// A change followed by a revert still requires manual review.
func (v *Verified) UnchangedKeys(ctx context.Context, keys map[string][]byte) bool {
	return v.DataCommits(ctx, keys) > 0
}

// DataCommits counts transitions in this increment only. A non-positive
// result cannot certify a data-only range, even if the last tree matches.
func (v *Verified) DataCommits(ctx context.Context, keys map[string][]byte) int {
	if v == nil || !v.span.Base.Valid() || !v.span.Tip.Valid() || len(keys) == 0 {
		return 0
	}
	l := ScopedLimits()
	line, err := v.objects.line(ctx, v.span.Tip, v.span.Base, commitCapacity(ctx, l))
	if err != nil || len(line) < 2 {
		return 0
	}
	for _, id := range line {
		reader := &projectionReader{v.objects, l.Reads + 1, l.SnapshotBytes + l.ObjectBytes}
		src, _, err := gitraw.SnapshotSource(ctx, reader, id)
		if err != nil {
			return 0
		}
		tree, err := snapshot.Load(src)
		if err != nil || len(tree.Issues) > 0 || !matchesDeclarations(tree, keys) {
			return 0
		}
	}
	if ctx.Err() != nil {
		return 0
	}
	return len(line) - 1
}

// IncludesBase requires an exact verified Git prefix and its operation
// inventory in this channel, including when a replacement clone is newer.
func (v *Verified) IncludesBase(ctx context.Context, base *Verified) bool {
	if v == nil || base == nil || v.operation == "" || base.operation == "" ||
		v.source.Channel != base.source.Channel || !base.span.Tip.Valid() ||
		!v.operations[base.operation] || !base.operations[base.operation] {
		return false
	}
	if _, err := v.objects.line(ctx, v.span.Tip, base.span.Tip, commitCapacity(ctx, ScopedLimits())); err != nil {
		return false
	}
	for op := range base.operations {
		if !v.operations[op] {
			return false
		}
	}
	for id, expected := range base.objects {
		if actual, ok := v.objects[id]; !ok || !same(actual, expected) {
			return false
		}
	}
	return ctx.Err() == nil
}

func matchesDeclarations(tree *snapshot.Tree, keys map[string][]byte) bool {
	n := 0
	for p, f := range tree.Files {
		if f.Role != snapshot.RolePubkey {
			continue
		}
		if want, ok := keys[p]; !ok || !bytes.Equal(f.Data, want) {
			return false
		}
		n++
	}
	return n == len(keys)
}
