//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// The transport verifier knows the original audited writer and the reviewed
// empty successor roster. Only the incoming custodian can audit P2 privately.
type custodyChannel struct {
	base   evidence.Checkpoint
	writer wire.Writer
}

func (c custodyChannel) custodySigned(ctx context.Context, r *Reader, b outergit.Binding, line []outergit.Entry, want evidence.Checkpoint) (*wire.SignedHistory, error) {
	if b != r.dst || want.Binding != r.binding || want.Binding != c.base.Binding || len(line) < 3 ||
		int64(len(line)) != want.Sequence || line[2].ID != c.base.Commit || want.Tip != c.base.Tip {
		return nil, ErrChanged
	}
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
	if err != nil {
		return nil, err
	}
	roster := map[string][]wire.Writer{c.base.Policy: {c.writer}}
	if want.Policy != c.base.Policy {
		roster[want.Policy] = []wire.Writer{}
	}
	signed, err := admin.VerifyWriters(ctx, roster)
	if err != nil {
		return nil, err
	}
	h := signed.Head()
	if h.OID != want.Commit || h.ID != want.Record || h.PolicyID != want.Policy || h.DataID != c.base.Record ||
		h.Revision != want.Revision || h.Epoch != want.Epoch || h.Sequence != want.Sequence || h.Target != want.Target ||
		h.Deadline != want.Deadline || h.Frozen != (want.Target != "") {
		return nil, ErrAudit
	}
	return signed, nil
}

// Always fetch the complete accepted bytes on a fresh client. Do not retain
// borrowed buffers or release even the ciphertext until the ref is stable.
func (c custodyChannel) custodyFetch(ctx context.Context, r *Reader, head evidence.Checkpoint) ([]outergit.Entry, error) {
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return nil, err
	}
	var entries []outergit.Entry
	client := outergit.Client{Binding: r.dst, Transport: tx, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if _, err := c.custodySigned(ctx, r, b, line, head); err != nil {
			return err
		}
		for _, entry := range line {
			entries = append(entries, custodyCopy(entry))
		}
		return nil
	}}
	tip, err := client.Observe(ctx, c.base.Commit)
	if err != nil || tip != head.Commit {
		return nil, ErrAudit
	}
	return entries, nil
}

func (c custodyChannel) custodyComparison(t *testing.T, r *Reader, head evidence.Checkpoint, mandate policychange.Mandate, at int64) adminjournal.Comparison {
	t.Helper()
	x := custodyChallenge(t, r, head, head, mandate, at, func(ctx context.Context) ([]outergit.Entry, error) {
		return c.custodyFetch(ctx, r, head)
	})
	return adminjournal.Comparison{Attempt: mandate.Attempt, Head: x.Head, Digest: x.Digest, Observed: x.Observed, Expires: x.ValidUntil}
}

// Serialize both handoffs with the single synthetic writer fence. A has a
// one-shot dispatch CAS. P needs a previously committed exposure and the
// exact instruction. Neither gate borrows authority from expired membership.
type custodyDispatch struct {
	custodyChannel
	j        adminjournal.Journal
	hold     *custodyHold
	approval adminjournal.Approval
	release  adminjournal.Release
}

func (d custodyDispatch) custodySend(t *testing.T, r *Reader, s adminjournal.State, env outergit.Envelope) adminjournal.State {
	t.Helper()
	ctx := t.Context()
	a := d.approval
	parent, head := a.Parent, a.Authorization
	policy := env.Kind == outergit.Policy
	if policy {
		parent, head = d.release.Parent, d.release.Result
	}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	watch := &membershipTransport{Transport: tx}
	var staged *wire.SignedHistory
	client := outergit.Client{Binding: r.dst, Transport: watch, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if int64(len(line)) == parent.Sequence {
			_, err := d.custodySigned(ctx, r, b, line, parent)
			return err
		}
		checked, err := d.custodySigned(ctx, r, b, line, head)
		staged = checked
		return err
	}}
	want := outergit.Update{Binding: r.dst, Expected: parent.Commit, Tip: head.Commit, Kind: env.Kind}
	sent, err := client.Advance(ctx, parent.Commit, func(ctx context.Context, got outergit.Update) error {
		if got != want || staged == nil || r.CheckHead(ctx, parent) != nil {
			return ErrTrust
		}
		if !policy {
			dispatch := adminjournal.Dispatch{Attempt: a.Attempt.ID, Evidence: membershipDigest("custody A", want, a.Recovery)}
			next, err := d.j.DispatchAuthorization(ctx, s.Generation, dispatch, membershipVerify(r, s, parent, dispatch))
			if err != nil {
				return err
			}
			s = next
		}
		actual, err := d.j.Read(ctx)
		if err != nil || !reflect.DeepEqual(actual, s) || !s.Frozen() || len(s.Changes) != 1 || len(s.Stops) != 1 ||
			s.Stops[0].PausedAt == 0 || s.Stops[0].ResumedAt != 0 || s.Floor != d.base || !d.hold.frozen ||
			!d.hold.custodyIntact(ctx, d.base) || d.hold.audit != a.Recovery.Audit {
			return ErrTrust
		}
		current := s.Changes[0]
		if !reflect.DeepEqual(current.Approval, a) || current.DispatchedAt == 0 || current.ClosedAt != 0 || current.DeniedAt != 0 ||
			!slices.Contains(s.Spent, a.Proofs[0].Nonce) {
			return ErrTrust
		}
		until := min(a.Attempt.Expires, a.Independent.Expires, a.Proofs[0].Expires, a.Proposed.Expires, d.hold.comparison.ValidUntil)
		if policy {
			if current.Release != d.release || current.ExposedAt == 0 || current.Exposure.Head != parent ||
				s.Pending != parent || d.hold.exposure.Policy != head || current.LatestInstruction() != d.release.Instruction {
				return ErrTrust
			}
			until = min(until, d.release.Attempt.Expires, d.release.Instruction.Expires, current.Exposure.Expires, d.hold.exposure.Comparison.ValidUntil)
		} else if current.ExposedAt != 0 || current.AuthorizedAt != 0 || len(env.Payloads) != 0 {
			return ErrTrust
		}
		return staged.CheckDispatch(wire.Dispatch{Parent: parent.Commit, Previous: parent.Record, Now: func() (time.Time, error) {
			at, err := d.j.Now(ctx)
			if err != nil || at < s.TimeFloor || at >= until {
				return time.Time{}, adminjournal.ErrTime
			}
			return time.Unix(at, 0), nil
		}})
	}, env)
	must(t, err)
	if sent.Update != want || watch.calls != 1 || watch.objects != uint32(4+len(env.Payloads)) ||
		sent.Dispatch != outergit.TransferPossible || !sent.Local.Closed || !sent.Local.CASAttempted || !sent.ExactReadback {
		t.Fatal("expected one isolated conditional update and exact signed read-back")
	}
	return s
}
