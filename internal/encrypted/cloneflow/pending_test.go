//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Add a signed pending authorization to a private fixture in memory.
// No policy material is prepared, no update is sent, and no active
// authority can follow from the historical test vector.
func pendingVector(t *testing.T, f *fixture, p publication, data outergit.Entry) []outergit.Entry {
	t.Helper()
	r := f.publisher
	prev, e := wire.RecordID(data.Record, data.Signature)
	must(t, e)
	rec := wire.Record{Binding: r.wirePin(), Sequence: 4, Revision: 1, Epoch: 1, Kind: wire.Authorize, Policy: p.release.Result.Policy,
		Previous: prev, Parent: data.ID, Target: hash([]byte("withheld policy")), Deadline: time.Now().Unix() - 1}
	exact, err := rec.MarshalText()
	must(t, err)
	raw, sig, err := r.profile.Sign(t.Context(), rec, f.cfg.Root, func(ctx context.Context, kind string, b []byte) ([]byte, error) {
		if ctx.Err() != nil || kind != wire.Authorize || !bytes.Equal(exact, b) {
			return nil, ErrTrust
		}
		return ed25519.Sign(f.admin, b), nil
	})
	must(t, err)
	env := outergit.Envelope{Kind: outergit.Authorize, Record: raw, Signature: sig}
	oid, err := outergit.CommitID(r.dst.Format, data.ID, env)
	must(t, err)
	return []outergit.Entry{p.entries[0], p.entries[1], data, {ID: oid, Parent: data.ID, Envelope: env}}
}

func TestPendingAuthorizationAuditsWithoutReleasingData(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	ctx := t.Context()
	p := f.publish(t)
	cp := p.release.Result
	r := f.publisher
	// Provision an independently signed minimum before the pending A.
	invite := issue(t, r.profile, evidence.Plan{Purpose: evidence.Invitation, Operation: nonce(), Subject: cp,
		Grant: f.member.Grant, Scope: hash([]byte(p.receipt + "pending-inspection")), Expires: f.expires - 60}, "administrator", "member")
	pin := clonejournal.Pin{Binding: cp.Binding, Checkout: hash([]byte("observer")), Branch: "refs/heads/observer",
		Approval: hash(invite.raw), Minimum: cp, Grant: f.member.Grant}
	j := journal(t, pin)
	state, err := j.Create(ctx, func(ctx context.Context, got clonejournal.Pin) error {
		if got != pin || got.Minimum != invite.plan.Subject || got.Grant != invite.plan.Grant {
			return ErrTrust
		}
		_, e := invite.to.Receive(ctx, invite.plan, invite.raw, nil)
		return e
	})
	must(t, err)
	state, _, err = r.Receive(ctx, j, state.Generation, f.member, nil)
	must(t, err)
	line := pendingVector(t, f, p, p.entries[2])
	_, err = j.Receive(ctx, state.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, k clonejournal.Keep) (clonejournal.Audit, error) {
		var zero clonejournal.Audit
		receiver, e := r.profile.NewReceiver(ctx, r.wirePin(), limits(), floor)
		if e != nil {
			return zero, e
		}
		walk := inbound{receiver: receiver, keep: k, floor: floor.Sequence, cursor: floor.Sequence}
		for _, entry := range line {
			if e := walk.step(ctx, entry); e != nil {
				return zero, e
			}
		}
		if e := receiver.Finish(); e != nil {
			return zero, e
		}
		v, e := r.audit(ctx, line, floor, f.member, time.Now().Unix())
		if e != nil || v.result.Data != nil || v.floor != cp || v.result.Checkpoint.Tip != cp.Tip || v.result.Checkpoint.Target == "" {
			return zero, ErrAudit
		}
		return clonejournal.Audit{Floor: v.floor, Head: v.result.Checkpoint, Tail: walk.links, Digest: v.result.Digest, PolicyExpires: v.result.Expires}, nil
	})
	if !errors.Is(err, clonejournal.ErrPending) {
		t.Fatal("missing verified pending receipt")
	}
	retained, err := j.Read(ctx)
	must(t, err)
	if retained.Observed != state.Observed || !retained.RefreshRequired || len(retained.Holds) != 1 ||
		retained.Pending.Head.Commit != line[3].ID || retained.Pending.Head.Tip != cp.Tip || retained.Pending.Digest == "" ||
		retained.Pending.Head.Target != retained.Holds[0].Target || retained.Pending.Head.Deadline >= retained.Pending.At {
		t.Fatal("pending authorization became live or lost its freeze")
	}
	if _, err := j.BeginInstall(ctx, retained.Generation, nonce()); !errors.Is(err, clonejournal.ErrBlocked) {
		t.Fatal("installed a frozen checkout")
	}

	// A valid administrative signature cannot hide an invalid intermediate
	// inner transition, even at a tip from which no data may be released.
	invalid := pendingVector(t, f, p, invalidTransition(t, f, p))
	if v, err := r.audit(ctx, invalid, wire.RestrictiveFloor{Creation: true}, f.member, time.Now().Unix()); !errors.Is(err, errInnerHistory) || v != (verifiedLine{}) {
		t.Fatal("pending audit skipped the inner history or returned a partial result")
	}
}
