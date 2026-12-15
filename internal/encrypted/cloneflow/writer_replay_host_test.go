//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncstate"
)

// The test host serializes these operations and retains the original
// accepted line, exact observation and replay receipt outside the checkout.
type writerReplaySession struct {
	*replayWriter
	received   Result
	generation uint64
	target     offlinepull.Target
	original   decisionhold.Local
	sources    []gitraw.OID
	retained   [32]byte
}

func (w *replayWriter) replaySession(t *testing.T, got Result, tip gitraw.OID) *writerReplaySession {
	t.Helper()
	ctx := t.Context()
	s, err := w.acquisition.Read(ctx)
	must(t, err)
	prior, err := w.decisions.Inspect(ctx, w.host.pin)
	must(t, err)
	span := got.Data.Range()
	common := slices.Index(prior.Accepted, span.Base)
	if !exactObservation(s, got) || prior.Head != got.Checkpoint || common < 0 || common+1 >= len(prior.Accepted) ||
		prior.Accepted[len(prior.Accepted)-1] != tip || span.Base.String() != w.order.minimum.Tip || span.Tip == tip {
		t.Fatal("missing original divergence or protected observation")
	}
	target := offlinepull.Target{Root: w.order.destination, Branch: w.order.branch, Original: tip,
		Checkpoint: got.Checkpoint, OperationID: got.Data.OperationID(), Span: span}
	return &writerReplaySession{replayWriter: w, received: got, generation: s.Generation, target: target, original: prior, sources: prior.Accepted[common+1:]}
}

// A retained conflict is not idle. Give only the offline bridge a read-only
// inspector of the original branch. Publication keeps its idle-only checks.
// ApplyLab also verifies the pinned controller digest and staged draft.
func (s *writerReplaySession) inspectOriginal(ctx context.Context, p datajournal.Pin) (decisionhold.Local, error) {
	var zero decisionhold.Local
	store, err := managedread.Open(ctx, s.target.Root)
	if err != nil || p != s.host.pin || s.retained == [32]byte{} {
		return zero, ErrTrust
	}
	repo := store.Repository()
	recovery, err := pullflow.InspectRecovery(ctx, repo)
	if err != nil || recovery.Disposition != pullflow.RecoveryAbsent {
		return zero, ErrTrust
	}
	active, err := pullflow.Active(repo)
	if err != nil || active == nil || active.Reason != "conflict" || active.Original.Ref == nil || *active.Original.Ref != p.Branch ||
		active.Original.Commit == nil || *active.Original.Commit != s.target.Original.String() {
		return zero, ErrChanged
	}
	ref, err := os.ReadFile(filepath.Join(repo.GitDir, p.Branch))
	if err != nil || string(ref) != s.target.Original.String()+"\n" {
		return zero, ErrChanged
	}
	raw, err := gitraw.AuditLineage(ctx, repo, s.target.Original)
	if err != nil || !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) != len(s.original.Accepted) {
		return zero, ErrAudit
	}
	line, err := managedread.ValidateLineage(ctx, raw)
	if err != nil || line.Validation.Status != checker.StatusComplete || line.Validation.HasErrors() || len(line.Audits) != len(raw.Commits) {
		return zero, ErrAudit
	}
	for i, c := range raw.Commits {
		if c.ID != s.original.Accepted[i] {
			return zero, ErrChanged
		}
	}
	return s.original, nil
}

// No installation is claimed for a writer copy. Protect the latest time
// through the data journal's replay gate, bound to this one host approval.
// The publication host itself has no replay permission.
type writerReplayApproval struct {
	*transferClock
	pin       datajournal.Pin
	transform datajournal.Replay
	current   func(context.Context) error
}

func (a writerReplayApproval) CheckReplay(ctx context.Context, p datajournal.Pin, r datajournal.Replay) error {
	if p != a.pin || r != a.transform {
		return ErrTrust
	}
	return a.current(ctx)
}

