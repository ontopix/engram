package bundle

import (
	"context"
	"errors"
	"slices"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

// Collect the exact closure once. Prefix must either be empty or the
// immutable closure of a previously verified data tip in this channel.
// A tree shared by arbitrarily many commits occupies one slot.
func collect(ctx context.Context, source gitraw.Reader, tip gitraw.OID, prefix objects, l Limits) (objects, error) {
	all := make(objects, len(prefix))
	left := l.ExpandedBytes
	commits := l.Commits
	charge := func(obj gitraw.Object) error {
		n := int64(len(obj.Data))
		if obj.Type == gitraw.TypeCommit {
			commits--
		}
		left -= n
		if len(all) >= l.Objects || n > l.ObjectBytes || left < 0 || commits < 0 {
			return ErrLimit
		}
		all[obj.OID] = obj
		return nil
	}
	for _, obj := range prefix {
		if err := charge(obj); err != nil {
			return nil, err
		}
	}
	// Schedule each ID at most once, even in a malicious repeated subtree.
	queued := map[gitraw.OID]bool{tip: true}
	stack := []gitraw.OID{tip}
	enqueue := func(id gitraw.OID) error {
		if _, ok := prefix[id]; ok || queued[id] {
			return nil
		}
		if len(queued) >= l.Objects-len(prefix) {
			return ErrLimit
		}
		queued[id] = true
		stack = append(stack, id)
		return nil
	}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return nil, failure(ctx, ErrCanceled)
		}
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		var obj gitraw.Object
		var err error
		if batch, ok := source.(*gitraw.BatchReader); ok {
			obj, err = readVerified(ctx, batch, id, min(l.ObjectBytes, left))
		} else {
			obj, err = source.ReadObject(ctx, id)
		}
		if err != nil {
			return nil, err
		}
		if obj.OID != id {
			return nil, ErrHistory
		}
		if err := charge(obj); err != nil {
			return nil, err
		}
		switch obj.Type {
		case gitraw.TypeCommit:
			c, err := gitraw.ParseCommit(tip.Format(), obj.Data)
			if err != nil || len(c.Parents) > 1 {
				return nil, ErrHistory
			}
			if err := enqueue(c.Tree); err != nil {
				return nil, err
			}
			for _, p := range c.Parents {
				if err := enqueue(p); err != nil {
					return nil, err
				}
			}
		case gitraw.TypeTree:
			entries, err := gitraw.ParseTree(tip.Format(), obj.Data)
			if err != nil {
				return nil, ErrHistory
			}
			for _, e := range entries {
				if !e.Mode.IsDirectory() && !e.Mode.IsRegular() {
					return nil, ErrHistory
				}
				if err := enqueue(e.OID); err != nil {
					return nil, err
				}
			}
		case gitraw.TypeBlob:
		default:
			return nil, ErrHistory
		}
	}
	return all, nil
}

// Repeated references count on every path. Reset these counters only
// after finishing the previous projection, never at a subtree boundary.
type projectionReader struct {
	all   objects
	reads int
	bytes int64
}

func (r *projectionReader) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if ctx.Err() != nil {
		return gitraw.Object{}, failure(ctx, ErrCanceled)
	}
	obj, ok := r.all[id]
	if !ok {
		return gitraw.Object{}, ErrHistory
	}
	r.reads--
	r.bytes -= int64(len(obj.Data))
	if r.bytes < 0 || r.reads < 0 {
		return gitraw.Object{}, ErrLimit
	}
	return obj, nil
}

func (all objects) line(ctx context.Context, tip, stop gitraw.OID, limit int) ([]gitraw.OID, error) {
	var ids []gitraw.OID
	for {
		if ctx.Err() != nil {
			return nil, failure(ctx, ErrCanceled)
		}
		if len(ids) >= limit {
			return nil, ErrLimit
		}
		obj, ok := all[tip]
		if !ok || obj.Type != gitraw.TypeCommit {
			return nil, ErrHistory
		}
		ids = append(ids, tip)
		if tip == stop {
			break
		}
		c, err := gitraw.ParseCommit(tip.Format(), obj.Data)
		if err != nil || len(c.Parents) > 1 {
			return nil, ErrHistory
		}
		if len(c.Parents) == 0 {
			if stop.Valid() {
				return nil, ErrHistory
			}
			break
		}
		tip = c.Parents[0]
	}
	slices.Reverse(ids)
	return ids, nil
}

