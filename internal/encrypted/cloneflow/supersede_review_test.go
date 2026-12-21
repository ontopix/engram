//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One freeze spans the entire run. The accepted policy and inner range
// stay at D1 while the exact parent of each replacement moves forward.
type supersedeChange struct {
	*membershipChange
	run []policychange.Abandoned
}

func supersedeRun(s adminjournal.State) ([]policychange.Abandoned, error) {
	var run []policychange.Abandoned
	var retired []access.Retirement
	parent := s.Floor
	for i, c := range s.Changes {
		a := c.Approval.Authorization
		if c.ClosedAt == 0 || c.ConfirmedAt != 0 || c.DeniedAt != 0 || c.ExposedAt == 0 ||
			c.Authorization.Parent != parent || c.Authorization.Head != a || c.Closure.Authorization != a ||
			c.Closure.Head != a || c.Closure.Receipt == "" || c.Closure.Attempt != c.Release.Attempt.ID ||
			c.Closure.IntendedPolicy != c.Release.Result.Record || i >= len(s.Discarded) || s.Discarded[i] != a.Target {
			return nil, ErrTrust
		}
		run = append(run, policychange.Abandoned{Parent: parent, Authorization: a, Closure: c.Closure.Receipt, OnAbandon: c.Approval.Fresh})
		retired = append(retired, c.Approval.Fresh...)
		parent = a
	}
	if len(run) != len(s.Discarded) || !slices.Equal(retired, s.Retired) || len(run) > 0 && s.Pending != parent {
		return nil, ErrTrust
	}
	return run, nil
}

func (c *supersedeChange) scope() string {
	m := c.review
	return membershipDigest("supersede", c.state.Stops[0], c.state.Floor, c.state.Audit, c.run,
		m.Parent, m.Attempt, m.Expires, m.Directory, c.proposed, c.deadline)
}

// Neither the active-only membership helper nor a new pause can replace
// review of a pending A. Reconstruct the run from the protected closures
// before signing and again before each handoff.
func (c *supersedeChange) authority(ctx context.Context, policy bool) error {
	s, err := c.j.Read(ctx)
	if err != nil || !reflect.DeepEqual(s, c.state) || !s.Frozen() || len(s.Stops) != 1 ||
		s.Stops[0].PausedAt == 0 || s.Stops[0].ResumedAt != 0 || s.Stops[0].Pause.Head != s.Floor ||
		c.f.writer != nil || len(c.pausedWriter) != ed25519.PrivateKeySize || !c.writer.Equal(c.pausedWriter.Public()) ||
		hash(c.f.admin.Public().(ed25519.PublicKey)) != s.Floor.Root || c.withdrawn {
		return ErrTrust
	}
	if len(c.run) == 0 {
		return c.membershipAuthority(ctx, policy)
	}
	m := c.review
	until := min(s.Active.Expires, c.proposed.Expires, c.deadline, m.Expires)
	if c.approval.Operation != "" {
		if len(s.Changes) != len(c.run)+1 {
			return ErrTrust
		}
		last := s.Changes[len(c.run)]
		if !reflect.DeepEqual(last.Approval, c.approval) || last.ClosedAt != 0 || last.ConfirmedAt != 0 || last.DeniedAt != 0 ||
			!reflect.DeepEqual(c.pending.Intent(), c.intent) || c.intent.Authorization.Record != c.signedA ||
			c.intent.Authorization.Target != c.target || !slices.Equal(c.intent.Recipients, membershipRecipients(c.proposed)) {
			return ErrTrust
		}
		until = min(until, c.approval.Independent.Expires)
		if policy {
			if last.AuthorizedAt == 0 || last.Authorization.Head != s.Pending || s.Pending != c.intent.Authorization ||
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
		} else if s.Pending != m.Parent {
			return ErrTrust
		}
		s.Changes = s.Changes[:len(c.run)]
		s.Pending = last.Approval.Parent
	} else if policy {
		return ErrTrust
	}
	run, err := supersedeRun(s)
	if err != nil || !reflect.DeepEqual(run, c.run) || s.Pending != m.Parent || c.scope() != m.Scope {
		return ErrTrust
	}
	at, err := c.j.Now(ctx)
	if err != nil || at < s.TimeFloor || at >= until {
		return adminjournal.ErrTime
	}
	return ctx.Err()
}

