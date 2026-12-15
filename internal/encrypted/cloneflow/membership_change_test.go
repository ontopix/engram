//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One ordinary, serialized A/P change. There is no handover instruction,
// recovery session, supersession or permission to dispatch a second time.
type membershipChange struct {
	*membershipLab
	review                   policychange.Review
	deadline                 int64
	proposed                 adminjournal.Policy
	writers                  map[string][]wire.Writer
	nextWriters              []wire.Writer
	nextSigner               ed25519.PrivateKey
	proofs                   []adminjournal.Proof
	signedA, target, signedP string
	a                        outergit.Envelope
	pending                  *policychange.Pending
	intent                   policychange.Intent
	approval                 adminjournal.Approval
	release                  policychange.Mandate
	comparison               policychange.Comparison
	delivery                 policychange.Delivery
	exposure                 adminjournal.Comparison
	withdrawn                bool
}

func (c *membershipChange) membershipAuthority(ctx context.Context, policy bool) error {
	s, m := c.state, c.review
	stop := s.Stops[len(s.Stops)-1]
	if c.withdrawn || !s.Frozen() || stop.PausedAt == 0 || stop.ResumedAt != 0 || stop.Pause.Head != m.Parent ||
		s.Floor != m.Parent || c.j.Binding != m.Parent.Binding || hash(c.f.admin.Public().(ed25519.PublicKey)) != m.Parent.Root ||
		!c.membershipFenced(s) || stop.Pause.Writers != membershipDigest("signers disabled", s.Active.Members) ||
		policy && c.approval.Operation == "" ||
		m.Scope != membershipDigest("authorize", stop, m.Attempt, s.Floor, s.Audit, c.proposed, m.Directory, c.proofs, c.deadline, m.Expires) {
		return ErrTrust
	}
	until := min(s.Active.Expires, c.proposed.Expires, c.deadline, m.Expires)
	for _, proof := range c.proofs {
		until = min(until, proof.Expires)
	}
	if c.approval.Operation != "" {
		curr := s.Changes[len(s.Changes)-1]
		if !reflect.DeepEqual(curr.Approval, c.approval) || !reflect.DeepEqual(c.pending.Intent(), c.intent) ||
			c.approval.Authorization.Record != c.signedA || c.approval.Authorization.Target != c.target ||
			!slices.Equal(c.intent.Recipients, membershipRecipients(c.proposed)) {
			return ErrTrust
		}
		for _, p := range c.proofs {
			if !slices.Contains(s.Spent, p.Nonce) {
				return ErrTrust
			}
		}
		until = min(until, c.approval.Independent.Expires)
		if policy {
			if s.Pending != c.intent.Authorization || curr.AuthorizedAt == 0 || curr.Authorization.Head != s.Pending ||
				c.release.Scope != membershipDigest("release", c.intent, c.release.Attempt, c.release.Expires) {
				return ErrTrust
			}
			until = min(until, c.release.Expires)
			if c.comparison.Digest != "" {
				until = min(until, c.comparison.ValidUntil)
			}
			if c.exposure.Digest != "" {
				until = min(until, c.exposure.Expires)
			}
		}
	}
	at, err := c.j.Now(ctx)
	if err != nil || at < s.TimeFloor || at >= until {
		return adminjournal.ErrTime
	}
	return ctx.Err()
}

// policychange owns construction of the random ciphertext commitments.
// Approve the exact canonical A once, then only its pinned unsigned P digest.
func (c *membershipChange) membershipSigner(kind string) wire.RecordSigner {
	return func(ctx context.Context, got string, raw []byte) ([]byte, error) {
		policy := kind == wire.Policy
		if got != kind || c.membershipAuthority(ctx, policy) != nil {
			return nil, ErrTrust
		}
		rec, err := wire.ParseRecord(raw)
		if err != nil {
			return nil, ErrTrust
		}
		parent := c.review.Parent
		want := wire.Record{Binding: c.f.publisher.wirePin(), Kind: kind, Policy: parent.Policy, Epoch: parent.Epoch, Revision: parent.Revision}
		slot := &c.signedA
		switch kind {
		case wire.Authorize:
			want.Target, want.Deadline = rec.Target, c.deadline
		case wire.Policy:
			parent = c.intent.Authorization
			if c.comparison.Mandate != c.release || c.comparison.Head != parent || c.comparison.Digest == "" || hash(raw) != c.intent.PolicyDigest {
				return nil, ErrTrust
			}
			want.Revision++
			want.Epoch = int64(len(c.proposed.Epochs))
			want.Files = rec.Files
			slot = &c.signedP
		default:
			return nil, ErrTrust
		}
		want.Parent, want.Previous, want.Sequence = parent.Commit, parent.Record, parent.Sequence+1
		b, err := want.MarshalText()
		if err != nil || *slot != "" || !bytes.Equal(b, raw) {
			return nil, ErrTrust
		}
		sig := ed25519.Sign(c.f.admin, b)
		id, err := wire.RecordID(b, sig)
		if err != nil {
			return nil, ErrTrust
		}
		*slot = id
		if !policy {
			c.target = want.Target
		}
		return sig, nil
	}
}

