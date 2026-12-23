//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package pullflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/rendezvous"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/syncstate"
)

// EncryptedLab is the local half of the draft.2 integration adapter.
// The caller holds the clone operation lock and supplies a pinned raw
// audit and a mandatory synchronous gate. No endpoint is selected here.
// Only replay needs a pre-provisioned writer and external trust registry.
type EncryptedLab struct{ Registry *hooks.Registry }

// Restrict the shared puller's command runner to the verbs used by the
// local transitions. Never dispatch a network verb or credential options,
// even if a future change routes them through the same runner.
func encryptedCommand(ctx context.Context, executable, root string, _ []string, input []byte, args ...string) commandResult {
	if executable == localrepo.Git && len(args) > 0 {
		switch args[0] {
		case "check-attr", "config", "hash-object", "symbolic-ref", "update-ref":
			env := isolatedEnvironment([]string{"PATH=/usr/bin:/bin"})
			env = append(env, "GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1")
			return execCommand(ctx, executable, root, env, input, args...)
		}
	}
	return commandResult{status: -1, err: ErrUnrelated}
}

// Even a previously trusted program cannot run in this offline experiment.
// Preserve the managed writer's physical-store check for the empty set.
type labTrust struct{ registry *hooks.Registry }

func (t labTrust) List(root string, set hooks.Set) (hooks.Selection, error) {
	if t.registry == nil || len(set.Hooks) != 0 {
		return hooks.Selection{}, ErrUnrelated
	}
	return t.registry.List(root, set)
}

func (l EncryptedLab) writerReady(ctx context.Context, p *Puller, r *gitraw.Repository) bool {
	installed, err := guard.Inspect(ctx, r)
	if err != nil || installed != guard.Unchanged {
		return false
	}
	selected, err := (labTrust{l.Registry}).List(r.Root, hooks.EmptySet())
	if err != nil || !selected.Trusted {
		return false
	}
	for _, k := range []string{"user.name", "user.email"} {
		out := p.command(ctx, localrepo.Git, r.Root, nil, "config", "--local", "--no-includes", "--get", k)
		if !out.started || out.status != 0 || out.err != nil || len(out.stdout) < 2 {
			return false
		}
	}
	return true
}

func labPair(r *gitraw.Repository, original managedread.GitState, label, tip string) ([32]byte, error) {
	state, plan, present, err := readReplay(r)
	if err != nil || !present || validateReplayPair(r, state, plan) != nil || !plan.DraftReady ||
		!sameGitState(original, state.Original) || !strings.HasPrefix(plan.PrivateRef, "refs/heads/engram-pull/") ||
		plan.Remote != label || plan.RemoteRef != *original.Ref || plan.RemoteTip != tip {
		return [32]byte{}, ErrReplayChanged
	}
	data, err := encodeCanonical(struct {
		State replayState
		Plan  replayPlan
	}{state, plan})
	if err != nil {
		return [32]byte{}, ErrReplayChanged
	}
	return sha256.Sum256(data), nil
}