func (c *supersedeChange) signer(kind string) wire.RecordSigner {
	if len(c.run) == 0 {
		return c.membershipSigner(kind)
	}
	return func(ctx context.Context, got string, raw []byte) ([]byte, error) {
		if got != kind || c.authority(ctx, kind == wire.Policy) != nil {
			return nil, ErrTrust
		}
		rec, err := wire.ParseRecord(raw)
		if err != nil {
			return nil, ErrTrust
		}
		p := c.review.Parent
		want := wire.Record{Binding: c.f.publisher.wirePin(), Kind: kind, Policy: p.Policy, Revision: p.Revision, Epoch: p.Epoch}
		slot := &c.signedA
		switch kind {
		case wire.Authorize:
			if slices.Contains(c.state.Discarded, rec.Target) {
				return nil, ErrTrust
			}
			want.Target, want.Deadline = rec.Target, c.deadline
		case wire.Policy:
			p = c.intent.Authorization
			if c.comparison.Head != p || c.comparison.Mandate != c.release || c.comparison.Digest == "" || hash(raw) != c.intent.PolicyDigest {
				return nil, ErrTrust
			}
			want.Revision++
			want.Epoch++
			want.Files = rec.Files
			slot = &c.signedP
		default:
			return nil, ErrTrust
		}
		want.Parent, want.Previous, want.Sequence = p.Commit, p.Record, p.Sequence+1
		b, err := want.MarshalText()
		if err != nil || *slot != "" || !bytes.Equal(b, raw) || c.f.publisher.CheckHead(ctx, p) != nil {
			return nil, ErrTrust
		}
		sig := ed25519.Sign(c.f.admin, b)
		*slot, err = wire.RecordID(b, sig)
		if kind == wire.Authorize {
			c.target = want.Target
		}
		return sig, err
	}
}

