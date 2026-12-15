//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestVerifiedPendingPrefixDoesNotBecomeLive(t *testing.T) {
	j := fixture(t, false)
	ctx := t.Context()
	old := observed(t, j)
	floor := old.Observed.Head
	a, p, links, next := update(floor)
	// A2 after an intervening data record, including an expired deadline.
	a.Deadline = 99
	pending := audited(floor)
	pending.Head = evidence.Checkpoint{Binding: floor.Binding, Sequence: a.Sequence, Commit: a.OID, Record: a.ID, Policy: a.PolicyID,
		Revision: a.Revision, Epoch: a.Epoch, Target: a.Target, Deadline: a.Deadline, Tip: next.Head.Tip}
	receive := func(audit Audit, failure error) error {
		_, err := j.Receive(ctx, read(t, j).Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
			must(t, k(a, links[:2]))
			return audit, failure
		})
		return err
	}
	want(t, receive(pending, nil), ErrPending)
	got := read(t, j)
	if !got.RefreshRequired || got.Observed != old.Observed || got.Pending.Head != pending.Head ||
		got.Pending.Digest != pending.Digest || got.Pending.PolicyExpires != pending.PolicyExpires || got.Pending.At != 100 ||
		len(got.Holds) != 1 || got.Holds[0] != a || got.Receipt != "" {
		t.Fatal("wrong pending audit")
	}
	_, err := j.BeginInstall(ctx, got.Generation, short("blocked"))
	want(t, err, ErrBlocked)
	// A failed refresh cannot keep a stale positive assertion for the prefix.
	want(t, receive(pending, privateFailure), ErrInvalid)
	for _, change := range []func(*Audit){
		func(x *Audit) { x.Head.Target = hash("other") },
		func(x *Audit) { x.Head.Deadline++ },
		func(x *Audit) { x.Head.Policy = hash("different") },
		func(x *Audit) { x.Digest = "" },
		func(x *Audit) { x.Receipt = hash("unrelated") },
		func(x *Audit) { x.PolicyExpires = 100 },
		func(x *Audit) { x.PolicyExpires++ },
		func(x *Audit) { x.Head.Tip = "" },
		func(x *Audit) {
			x.Tail = []Link{{wire.Data, outer("D3"), hash("D3"), a.OID, a.ID}}
			x.Head.Commit = outer("D3")
			x.Head.Record = hash("D3")
			x.Head.Sequence++
		},
	} {
		changed := pending
		change(&changed)
		if e := receive(changed, nil); e == nil || e == ErrPending {
			t.Fatal("invalid pending prefix recorded")
		}
		if s := read(t, j); s.Pending != (PendingAudit{}) || s.Observed != old.Observed || len(s.Holds) != 1 || s.Holds[0] != a || !s.RefreshRequired {
			t.Fatal("failed audit weakened hold")
		}
	}
	// A later matching P can discharge the hold only after full verification.
	want(t, receive(pending, nil), ErrPending)
	after, err := j.Receive(ctx, read(t, j).Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		must(t, k(a, links[:2]))
		must(t, k(p, links[2:]))
		return next, nil
	})
	must(t, err)
	if after.Observed.Head != next.Head || after.Pending != (PendingAudit{}) || len(after.Holds) != 0 || after.RefreshRequired {
		t.Fatal("verified successor not recorded")
	}
}
