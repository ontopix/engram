//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package policychange prepares post-genesis A and P records in the synthetic
// draft.2 lab. The trusted controller owns authentication, serialization,
// durable evidence, transport and verification of activation.
// Ordinary builds target Darwin arm64 and Linux amd64/arm64. Both native
// providers must be available on the host. The ed25519lab tag enables
// the synthetic native tests.
//
// Hold the binding lock from review through each handoff. Use the same
// labsign.Profile and pinned native age provider for the audit, proofs,
// approval and staging. Approval retains no parent, custody mandate or proof
// receipt. Bind those independently to the decision at approval time. Audit
// with the entire protected access.Trust.Retired log, including proposals
// whose transfers have not been accepted. Never reuse spent proofs.
//
// Build returns A plus a private Pending. Persist Pending.Intent and hand
// only A to a clean sender. After independently confirming the exact pending
// A, call Pending.Prepare. Use Prepared.Metadata for the release journal and
// any restricted verifier instruction. Prepared.Deliver requires separate
// authorization and durable exposure before returning P. Keep the freeze
// and any exposure until independent reconciliation, including on failure.
// Callbacks must honor cancellation and enforce their own scope and freshness.
// No handle grants permission to publish, issue invitations or resume writers.
package policychange

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Error deliberately excludes input, helper and controller diagnostics.
type Error string

func (e Error) Error() string { return "policy change: " + string(e) }

const (
	ErrCapability Error = "required capability unavailable"
	ErrInvalid    Error = "invalid policy change"
	ErrLimit      Error = "budget exhausted"
	ErrTime       Error = "unreliable time or expired authority"
	ErrDenied     Error = "authorization denied"
	ErrSpent      Error = "attempt already consumed"
	ErrCanceled   Error = "operation canceled"
)

const timeout = 2 * time.Minute

// Mandate names one private operation. Scope is the protected SHA-256
// commitment to the controller's exact authority, proof receipts and limits.
type Mandate struct {
	Attempt, Scope string
	Expires        int64
}

// Review is the independently retained decision supplied alongside Approval.
// Directory is SHA-256 of Codec.EncodeDirectory on the reviewed proposal.
// Epochs holds H(ASCII(recipient)) in order from K[1] through the proposal.
// Recovery denotes an explicitly approved §6.3 audit and one-change mandate.
// Verifier is the chosen opener's encryption fingerprint for a handover.
type Review struct {
	Mandate
	Parent    evidence.Checkpoint
	Directory string
	Epochs    []string
	Recovery  bool
	Verifier  string
}

// Abandoned is one authenticated link of the pending A run, oldest first.
// Closure identifies the controller-verified §7.3 receipt for this attempt.
// OnAbandon must include every fresh key even after an uncertain handoff.
// Supply a known empty slice for a renewal without new keys.
type Abandoned struct {
	Parent, Authorization evidence.Checkpoint
	Closure               string
	OnAbandon             []access.Retirement
}

// Input borrows an authenticated, fully audited D or P checkpoint and its
// active directory. RetiredTargets contains the superseded targets from
// completed runs through Base (non-nil even when empty). Superseded covers
// the entire subsequent pending run, if any.
// Approval and Ring must come from the same native codec and reviewed state.
// Limits is the remaining wire budget for the two new records. Now supplies
// trusted Unix seconds. SignAuthorization must check the exact A bytes.
type Input struct {
	Base              evidence.Checkpoint
	Active            access.Directory
	RetiredTargets    []string
	Superseded        []Abandoned
	Review            Review
	Approval          *access.Approval
	Ring              *access.Ring
	Profile           labsign.Profile
	Age               *ageprovider.Provider
	Administrator     ed25519.PublicKey
	Limits            wire.Limits
	Deadline          int64
	Now               func(context.Context) (int64, error)
	SignAuthorization wire.RecordSigner
}

// Intent is private journal material. Recipients and Removed are sorted
// decryption fingerprints, including custody. OnAbandon instead identifies
// fresh material to retire on abandonment, including new signing keys.
// PolicyDigest commits to the exact unsigned P record, including both IDs
// of A and the two ciphertext commitments. No ciphertext leaves via Intent.
type Intent struct {
	Review
	Authorization       evidence.Checkpoint
	PolicyDigest        string
	PolicyExpires       int64
	Recipients, Removed []string
	OnAbandon           []access.Retirement
}