func (s *writerReplaySession) run(t *testing.T, action offlinepull.Action, replay [32]byte) offlinepull.Result {
	t.Helper()
	if replay != s.retained {
		t.Fatal("unreviewed replay")
	}
	index := sha256.Sum256(s.file(t, ".git/index"))
	target := s.target
	common := target.Span.Base
	j := s.decisions
	if action != offlinepull.Integrate {
		j.Inspect = s.inspectOriginal
	}
	clock := &transferClock{Host: s.host}
	current := func(ctx context.Context) error {
		held, _, err := advisorylock.Inspect(syncstate.OperationLockPath(filepath.Join(target.Root, ".git")))
		if err != nil || !held || !s.host.readAllowed || !s.bound() || s.host.pin != j.Data.Pin ||
			s.host.checkAdministration(ctx) != nil || s.eligible(ctx, &s.received) != nil {
			return ErrTrust
		}
		if _, err := s.order.match(s.reader, s.acquisition.Pin, s.invite); err != nil {
			return err
		}
		root, err := os.Stat(target.Root)
		if err != nil || !os.SameFile(root, s.host.root) {
			return ErrChanged
		}
		acquired, err := s.acquisition.Read(ctx)
		if err != nil || acquired.Generation != s.generation || !exactObservation(acquired, s.received) || acquired.Installation.Attempt != "" {
			return ErrChanged
		}
		admin, err := s.host.administration.Read(ctx)
		if err != nil || admin.Frozen() || admin.Floor != s.order.minimum || admin.Floor.Policy != target.Checkpoint.Policy ||
			admin.Active.Expires != s.received.Expires {
			return ErrTrust
		}
		data, err := j.Data.Read(ctx)
		if err != nil || len(data.Attempts) != 0 {
			return ErrTrust
		}
		clock.high = max(clock.high, admin.TimeFloor, acquired.TimeFloor, data.TimeFloor)
		at, err := clock.Now(ctx)
		if err != nil || at >= min(s.order.expires, s.received.Expires) {
			return ErrTrust
		}
		return ctx.Err()
	}
	transform := datajournal.Replay{Base: common.String(), Tip: target.Original.String(), Onto: target.Checkpoint.Tip}
	j.Data.Host = writerReplayApproval{clock, s.host.pin, transform, current}
	authorize := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Target != target || d.Action != action || d.Index != index || d.Replay != replay || d.Common != common ||
			!slices.Equal(d.Transform, s.sources) {
			return ErrChanged
		}
		return current(ctx)
	}
	bridge := offlinepull.Bridge{Local: pullflow.EncryptedLab{Registry: s.registry}, Authorize: authorize, Guard: j.Guard,
		Final: func(ctx context.Context, d offlinepull.Decision) error {
			data, err := j.Data.Read(ctx)
			if err != nil {
				return err
			}
			if _, err = j.Protected().CheckReplay(ctx, data.Generation, transform); err != nil {
				return err
			}
			return authorize(ctx, d)
		}}
	out, err := bridge.Run(t.Context(), action, target, s.received.Data, replay)
	must(t, err)
	if out.Incoming != target.Span.Tip || out.Outer.String() != target.Checkpoint.Commit || out.Outer.Format() == out.Incoming.Format() {
		t.Fatal("mixed outer and inner tips")
	}
	s.retained = out.Replay
	return out
}

func (s *writerReplaySession) assertBlocked(t *testing.T, peer *replayWriter, conflict offlinepull.Result) {
	t.Helper()
	ctx := t.Context()
	repo, err := gitraw.Discover(ctx, s.target.Root)
	must(t, err)
	if !errors.Is(pullflow.RequireIdle(repo), pullflow.ErrActiveReplay) {
		t.Fatal("missing active replay interlock")
	}
	hold, err := s.decisions.Read(ctx)
	must(t, err)
	if hold.Active() {
		t.Fatal("unexpected protected decision")
	}
	index := s.file(t, ".git/index")
	// Refuse the original tip and the checked-out private tip before a
	// new observation or an export can create any publication intent.
	for _, tip := range []gitraw.OID{s.target.Original, conflict.Head} {
		assertOrdinaryBlocked(t, &s.incrementalWriter, s.host, s.target.Checkpoint, tip)
	}
	data, err := s.decisions.Data.Read(ctx)
	must(t, err)
	if len(data.Attempts) != 0 || s.transfers.calls != 0 || !bytes.Equal(index, s.file(t, ".git/index")) {
		t.Fatal("active replay allowed publication or changed the draft")
	}
	must(t, peer.reader.CheckHead(ctx, s.target.Checkpoint))
}