// Only the preceding snapshot and its successor are live. Reconstruct
// the anchor snapshot for the boundary transition but never treat it as
// an initialization or grant validity to an unchecked prefix.
func (all objects) validate(ctx context.Context, line []gitraw.OID, anchored bool, l Limits) error {
	return all.validateEach(ctx, line, anchored, l, nil)
}

func (all objects) validateEach(ctx context.Context, line []gitraw.OID, anchored bool, l Limits, visit func(*snapshot.Tree)) error {
	var base *checker.Snapshot
	for i, id := range line {
		r := &projectionReader{all, l.Reads, l.SnapshotBytes}
		obj := all[id]
		c, err := gitraw.ParseCommit(id.Format(), obj.Data)
		if err != nil {
			return ErrHistory
		}
		source := gitraw.NewTreeSource(ctx, r, c.Tree)
		candidate, err := checker.CheckSource(source)
		if errors.Is(err, ErrLimit) {
			return ErrLimit
		}
		if err != nil || candidate == nil || len(source.PrunedWithoutCoreFinding()) != 0 ||
			candidate.Validation.Status != checker.StatusComplete || candidate.Validation.HasErrors() {
			return failure(ctx, ErrHistory)
		}
		if !anchored || i > 0 {
			v, _ := checker.CheckTransition(base, candidate, i == 0)
			if v.Status != checker.StatusComplete || v.HasErrors() {
				return ErrHistory
			}
		}
		if visit != nil {
			visit(candidate.Tree)
		}
		base = candidate
	}
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	return nil
}

func databaseGraph(ctx context.Context, db database, tip gitraw.OID, prefix objects, l Limits, compare bool) (objects, error) {
	var all objects
	err := gitraw.WithBatchCommand(ctx, db.command(ctx, "cat-file", "--batch"), tip.Format(), func(batch *gitraw.BatchReader) error {
		if compare {
			for id, expected := range prefix {
				got, err := readVerified(ctx, batch, id, int64(len(expected.Data)))
				if err != nil || !same(got, expected) {
					return failure(ctx, ErrHistory)
				}
			}
		}
		var err error
		all, err = collect(ctx, batch, tip, prefix, l)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrLimit) {
			return nil, ErrLimit
		}
		return nil, failure(ctx, ErrHistory)
	}
	return all, nil
}

func streamAudit(ctx context.Context, db database, span Range, l Limits, prefix objects, compare bool) (objects, objects, error) {
	stop := gitraw.OID{}
	if len(prefix) > 0 {
		if !span.Base.Valid() {
			return nil, nil, ErrHistory
		}
		stop = span.Base
	}
	all, err := databaseGraph(ctx, db, span.Tip, prefix, l, compare)
	if err != nil {
		return nil, nil, err
	}
	line, err := all.line(ctx, span.Tip, stop, l.Commits)
	if err != nil {
		return nil, nil, err
	}
	if span.Base.Valid() && !slices.Contains(line[:len(line)-1], span.Base) {
		return nil, nil, ErrHistory
	}
	if err = all.validate(ctx, line, stop.Valid(), l); err != nil {
		return nil, nil, err
	}
	if !stop.Valid() && span.Base.Valid() {
		prefix, err = all.closure(ctx, span.Base)
	}
	return all, prefix, err
}

// InspectLine re-reads the exact closure for checkout recovery or a
// retained replay. A Verified source already passed transition validation.
// The caller owns the returned object copies.
func InspectLine(ctx context.Context, source gitraw.Reader, tip gitraw.OID, l Limits) (map[gitraw.OID]gitraw.Object, []gitraw.OID, error) {
	if !l.valid() || l.SnapshotBytes == 0 || !tip.Valid() || source == nil {
		return nil, nil, ErrInvalid
	}
	all, err := collect(ctx, source, tip, nil, l)
	if err != nil {
		return nil, nil, err
	}
	line, err := all.line(ctx, tip, gitraw.OID{}, l.Commits)
	if err != nil {
		return nil, nil, err
	}
	if v, ok := source.(*Verified); !ok || v.span.Tip != tip || v.operation == "" {
		if err = all.validate(ctx, line, false, l); err != nil {
			return nil, nil, err
		}
	}
	return all, line, nil
}