// Audit the accepted prefix with every off-chain retirement, then approve
// against the independently audited pending parent. Only A proposes a new
// applicant. Every candidate, including A, generates its own K[2].
func supersedeReview(t *testing.T, l *membershipLab, discarded []string) (*supersedeChange, []byte, string) {
	t.Helper()
	ctx, r, s := t.Context(), l.f.publisher, l.state
	run, err := supersedeRun(s)
	must(t, err)
	parent := s.Floor
	if len(run) > 0 {
		parent = s.Pending
		prior, err := l.author.log.Read(ctx)
		must(t, err)
		if prior.Pending.Head != parent || prior.Pending.Digest != s.Changes[len(run)-1].Authorization.Audit {
			t.Fatal("missing parent audit")
		}
	}
	must(t, r.CheckHead(ctx, parent))
	codec, err := r.profile.Codec(r.age)
	must(t, err)
	var keys [][]byte
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	prefix := *l
	prefix.line = l.line[:s.Floor.Sequence:s.Floor.Sequence]
	history, active := prefix.membershipHistory(t, codec, &keys)
	secret, to, err := r.age.Generate(ctx)
	must(t, err)
	keys = append(keys, secret)
	d := active
	d.Members = slices.Clone(active.Members)
	d.Revision++
	d.Epoch++
	d.Recipient = to
	var approved *access.Approval
	var proofs []adminjournal.Proof
	if len(run) == 0 {
		applicant, err := r.age.Recipient(ctx, l.applicant.Identity)
		must(t, err)
		reader := access.Member{Recipient: applicant, Role: access.Reader}
		d.Members = append(d.Members, reader)
		approved, proofs = l.membershipApprove(t, codec, history, d, reader, true)
	} else {
		base := access.Parent{PolicyID: parent.Policy, RecordID: parent.Record, CommitID: parent.Commit, Superseding: true}
		review := access.Review{Parent: base, Proposed: d, FullHistoryApproved: true}
		for _, prior := range discarded {
			bad := review
			bad.Proposed.Recipient = prior
			if a, e := history.Approve(ctx, base, bad, time.Now().Unix(), nil); a != nil || !errors.Is(e, access.ErrHistory) {
				t.Fatal("access approved an abandoned epoch key")
			}
		}
		approved, err = history.Approve(ctx, base, review, time.Now().Unix(), nil)
		must(t, err)
	}
	epochs := append(slices.Clone(s.Active.Epochs), hash([]byte(to)))
	proposed := membershipPolicy(t, d, epochs)
	directory, err := codec.EncodeDirectory(ctx, d)
	must(t, err)
	review := policychange.Review{Parent: parent, Directory: hash(directory), Epochs: epochs,
		Mandate: policychange.Mandate{Attempt: nonce(), Expires: l.f.expires - 60}}
	clear(directory)
	ring, err := codec.NewRing(ctx, d.Scope, keys)
	must(t, err)
	defer ring.Destroy()
	c := &supersedeChange{membershipChange: &membershipChange{membershipLab: l, review: review, deadline: min(l.f.expires-90, s.TimeFloor+540), proposed: proposed, proofs: proofs,
		writers: membershipWriters(history), nextWriters: reviewedWriters(t, d)}, run: run}
	if len(run) == 0 {
		c.review.Scope = membershipDigest("authorize", s.Stops[0], review.Attempt, s.Floor, s.Audit, proposed, review.Directory, proofs, c.deadline, review.Expires)
	} else {
		c.review.Scope = c.scope()
	}
	budget := limits()
	for _, e := range l.line {
		budget.Records--
		budget.Bytes -= int64(len(e.Record) + len(e.Signature))
		for _, b := range e.Payloads {
			budget.Bytes -= int64(len(b))
		}
	}
	// Genesis has no completed supersession runs. All discarded targets
	// belong to this still-pending run and travel via Superseded.
	in := policychange.Input{Base: s.Floor, Active: active, RetiredTargets: []string{}, Superseded: run, Review: c.review,
		Approval: approved, Ring: ring, Profile: r.profile, Age: r.age, Administrator: l.f.cfg.Root, Limits: budget,
		Deadline: c.deadline, Now: l.j.Now, SignAuthorization: c.signer(wire.Authorize)}
	if len(run) > 0 {
		bad := in
		bad.Superseded = slices.Clone(run)
		bad.Superseded[0].Closure = ""
		if _, p, e := policychange.Build(ctx, bad); p != nil || !errors.Is(e, policychange.ErrInvalid) || c.signedA != "" {
			t.Fatal("missing closure reached the signer")
		}
	}
	c.a, c.pending, err = policychange.Build(ctx, in)
	must(t, err)
	i := c.pending.Intent()
	if !reflect.DeepEqual(i.Review, c.review) || i.Authorization.Record != c.signedA || i.Authorization.Target != c.target ||
		i.PolicyExpires != proposed.Expires || len(c.a.Payloads) != 0 || len(i.Removed) != 0 ||
		!slices.Equal(i.Recipients, membershipRecipients(proposed)) || !slices.Equal(i.OnAbandon, approved.OnAbandon()) ||
		!slices.Contains(i.OnAbandon, access.Retirement{Role: access.EpochKey, Epoch: 2, Fingerprint: epochs[1]}) {
		t.Fatal("incorrect staged rotation")
	}
	c.intent = i
	// A private test oracle only. The controller never reuses these bytes.
	oracle := bytes.Clone(secret)
	t.Cleanup(func() { clear(oracle) })
	return c, oracle, to
}
