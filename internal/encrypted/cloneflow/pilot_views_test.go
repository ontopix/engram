//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Separate comparison model. The real pinned service accepts just one
// child. Model a second observer seeing the sibling as its tip by feeding
// its exact signed ciphertext vector into a fresh private verification
// journal. Never redirect a transport, replace a pin, move the live ref,
// or present this test-only observation as a service receipt.
func pilotSibling(t *testing.T, observer membershipClient, p publication, u *pilotUpload) clonejournal.Observation {
	t.Helper()
	ctx := t.Context()
	// Reuse only the pack inspection helper. It checks the raw commit ID
	// in a disposable bare database with no reference to the shared store.
	packet := revocationReceiver{want: u.want, upload: u.upload, pack: u.pack}
	payload := packet.ciphertext(t)
	child := outergit.Entry{ID: u.want.Tip, Parent: u.want.Expected, Envelope: outergit.Envelope{
		Kind: outergit.Data, Record: u.record, Signature: u.signature, Payloads: map[string][]byte{"parts/00000000": payload}}}
	line := append(p.entries[:], child)
	parent := ""
	for _, entry := range line {
		id, err := outergit.CommitID(u.want.Format, parent, entry.Envelope)
		if err != nil || entry.Parent != parent || entry.ID != id {
			t.Fatal("synthetic view has an invalid outer edge")
		}
		parent = id
	}
	base := p.release.Result
	state, err := observer.log.Read(ctx)
	must(t, err)
	if observer.log.Pin.Minimum != base || state.Observed.At != 0 || child.Parent != base.Commit {
		t.Fatal("wrong independent floor")
	}
	state, err = observer.log.Receive(ctx, state.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, keep clonejournal.Keep) (clonejournal.Audit, error) {
		r := observer.reader
		receiver, e := r.profile.NewReceiver(ctx, r.wirePin(), limits(), floor)
		if e != nil {
			return clonejournal.Audit{}, e
		}
		cursor := inbound{receiver: receiver, keep: keep, floor: floor.Sequence, cursor: floor.Sequence}
		for _, entry := range line {
			if e := cursor.step(ctx, entry); e != nil {
				return clonejournal.Audit{}, e
			}
		}
		if e := receiver.Finish(); e != nil {
			return clonejournal.Audit{}, e
		}
		v, e := r.audit(ctx, line, floor, observer.key, time.Now().Unix())
		if e != nil || v.floor != base || v.result.Checkpoint != u.upload.Child.Head || v.result.Data == nil ||
			v.result.Data.OperationID() != u.upload.Child.Operation || v.result.Data.Range().Base.String() != base.Tip ||
			v.result.Data.Range().Tip.String() != u.upload.Tip || v.trail.positions[len(line)-1].writer != u.upload.Child.Writer {
			return clonejournal.Audit{}, ErrAudit
		}
		return clonejournal.Audit{Floor: v.floor, Head: v.result.Checkpoint, Digest: v.result.Digest,
			PolicyExpires: v.result.Expires, Tail: cursor.links}, nil
	})
	must(t, err)
	if state.RefreshRequired || state.Observed.Head != u.upload.Child.Head || len(state.Holds) != 0 || state.Observed.Digest == "" {
		t.Fatal("second view did not pass the full history audit")
	}
	return state.Observed
}

// Both journals verified a single edge from the same independently pinned
// parent. This check is deliberately limited to that case. The host holds
// the binding exclusively from comparison through persistence. It must not
// ask the service to confirm its own fork before recording a conflict.
func pilotBlockSibling(ctx context.Context, admin adminjournal.Journal, live, model clonejournal.Journal) error {
	base := live.Pin.Minimum
	if base != model.Pin.Minimum || base.Binding != admin.Binding || live.Dir == model.Dir {
		return ErrTrust
	}
	left, err := live.Read(ctx)
	if err != nil {
		return err
	}
	right, err := model.Read(ctx)
	if err != nil {
		return err
	}
	a, b := left.Observed.Head, right.Observed.Head
	if a.Binding != base.Binding || b.Binding != base.Binding || a.Sequence != base.Sequence+1 || b.Sequence != a.Sequence ||
		a.Commit == b.Commit || a.Record == b.Record || left.Observed.At == 0 || right.Observed.At == 0 {
		return ErrAudit
	}
	before, err := admin.Read(ctx)
	if err != nil {
		return err
	}
	_, err = admin.Block(ctx, before.Generation, b, func(ctx context.Context, s adminjournal.State, conflict evidence.Checkpoint) error {
		if s.Floor != base || conflict != b {
			return ErrTrust
		}
		for _, view := range []struct {
			j clonejournal.Journal
			s clonejournal.State
		}{{live, left}, {model, right}} {
			current, err := view.j.Read(ctx)
			if err != nil || current.Generation != view.s.Generation || current.Observed != view.s.Observed {
				return ErrChanged
			}
		}
		return ctx.Err()
	})
	return err
}