func membershipAttempt(m policychange.Mandate, head evidence.Checkpoint) adminjournal.Attempt {
	return adminjournal.Attempt{ID: m.Attempt, Scope: m.Scope, Expires: m.Expires, Transfers: membershipDigest("single CAS", m, head)}
}

func (c *membershipChange) membershipAuthorize(t *testing.T, fault string) {
	t.Helper()
	ctx, j, s, r := t.Context(), c.j, c.state, c.f.publisher
	i := c.intent
	x, err := c.observer.membershipCompare(ctx, t, i.Mandate, s.Floor, s.Audit)
	must(t, err)
	a := adminjournal.Approval{Operation: nonce(), Attempt: membershipAttempt(i.Mandate, i.Authorization), Parent: s.Floor,
		Authorization: i.Authorization, Proposed: c.proposed, Proofs: c.proofs, Fresh: i.OnAbandon, Independent: x}
	c.state, err = j.PrepareAuthorization(ctx, s.Generation, a, membershipVerify(r, s, s.Floor, a))
	must(t, err)
	c.approval = a
	if !c.membershipSend(t, s.Floor, i.Authorization, c.a, fault) {
		return
	}
	verified, _, err := c.author.membershipRead(ctx, i.Authorization)
	must(t, err)
	inc := adminjournal.Inclusion{Attempt: i.Attempt, Parent: s.Floor, Head: i.Authorization, Audit: verified.Pending.Digest}
	s = c.state
	c.state, err = j.ConfirmAuthorization(ctx, s.Generation, inc, membershipVerify(r, s, inc.Head, inc))
	must(t, err)
	if c.state.Pending != inc.Head || !c.state.Frozen() || c.state.Floor != inc.Parent {
		t.Fatal("authorization lost its freeze or advanced the live floor")
	}
}

func (c *membershipChange) membershipComparePending(ctx context.Context, t *testing.T) (adminjournal.Comparison, error) {
	s, err := c.j.Read(ctx)
	if err != nil || !reflect.DeepEqual(s, c.state) || c.membershipAuthority(ctx, true) != nil {
		return adminjournal.Comparison{}, ErrTrust
	}
	prior, err := c.author.log.Read(ctx)
	if err != nil || prior.Pending.Head != s.Pending || prior.Pending.Digest != s.Changes[len(s.Changes)-1].Authorization.Audit {
		return adminjournal.Comparison{}, ErrAudit
	}
	return c.observer.membershipCompare(ctx, t, c.release, s.Pending, prior.Pending.Digest)
}

func (c *membershipChange) membershipPrepare(t *testing.T) outergit.Envelope {
	t.Helper()
	ctx, s, j, r := t.Context(), c.state, c.j, c.f.publisher
	// Make release authority expire independently, before the admission proof.
	m := policychange.Mandate{Attempt: nonce(), Expires: c.deadline - 60}
	m.Scope = membershipDigest("release", c.intent, m.Attempt, m.Expires)
	c.release = m
	confirm := func(ctx context.Context, i policychange.Intent, mandate policychange.Mandate) (policychange.Comparison, error) {
		if !reflect.DeepEqual(i, c.intent) || mandate != m {
			return policychange.Comparison{}, ErrTrust
		}
		x, err := c.membershipComparePending(ctx, t)
		if err != nil {
			return policychange.Comparison{}, err
		}
		c.comparison = policychange.Comparison{Mandate: m, Head: x.Head, Digest: x.Digest, Observed: x.Observed, ValidUntil: x.Expires}
		return c.comparison, nil
	}
	prepared, err := c.pending.Prepare(ctx, policychange.Release{Mandate: m, Confirm: confirm, SignPolicy: c.membershipSigner(wire.Policy)})
	must(t, err)
	d := prepared.Metadata()
	if !reflect.DeepEqual(d.Intent, c.intent) || d.Policy.Record != c.signedP || d.Comparison != c.comparison {
		t.Fatal("unreviewed policy")
	}
	c.delivery = d
	release := adminjournal.Release{Attempt: membershipAttempt(m, d.Policy), Parent: s.Pending, Result: d.Policy}
	c.state, err = j.PrepareRelease(ctx, s.Generation, release, membershipVerify(r, s, s.Pending, release))
	must(t, err)
	authorize := func(ctx context.Context, got policychange.Delivery) error {
		if !reflect.DeepEqual(got, d) || c.state.Changes[len(c.state.Changes)-1].Release != release {
			return ErrTrust
		}
		if err := r.CheckHead(ctx, s.Pending); err != nil {
			return err
		}
		return c.membershipAuthority(ctx, true)
	}
	env, err := prepared.Deliver(ctx, authorize, func(ctx context.Context, got policychange.Delivery) error {
		if !reflect.DeepEqual(got, d) {
			return ErrTrust
		}
		x, err := c.membershipComparePending(ctx, t)
		if err != nil || x.Digest == c.comparison.Digest {
			return ErrTrust
		}
		c.exposure = x
		if err := c.membershipAuthority(ctx, true); err != nil {
			return err
		}
		c.state, err = j.Expose(ctx, c.state.Generation, x, membershipVerify(r, c.state, s.Pending, x))
		return err
	})
	must(t, err)
	retained, err := j.Read(ctx)
	must(t, err)
	last := retained.Changes[len(retained.Changes)-1]
	target, err := wire.PolicyTarget(env.Payloads["access.age"], env.Payloads["keys.age"])
	must(t, err)
	if target != c.target || hash(env.Record) != c.intent.PolicyDigest || last.Exposure != c.exposure || last.ExposedAt == 0 ||
		!reflect.DeepEqual(retained, c.state) || last.ConfirmedAt != 0 || !retained.Frozen() {
		t.Fatal("policy left custody without exact durable exposure")
	}
	return env
}

