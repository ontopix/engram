//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package policychange

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"sync/atomic"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Comparison references a fresh, independently authenticated response for
// the exact release mandate and durable pending A. Only the host can check
// the underlying evidence, nonce, protected time floor and issuer.
type Comparison struct {
	Mandate
	Head                 evidence.Checkpoint
	Digest               string
	Observed, ValidUntil int64
}

// Release is separate authority for one P signature. Confirm must check
// read-back, proofs, the independent comparison and continued authority
// for this exact intent. SignPolicy must authorize the actual record bytes.
type Release struct {
	Mandate
	Confirm    func(context.Context, Intent, Mandate) (Comparison, error)
	SignPolicy wire.RecordSigner
}

// Delivery is private metadata for authorization, instruction and exposure.
// Policy is the exact expected checkpoint after P. Intent.Mandate covers A,
// Comparison.Mandate covers P. Each recipient is exposed to all Intent.Epochs.
type Delivery struct {
	Intent     Intent
	Comparison Comparison
	Policy     evidence.Checkpoint
}

func (d Delivery) clone() Delivery {
	d.Intent = d.Intent.clone()
	return d
}

// Prepared holds the signed P inside the controller until durable exposure.
type Prepared struct{ state *delivery }
type delivery struct {
	used     atomic.Bool
	clock    window
	metadata Delivery
	envelope outergit.Envelope
}

func (Comparison) Format(f fmt.State, _ rune) { redact(f) }
func (Release) Format(f fmt.State, _ rune)    { redact(f) }
func (Delivery) Format(f fmt.State, _ rune)   { redact(f) }
func (Prepared) Format(f fmt.State, _ rune)   { redact(f) }

func (p *Prepared) Metadata() Delivery {
	if p == nil || p.state == nil {
		return Delivery{}
	}
	return p.state.metadata.clone()
}

func (s *staging) authorize(ctx context.Context, deadline int64, limits wire.Limits, targets map[string]bool, sign wire.RecordSigner) (outergit.Envelope, error) {
	var empty outergit.Envelope
	target, err := wire.PolicyTarget(s.directory, s.keys)
	if err != nil || targets[target] {
		return empty, ErrInvalid
	}
	b := s.intent.Parent
	a := wire.Record{
		Binding: wire.Binding{Channel: b.Channel, Ref: b.Ref, Outer: b.Outer},
		Parent:  b.Commit, Previous: b.Record, Policy: b.Policy, Kind: wire.Authorize,
		Revision: b.Revision, Epoch: b.Epoch, Sequence: b.Sequence + 1, Target: target, Deadline: deadline,
	}
	// A's two as-yet unknown IDs have exactly the widths of its parent's.
	// Budget the exact P length before signing A, then replace both links.
	p := wire.Record{
		Binding: a.Binding, Parent: b.Commit, Previous: b.Record, Policy: b.Policy, Kind: wire.Policy,
		Revision: b.Revision + 1, Epoch: int64(len(s.intent.Epochs)), Sequence: b.Sequence + 2,
		Files: []wire.File{
			{Path: "access.age", Size: int64(len(s.directory)), SHA256: digest(s.directory)},
			{Path: "keys.age", Size: int64(len(s.keys)), SHA256: digest(s.keys)},
		},
	}
	ar, ae := a.MarshalText()
	pr, pe := p.MarshalText()
	if ae != nil || pe != nil {
		return empty, ErrInvalid
	}
	if int64(len(ar)+len(pr)+2*ed25519.SignatureSize+len(s.directory)+len(s.keys)) > limits.Bytes {
		return empty, ErrLimit
	}
	env, head, err := s.sign(ctx, a, nil, sign)
	if err != nil {
		return empty, err
	}
	p.Parent, p.Previous = head.Commit, head.Record
	raw, err := p.MarshalText()
	if err != nil || len(raw) != len(pr) {
		return empty, ErrInvalid
	}
	s.intent.Authorization, s.intent.PolicyDigest, s.policy = head, digest(raw), p
	return env, nil
}

