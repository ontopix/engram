//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package pullflow

import (
	"context"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// ApplyScoped uses the same locking, authorization, replay and recovery
// logic as ApplyLab. The immutable line supplies independently audited
// ancestry and allows on-demand projection of divergent commits.
func (l EncryptedLab) ApplyScoped(ctx context.Context, store *managedread.Store, action string, original managedread.GitState, line *bundle.Line, binding, replay [32]byte,
	gate func(gitraw.OID, []gitraw.OID, bool, func() error) error) (string, int, []string, [32]byte, error) {
	if line == nil {
		return "", 0, nil, [32]byte{}, ErrUnrelated
	}
	commits, err := line.Commits()
	if err != nil {
		return "", 0, nil, [32]byte{}, err
	}
	raw := &gitraw.Audit{Tip: line.Tip(), Commits: commits}
	return l.applyLab(ctx, store, action, original, raw, binding, replay, gate, line)
}

// Keep only the tip and ancestry for commonPrefix, sourceRecords and
// the local transition. Never pass this as a full diagnostic audit.
func compactTip(ctx context.Context, line *bundle.Line) (*managedread.AcceptedAudit, error) {
	tip := line.Tip()
	view, err := line.Snapshot(ctx, tip)
	if err != nil {
		return nil, err
	}
	commits, err := line.Commits()
	if err != nil {
		return nil, err
	}
	return &managedread.AcceptedAudit{Tip: tip.String(),
		Raw:        &gitraw.Audit{Tip: tip, Commits: commits},
		Validation: checker.Result{Target: checker.TargetManagedStore, Status: checker.StatusComplete, Findings: []checker.Finding{}},
		Snapshots:  map[string]*checker.Snapshot{tip.String(): view}}, nil
}

func (p *Puller) scopedAttributes(ctx context.Context, r *gitraw.Repository, a *lineageAudit) bool {
	return a != nil && p.auditIncomingAttributes(ctx, localrepo.Git, r, a) == nil && a.Validation.Status == checker.StatusComplete && !a.Validation.HasErrors()
}

func (p *Puller) checkedBranches(ctx context.Context, store *managedread.Store, original managedread.GitState, remote *bundle.Line, resume bool) (*bundle.Line, *managedread.AcceptedAudit, *lineageAudit, error) {
	r := store.Repository()
	state, err := store.InspectAcceptedState(ctx)
	if err != nil || state.Tip != *r.Head || state.Validation.Status != checker.StatusComplete || state.Validation.HasErrors() {
		return nil, nil, nil, ErrUnrelated
	}
	local, err := remote.Branch(ctx, r, *r.Head)
	if err != nil {
		return nil, nil, nil, ErrUnrelated
	}
	if resume {
		if !local.Contains(remote.Tip()) {
			return nil, nil, nil, ErrReplayChanged
		}
		originalTip, err := gitraw.ParseOID(r.Format, *original.Commit)
		if err != nil {
			return nil, nil, nil, ErrReplayChanged
		}
		local, err = remote.Branch(ctx, r, originalTip)
		if err != nil {
			return nil, nil, nil, ErrReplayChanged
		}
	}
	before, err := compactTip(ctx, local)
	if err != nil || resume && !p.scopedAttributes(ctx, r, (*lineageAudit)(before)) {
		return nil, nil, nil, ErrReplayChanged
	}
	after, err := compactTip(ctx, remote)
	if err != nil || !p.scopedAttributes(ctx, r, (*lineageAudit)(after)) {
		return nil, nil, nil, ErrUnrelated
	}
	return local, before, (*lineageAudit)(after), nil
}
