//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package datapublish privately prepares one post-genesis draft.2 data
// record for the synthetic lab. It never observes a destination,
// advances a checkpoint, persists intent or performs a transfer.
// Ordinary builds on Darwin arm64 and Linux amd64/arm64 expose Open.
// It requires pinned native point validation and age executables for the
// target host. The ed25519lab tag enables native tests only.
//
// The host holds the operation and source locks, checks guards and recovery
// state, and supplies a fresh audited observation. Keep Prepared and its
// Metadata in controller custody. Persist the complete host intent including
// the returned private fields before allowing Deliver. At the final transport
// gate require the same binding, a single data child, Expected equal to
// Parent.Commit and Tip equal to Result.Commit. A lost response requires
// reconciliation of that exact attempt before another preparation.
//
// Each preparation and handoff has a two-minute ceiling. The full line
// including the proposed child must fit 512 records and 96 MiB of signed
// records, signatures and payloads. The bundle and native providers enforce
// separate limits, including at most 64 MiB per encrypted data package.
// The host supplies OS quotas and a private scratch directory outside Git.
package datapublish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Publisher is bound to one protected destination. The host serializes
// access to its private scratch.
type Publisher struct {
	binding evidence.Binding
	admin   string
	profile labsign.Profile
	age     *ageprovider.Provider
	codec   bundle.Codec
	limits  wire.Limits
	now     func(context.Context) (int64, error)
}

// Input is a private, locked observation and a mandate for one attempt.
// Parent is the protected checkpoint, Destination the independently resolved
// outer binding, Line the exact ordered entries from A1 through Parent.
// Supply the environment's own identity, pinned grant and writer public key,
// and an authenticated retirement inventory (explicitly empty if none).
// Source is a local Codec.Export, never a received package. For equal tips
// use an audited export ending at that tip. No empty bundle is needed.
// Attempt is a 32-digit lowercase hex ID. Scope is a 64-digit lowercase
// hex commitment to the local branch, authority, limits and host conditions.
// Expires is the exclusive Unix-second deadline for this mandate.
// SignData must independently authorize the exact D bytes. All inputs are
// borrowed read-only for the duration of Prepare.
type Input struct {
	Parent         evidence.Checkpoint
	Destination    outergit.Binding
	Line           []outergit.Entry
	Grant          evidence.Grant
	Identity       []byte
	Writer         ed25519.PublicKey
	Retired        []access.Retirement
	Source         *bundle.Verified
	Attempt, Scope string
	Expires        int64
	SignData       wire.RecordSigner
}

func redact(s fmt.State)                       { io.WriteString(s, "[private data publication]") }
func (Input) Format(s fmt.State, _ rune)       { redact(s) }
func (Publisher) Format(s fmt.State, _ rune)   { redact(s) }
func (Input) MarshalJSON() ([]byte, error)     { return nil, ErrDenied }
func (Publisher) MarshalJSON() ([]byte, error) { return nil, ErrDenied }

// Error never includes input bytes or provider, clock or journal diagnostics.
type Error string

func (e Error) Error() string { return "datapublish: " + string(e) }

const (
	ErrCapability Error = "missing or failed capability"
	ErrInvalid    Error = "invalid binding, line or range"
	ErrLimit      Error = "budget exhausted"
	ErrTime       Error = "unreliable time or expired authority"
	ErrDenied     Error = "authorization denied"
	ErrSpent      Error = "handoff already consumed"
	ErrCanceled   Error = "operation canceled"
	ErrNoChanges  Error = "audited tips equal"
)

const timeout = 2 * time.Minute

