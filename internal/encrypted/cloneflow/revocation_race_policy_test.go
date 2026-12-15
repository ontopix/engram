//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/policychange"
)

func activateRevocation(t *testing.T, c *membershipChange, base Result, w *incrementalWriter, q *revocationReceiver) (evidence.Checkpoint, string) {
	t.Helper()
	ctx, r, j := t.Context(), c.f.publisher, c.j
	env := c.membershipPrepare(t)
	s, head := c.state, c.delivery.Policy
	if base.Checkpoint != s.Floor || head.Tip != base.Checkpoint.Tip || !c.membershipSend(t, s.Pending, head, env, "") {
		t.Fatal("revocation changed the reviewed data lineage")
	}
	inc := adminjournal.Inclusion{Attempt: c.release.Attempt, Parent: s.Pending, Head: head,
		Audit: membershipDigest("signed readback", s.Pending, head, c.intent.PolicyDigest)}
	s, err := j.KeepPolicy(ctx, s.Generation, inc, membershipVerify(r, s, head, inc))
	must(t, err)
	if !s.Frozen() || s.Floor != base.Checkpoint || c.f.writer != nil {
		t.Fatal("P read-back lifted the pause")
	}
	_, got, err := c.author.membershipRead(ctx, head)
	must(t, err)
	if got.Data.OperationID() != base.Data.OperationID() || got.Data.Range() != base.Data.Range() || got.Expires != c.proposed.Expires {
		t.Fatal("rotation changed the preceding data")
	}
	inc.Audit = got.Digest
	confirmed := adminjournal.Confirmation{Inclusion: inc}
	s, err = j.ConfirmPolicy(ctx, s.Generation, confirmed, membershipVerify(r, s, head, confirmed))
	must(t, err)
	if !s.Frozen() || s.Floor != head || s.Pending.Sequence != 0 || s.Audit != got.Digest || c.f.writer != nil {
		t.Fatal("rotation skipped the writer pause")
	}
	// The pause bound the upload before this A/P pair. Match its inventory
	// again at Resume, including the independent inclusion audit for D-first.
	if len(c.transfers) < 2 {
		t.Fatal("missing authorization or policy transfer")
	}
	priorTransfers := c.transfers[:len(c.transfers)-2]
	var loss datajournal.Receipt
	var resume adminjournal.Comparison
	var checked datajournal.Phase
	tryResume := func() (adminjournal.State, error) {
		resume, err = c.observer.membershipCompare(ctx, t, c.release, head, got.Digest)
		must(t, err)
		return j.Resume(ctx, s.Generation, resume, func(ctx context.Context, before adminjournal.State, x adminjournal.Comparison) error {
			if err := membershipVerify(r, s, head, resume)(ctx, before, x); err != nil {
				return err
			}
			data, err := q.log.Read(ctx)
			last, a := data.Last(), q.upload
			if err != nil || len(data.Attempts) != 1 || !q.consumed || !c.membershipFenced(before) ||
				last.Intent != a.Intent || last.Dispatch != a.Dispatch {
				return ErrTrust
			}
			checked = last.Phase
			rec := last.Receipt
			if last.ClosedAt < a.Dispatch.At || rec.Attempt != a.Attempt || rec.Operation != a.Child.Operation || rec.Parent != a.View.Head {
				return ErrTrust
			}
			var paused datajournal.Attempt
			switch last.Phase {
			case datajournal.Confirmed:
				if base.Checkpoint != a.Child.Head || rec.Head != base.Checkpoint || rec.Child != a.Child || rec.Occurrences != 1 {
					return ErrTrust
				}
				paused = last
			case datajournal.Lost:
				if base.Checkpoint != a.View.Head || rec != loss || rec.Head != head || rec.Child.Head != c.intent.Authorization || rec.Occurrences != 0 {
					return ErrTrust
				}
				paused = a
			default:
				return ErrTrust
			}
			inventory := q.transferInventory(c.genesis.receipt, priorTransfers, paused, q.signature)
			if before.Stops[len(before.Stops)-1].Pause.Transfers != inventory {
				return ErrTrust
			}
			return nil
		})
	}
	if base.Checkpoint == q.upload.View.Head {
		// Lose local barrier evidence after A won. Even a fresh comparison
		// on the verified rotation must leave this Unknown upload frozen.
		saved := q.fencedAt
		q.fencedAt = 0
		if _, e := tryResume(); !errors.Is(e, adminjournal.ErrInvalid) || checked != datajournal.Unknown {
			t.Fatal("resume bypassed the unresolved data journal")
		}
		s, err = j.Read(ctx)
		must(t, err)
		data, e := q.log.Read(ctx)
		must(t, e)
		stop := s.Stops[len(s.Stops)-1]
		if !s.Frozen() || !c.membershipFenced(s) || stop.ResumedAt != 0 || len(stop.ResumeAttempts) != 0 || data.Last() != q.upload {
			t.Fatal("failed resume released a signer or lost the outstanding upload")
		}
		q.fencedAt = saved
		loss = reconcileRevocationLoss(t, c, w, q, got)
	}
	s, err = tryResume()
	must(t, err)
	c.state, err = j.Read(ctx)
	must(t, err)
	stop, last := s.Stops[len(s.Stops)-1], s.Changes[len(s.Changes)-1]
	if !reflect.DeepEqual(s, c.state) || s.Frozen() || !reflect.DeepEqual(s.Active, c.proposed) || last.Confirmation != confirmed ||
		last.ExposedAt == 0 || last.Exposure != c.exposure || last.ConfirmedAt == 0 || stop.Resume != resume || stop.ResumedAt < resume.Observed ||
		stop.ResumedAt >= resume.Expires || !slices.Equal(stop.ResumeAttempts, []adminjournal.Comparison{resume}) {
		t.Fatal("lost exposure or early resumption")
	}
	c.f.writer, c.pausedWriter = c.pausedWriter, nil
	return head, resume.Digest
}

