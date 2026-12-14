package pullflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/syncstate"
)

// CatalogProposal describes one complete initial candidate against the private
// replay tip. SourceChanges includes even operations already satisfied there.
type CatalogProposal struct {
	SourceBase    string               `json:"source_base"`
	Source        string               `json:"source"`
	Private       managedread.GitState `json:"private"`
	SourceChanges []changeset.Change   `json:"source_changes"`
	Changes       []changeset.Change   `json:"changes"`
	Catalogs      map[string]string    `json:"catalogs"`
	Validation    checker.Result       `json:"validation"`
	SHA256        string               `json:"sha256"`
	Staged        bool                 `json:"staged"`
}

// ResolveCatalogs previews a retained conflict when approval is empty. Only
// a matching previous preview digest authorizes staging. This operation never
// accepts a candidate, advances replay, contacts a remote or invokes hooks.
func (p *Puller) ResolveCatalogs(ctx context.Context, store *managedread.Store, approval string) (out *CatalogProposal, resultErr error) {
	if p == nil || store == nil || store.Repository() == nil {
		return nil, errors.New("catalog resolution requires a managed store and pull controller")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	repo := store.Repository()
	if approval != "" {
		lock, err := advisorylock.TryAcquire(syncstate.OperationLockPath(repo.CommonGitDir), "catalog-resolution")
		if err != nil {
			return nil, fmt.Errorf("acquire clone operation lock: %w", err)
		}
		defer func() { resultErr = errors.Join(resultErr, lock.Release()) }()
	}

	if _, present, err := readControllerFile(transitionPath(repo)); err != nil || present {
		return nil, errors.Join(ErrRecovery, err)
	}
	state, plan, present, err := readReplay(repo)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, ErrNoActiveReplay
	}
	if err := validateReplayPair(repo, state, plan); err != nil {
		return nil, errors.Join(ErrRecovery, err)
	}
	if state.Reason != "conflict" || !plan.DraftReady || plan.Next >= len(plan.Sources) {
		return nil, errors.New("expected a retained mechanical replay conflict")
	}
	if err := verifyCatalogSource(ctx, repo, state, plan); err != nil {
		return nil, err
	}

	expected := ReplayReport{state: state, plan: plan}
	recheck := func() error { return expected.verifyCatalogDraft(ctx, store) }
	if err := recheck(); err != nil {
		return nil, err
	}

	source := plan.Sources[plan.Next]
	original, err := snapshotAt(ctx, repo, source.Base)
	if err != nil {
		return nil, err
	}
	next, err := snapshotAt(ctx, repo, source.ID)
	if err != nil {
		return nil, err
	}
	current, err := store.Accepted(ctx)
	if err != nil {
		return nil, err
	}
	candidate, proposal, err := catalogCandidate(original, next, current.Snapshot, state.Conflicts)
	if err != nil {
		return nil, err
	}
	proposal.SourceBase, proposal.Source, proposal.Private = source.Base, source.ID, state.Private
	// Bind approval to this checkout and replay instance, its exact Git
	// inputs and every output change. Keep arbitrary attachment bytes out
	// of the preview and avoid encoding a second full tree into memory.
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode([]any{repo.Root, repo.GitDir, state, plan, proposal}); err != nil {
		return nil, err
	}
	for _, change := range proposal.Changes {
		sum := sha256.Sum256(candidate.Tree.Files[change.Path].Data)
		digest.Write(sum[:])
	}
	proposal.SHA256 = hex.EncodeToString(digest.Sum(nil))
	if approval == "" {
		return proposal, nil
	}
	if approval != proposal.SHA256 {
		return nil, errors.New("catalog proposal changed or approval is invalid; preview again")
	}

	git, err := p.gitPath()
	if err != nil {
		return nil, err
	}
	modes := candidateModes(candidate, current.Modes)
	index, err := p.indexForSnapshot(ctx, git, repo, candidate, modes)
	if err != nil {
		return nil, err
	}
	// The controller remains at the same conflict. Verify both refs without
	// moving either and install only the approved index and working draft.
	refs := sortedRefUpdates([]transitionRef{
		{Ref: *state.Original.Ref, Before: state.Original.Commit, After: state.Original.Commit},
		{Ref: *state.Private.Ref, Before: state.Private.Commit, After: state.Private.Commit},
	})
	err = withReplayLock(repo, func() error {
		_, err := p.transition(ctx, transitionRequest{
			repository: repo, refs: refs, headAfter: state.Private,
			snapshot: candidate, modes: modes, index: index, recheck: recheck,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	proposal.Staged = true
	return proposal, nil
}

// verifyCatalogDraft runs both before planning and under the writer locks.
// Check the index too, since an editor may already have staged their work.
func (r *ReplayReport) verifyCatalogDraft(ctx context.Context, store *managedread.Store) error {
	repo := store.Repository()
	if _, _, present, err := readReplayTerminal(repo); err != nil || present {
		return errors.Join(ErrRecovery, err)
	}
	if _, err := os.Lstat(journal.Path(repo.GitDir)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrManagedRecovery, err)
	}
	observed, progress, present, err := readReplay(repo)
	if err != nil || !present || !r.matchesReplay(observed, progress) {
		return errors.Join(ErrReplayChanged, err)
	}
	status, err := store.Status(ctx)
	if err != nil {
		return err
	}
	if !sameGitState(status.Accepted, r.state.Private) {
		return ErrReplayChanged
	}
	if len(status.Staged) != 0 || len(status.Unstaged) != 0 {
		return ErrDraftChanged
	}
	return nil
}

// The replay plan is local controller state. Check its source against the
// actual original branch and single-parent commits before using those bytes.
func verifyCatalogSource(ctx context.Context, repo *gitraw.Repository, state replayState, plan replayPlan) error {
	if state.Original.Ref == nil || state.Original.Commit == nil ||
		!strings.HasPrefix(*state.Original.Ref, "refs/heads/") || *state.Original.Ref == plan.PrivateRef ||
		!strings.HasPrefix(plan.PrivateRef, "refs/heads/engram-pull/") {
		return ErrReplayChanged
	}
	// The first source replays directly onto the fetched tip. A later one
	// may also have earlier accepted replay commits in its private ancestry.
	if *state.Private.Commit != plan.RemoteTip {
		remote, err := gitraw.ParseOID(repo.Format, plan.RemoteTip)
		if err != nil || plan.Next == 0 {
			return ErrReplayChanged
		}
		if _, found, err := repo.FindLinearCommit(ctx, remote); err != nil || !found {
			return errors.Join(ErrReplayChanged, err)
		}
	}
	tip, err := resolveRef(ctx, repo.Root, *state.Original.Ref, repo.Format)
	if err != nil || !equalString(tip, state.Original.Commit) {
		return errors.Join(ErrReplayChanged, err)
	}
	want := *tip
	for i := len(plan.Sources) - 1; i >= plan.Next; i-- {
		source := plan.Sources[i]
		if source.ID != want {
			return ErrReplayChanged
		}
		id, err := gitraw.ParseOID(repo.Format, source.ID)
		if err != nil {
			return err
		}
		_, commit, err := repo.SnapshotSource(ctx, id)
		if err != nil {
			return err
		}
		if len(commit.Parents) != 1 || commit.Parents[0].String() != source.Base {
			return ErrReplayChanged
		}
		want = source.Base
	}
	return nil
}
