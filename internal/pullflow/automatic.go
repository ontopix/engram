package pullflow

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/replay"
	"github.com/ontopix/engram/internal/treeimage"
)

var (
	// ErrReplayChanged means the active replay is no longer the one an
	// automatic abort inspected.
	ErrReplayChanged = errors.New("the active pull replay changed after it was inspected")
	// ErrDraftChanged means the staged resolution draft or the working draft
	// changed after an automatic abort inspected it. The abort discards
	// nothing it did not see.
	ErrDraftChanged = errors.New("the replay draft changed after it was inspected")
)

// ReplaySource is one local accepted commit that a replay re-accepts.
type ReplaySource struct {
	ID      string `json:"id"`
	Base    string `json:"base"`
	Message string `json:"message"`
}

// ReplayReport describes the active replay and the exact draft an automatic
// abort may discard. It is captured right after a pull stops, while the
// caller still holds the clone's operation lock.
type ReplayReport struct {
	Remote    string
	RemoteRef string
	RemoteTip string
	Original  managedread.GitState
	Private   managedread.GitState
	Base      managedread.GitState
	Reason    string
	Conflicts []string
	// Source is the local commit whose replay stopped, or nil when the plan
	// has no current source.
	Source *ReplaySource
	// Remaining counts the local source commits not yet replayed, including
	// Source.
	Remaining int
	// Changes is the complete changeset of Source. A mechanical conflict
	// applies none of it, so a resolution must account for every change, not
	// only the conflicting paths.
	Changes []changeset.Change
	// Records lists the logical paths among the conflicting paths, or among
	// Changes when nothing conflicted mechanically, that are records in the
	// source base, the source commit, or the current replay base.
	Records []string

	state replayState
	plan  replayPlan
	draft treeimage.Image
	clean bool
}

// InspectReplay captures the active replay and its draft. It changes nothing.
func InspectReplay(ctx context.Context, store *managedread.Store) (*ReplayReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if store == nil || store.Repository() == nil {
		return nil, typed(ErrorRepository, "inspect pull replay", errors.New("nil managed store"))
	}
	repository, err := recapture(ctx, store.Repository())
	if err != nil {
		return nil, err
	}
	if _, _, present, err := readReplayTerminal(repository); err != nil || present {
		return nil, typed(ErrorConflict, "inspect pull replay", errors.Join(ErrRecovery, err))
	}
	state, plan, present, err := readReplay(repository)
	if err != nil {
		return nil, typed(ErrorConflict, "inspect pull replay", errors.Join(ErrRecovery, err))
	}
	if !present {
		return nil, typed(ErrorConflict, "inspect pull replay", ErrNoActiveReplay)
	}
	if err := validateReplayPair(repository, state, plan); err != nil {
		return nil, typed(ErrorConflict, "inspect pull replay", errors.Join(ErrRecovery, err))
	}
	draft, clean, err := captureDraft(ctx, store)
	if err != nil {
		return nil, err
	}
	report := &ReplayReport{
		Remote: plan.Remote, RemoteRef: plan.RemoteRef, RemoteTip: plan.RemoteTip,
		Original: cloneGitState(state.Original), Private: cloneGitState(state.Private), Base: cloneGitState(state.Base),
		Reason: state.Reason, Conflicts: append([]string{}, state.Conflicts...),
		state: state, plan: plan, draft: draft, clean: clean,
	}
	report.Changes, report.Records = []changeset.Change{}, []string{}
	if plan.Next >= 0 && plan.Next < len(plan.Sources) {
		source := plan.Sources[plan.Next]
		report.Source = &ReplaySource{ID: source.ID, Base: source.Base, Message: originalSubject(ctx, repository, source.ID)}
		report.Remaining = len(plan.Sources) - plan.Next
		original, err := snapshotAt(ctx, repository, source.Base)
		if err != nil {
			return nil, classifyReadError(ctx, "read replay source base", err)
		}
		next, err := snapshotAt(ctx, repository, source.ID)
		if err != nil {
			return nil, classifyReadError(ctx, "read replay source commit", err)
		}
		current, err := store.Accepted(ctx)
		if err != nil {
			return nil, classifyReadError(ctx, "read current replay base", err)
		}
		report.Changes = replay.Diff(snapshotFiles(original), snapshotFiles(next))
		involved := report.Conflicts
		if len(involved) == 0 {
			involved = make([]string, 0, len(report.Changes))
			for _, change := range report.Changes {
				involved = append(involved, change.Path)
			}
		}
		for _, path := range involved {
			if isRecord(original, path) || isRecord(next, path) || isRecord(current.Snapshot, path) {
				report.Records = append(report.Records, path)
			}
		}
	}
	return report, nil
}

