package bundle

import (
	"bytes"
	"context"
	"errors"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

type objects map[gitraw.OID]gitraw.Object

// Capture only reads made by the raw auditor, including historical trees,
// modes and assets. Account for repeated tree and blob projections too.
type capture struct {
	batch     *gitraw.BatchReader
	seen      objects
	remaining Limits
}

func (c *capture) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if ctx.Err() != nil || c.remaining.Reads == 0 {
		return gitraw.Object{}, failure(ctx, ErrLimit)
	}
	c.remaining.Reads--
	obj, ok := c.seen[id]
	if !ok {
		if len(c.seen) >= c.remaining.Objects {
			return gitraw.Object{}, ErrLimit
		}
		var err error
		obj, err = readVerified(ctx, c.batch, id, min(c.remaining.ObjectBytes, c.remaining.ExpandedBytes))
		if err != nil {
			return gitraw.Object{}, err
		}
		c.seen[id] = obj
	}
	if obj.Type == gitraw.TypeCommit {
		if c.remaining.Commits == 0 {
			return gitraw.Object{}, ErrLimit
		}
		c.remaining.Commits--
	}
	c.remaining.ExpandedBytes -= int64(len(obj.Data))
	if c.remaining.ExpandedBytes < 0 {
		return gitraw.Object{}, ErrLimit
	}
	return obj, nil
}

// Rewalk the raw edges independently of Git's revision walker. A projected
// snapshot alone cannot prove which raw objects a pack is allowed to carry.
func (all objects) closure(ctx context.Context, tip gitraw.OID) (objects, error) {
	out := make(objects)
	stack := []gitraw.OID{tip}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return nil, failure(ctx, ErrCanceled)
		}
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, ok := out[id]; ok {
			continue
		}
		obj, ok := all[id]
		if !ok {
			return nil, ErrHistory
		}
		out[id] = obj
		switch obj.Type {
		case gitraw.TypeCommit:
			commit, err := gitraw.ParseCommit(id.Format(), obj.Data)
			if err != nil || len(commit.Parents) > 1 {
				return nil, ErrHistory
			}
			stack = append(stack, commit.Tree)
			stack = append(stack, commit.Parents...)
		case gitraw.TypeTree:
			entries, err := gitraw.ParseTree(id.Format(), obj.Data)
			if err != nil {
				return nil, ErrHistory
			}
			for _, entry := range entries {
				stack = append(stack, entry.OID)
			}
		case gitraw.TypeBlob:
		default:
			return nil, ErrHistory
		}
	}
	return out, nil
}

func audit(ctx context.Context, db database, span Range, l Limits) (objects, objects, error) {
	if l.SnapshotBytes > 0 {
		return streamAudit(ctx, db, span, l, nil, false)
	}
	seen := make(objects)
	var raw *gitraw.Audit
	cmd := db.command(ctx, "cat-file", "--batch")
	err := gitraw.WithBatchCommand(ctx, cmd, span.Format(), func(batch *gitraw.BatchReader) error {
		reader := &capture{batch: batch, seen: seen, remaining: l}
		var err error
		raw, err = gitraw.AuditLineage(ctx, reader, span.Tip)
		return err
	})
	var kind Error
	if errors.As(err, &kind) {
		return nil, nil, failure(ctx, kind)
	}
	if err != nil || !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) == 0 {
		return nil, nil, failure(ctx, ErrHistory)
	}
	result, err := managedread.ValidateLineage(ctx, raw)
	if err != nil || result.Validation.Status != checker.StatusComplete || result.Validation.HasErrors() ||
		len(result.Audits) != len(raw.Commits) || len(result.Snapshots) != len(raw.Commits) {
		return nil, nil, failure(ctx, ErrHistory)
	}
	found := span.Base == (gitraw.OID{})
	for i, commit := range raw.Commits {
		a := result.Audits[i]
		if a.Candidate != commit.ID.String() || a.Validation.Status != checker.StatusComplete || a.Validation.HasErrors() {
			return nil, nil, ErrHistory
		}
		if commit.ID == span.Base && i < len(raw.Commits)-1 {
			found = true
		}
	}
	if !found || result.Tip != span.Tip.String() {
		return nil, nil, ErrHistory
	}
	all, err := seen.closure(ctx, span.Tip)
	if err != nil || len(all) != len(seen) {
		return nil, nil, failure(ctx, ErrHistory)
	}
	var prefix objects
	if span.Base.Valid() {
		prefix, err = all.closure(ctx, span.Base)
	}
	return all, prefix, err
}

func same(a, b gitraw.Object) bool {
	return a.OID == b.OID && a.Type == b.Type && bytes.Equal(a.Data, b.Data)
}

// The local store is a comparison oracle only. It never supplies missing
// pack objects or delta bases. Absence must be an explicit Git miss.
func (all objects) compare(ctx context.Context, local gitraw.Reader) error {
	if local == nil {
		return nil
	}
	for id, obj := range all {
		other, err := local.ReadObject(ctx, id)
		if errors.Is(err, gitraw.ErrMissingObject) {
			continue
		}
		if err != nil || ctx.Err() != nil {
			return failure(ctx, ErrCapability)
		}
		if !same(obj, other) {
			return ErrHistory
		}
	}
	return nil
}
