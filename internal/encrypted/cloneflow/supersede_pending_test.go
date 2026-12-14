//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// The ordinary membership reader expects a single pending restriction.
// For a replacement, verify every retained A from this client's own floor.
func (c *supersedeChange) readPending(ctx context.Context, client membershipClient, head evidence.Checkpoint) (clonejournal.PendingAudit, error) {
	before, err := client.log.Read(ctx)
	if err != nil || before.Observed.Head != c.state.Floor || !slices.Equal(client.key.Retired, c.state.Retired) {
		return clonejournal.PendingAudit{}, ErrTrust
	}
	_, got, err := client.reader.Receive(ctx, client.log, before.Generation, client.key, nil)
	if !errors.Is(err, clonejournal.ErrPending) || got != (Result{}) {
		return clonejournal.PendingAudit{}, ErrAudit
	}
	s, err := client.log.Read(ctx)
	if err != nil || s.Generation <= before.Generation || s.Observed != before.Observed || !s.RefreshRequired ||
		s.Pending.Head != head || s.Pending.Digest == "" || s.Pending.At != s.TimeFloor || s.Pending.PolicyExpires != c.state.Active.Expires ||
		s.Pending.PolicyExpires <= s.TimeFloor || len(s.Holds) != len(c.state.Changes) {
		return clonejournal.PendingAudit{}, ErrAudit
	}
	for i, hold := range s.Holds {
		if hold != membershipHold(c.state.Changes[i].Approval.Authorization) {
			return clonejournal.PendingAudit{}, ErrAudit
		}
	}
	return s.Pending, nil
}

func (c *supersedeChange) compare(ctx context.Context, t *testing.T, m policychange.Mandate, head evidence.Checkpoint) (adminjournal.Comparison, error) {
	t.Helper()
	local, err := c.author.log.Read(ctx)
	if err != nil || local.Pending.Head != head || local.Pending.Digest == "" ||
		local.Pending.Digest != c.state.Changes[len(c.state.Changes)-1].Authorization.Audit {
		return adminjournal.Comparison{}, ErrTrust
	}
	observer := c.observer
	msg := issue(t, observer.reader.profile, evidence.Plan{Purpose: evidence.Comparison, Operation: m.Attempt,
		Scope: m.Scope, Subject: head, Expires: m.Expires}, "operator", "observer")
	var observed int64
	digest, err := msg.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		prior, e := observer.log.Read(ctx)
		if e != nil || p != msg.plan || p.Subject != head || p.Operation != m.Attempt || p.Scope != m.Scope {
			return evidence.Result{}, ErrTrust
		}
		floor := prior.Observed.Head
		if prior.Pending.At != 0 {
			floor = prior.Pending.Head
		}
		audit, e := c.readPending(ctx, observer, head)
		if e != nil || audit.Digest != local.Pending.Digest {
			return evidence.Result{}, ErrAudit
		}
		outcome := "extension"
		if floor == head {
			outcome = "equal"
		}
		observed = audit.At
		return evidence.Result{Outcome: outcome, Actual: audit.Head, Floor: floor, Observed: observed}, nil
	})
	if err != nil {
		return adminjournal.Comparison{}, err
	}
	return adminjournal.Comparison{Attempt: m.Attempt, Digest: digest, Head: head, Observed: observed, Expires: m.Expires}, nil
}

func (c *supersedeChange) reload(t *testing.T) {
	t.Helper()
	// membershipStart provisions journalstore.Admin and a separate witness.
	// Every Read reopens the private image named by that protected slot.
	s, err := c.j.Read(t.Context())
	must(t, err)
	if !reflect.DeepEqual(s, c.state) || !s.Frozen() || c.f.writer != nil || c.pausedWriter == nil ||
		s.Floor != c.genesis.release.Result || s.Audit != c.genesis.audit {
		t.Fatal("lost obligations or advanced the accepted floor")
	}
	c.state = s
}