// A private HEAD is never the original acceptance boundary. Reject
// interrupted controllers instead of letting Continue repair them implicitly.
func labReady(ctx context.Context, store *managedread.Store, original managedread.GitState, label, tip string, replay [32]byte) error {
	r := store.Repository()
	if held, _, err := advisorylock.Inspect(syncstate.OperationLockPath(r.CommonGitDir)); err != nil || !held {
		return ErrRecovery
	}
	if err := verifyRepository(ctx, r, r.Head.String()); err != nil {
		return err
	}
	locks := filepath.Dir(rendezvous.RefPath(r.CommonGitDir, r.HeadRef))
	if entries, err := os.ReadDir(locks); !os.IsNotExist(err) && (err != nil || len(entries) != 0) {
		return ErrRecovery
	}
	// The lab only admits loose refs. A surviving private ref without its
	// controller is evidence of an interrupted replay, even on main.
	private, err := os.ReadDir(filepath.Join(r.CommonGitDir, "refs/heads/engram-pull"))
	if err != nil && !os.IsNotExist(err) {
		return ErrRecovery
	}
	if replay == [32]byte{} && len(private) != 0 || replay != [32]byte{} &&
		(len(private) != 1 || "refs/heads/engram-pull/"+private[0].Name() != r.HeadRef) {
		return ErrRecovery
	}
	// A git status may hold the index lock for an instant. Give it time to
	// end; the check below still refuses a lock that stays.
	_ = rendezvous.AwaitNative(ctx, func() error {
		if _, err := os.Lstat(filepath.Join(r.GitDir, "index.lock")); err == nil {
			return os.ErrExist
		}
		return nil
	})
	for _, name := range []string{journal.Path(r.GitDir), rendezvous.WorktreePath(r.GitDir),
		filepath.Join(r.CommonGitDir, r.HeadRef+".lock"), filepath.Join(r.CommonGitDir, *original.Ref+".lock"),
		filepath.Join(r.GitDir, "index.lock"), filepath.Join(r.GitDir, "HEAD.lock")} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return ErrRecovery
		}
	}
	if replay == [32]byte{} {
		if err := RequireIdle(r); err != nil {
			return err
		}
		if r.HeadRef != *original.Ref || r.Head.String() != *original.Commit {
			return ErrReplayChanged
		}
	} else {
		inspection, err := InspectRecovery(ctx, r)
		if err != nil || inspection.Disposition != RecoveryAbsent {
			return ErrRecovery
		}
		digest, err := labPair(r, original, label, tip)
		if err != nil || digest != replay {
			return ErrReplayChanged
		}
		current, err := resolveRef(ctx, r.Root, *original.Ref, r.Format)
		if err != nil || !equalString(current, original.Commit) {
			return ErrReplayChanged
		}
	}
	status, err := store.Status(ctx)
	if err != nil || len(status.Unstaged) != 0 || replay == [32]byte{} && len(status.Staged) != 0 {
		return ErrUnrelated
	}
	return nil
}

// A key change was authorized against its original base only. Never
// transform it automatically or admit a replacement in a resolution.
func sameDeclarations(a, b *checker.Snapshot) bool {
	if a == nil || b == nil || a.Tree == nil || b.Tree == nil {
		return false
	}
	n := 0
	for name, f := range a.Tree.Files {
		if f.Role != snapshot.RolePubkey {
			continue
		}
		g, ok := b.Tree.Files[name]
		if !ok || g.Role != snapshot.RolePubkey || !bytes.Equal(f.Data, g.Data) {
			return false
		}
		n++
	}
	for _, f := range b.Tree.Files {
		if f.Role == snapshot.RolePubkey {
			n--
		}
	}
	return n == 0
}

func labNoPrograms(s *checker.Snapshot) bool {
	if s == nil {
		return false
	}
	set, err := hooks.SelectTree(s.Tree)
	return err == nil && len(set.Hooks) == 0
}

// ApplyLab accepts only inner IDs. The opaque binding is a replay label,
// never a transport location. A retained pair is returned only for a
// complete, inspectable conflict or rejected draft.
func (l EncryptedLab) ApplyLab(ctx context.Context, store *managedread.Store, action string, original managedread.GitState,
	raw *gitraw.Audit, binding, replay [32]byte,
	gate func(common gitraw.OID, sources []gitraw.OID, importMissing bool, recheck func() error) error,
) (state string, replayed int, conflicts []string, retained [32]byte, err error) {
	return l.applyLab(ctx, store, action, original, raw, binding, replay, gate, nil)
}