func isRecord(snapshot *checker.Snapshot, path string) bool {
	if snapshot == nil {
		return false
	}
	_, record := snapshot.Records[path]
	return record
}

// AbortInspected aborts the replay that report describes, and only that one.
// It refuses, preserving every byte, when the replay state, plan, staged
// draft, or working draft changed after InspectReplay.
func (p *Puller) AbortInspected(ctx context.Context, store *managedread.Store, report *ReplayReport) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if p == nil {
		return nil, typed(ErrorOperational, "abort pull", errors.New("nil pull controller"))
	}
	if report == nil {
		return nil, typed(ErrorOperational, "abort pull", errors.New("no inspected replay"))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.abortLocked(ctx, store, report)
}

func (r *ReplayReport) matchesReplay(state replayState, plan replayPlan) bool {
	return reflect.DeepEqual(r.state, state) && reflect.DeepEqual(r.plan, plan)
}

func (r *ReplayReport) verifyDraft(ctx context.Context, store *managedread.Store) error {
	draft, clean, err := captureDraft(ctx, store)
	if err != nil {
		return err
	}
	if !clean || !r.clean || !treeimage.Equal(draft, r.draft) {
		return typed(ErrorConflict, "verify automatic abort draft", ErrDraftChanged)
	}
	return nil
}

// captureDraft returns the staged image and whether the working draft holds
// nothing outside it.
func captureDraft(ctx context.Context, store *managedread.Store) (treeimage.Image, bool, error) {
	status, err := store.Status(ctx)
	if err != nil {
		return nil, false, classifyReadError(ctx, "inspect replay draft", err)
	}
	view, err := store.Staged(ctx)
	if err != nil {
		return nil, false, classifyReadError(ctx, "capture replay draft", err)
	}
	image, err := treeimage.FromSnapshot(view.Snapshot.Tree, view.Modes)
	if err != nil {
		return nil, false, typed(ErrorRepository, "capture replay draft", err)
	}
	return image, len(status.Unstaged) == 0, nil
}

// originalSubject returns the first line of the source commit's own message,
// which identifies the local change for a reader. Replay records its own
// bookkeeping message on the new commit; this is not that message. An
// unreadable or non-UTF-8 message reports an empty subject.
func originalSubject(ctx context.Context, repository *gitraw.Repository, id string) string {
	oid, err := gitraw.ParseOID(repository.Format, id)
	if err != nil {
		return ""
	}
	object, err := repository.ReadObject(ctx, oid)
	if err != nil || object.Type != gitraw.TypeCommit {
		return ""
	}
	commit, err := gitraw.ParseCommit(repository.Format, object.Data)
	if err != nil || !utf8.Valid(commit.Message) {
		return ""
	}
	subject, _, _ := strings.Cut(string(commit.Message), "\n")
	return strings.TrimSpace(subject)
}

// ErrManagedRecovery means an interrupted managed transaction still needs
// explicit recovery.
var ErrManagedRecovery = errors.New("an interrupted managed transaction requires recovery")

// RequireIdle fails unless the clone has no active or interrupted pull
// replay, no pending pull transition, and no pending managed-transaction
// recovery. Synchronization checks it before it observes or publishes
// anything, so neither a private replay branch nor a half-recovered accepted
// ref can ever be treated as publishable state.
func RequireIdle(repository *gitraw.Repository) error {
	if repository == nil {
		return typed(ErrorRepository, "inspect clone state", errors.New("nil repository"))
	}
	if _, present, err := readControllerFile(transitionPath(repository)); err != nil || present {
		if err == nil {
			err = ErrRecovery
		}
		return typed(ErrorConflict, "inspect pull recovery", err)
	}
	if active, err := Active(repository); err != nil {
		return typed(ErrorConflict, "inspect active replay", errors.Join(ErrRecovery, err))
	} else if active != nil {
		return typed(ErrorConflict, "inspect active replay", ErrActiveReplay)
	}
	if _, err := os.Lstat(journal.Path(repository.GitDir)); err == nil {
		return typed(ErrorConflict, "inspect managed recovery", ErrManagedRecovery)
	} else if !errors.Is(err, os.ErrNotExist) {
		return typed(ErrorIO, "inspect managed recovery", err)
	}
	return nil
}