func (c *supersedeChange) authorize(t *testing.T) {
	t.Helper()
	if len(c.run) == 0 {
		c.membershipAuthorize(t, "")
		return
	}
	ctx, s, i, r := t.Context(), c.state, c.intent, c.f.publisher
	x, err := c.compare(ctx, t, i.Mandate, s.Pending)
	must(t, err)
	a := adminjournal.Approval{Operation: nonce(), Attempt: membershipAttempt(i.Mandate, i.Authorization), Parent: s.Pending,
		Authorization: i.Authorization, Proposed: c.proposed, Fresh: i.OnAbandon, Independent: x}
	// An unauthorized candidate must be stopped before the host's approval
	// callback, without relying on a later signature or transport failure.
	deny := func(bad adminjournal.Approval) {
		t.Helper()
		_, e := c.j.PrepareAuthorization(ctx, c.state.Generation, bad, func(context.Context, adminjournal.State, adminjournal.Approval) error {
			t.Fatal("invalid supersession reached the approval boundary")
			return ErrTrust
		})
		if !errors.Is(e, adminjournal.ErrInvalid) {
			t.Fatal("invalid supersession was not rejected")
		}
		c.state, e = c.j.Read(ctx)
		must(t, e)
		if !c.state.Frozen() || c.state.Pending != s.Pending || !reflect.DeepEqual(c.state.Changes, s.Changes) {
			t.Fatal("failed review changed the pending run")
		}
	}
	bad := a
	bad.Independent = adminjournal.Comparison{}
	deny(bad)
	for _, target := range s.Discarded {
		bad = a
		bad.Authorization.Target = target
		deny(bad)
	}
	for _, key := range s.Retired {
		bad = a
		bad.Proposed.Epochs = slices.Clone(a.Proposed.Epochs)
		bad.Proposed.Epochs[1] = key.Fingerprint
		bad.Fresh = []access.Retirement{{Role: access.EpochKey, Epoch: 2, Fingerprint: key.Fingerprint}}
		deny(bad)
	}
	s = c.state
	c.state, err = c.j.PrepareAuthorization(ctx, s.Generation, a, membershipVerify(r, s, s.Pending, a))
	must(t, err)
	c.approval = a
	c.send(t, c.a, len(c.run) == 1, false)
	c.reload(t)
	last := c.state.Changes[len(c.run)]
	if last.DispatchedAt == 0 || last.AuthorizedAt != 0 || last.ExposedAt != 0 || c.state.Pending != i.Parent {
		t.Fatal("A dispatch inferred acceptance")
	}
	// Reconcile A, including a lost reply, without issuing another transfer.
	audit, err := c.readPending(ctx, c.author, i.Authorization)
	must(t, err)
	inc := adminjournal.Inclusion{Attempt: i.Attempt, Parent: i.Parent, Head: i.Authorization, Audit: audit.Digest}
	c.state, err = c.j.ConfirmAuthorization(ctx, c.state.Generation, inc, membershipVerify(r, c.state, inc.Head, inc))
	must(t, err)
	c.reload(t)
}

// The first change uses the ordinary private delivery path. Later attempts
// have a different A parent and a growing set of mandatory restrictions.
func (c *supersedeChange) prepare(t *testing.T) outergit.Envelope {
	t.Helper()
	if len(c.run) == 0 {
		return c.membershipPrepare(t)
	}
	ctx, r, s := t.Context(), c.f.publisher, c.state
	m := policychange.Mandate{Attempt: nonce(), Expires: c.deadline - 60}
	m.Scope = membershipDigest("release", c.intent, m.Attempt, m.Expires)
	c.release = m
	confirm := func(ctx context.Context, i policychange.Intent, mandate policychange.Mandate) (policychange.Comparison, error) {
		if !reflect.DeepEqual(i, c.intent) || mandate != m || c.authority(ctx, true) != nil {
			return policychange.Comparison{}, ErrTrust
		}
		x, err := c.compare(ctx, t, m, s.Pending)
		if err != nil {
			return policychange.Comparison{}, err
		}
		c.comparison = policychange.Comparison{Mandate: m, Head: x.Head, Digest: x.Digest, Observed: x.Observed, ValidUntil: x.Expires}
		return c.comparison, nil
	}
	prepared, err := c.pending.Prepare(ctx, policychange.Release{Mandate: m, Confirm: confirm, SignPolicy: c.signer(wire.Policy)})
	must(t, err)
	d := prepared.Metadata()
	if !reflect.DeepEqual(d.Intent, c.intent) || d.Policy.Record != c.signedP || d.Comparison != c.comparison {
		t.Fatal("unreviewed policy")
	}
	c.delivery = d
	release := adminjournal.Release{Attempt: membershipAttempt(m, d.Policy), Parent: s.Pending, Result: d.Policy}
	c.state, err = c.j.PrepareRelease(ctx, s.Generation, release, membershipVerify(r, s, s.Pending, release))
	must(t, err)
	gate := func(ctx context.Context, got policychange.Delivery) error {
		if !reflect.DeepEqual(got, d) || c.state.Changes[len(c.run)].Release != release || r.CheckHead(ctx, s.Pending) != nil {
			return ErrTrust
		}
		return c.authority(ctx, true)
	}
	env, err := prepared.Deliver(ctx, gate, func(ctx context.Context, got policychange.Delivery) error {
		if gate(ctx, got) != nil {
			return ErrTrust
		}
		x, e := c.compare(ctx, t, m, s.Pending)
		if e != nil || x.Digest == c.comparison.Digest {
			return ErrTrust
		}
		c.exposure = x
		if e = c.authority(ctx, true); e != nil {
			return e
		}
		c.state, e = c.j.Expose(ctx, c.state.Generation, x, membershipVerify(r, c.state, s.Pending, x))
		return e
	})
	must(t, err)
	c.reload(t)
	target, err := wire.PolicyTarget(env.Payloads["access.age"], env.Payloads["keys.age"])
	must(t, err)
	last := c.state.Changes[len(c.run)]
	if last.ExposedAt == 0 || last.Exposure != c.exposure || target != c.target || hash(env.Record) != c.intent.PolicyDigest {
		t.Fatal("missing durable exposure for exact P")
	}
	return env
}
