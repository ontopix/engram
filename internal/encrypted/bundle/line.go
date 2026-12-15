package bundle

import (
	"context"
	"maps"
	"path/filepath"
	"slices"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
)

// Line owns the immutable raw bytes of one audited line. It can project
// individual snapshots on demand, without holding the historical trees.
type Line struct {
	all objects
	ids []gitraw.OID
}

// CheckedLine accepts either a verified publication or the local batch
// re-read during recovery. The latter is validated from genesis.
func CheckedLine(ctx context.Context, source gitraw.Reader, tip gitraw.OID) (*Line, error) {
	all, ids, err := InspectLine(ctx, source, tip, ScopedLimits())
	if err != nil {
		return nil, err
	}
	return &Line{all, ids}, nil
}

func (line *Line) Tip() gitraw.OID             { return line.ids[len(line.ids)-1] }
func (line *Line) Contains(id gitraw.OID) bool { return slices.Contains(line.ids, id) }

// ObjectIDs enumerates the exact closure without copying every historical
// blob into a second heap allocation.
func (line *Line) ObjectIDs() []gitraw.OID {
	ids := make([]gitraw.OID, 0, len(line.all))
	for id := range line.all {
		ids = append(ids, id)
	}
	return ids
}

// Object returns an independent copy of a member of this immutable line.
func (line *Line) Object(id gitraw.OID) gitraw.Object {
	obj := line.all[id]
	obj.Data = slices.Clone(obj.Data)
	return obj
}

// Objects returns an independent copy for collision checks and import.
func (line *Line) Objects() map[gitraw.OID]gitraw.Object {
	copy := make(objects, len(line.all))
	for id, obj := range line.all {
		obj.Data = slices.Clone(obj.Data)
		copy[id] = obj
	}
	return copy
}

// Commits returns only the ancestry metadata. It deliberately omits
// snapshot evidence, which is held by the line rather than a raw audit.
func (line *Line) Commits() ([]gitraw.AuditedCommit, error) {
	out := make([]gitraw.AuditedCommit, 0, len(line.ids))
	for _, id := range line.ids {
		c, err := gitraw.ParseCommit(id.Format(), line.all[id].Data)
		if err != nil {
			return nil, ErrHistory
		}
		out = append(out, gitraw.AuditedCommit{ID: id, Commit: c})
	}
	return out, nil
}

func (line *Line) Snapshot(ctx context.Context, id gitraw.OID) (*checker.Snapshot, error) {
	l := ScopedLimits()
	src, _, err := gitraw.SnapshotSource(ctx, &projectionReader{line.all, l.Reads + 1, l.SnapshotBytes + l.ObjectBytes}, id)
	if err != nil {
		return nil, err
	}
	result, err := checker.CheckSource(src)
	if err != nil || result.Validation.Status != checker.StatusComplete || result.Validation.HasErrors() {
		return nil, ErrHistory
	}
	return result, nil
}

// Branch finds the actual common commit using bounded local reads.
// Only the exact shared closure may reuse validation. A divergent suffix
// is independently validated starting at its own parent in that closure.
func (line *Line) Branch(ctx context.Context, repo *gitraw.Repository, tip gitraw.OID) (*Line, error) {
	l := ScopedLimits()
	if repo == nil || !tip.Valid() || tip.Format() != repo.Format || repo.Format != line.Tip().Format() {
		return nil, ErrInvalid
	}
	index := make(map[gitraw.OID]int, len(line.ids))
	for i, id := range line.ids {
		index[id] = i
	}
	var common gitraw.OID
	err := repo.WithBatch(ctx, func(reader gitraw.Reader) error {
		batch, ok := reader.(*gitraw.BatchReader)
		if !ok {
			return ErrCapability
		}
		id := tip
		left := l.ExpandedBytes
		for range commitCapacity(ctx, l) {
			if _, ok := index[id]; ok {
				common = id
				return nil
			}
			obj, err := readVerified(ctx, batch, id, min(l.ObjectBytes, left))
			if err != nil || obj.Type != gitraw.TypeCommit {
				return ErrHistory
			}
			left -= int64(len(obj.Data))
			c, err := gitraw.ParseCommit(repo.Format, obj.Data)
			if err != nil || len(c.Parents) > 1 {
				return ErrHistory
			}
			if len(c.Parents) == 0 {
				return nil
			}
			id = c.Parents[0]
		}
		return ErrLimit
	})
	if err != nil {
		return nil, err
	}
	var prefix objects
	if common.Valid() {
		prefix, err = line.all.closure(ctx, common)
		if err != nil {
			return nil, err
		}
		if common == tip {
			if err = prefix.checkLocal(ctx, repo); err != nil {
				return nil, err
			}
			return &Line{prefix, line.ids[:index[common]+1]}, nil
		}
	}
	all, _, err := streamAudit(ctx, database(repo.Root), Range{Base: common, Tip: tip}, l, prefix, true)
	if err != nil {
		return nil, err
	}
	ids, err := all.line(ctx, tip, gitraw.OID{}, commitCapacity(ctx, l))
	if err != nil {
		return nil, err
	}
	return &Line{all, ids}, nil
}

func (line *Line) CheckLocal(ctx context.Context, repo *gitraw.Repository) error {
	return line.all.checkLocal(ctx, repo)
}

func (all objects) checkLocal(ctx context.Context, repo *gitraw.Repository) error {
	if repo != nil && repo.GitDir == filepath.Join(repo.Root, ".git") && repo.CommonGitDir == repo.GitDir && all.confirmedLocal(ctx, repo.Root) {
		return nil
	}
	return repo.WithBatch(ctx, func(reader gitraw.Reader) error {
		batch, ok := reader.(*gitraw.BatchReader)
		if !ok {
			return ErrCapability
		}
		return all.checkBatch(ctx, batch)
	})
}

func (all objects) checkBatch(ctx context.Context, batch *gitraw.BatchReader) error {
	err := batch.ReadGroup(ctx, slices.Collect(maps.Keys(all)), func(id gitraw.OID) int64 { return int64(len(all[id].Data)) },
		func(id gitraw.OID, obj gitraw.Object, missing bool) error {
			if missing || !same(obj, all[id]) {
				return ErrHistory
			}
			return nil
		})
	if err != nil {
		return failure(ctx, ErrHistory)
	}
	return nil
}

// CheckLocal establishes equality for an otherwise no-op publication.
func (v *Verified) CheckLocal(ctx context.Context, root string) error {
	if v == nil || v.operation == "" {
		return ErrInvalid
	}
	store, err := accepted(ctx, root, v.span.Tip)
	if err != nil {
		return err
	}
	return v.objects.checkLocal(ctx, store.Repository())
}
