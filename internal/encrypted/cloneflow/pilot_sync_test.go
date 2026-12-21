//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncstate"
)

// The earlier replay fixture requires an empty publication log. Here both
// journals must retain exactly one fully reconciled attempt. Only the loser
// may replay. The winner may later fast-forward through that exact D2.
func pilotIntegrate(t *testing.T, w *replayWriter, prior datajournal.Attempt, received Result) gitraw.OID {
	t.Helper()
	ctx := t.Context()
	original, err := gitraw.ParseOID(gitraw.ObjectFormat(w.host.pin.Inner), prior.Tip)
	must(t, err)
	checkClean(t, w.order.destination, original.String())
	config := w.file(t, ".git/config")
	observed, err := w.acquisition.Read(ctx)
	must(t, err)
	span := received.Data.Range()
	var order replayOrder
	var transform []gitraw.OID
	switch prior.Phase {
	case datajournal.Lost:
		if prior.Receipt.Head != received.Checkpoint || prior.Receipt.Child.Operation != received.Data.OperationID() ||
			prior.Receipt.Occurrences != 0 || prior.Receipt.Comparison.Observed <= prior.Receipt.Closure.ResolvedAt {
			t.Fatal("missing independent closure before replay")
		}
		session := w.replaySession(t, received, original)
		order = session.review(t, offlinepull.Integrate)
		transform = []gitraw.OID{original}
		if !slices.Equal(session.sources, transform) {
			t.Fatal("unexpected original replay line")
		}
	case datajournal.Confirmed:
		if prior.Receipt.Head != prior.Child.Head || prior.Receipt.Occurrences != 1 || span.Base != original ||
			received.Checkpoint.Sequence != prior.Child.Head.Sequence+1 {
			t.Fatal("catch-up did not start at the confirmed child")
		}
		order = replayOrder{action: offlinepull.Integrate, generation: observed.Generation, index: sha256.Sum256(w.file(t, ".git/index")),
			target: offlinepull.Target{Root: w.order.destination, Branch: w.order.branch, Original: original, Checkpoint: received.Checkpoint,
				OperationID: received.Data.OperationID(), Span: span}}
	default:
		t.Fatal("cannot integrate with pending evidence")
	}
	j := w.decisions
	clock := &transferClock{Host: w.host}
	current := func(ctx context.Context) error {
		held, _, e := advisorylock.Inspect(syncstate.OperationLockPath(filepath.Join(w.order.destination, ".git")))
		if e != nil || !held || !w.host.readAllowed || w.host.pin != j.Data.Pin || w.host.checkAdministration(ctx) != nil ||
			w.eligible(ctx, &received) != nil {
			return ErrTrust
		}
		if _, e := w.order.match(w.reader, w.acquisition.Pin, w.invite); e != nil {
			return e
		}
		info, e := os.Stat(w.order.destination)
		if e != nil || !os.SameFile(info, w.host.root) {
			return ErrChanged
		}
		acquired, e := w.acquisition.Read(ctx)
		if e != nil || acquired.Generation != order.generation || acquired.Installation.Attempt != "" ||
			!exactObservation(acquired, received) {
			return ErrChanged
		}
		admin, e := w.host.administration.Read(ctx)
		if e != nil || admin.Frozen() || admin.Floor != w.order.minimum || admin.Floor.Policy != received.Checkpoint.Policy ||
			admin.Active.Expires != received.Expires {
			return ErrTrust
		}
		data, e := j.Data.Read(ctx)
		if e != nil || len(data.Attempts) != 1 || data.Last() != prior {
			return ErrChanged
		}
		clock.high = max(clock.high, admin.TimeFloor, acquired.TimeFloor, data.TimeFloor)
		at, e := clock.Now(ctx)
		if e != nil || at >= min(w.order.expires, received.Expires) {
			return ErrTrust
		}
		return ctx.Err()
	}
	r := datajournal.Replay{Base: span.Base.String(), Tip: original.String(), Onto: span.Tip.String()}
	if len(transform) != 0 {
		j.Data.Host = writerReplayApproval{clock, w.host.pin, r, current}
	}
	authorize := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Target != order.target || d.Action != order.action || d.Index != order.index || d.Replay != order.replay ||
			d.Common != span.Base || !slices.Equal(d.Transform, transform) {
			return ErrChanged
		}
		return current(ctx)
	}
	bridge := offlinepull.Bridge{Local: pullflow.EncryptedLab{Registry: w.registry}, Authorize: authorize, Guard: j.Guard,
		Final: func(ctx context.Context, d offlinepull.Decision) error {
			if len(transform) != 0 {
				data, e := j.Data.Read(ctx)
				if e != nil {
					return e
				}
				if _, e = j.Protected().CheckReplay(ctx, data.Generation, r); e != nil {
					return e
				}
			}
			return authorize(ctx, d)
		}}
	out, err := bridge.Run(ctx, order.action, order.target, received.Data, order.replay)
	must(t, err)
	if out.Incoming != span.Tip || out.Outer.String() != received.Checkpoint.Commit || out.Replay != [32]byte{} ||
		len(out.Conflicts) != 0 || out.Replayed != len(transform) || w.transfers.calls != 1 ||
		!bytes.Equal(config, w.file(t, ".git/config")) {
		t.Fatal("unexpected integration effect")
	}
	if prior.Phase == datajournal.Confirmed {
		if out.State != "fast-forwarded" || out.Head != span.Tip {
			t.Fatal("lagging writer failed to fast-forward")
		}
	} else if out.State != "replayed" || out.Head == original || out.Head == span.Tip ||
		string(git(t, w.order.destination, "rev-parse", "HEAD^")) != span.Tip.String()+"\n" {
		t.Fatal("wrong replay parent")
	}
	checkClean(t, w.order.destination, out.Head.String())
	repo, err := gitraw.Discover(ctx, w.order.destination)
	must(t, err)
	must(t, pullflow.RequireIdle(repo))
	data, err := j.Data.Read(ctx)
	must(t, err)
	retained, err := w.acquisition.Read(ctx)
	must(t, err)
	if repo.HeadRef != w.order.branch || len(data.Attempts) != 1 || data.Last() != prior ||
		retained.Generation != observed.Generation || retained.Observed != observed.Observed {
		t.Fatal("integration changed the pinned branch, initial attempt or observation")
	}
	must(t, w.reader.CheckHead(ctx, received.Checkpoint))
	return out.Head
}

