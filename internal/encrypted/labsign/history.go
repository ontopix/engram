package labsign

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Keep direct callers within outergit's in-memory experiment too.
const maxBytes = 96 << 20

func bounded(l wire.Limits) wire.Limits {
	return wire.Limits{Records: min(l.Records, 512), Bytes: min(l.Bytes, maxBytes)}
}

// Commit converts one framed outer entry without I/O or signature checks.
// Payloads are borrowed read-only until consumed. Use VerifyAdmin or a
// Receiver for binding, ancestry, transitions and signature checks.
func Commit(ctx context.Context, e outergit.Entry) (wire.Commit, error) {
	left := wire.Limits{Records: 1, Bytes: maxBytes}
	return convert(ctx, e, &left)
}

func convert(ctx context.Context, e outergit.Entry, left *wire.Limits) (wire.Commit, error) {
	if err := ctx.Err(); err != nil {
		return wire.Commit{}, err
	}
	if left.Records < 1 || len(e.Record) > wire.MaxRecordBytes || int64(len(e.Record)+ed25519.SignatureSize) > left.Bytes {
		return wire.Commit{}, wire.ErrLimit
	}
	if len(e.Signature) != ed25519.SignatureSize {
		return wire.Commit{}, wire.ErrSignature
	}
	r, err := wire.ParseRecord(e.Record)
	if err != nil {
		return wire.Commit{}, err
	}
	if r.Parent != e.Parent {
		return wire.Commit{}, wire.ErrLink
	}
	// ParseRecord fixes unique canonical paths in bytewise order. Check
	// equality of the whole inventory before projecting ANY of the map.
	if e.Kind != outergit.Kind(r.Kind) || len(e.Payloads) != len(r.Files) {
		return wire.Commit{}, wire.ErrFiles
	}
	left.Records--
	left.Bytes -= int64(len(e.Record) + len(e.Signature))
	for _, file := range r.Files {
		data, exists := e.Payloads[file.Path]
		if !exists || int64(len(data)) != file.Size {
			return wire.Commit{}, wire.ErrFiles
		}
		if file.Size > left.Bytes {
			return wire.Commit{}, wire.ErrLimit
		}
		left.Bytes -= file.Size
	}
	c := wire.Commit{OID: e.ID, Parent: e.Parent, Record: bytes.Clone(e.Record), Signature: bytes.Clone(e.Signature)}
	for _, file := range r.Files {
		if err := ctx.Err(); err != nil {
			return wire.Commit{}, err
		}
		data := e.Payloads[file.Path]
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.SHA256 {
			return wire.Commit{}, wire.ErrFiles
		}
		c.Payloads = append(c.Payloads, wire.Blob{Path: file.Path, Body: bytes.NewReader(data)})
	}
	if err := ctx.Err(); err != nil {
		return wire.Commit{}, err
	}
	id, err := outergit.CommitID(gitraw.ObjectFormat(r.Outer), e.Parent, e.Envelope)
	if err != nil || id != e.ID {
		return wire.Commit{}, wire.ErrLink
	}
	if err := ctx.Err(); err != nil {
		return wire.Commit{}, err
	}
	return c, nil
}

// VerifyAdmin checks the entire ordered line before any ring may be opened.
// Check every R on the same detached signature bytes that Inspect retains.
// AdminHistory.VerifyWriters then applies the same validator to every key
// and verifies the data equations against their historical rosters. Keep
// ctx alive through both passes. Neither pass establishes live authority.
func (p Profile) VerifyAdmin(ctx context.Context, pin wire.Binding, limits wire.Limits, line []outergit.Entry) (*wire.AdminHistory, error) {
	if p.provider == nil {
		return nil, wire.ErrCapability
	}
	limits = bounded(limits)
	left := limits
	if int64(len(line)) > left.Records || left.Bytes < 1 {
		return nil, wire.ErrLimit
	}
	commits := make([]wire.Commit, len(line))
	for i, entry := range line {
		c, err := convert(ctx, entry, &left)
		if err != nil {
			return nil, err
		}
		commits[i] = c
	}
	history, err := wire.Inspect(ctx, pin, limits, commits)
	if err != nil {
		return nil, err
	}
	// One validator covers all R values, the root and the subsequent
	// historical writer pass. A new audit starts with no accepted points.
	validate := p.validator(ctx)
	for _, c := range commits {
		if err := checkSignatureR(ctx, validate, c.Signature); err != nil {
			return nil, err
		}
	}
	return history.VerifyAdmin(ctx, p.root[:], validate)
}

// Receiver is a serial, one-stream restriction cursor. Copies share the
// same terminal failure, including failures before the underlying Step.
type Receiver struct{ state *receiveState }

type receiveState struct {
	profile  Profile
	verifier *wire.RestrictiveVerifier
	left     wire.Limits
	stopped  error
}

// NewReceiver takes a protected floor for this binding, never a remote claim.
func (p Profile) NewReceiver(ctx context.Context, pin wire.Binding, limits wire.Limits, floor wire.RestrictiveFloor) (*Receiver, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limits = bounded(limits)
	v, err := wire.NewRestrictiveVerifier(pin, limits, p.root[:], p.validator(ctx), floor)
	if err != nil {
		return nil, err
	}
	return &Receiver{&receiveState{profile: p, verifier: v, left: limits}}, nil
}

// Step returns only authenticated administrative restrictions. Persist a
// non-nil hold synchronously before continuing. A data point passing this
// filter says nothing about its writer. Never use a hold as a checkpoint.
func (v *Receiver) Step(ctx context.Context, e outergit.Entry) (*wire.Restriction, error) {
	if v == nil || v.state == nil {
		return nil, wire.ErrCapability
	}
	s := v.state
	if s.stopped != nil {
		return nil, s.stopped
	}
	s.stopped = wire.ErrTransition
	c, err := convert(ctx, e, &s.left)
	if err == nil {
		err = s.profile.checkR(ctx, c.Signature)
	}
	var hold *wire.Restriction
	if err == nil {
		hold, err = s.verifier.Step(ctx, c)
	}
	s.stopped = err
	return hold, err
}

// Finish is mandatory at clean EOF. It neither releases a hold nor
// establishes that a data signature, directory or inner range is valid.
func (v *Receiver) Finish() error {
	if v == nil || v.state == nil {
		return wire.ErrCapability
	}
	s := v.state
	if s.stopped != nil {
		return s.stopped
	}
	s.stopped = s.verifier.Finish()
	if s.stopped != nil {
		return s.stopped
	}
	s.stopped = wire.ErrTransition
	return nil
}
