package gitraw

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/ontopix/engram/internal/snapshot"
)

type Finding struct {
	Code    string
	Path    string
	Commits []OID
	Detail  []string
}

type AuditedCommit struct {
	ID       OID
	Commit   *Commit
	Snapshot *snapshot.Tree
}

type Audit struct {
	Tip      OID
	Commits  []AuditedCommit // Root to tip for every commit actually inspected.
	Findings []Finding
	Complete bool
}

// SnapshotSource returns a lazy snapshot.Source for a well-formed commit.
func (r *Repository) SnapshotSource(ctx context.Context, id OID) (snapshot.Source, *Commit, error) {
	return SnapshotSource(ctx, r, id)
}

// SnapshotSource builds a lazy projection whose lifetime is bounded by
// reader. With a batch reader, finish the entire projection inside use.
func SnapshotSource(ctx context.Context, r Reader, id OID) (snapshot.Source, *Commit, error) {
	object, err := r.ReadObject(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if object.Type != TypeCommit {
		return nil, nil, wrongType("read-commit", id, object.Type, TypeCommit)
	}
	commit, err := ParseCommit(id.Format(), object.Data)
	if err != nil {
		return nil, nil, err
	}
	return NewTreeSource(ctx, r, commit.Tree), commit, nil
}

func (r *Repository) Audit(ctx context.Context) (*Audit, error) {
	if r == nil || r.Head == nil {
		return nil, &Error{Kind: FailureRepository, Op: "audit", Detail: "accepted ref does not contain a commit"}
	}
	return AuditLineage(ctx, r, *r.Head)
}

// FindLinearCommit resolves target by walking commit objects from the accepted
// tip. It stops as soon as target is reached and never reads an intermediate
// tree. A merge, malformed commit, non-commit target, cycle, or root before the
// target is a closed ancestry boundary and returns found=false. Missing commit
// objects remain capability failures.
func (r *Repository) FindLinearCommit(ctx context.Context, target OID) (*Commit, bool, error) {
	if r == nil || r.Head == nil {
		return nil, false, &Error{Kind: FailureRepository, Op: "find-linear-commit", Detail: "accepted ref does not contain a commit"}
	}
	if !target.Valid() || target.Format() != r.Format {
		return nil, false, &Error{Kind: FailureMalformed, Op: "find-linear-commit", OID: target, Detail: "target object ID does not match repository format"}
	}
	return findLinearCommit(ctx, r, *r.Head, target)
}

func findLinearCommit(ctx context.Context, reader Reader, tip, target OID) (*Commit, bool, error) {
	seen := make(map[OID]struct{})
	current := tip
	for {
		if _, duplicate := seen[current]; duplicate {
			return nil, false, nil
		}
		seen[current] = struct{}{}
		object, err := reader.ReadObject(ctx, current)
		if err != nil {
			if errors.Is(err, ErrMalformedObject) || errors.Is(err, ErrWrongObjectType) {
				return nil, false, nil
			}
			return nil, false, err
		}
		if object.Type != TypeCommit {
			return nil, false, nil
		}
		commit, err := ParseCommit(current.Format(), object.Data)
		if err != nil || len(commit.Parents) > 1 {
			return nil, false, nil
		}
		if current.Equal(target) {
			return commit, true, nil
		}
		if len(commit.Parents) == 0 {
			return nil, false, nil
		}
		current = commit.Parents[0]
	}
}

// AuditLineage walks raw parent IDs itself. A merge stops before its tree or
// either parent is resolved; missing required targets remain capability errors.
func AuditLineage(ctx context.Context, reader Reader, tip OID) (*Audit, error) {
	if repository, ok := reader.(*Repository); ok {
		var audit *Audit
		err := repository.WithBatch(ctx, func(batch Reader) error {
			var err error
			audit, err = auditLineage(ctx, batch, tip)
			return err
		})
		if err != nil && audit != nil {
			// A late protocol or process failure invalidates even a walk
			// that had already reached the root.
			audit.Complete = false
		}
		return audit, err
	}
	return auditLineage(ctx, reader, tip)
}

func auditLineage(ctx context.Context, reader Reader, tip OID) (*Audit, error) {
	return walkLineage(ctx, reader, tip, nil)
}

// VisitLineage lends each projection to visit in tip-to-root order, then
// releases it. Returned metadata must not be used as a materialized audit.
func (r *Repository) VisitLineage(ctx context.Context, visit func(AuditedCommit) error) (*Audit, error) {
	if r == nil || r.Head == nil || visit == nil {
		return nil, &Error{Kind: FailureRepository, Op: "visit-lineage"}
	}
	var raw *Audit
	err := r.WithBatch(ctx, func(batch Reader) error {
		var err error
		reader := &walkReader{batch, make(map[OID]Object), 128 << 20}
		raw, err = walkLineage(ctx, reader, *r.Head, visit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// Reuse immutable tree and blob bytes only for one traversal. A later
// operation must detect missing, replaced or unavailable objects anew.
type walkReader struct {
	source  Reader
	objects map[OID]Object
	left    int
}

func (r *walkReader) ReadObject(ctx context.Context, id OID) (Object, error) {
	if obj, ok := r.objects[id]; ok {
		return obj, ctx.Err()
	}
	obj, err := r.source.ReadObject(ctx, id)
	if err == nil && obj.Type != TypeCommit && len(r.objects) < 65536 && len(obj.Data) <= r.left {
		r.objects[id] = obj
		r.left -= len(obj.Data)
	}
	return obj, err
}

func walkLineage(ctx context.Context, reader Reader, tip OID, visit func(AuditedCommit) error) (*Audit, error) {
	audit := &Audit{Tip: tip}
	seen := make(map[OID]struct{})
	findings := make(map[string]*Finding)
	var availability error

	current := tip
	for {
		if _, duplicate := seen[current]; duplicate {
			addFinding(findings, "E601", current, "raw parent cycle")
			break
		}
		seen[current] = struct{}{}
		object, err := reader.ReadObject(ctx, current)
		if err != nil {
			if errors.Is(err, ErrMissingObject) {
				availability = err
				break
			}
			if errors.Is(err, ErrMalformedObject) || errors.Is(err, ErrWrongObjectType) {
				addFinding(findings, "E601", current, err.Error())
				break
			}
			return audit, err
		}
		if object.Type != TypeCommit {
			addFinding(findings, "E601", current, fmt.Sprintf("accepted parent target has type %s", object.Type))
			break
		}
		commit, parseErr := ParseCommit(current.Format(), object.Data)
		if parseErr != nil {
			addFinding(findings, "E601", current, parseErr.Error())
			break
		}
		audited := AuditedCommit{ID: current, Commit: commit}
		audit.Commits = append(audit.Commits, audited)

		if len(commit.Parents) > 1 {
			addFinding(findings, "E602", current, "commit has more than one parent")
			break
		}

		source := NewTreeSource(ctx, reader, commit.Tree)
		projected, projectionErr := snapshot.Load(source)
		if projectionErr != nil {
			switch {
			case errors.Is(projectionErr, ErrMissingObject):
				if availability == nil {
					availability = projectionErr
				}
			case errors.Is(projectionErr, ErrMalformedObject), errors.Is(projectionErr, ErrWrongObjectType):
				addFinding(findings, "E601", current, projectionErr.Error())
			default:
				return audit, projectionErr
			}
		} else {
			audit.Commits[len(audit.Commits)-1].Snapshot = projected
			pruned := source.PrunedWithoutCoreFinding()
			if len(pruned) != 0 {
				addFinding(findings, "E603", current, fmt.Sprintf("pruned raw paths: %v", pruned))
			}
		}

		if visit != nil {
			last := &audit.Commits[len(audit.Commits)-1]
			if err := visit(*last); err != nil {
				return nil, err
			}
			last.Snapshot = nil
		}
		if len(commit.Parents) == 0 {
			break
		}
		current = commit.Parents[0]
	}

	slices.Reverse(audit.Commits)
	audit.Findings = make([]Finding, 0, len(findings))
	for _, finding := range findings {
		audit.Findings = append(audit.Findings, *finding)
	}
	sort.Slice(audit.Findings, func(i, j int) bool {
		if audit.Findings[i].Path != audit.Findings[j].Path {
			return audit.Findings[i].Path < audit.Findings[j].Path
		}
		return audit.Findings[i].Code < audit.Findings[j].Code
	})
	audit.Complete = availability == nil
	if availability != nil {
		return audit, availability
	}
	return audit, nil
}

func addFinding(findings map[string]*Finding, code string, commit OID, detail string) {
	key := code + "\x00."
	finding, ok := findings[key]
	if !ok {
		finding = &Finding{Code: code, Path: "."}
		findings[key] = finding
	}
	finding.Commits = append(finding.Commits, commit)
	if detail != "" {
		finding.Detail = append(finding.Detail, detail)
	}
}