// The rejected child stays spent. The explicit new action uses a fresh
// permission, only the rebased suffix and the verified winning parent.
func pilotSendSuffix(t *testing.T, w, peer *replayWriter, prior datajournal.Attempt, tip gitraw.OID) (datajournal.Attempt, Result) {
	t.Helper()
	ctx := t.Context()
	parent := prior.Receipt.Head
	log := w.decisions.Data
	before, err := log.Read(ctx)
	must(t, err)
	if prior.Phase != datajournal.Lost || len(before.Attempts) != 1 || before.Last() != prior || w.transfers.calls != 1 {
		t.Fatal("unsettled previous attempt")
	}
	req, export := w.host.authorize(t, &w.incrementalWriter, parent, tip)
	state, draft, err := w.prepare(ctx, before.Generation, req, export)
	must(t, err)
	if draft == nil || state.Last().Phase != datajournal.Prepared || req.Authority.MaxAttempts != 1 || req.RetryOf != "" ||
		req.Authority.Grant == prior.Authority.Grant || state.Last().Child.Operation == prior.Child.Operation ||
		state.Last().Child.Range.Base != parent.Tip || state.Last().Child.Range.Tip != tip.String() {
		t.Fatal("unreviewed or duplicate suffix")
	}
	sent, err := w.handoff(ctx, state, draft, w.transfers, hash([]byte(nonce())))
	must(t, err)
	if !sent.ExactReadback || sent.Expected != parent.Commit || w.transfers.calls != 2 {
		t.Fatal("wrong suffix transfer")
	}
	state, err = log.Read(ctx)
	must(t, err)
	done, err := w.reconcile(ctx, state.Generation, req.Attempt)
	must(t, err)
	a := done.Last()
	if len(done.Attempts) != 2 || done.Attempts[0] != prior || a.Phase != datajournal.Confirmed || a.Receipt.Occurrences != 1 ||
		a.Receipt.Head != a.Child.Head || a.Receipt.Parent != parent || a.Child.Writer != hash(w.writer) {
		t.Fatal("lost original evidence or suffix inclusion")
	}
	received, trail, err := peer.observe(ctx)
	must(t, err)
	receipt, err := trail.receipt(a.Intent, received)
	must(t, err)
	if receipt != a.Receipt || trail.activeWriter != hash(peer.writer) || received.Data.OperationID() != a.Child.Operation ||
		received.Data.Range().Tip != tip {
		t.Fatal("lagging writer failed to authenticate D3")
	}
	return a, received
}