// The signed barrier settles the old transfer's ability to update the ref.
// Loss still requires the audited A/P suffix and independent comparison
// after that barrier. The default continuity-only adapter cannot assert it.
func reconcileRevocationLoss(t *testing.T, c *membershipChange, w *incrementalWriter, q *revocationReceiver, got Result) datajournal.Receipt {
	t.Helper()
	ctx, a := t.Context(), q.upload
	s, err := q.log.Read(ctx)
	must(t, err)
	if _, e := w.reconcile(ctx, s.Generation, a.Attempt); !errors.Is(e, datajournal.ErrUnknown) {
		t.Fatal("loss without independent closure")
	}
	s, err = q.log.Read(ctx)
	must(t, err)
	if s.Last().Witness.Head != c.intent.Authorization || s.Last().Dispatch != a.Dispatch || !s.Last().Pending() {
		t.Fatal("missing competing A or lost exposure")
	}
	proof := membershipDigest("signed receiver barrier", q.fenceBody(), q.signature)
	closure := datajournal.Closure{Attempt: a.Attempt, Operation: a.Child.Operation, Handle: a.Dispatch.Handle,
		Fence: c.state.Stops[len(c.state.Stops)-1].Pause.Fence, Method: "barrier", Proof: proof, ResolvedAt: q.fencedAt}
	m := policychange.Mandate{Attempt: a.Attempt, Scope: membershipDigest("excluded D", a.Intent, closure, got.Checkpoint), Expires: c.deadline}
	x, err := c.observer.membershipCompare(ctx, t, m, got.Checkpoint, got.Digest)
	must(t, err)
	var expected datajournal.Receipt
	resolved, err := q.log.Reconcile(ctx, s.Generation, a.Attempt, func(ctx context.Context, p datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
		if p != q.log.Pin || i != a.Intent || d != a.Dispatch || !q.consumed || q.verifyFence(ctx, c.f.publisher, q.signature) != nil ||
			x.Observed <= q.fencedAt || x.Head != got.Checkpoint || x.Attempt != a.Attempt {
			return datajournal.Receipt{}, ErrTrust
		}
		current, trail, e := w.observe(ctx)
		if e != nil || current.Checkpoint != x.Head || current.Digest != got.Digest {
			return datajournal.Receipt{}, ErrAudit
		}
		rec, e := trail.receipt(i, current)
		if e != nil || rec.Child.Head != c.intent.Authorization || rec.Occurrences != 0 {
			return datajournal.Receipt{}, ErrAudit
		}
		rec.Closure = closure
		rec.Comparison = datajournal.Comparison{Attempt: a.Attempt, Operation: a.Child.Operation, Digest: x.Digest, Head: x.Head, Observed: x.Observed, Expires: x.Expires}
		expected = rec
		return rec, nil
	})
	must(t, err)
	if resolved.Last().Phase != datajournal.Lost || resolved.Last().Dispatch != a.Dispatch || resolved.Last().Receipt != expected {
		t.Fatal("lost D was retried or lost its disclosure record")
	}
	return expected
}