func (l EncryptedLab) applyLab(ctx context.Context, store *managedread.Store, action string, original managedread.GitState, raw *gitraw.Audit, binding, replay [32]byte,
	gate func(gitraw.OID, []gitraw.OID, bool, func() error) error, line *bundle.Line,
) (state string, replayed int, conflicts []string, retained [32]byte, err error) {
	if ctx == nil || store == nil || store.Repository() == nil || store.Repository().Head == nil ||
		gate == nil || original.Ref == nil || original.Commit == nil || raw == nil || !raw.Tip.Valid() ||
		raw.Tip.Format() != store.Repository().Format || binding == [32]byte{} ||
		(action != "integrate" && action != "continue" && action != "abort") || (action == "integrate") != (replay == [32]byte{}) {
		return "", 0, nil, retained, ErrReplayChanged
	}
	r := store.Repository()
	label := fmt.Sprintf("offline-lab:%x", binding)
	p := New(managedwrite.New(hookexec.New(labTrust{l.Registry})))
	p.LookPath = func(string) (string, error) { return localrepo.Git, nil }
	p.run = encryptedCommand
	ready := func() error { return labReady(ctx, store, original, label, raw.Tip.String(), replay) }
	if err = ready(); err != nil {
		return
	}
	var local *managedread.AcceptedAudit
	var incoming *lineageAudit
	var branch *bundle.Line
	var e error
	if line != nil {
		branch, local, incoming, e = p.checkedBranches(ctx, store, original, line, action != "integrate")
		if e != nil {
			return "", 0, nil, retained, e
		}
	} else {
		local, e = store.AuditAccepted(ctx)
		if e != nil || requireCompleteLocal(local) != nil || local.Tip != r.Head.String() ||
			local.Validation.Status != checker.StatusComplete || local.Validation.HasErrors() {
			return "", 0, nil, retained, ErrUnrelated
		}
		verified, e := managedread.ValidateLineage(ctx, raw)
		incoming = (*lineageAudit)(verified)
		if e != nil || !p.labIncoming(ctx, r, incoming) {
			return "", 0, nil, retained, ErrUnrelated
		}
		if action != "integrate" {
			if commonPrefix(local, incoming) != len(raw.Commits) {
				return "", 0, nil, retained, ErrReplayChanged
			}
			oid, e := gitraw.ParseOID(r.Format, *original.Commit)
			if e != nil {
				return "", 0, nil, retained, ErrReplayChanged
			}
			prior, e := auditIncoming(ctx, r, oid)
			if e != nil || !p.labIncoming(ctx, r, prior) {
				return "", 0, nil, retained, ErrReplayChanged
			}
			local = (*managedread.AcceptedAudit)(prior)
		}
	}
	common := commonPrefix(local, incoming)
	if common == 0 {
		if action != "integrate" {
			return "", 0, nil, retained, ErrReplayChanged
		}
		if err = gate(gitraw.OID{}, nil, false, ready); err != nil {
			return
		}
		return string(CauseUnrelated), 0, nil, retained, nil
	}
	base := local.Raw.Commits[common-1].ID
	divergent := common < len(local.Raw.Commits) && common < len(raw.Commits)
	var sources []gitraw.OID
	if divergent {
		load := func(id gitraw.OID) (*checker.Snapshot, error) {
			if branch != nil {
				return branch.Snapshot(ctx, id)
			}
			return local.Snapshots[id.String()], nil
		}
		previous, loadErr := load(base)
		if loadErr != nil {
			return "", 0, nil, retained, ErrReplayChanged
		}
		for _, commit := range local.Raw.Commits[common:] {
			current, loadErr := load(commit.ID)
			if loadErr != nil {
				return "", 0, nil, retained, ErrReplayChanged
			}
			if branch != nil && action != "abort" && !labNoPrograms(current) {
				return "", 0, nil, retained, managedwrite.ErrGuard
			}
			if action != "abort" && !sameDeclarations(previous, current) {
				return "", 0, nil, retained, ErrReplayChanged
			}
			previous = current
			sources = append(sources, commit.ID)
		}
	} else if action != "integrate" {
		return "", 0, nil, retained, ErrReplayChanged
	}
	recheck := func() error {
		if err := ready(); err != nil {
			return err
		}
		if divergent && action != "abort" {
			if !l.writerReady(ctx, p, r) || !labNoPrograms(incoming.Snapshots[incoming.Tip]) {
				return managedwrite.ErrGuard
			}
			for _, id := range sources {
				if branch == nil && !labNoPrograms(local.Snapshots[id.String()]) {
					return managedwrite.ErrGuard
				}
			}
			if action == "continue" {
				staged, err := store.Staged(ctx)
				if err != nil || !labNoPrograms(staged.Snapshot) {
					return managedwrite.ErrGuard
				}
				current, err := store.Accepted(ctx)
				if err != nil || !sameDeclarations(current.Snapshot, staged.Snapshot) {
					return managedwrite.ErrGuard
				}
			}
		}
		return nil
	}
	// Guard the original range before sourceRecords, replay.Apply, or even
	// inserting a loose object. Repeat after re-auditing from the clone.
	move := action == "integrate" && common < len(raw.Commits)
	if err = gate(base, sources, move, recheck); err != nil {
		return
	}
	installed := incoming
	if line != nil {
		// The gate imported only the missing objects. Compare the complete
		// installed closure against the checked bytes before the final gate.
		if line.CheckLocal(ctx, r) != nil || !p.scopedAttributes(ctx, r, installed) {
			return "", 0, nil, retained, ErrUnrelated
		}
	} else {
		installed, e = auditIncoming(ctx, r, raw.Tip)
		if e != nil || !p.labIncoming(ctx, r, installed) || !slices.Equal(historyIDs(raw), historyIDs(installed.Raw)) {
			return "", 0, nil, retained, ErrUnrelated
		}
	}
	var start *Result
	var report *ReplayReport
	if move {
		start = &Result{Remote: label, RemoteRef: *original.Ref, Before: original, After: original,
			Fetched: len(raw.Commits) - common, Conflicts: []string{}, Validation: cloneValidation(installed.Validation), Audits: cloneAudits(installed.Audits)}
	} else if action != "integrate" {
		report, e = InspectReplay(ctx, store)
		expected, sourceErr := sourceRecords(local, common)
		if e != nil || sourceErr != nil || !report.clean || !slices.Equal(expected, report.plan.Sources) {
			return "", 0, nil, retained, ErrReplayChanged
		}
	}
	// Finish preparation before the gate. Its last host check samples
	// protected time after recheck, immediately before local dispatch.
	if err = gate(base, sources, false, recheck); err != nil {
		return
	}
	var result *Result
	switch action {
	case "integrate":
		if !move {
			return string(UpToDate), 0, nil, retained, nil
		}
		if divergent {
			result, err = p.startReplay(ctx, r, local, installed, common, start)
		} else {
			result, err = p.fastForward(ctx, r, local, installed, start)
		}
	case "abort":
		result, err = p.AbortInspected(ctx, store, report)
	case "continue":
		result, err = p.Continue(ctx, store)
	}
	if err != nil {
		return
	}
	current, e := recapture(ctx, r)
	if e != nil || result == nil || current.Head == nil ||
		!sameGitState(result.After, gitState(current.HeadRef, current.Head.String())) {
		return "", 0, nil, retained, ErrRecovery
	}
	if result.State == Conflict || result.State == Rejected {
		retained, err = labPair(current, original, label, raw.Tip.String())
		if err != nil {
			return
		}
	} else if err = RequireIdle(current); err != nil {
		return
	}
	return string(result.State), result.Replayed, result.Conflicts, retained, nil
}

func (p *Puller) labIncoming(ctx context.Context, r *gitraw.Repository, a *lineageAudit) bool {
	return requireCompleteIncoming(a) == nil && p.auditIncomingAttributes(ctx, localrepo.Git, r, a) == nil &&
		a.Validation.Status == checker.StatusComplete && !a.Validation.HasErrors()
}