func (s *staging) sign(ctx context.Context, r wire.Record, files map[string][]byte, signer wire.RecordSigner) (outergit.Envelope, evidence.Checkpoint, error) {
	var empty outergit.Envelope
	var zero evidence.Checkpoint
	var gate error
	raw, sig, err := s.profile.Sign(ctx, r, s.admin, func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		if gate = s.clock.check(ctx); gate != nil {
			return nil, gate
		}
		return signer(ctx, kind, raw)
	})
	if gate != nil {
		return empty, zero, gate
	}
	if err != nil {
		return empty, zero, failure(ctx, err)
	}
	env := outergit.Envelope{Kind: outergit.Kind(r.Kind), Record: raw, Signature: sig, Payloads: files}
	head := s.intent.Parent
	head.Sequence, head.Revision, head.Epoch = r.Sequence, r.Revision, r.Epoch
	head.Target, head.Deadline = r.Target, r.Deadline
	head.Record, err = wire.RecordID(raw, sig)
	if err != nil {
		return empty, zero, failure(ctx, err)
	}
	if r.Kind == wire.Policy {
		head.Policy = head.Record
	}
	head.Commit, err = outergit.CommitID(gitraw.ObjectFormat(head.Outer), r.Parent, env)
	if err != nil {
		return empty, zero, failure(ctx, err)
	}
	if err := s.clock.check(ctx); err != nil {
		return empty, zero, err
	}
	return env, head, nil
}

// Prepare consumes the single signing opportunity even on failure. Only
// after confirmation may the exact P reach its dedicated signer.
func (p *Pending) Prepare(ctx context.Context, r Release) (*Prepared, error) {
	if p == nil || p.stage == nil {
		return nil, ErrCapability
	}
	s := p.stage
	if !s.used.CompareAndSwap(false, true) {
		return nil, ErrSpent
	}
	defer func() { s.directory, s.keys = nil, nil }()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.Confirm == nil || r.SignPolicy == nil {
		return nil, ErrCapability
	}
	if !r.valid() || r.Attempt == s.intent.Attempt {
		return nil, ErrInvalid
	}
	built := s.clock.floor
	s.clock.until = min(s.clock.until, r.Expires)
	if err := s.clock.check(ctx); err != nil {
		return nil, err
	}
	proof, err := r.Confirm(ctx, s.intent.clone(), r.Mandate)
	if clockErr := s.clock.check(ctx); clockErr != nil {
		return nil, clockErr
	}
	a := s.intent.Authorization
	if err != nil || proof.Mandate != r.Mandate || proof.Head != a || !identifier(proof.Digest, 64) ||
		proof.Observed < built || proof.Observed > s.clock.floor || proof.ValidUntil <= s.clock.floor {
		return nil, ErrDenied
	}
	s.clock.until = min(s.clock.until, proof.ValidUntil)
	target, err := wire.PolicyTarget(s.directory, s.keys)
	if err != nil || target != a.Target {
		return nil, ErrInvalid
	}
	raw, err := s.policy.MarshalText()
	if err != nil || digest(raw) != s.intent.PolicyDigest {
		return nil, ErrInvalid
	}
	files := map[string][]byte{"access.age": s.directory, "keys.age": s.keys}
	env, head, err := s.sign(ctx, s.policy, files, r.SignPolicy)
	if err != nil {
		return nil, err
	}
	d := &delivery{clock: s.clock, envelope: env, metadata: Delivery{Intent: s.intent, Comparison: proof, Policy: head}}
	return &Prepared{state: d}, nil
}

// Gate receives independent private metadata, never a payload. Success
// attests to the entire supplied decision. Return an error on uncertainty.
type Gate func(context.Context, Delivery) error

// Deliver consumes the only handoff, even on denial. Authorize must recheck
// the pending A, live mandate, private evidence and any §6.3 instruction.
// Expose must durably record possible disclosure of every covered epoch to
// every recipient before returning success. Never undo exposure on failure.
func (p *Prepared) Deliver(ctx context.Context, authorize, expose Gate) (outergit.Envelope, error) {
	var empty outergit.Envelope
	if p == nil || p.state == nil {
		return empty, ErrCapability
	}
	d := p.state
	if !d.used.CompareAndSwap(false, true) {
		return empty, ErrSpent
	}
	defer func() { d.envelope = empty }()
	if authorize == nil || expose == nil {
		return empty, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := d.clock.check(ctx); err != nil {
		return empty, err
	}
	// Recompute the Git commitment, exact inventory, lengths and digests.
	m := d.metadata
	entry := outergit.Entry{ID: m.Policy.Commit, Parent: m.Intent.Authorization.Commit, Envelope: d.envelope}
	if _, err := labsign.Commit(ctx, entry); err != nil {
		return empty, failure(ctx, err)
	}
	if err := d.clock.check(ctx); err != nil {
		return empty, err
	}
	for _, gate := range []Gate{authorize, expose} {
		err := gate(ctx, m.clone())
		if clockErr := d.clock.check(ctx); clockErr != nil {
			return empty, clockErr
		}
		if err != nil {
			return empty, ErrDenied
		}
	}
	return d.envelope, nil
}