func failure(ctx context.Context, err error) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrLimit
	}
	switch err {
	case wire.ErrLimit, ageprovider.ErrLimit, bundle.ErrLimit, access.ErrLimit, outergit.ErrLimit:
		return ErrLimit
	case wire.ErrCapability, wire.ErrProfile, ageprovider.ErrCapability, ageprovider.ErrCanceled, bundle.ErrCapability, access.ErrUnavailable:
		return ErrCapability
	case wire.ErrSignature, wire.ErrRole, access.ErrDenied, ageprovider.ErrInvalidKey:
		return ErrDenied
	case access.ErrExpired:
		return ErrTime
	}
	return ErrInvalid
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func identifier(s string, n int) bool {
	if len(s) != n || strings.Trim(s, "0") == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

type window struct {
	now          func(context.Context) (int64, error)
	floor, until int64
}

func (w *window) check(ctx context.Context) error {
	return w.checkObserved(ctx, nil)
}

func (w *window) checkObserved(ctx context.Context, observe func(int64) error) error {
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	now, err := w.now(ctx)
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	if err != nil || now <= 0 || now < w.floor {
		return ErrTime
	}
	// Expiration denies the operation. The trusted time that caused the
	// denial still advances the floor and must reach the host.
	w.floor = now
	if observe != nil && observe(now) != nil {
		return ErrTime
	}
	if now >= w.until {
		return ErrTime
	}
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	return nil
}

func (p *Publisher) check(in Input) error {
	if p == nil || p.age == nil || p.now == nil || in.Source == nil || in.Retired == nil {
		return ErrCapability
	}
	h, dst := in.Parent, in.Destination
	if h.Binding != p.binding || h.Destination != hex.EncodeToString(dst.Destination[:]) ||
		h.Ref != dst.Ref || h.Outer != string(dst.Format) || h.Sequence < 3 ||
		int64(len(in.Line)) != h.Sequence || in.Line[len(in.Line)-1].ID != h.Commit ||
		!identifier(in.Attempt, 32) || !identifier(in.Scope, 64) {
		return ErrInvalid
	}
	if h.Target != "" || h.Deadline != 0 || in.Line[len(in.Line)-1].Kind == outergit.Authorize ||
		in.Grant.Access != string(access.Writer) || len(in.Writer) != ed25519.PublicKeySize {
		return ErrDenied
	}
	span := in.Source.Range()
	if !span.Tip.Valid() || string(span.Format()) != h.Inner || in.Source.OperationID() != "" ||
		span.Tip.String() != h.Tip && (!span.Base.Valid() || span.Base.String() != h.Tip) {
		return ErrInvalid
	}
	return nil
}

// Prepare checks live writer eligibility even when there is no outgoing
// range. ErrNoChanges returns no handle and never invokes the signer. No
// result proves freshness, delivery or remote acceptance.
func (p *Publisher) Prepare(ctx context.Context, in Input) (*Prepared, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := p.check(in); err != nil {
		return nil, err
	}
	in.Writer = bytes.Clone(in.Writer)
	source := *in.Source
	in.Source = &source
	clock := window{now: p.now, until: in.Expires}
	if err := clock.check(ctx); err != nil {
		return nil, err
	}
	a, err := p.audit(ctx, in, clock.floor)
	if err != nil {
		return nil, err
	}
	defer a.ring.Destroy()
	clock.until = min(clock.until, a.expires)
	if err := clock.check(ctx); err != nil {
		return nil, err
	}
	span := source.Range()
	if span.Tip == a.previous.Range().Tip {
		return nil, ErrNoChanges
	}
	if in.SignData == nil {
		return nil, ErrCapability
	}
	if in.Parent.Sequence >= p.limits.Records || a.dataCount >= p.codec.Limits.Records ||
		span.Length >= p.codec.Limits.PackageBytes || span.Length >= a.remaining {
		return nil, ErrLimit
	}
	intent := Intent{
		Attempt: in.Attempt, Scope: in.Scope, Expires: in.Expires, PolicyExpires: a.expires,
		Parent: in.Parent, Result: in.Parent, Range: span, Member: in.Grant.Recipient,
		Writer: digest(in.Writer), EpochFingerprint: digest([]byte(a.epoch)),
	}
	intent.Result.Sequence++
	intent.Result.Tip = span.Tip.String()
	child, err := p.assemble(ctx, in, a, &clock, &intent)
	if err != nil {
		return nil, err
	}
	if err := p.verifyCandidate(ctx, in, a, child, intent, &clock); err != nil {
		return nil, err
	}
	return &Prepared{state: &delivery{intent: intent, clock: clock, envelope: child.Envelope}}, nil
}
