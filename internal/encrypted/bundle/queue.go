package bundle

import (
	"bytes"
	"context"
	"errors"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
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
	_, line, changed, err := v.dataRange(ctx, root, tip, keys, false)
	if err != nil {
		return 0, false, err
	}
	return len(line) - 1, changed, nil
}

func (v *Verified) dataRange(ctx context.Context, root string, tip gitraw.OID, keys map[string][]byte, compare bool) (objects, []gitraw.OID, bool, error) {
	l := ScopedLimits()
	all, err := databaseGraph(ctx, database(root), tip, v.objects, l, compare)
	if err != nil {
		return nil, nil, false, err
	}
	line, err := all.line(ctx, tip, v.span.Tip, commitCapacity(ctx, l))
	if err != nil {
		return nil, nil, false, err
	}
	changed := false
	err = all.validateEach(ctx, line, true, l, func(tree *snapshot.Tree) {
		if !matchesDeclarations(tree, keys) {
			changed = true
		}
	})
	return all, line, changed, err
}

// ErrDeclarations identifies a queue requiring a separate key decision.
const ErrDeclarations Error = "bundle: queue includes declaration changes"

// DataQueue is a read-only plan over the entire accepted, data-only suffix.
// Its lifetime is that of the caller's checkout lease and history storage.
// No partial plan exists if a later commit or the current checkout is bad.
type DataQueue struct {
	codec       Codec
	store       *managedread.Store
	all, prefix objects
	line        []gitraw.OID // starts with the verified base
}

func (c Codec) PlanData(ctx context.Context, root string, previous *Verified, tip gitraw.OID, keys map[string][]byte) (*DataQueue, error) {
	if c.Limits != ScopedLimits() || previous == nil || !previous.span.Tip.Valid() || previous.operation == "" ||
		len(previous.objects) == 0 || !tip.Valid() || previous.span.Format() != tip.Format() || tip == previous.span.Tip || len(keys) == 0 {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	store, err := accepted(ctx, root, tip)
	if err != nil {
		return nil, err
	}
	all, line, changed, err := previous.dataRange(ctx, store.Repository().Root, tip, keys, true)
	if err != nil {
		return nil, err
	}
	if changed {
		return nil, ErrDeclarations
	}
	return &DataQueue{c, store, all, previous.objects, line}, nil
}

func (q *DataQueue) Count() int { return len(q.line) - 1 }

// Next seals no bytes. It builds and round-trips the next contiguous
// Git bundle. Only a size limit permits trying a shorter range. Never cut
// a commit, retry an authentication failure or change the checkout ref.
func (q *DataQueue) Next(ctx context.Context, start int) (*Verified, int, error) {
	if q == nil || start < 0 || start >= q.Count() {
		return nil, 0, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, q.codec.Limits.Timeout)
	defer cancel()
	prefix := q.prefix
	if start > 0 {
		var err error
		prefix, err = q.all.closure(ctx, q.line[start])
		if err != nil {
			return nil, 0, err
		}
	}
	head := q.line[q.Count()]
	for end := q.Count(); ; end = start + (end-start)/2 {
		all := q.all
		if end < q.Count() {
			var err error
			all, err = q.all.closure(ctx, q.line[end])
			if err != nil {
				return nil, 0, err
			}
		}
		span := Range{Base: q.line[start], Tip: q.line[end]}
		v, err := q.codec.assemble(ctx, q.store, head, span, all, prefix)
		// Leave room for the private frame, one hybrid age recipient
		// and authenticated chunks. The actual encoder enforces the limit.
		if err == nil && end-start > 1 && v.span.Length > q.codec.Limits.PackageBytes-(32<<10) {
			err = ErrLimit
		}
		if err == nil {
			return v, end, nil
		}
		if !errors.Is(err, ErrLimit) || end-start == 1 || ctx.Err() != nil {
			return nil, 0, err
		}
	}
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