func TestPilotDivergentViews(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	f := fixtureFor(t, "sha1", "sha256")
	f.expires = time.Now().Add(30 * time.Minute).Unix()
	f.addIndependentWriter(t)
	p := f.publish(t)
	base := p.release.Result
	admin := incrementAdministration(t, f, p)
	keys := additionalWriter{signing: f.writer, material: f.author}
	a := newReplayWriter(t, f, p, admin, keys, "alpha")
	b := newReplayWriter(t, f, p, admin, *f.additional, "beta")
	// This independent copy has no outstanding transfers. Its standing
	// permission must fail specifically because the host froze the binding.
	control := newReplayWriter(t, f, p, admin, keys, "control")
	permission := bindSource(t, &control.incrementalWriter, control.host, p)
	permission.grant = bindinggate.Request{ID: hash([]byte(nonce())), Mode: bindinggate.Automatic, Action: bindinggate.Synchronize,
		Tip: base.Tip, Expires: f.expires - 65}
	must(t, control.permission.Grant(ctx, permission.grant))
	control.host.automaticGrant = permission.grant.ID
	tip := control.accept(t, replayOwn, "Unpublished automatic candidate")
	request, _ := control.host.authorize(t, &control.incrementalWriter, base, tip)
	grant := permission.grant
	grant.Tip = tip.String()
	must(t, control.permission.Preflight(ctx, grant))

	live := membershipInvite(t, f.cfg, f.member, base, p.receipt, f.expires-60)
	model := membershipInvite(t, f.cfg, f.author, base, p.receipt, f.expires-60)
	left := pilotPrepare(t, a, base, a.accept(t, replayOwn, "First sibling"))
	right := pilotPrepare(t, b, base, b.accept(t, replayShared, "Second sibling"))
	won, lost := pilotRace(t, left, right)
	actual, _, err := live.membershipRead(ctx, won.upload.Child.Head)
	must(t, err)
	// Confirm that the live view and permission work before the fork.
	challenge := func(view clonejournal.Observation) (adminjournal.Comparison, error) {
		m := policychange.Mandate{Attempt: nonce(), Scope: membershipDigest("pilot compare", base, view), Expires: f.expires - 60}
		return live.membershipCompare(ctx, t, m, view.Head, view.Digest)
	}
	ok, err := challenge(actual.Observed)
	must(t, err)
	first := actual.Observed.Head
	if ok.Head != first || ok.Digest == "" {
		t.Fatal("missing comparison control")
	}
	prior, err := live.log.Read(ctx)
	must(t, err)
	must(t, control.permission.Preflight(ctx, grant))
	alternate := pilotSibling(t, model, p, lost)
	second := alternate.Head
	if first.Tip == second.Tip || first.Policy != second.Policy || actual.Observed.Digest == alternate.Digest {
		t.Fatal("expected distinct authenticated children of the same ancestor")
	}

	// Lose the entire synthetic service after authentication. Record the
	// restriction locally before any retry, permission check or new scan.
	offline := filepath.Join(private(t), "offline")
	must(t, os.Rename(f.cfg.Bare, offline))
	must(t, pilotBlockSibling(ctx, admin, live.log, model.log))
	if f.publisher.CheckHead(ctx, first) == nil {
		t.Fatal("service remained reachable during the conflict")
	}
	blocked, err := admin.Read(ctx)
	must(t, err)
	if !blocked.Frozen() || blocked.Floor != base || blocked.Conflict != second ||
		!errors.Is(control.permission.Preflight(ctx, grant), bindinggate.ErrDenied) {
		t.Fatal("reopening offline lost the authenticated fork")
	}

	// Reconnecting to the original child cannot clear either the contrary
	// observation or the block. The independent exchange still refuses it.
	must(t, os.Rename(offline, f.cfg.Bare))
	must(t, f.publisher.CheckHead(ctx, first))
	refusal, err := challenge(alternate)
	if !errors.Is(err, evidence.ErrUnresolved) || refusal != (adminjournal.Comparison{}) {
		t.Fatal("independent comparison accepted siblings")
	}
	retained, err := live.log.Read(ctx)
	must(t, err)
	other, err := model.log.Read(ctx)
	must(t, err)
	if retained.Observed.Head != first || retained.Observed.Digest != actual.Observed.Digest || retained.Generation <= prior.Generation ||
		other.Observed != alternate || other.RefreshRequired || retained.RefreshRequired {
		t.Fatal("comparison lost one of the opposing checkpoints")
	}
	reopened, err := admin.Read(ctx)
	must(t, err)
	if !reopened.Frozen() || reopened.Conflict != second || reopened.Generation != blocked.Generation ||
		!errors.Is(control.permission.Preflight(ctx, grant), bindinggate.ErrDenied) {
		t.Fatal("fork did not stop automatic use of the enrolled route")
	}
	seed, err := control.acquisition.Read(ctx)
	must(t, err)
	data, err := control.decisions.Data.Read(ctx)
	must(t, err)
	_, draft, err := control.prepare(ctx, data.Generation, request, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error) {
		t.Fatal("fork reached automatic export")
		return nil, ErrTrust
	})
	if !errors.Is(err, ErrTrust) || draft != nil {
		t.Fatal("fork allowed automatic preparation")
	}
	after, err := control.acquisition.Read(ctx)
	must(t, err)
	final, err := control.decisions.Data.Read(ctx)
	must(t, err)
	if len(final.Attempts) != 0 || control.transfers.calls != 0 || after.Generation != seed.Generation {
		t.Fatal("automatic attempt escaped the freeze")
	}
	checkClean(t, control.order.destination, tip.String())
	must(t, f.publisher.CheckHead(ctx, first))
	t.Log("Independent comparison refused fully audited sibling views. Both checkpoints retained, automation frozen. The second view is a private model.")
}