func (i Intent) clone() Intent {
	i.Epochs = slices.Clone(i.Epochs)
	i.Recipients = slices.Clone(i.Recipients)
	i.Removed = slices.Clone(i.Removed)
	i.OnAbandon = slices.Clone(i.OnAbandon)
	return i
}

// Pending is a single private opportunity to confirm A and sign P.
// Copies share the same attempt. No signing handle or plaintext is retained.
type Pending struct{ stage *staging }

type staging struct {
	used            atomic.Bool
	clock           window
	profile         labsign.Profile
	admin           ed25519.PublicKey
	intent          Intent
	policy          wire.Record
	directory, keys []byte
}

func redact(f fmt.State)                     { io.WriteString(f, "[private policy change]") }
func (Mandate) Format(f fmt.State, _ rune)   { redact(f) }
func (Input) Format(f fmt.State, _ rune)     { redact(f) }
func (Review) Format(f fmt.State, _ rune)    { redact(f) }
func (Abandoned) Format(f fmt.State, _ rune) { redact(f) }
func (Pending) Format(f fmt.State, _ rune)   { redact(f) }
func (Intent) Format(f fmt.State, _ rune)    { redact(f) }

// Intent returns an independent copy. Journal it before the A handoff.
func (p *Pending) Intent() Intent {
	if p == nil || p.stage == nil {
		return Intent{}
	}
	return p.stage.intent.clone()
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func failure(ctx context.Context, err error) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrLimit
	}
	switch err {
	case wire.ErrLimit, ageprovider.ErrLimit, access.ErrLimit, outergit.ErrLimit:
		return ErrLimit
	case wire.ErrCapability, ageprovider.ErrCapability, ageprovider.ErrCanceled, access.ErrUnavailable:
		return ErrCapability
	case wire.ErrSignature, wire.ErrRole, access.ErrReview:
		return ErrDenied
	}
	return ErrInvalid
}

type window struct {
	now          func(context.Context) (int64, error)
	floor, until int64
}

func (w *window) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	now, err := w.now(ctx)
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	if err != nil || now <= 0 || now < w.floor || now >= w.until {
		return ErrTime
	}
	w.floor = now
	return nil
}

// Build stages the controls once via Approval.Stage. It returns only the
// payload-free A and a private capability. The controller must recheck the
// exact parent and record the intent before handing A to an isolated sender.
func Build(ctx context.Context, in Input) (outergit.Envelope, *Pending, error) {
	var empty outergit.Envelope
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ctx.Err() != nil {
		return empty, nil, failure(ctx, nil)
	}
	if in.Approval == nil || in.Ring == nil || in.Now == nil || in.SignAuthorization == nil || in.Age == nil {
		return empty, nil, ErrCapability
	}
	prior, err := validate(in)
	if err != nil {
		return empty, nil, err
	}
	review := in.Review
	review.Epochs = slices.Clone(review.Epochs)
	s := &staging{
		clock:   window{now: in.Now, until: min(in.Deadline, review.Expires)},
		profile: in.Profile, admin: bytes.Clone(in.Administrator),
		intent: Intent{Review: review, OnAbandon: append([]access.Retirement{}, in.Approval.OnAbandon()...)},
	}
	if !review.Recovery {
		s.clock.until = min(s.clock.until, in.Active.Expires)
	}
	age := *in.Age
	check := &epochCheck{Provider: &age, want: review.Epochs}
	codec, err := s.profile.Codec(check)
	if err != nil {
		return empty, nil, ErrCapability
	}
	if err := s.clock.check(ctx); err != nil {
		return empty, nil, err
	}
	// Stage redacts callback errors. Preserve only our own closed category.
	var result error
	err = in.Approval.Stage(ctx, in.Ring, func(ctx context.Context, epoch string, directory []byte, recipients []string, ring []byte) error {
		result = s.controls(ctx, codec, check, prior, epoch, directory, recipients, ring)
		return result
	})
	if result != nil {
		return empty, nil, result
	}
	if err != nil {
		return empty, nil, failure(ctx, err)
	}
	a, err := s.authorize(ctx, in.Deadline, in.Limits, prior.targets, in.SignAuthorization)
	if err != nil {
		return empty, nil, err
	}
	return a, &Pending{stage: s}, nil
}