// First keep the authenticated P as restrictive evidence. Only a separate
// member audit and fresh observer agreement can confirm it and lift the pause.
func (c *membershipChange) membershipActivate(t *testing.T, fault string) string {
	t.Helper()
	ctx, j, r := t.Context(), c.j, c.f.publisher
	env := c.membershipPrepare(t)
	head := c.delivery.Policy
	if !c.membershipSend(t, c.state.Pending, head, env, fault) {
		return ""
	}
	s := c.state
	inc := adminjournal.Inclusion{Attempt: c.release.Attempt, Parent: s.Pending, Head: head,
		Audit: membershipDigest("signed readback", s.Pending, head, c.intent.PolicyDigest)}
	s, err := j.KeepPolicy(ctx, s.Generation, inc, membershipVerify(r, s, head, inc))
	must(t, err)
	if !s.Frozen() || s.Floor != c.intent.Parent || s.Changes[len(s.Changes)-1].Denial != inc {
		t.Fatal("inclusion alone authorized the new policy")
	}
	_, got, err := c.author.membershipRead(ctx, head)
	must(t, err)
	if got.Data.OperationID() != c.genesis.creation.Operation || got.Data.Range() != c.f.export.Range() || got.Expires != c.proposed.Expires {
		t.Fatal("policy changed the data history or expiry")
	}
	inc.Audit = got.Digest
	confirmed := adminjournal.Confirmation{Inclusion: inc}
	s, err = j.ConfirmPolicy(ctx, s.Generation, confirmed, membershipVerify(r, s, head, confirmed))
	must(t, err)
	if !s.Frozen() || s.Floor != head || s.Pending.Sequence != 0 || s.Audit != got.Digest {
		t.Fatal("confirmation skipped the writer pause")
	}
	resume, err := c.observer.membershipCompare(ctx, t, c.release, head, got.Digest)
	must(t, err)
	frozen := s.Generation
	s, err = j.Resume(ctx, s.Generation, resume, membershipVerify(r, s, head, resume))
	must(t, err)
	c.state, err = j.Read(ctx)
	must(t, err)
	last := s.Changes[len(s.Changes)-1]
	stop := s.Stops[len(s.Stops)-1]
	if !reflect.DeepEqual(s, c.state) || s.Frozen() || !reflect.DeepEqual(s.Active, c.proposed) || last.Confirmation != confirmed ||
		last.ConfirmedAt == 0 || last.Exposure != c.exposure || s.Generation != frozen+2 ||
		!slices.Equal(stop.ResumeAttempts, []adminjournal.Comparison{resume}) || stop.Resume != resume ||
		stop.ResumedAt < resume.Observed || stop.ResumedAt >= resume.Expires || stop.ResumedAt != s.TimeFloor {
		t.Fatal("missing protected activation or comparison")
	}
	c.f.writer, c.pausedWriter = c.pausedWriter, nil
	c.applicantWriter, c.pausedApplicant = c.nextSigner, nil
	c.nextSigner = nil
	c.applicant.Grant.Access = "reader"
	if c.applicantWriter != nil {
		c.applicant.Grant.Access = "writer"
	}
	// The signed post-confirmation comparison binds the invitation to this
	// activation. Ordinary changes never fabricate a custody receipt.
	return resume.Digest
}
