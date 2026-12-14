//go:build darwin && arm64 && !ios

package datapublish

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Intent is private, comparable metadata for the controller's journal.
// Parent is the exact expected head. Result identifies the proposed child,
// including its Git and signed record IDs. Operation is the encrypted
// header's ID, distinct in purpose from the local Attempt identifier.
type Intent struct {
	Parent, Result                   evidence.Checkpoint
	Range                            bundle.Range
	Attempt, Scope, Operation        string
	Member, Writer, EpochFingerprint string
	Expires, PolicyExpires           int64
}

// Exposure is the host's verified journal result, including the trusted
// Unix second at which it recorded possible delivery for this intent.
type Exposure struct {
	Intent Intent
	At     int64
}

// Authorize runs synchronously under the host's operation lock. Recheck
// the exact live head, authority, grant, credentials, protected state and
// source. Persist and verify the full intent and possible exposure BEFORE
// returning success. An echo alone cannot prove these host obligations.
type Authorize func(context.Context, Intent) (Exposure, error)

// Prepared confines one encrypted child. Copies share a single handoff.
type Prepared struct{ state *delivery }

type delivery struct {
	used     atomic.Bool
	intent   Intent
	clock    window
	envelope outergit.Envelope
}

func (Intent) Format(s fmt.State, _ rune)     { redact(s) }
func (Exposure) Format(s fmt.State, _ rune)   { redact(s) }
func (Prepared) Format(s fmt.State, _ rune)   { redact(s) }
func (Intent) MarshalJSON() ([]byte, error)   { return nil, ErrDenied }
func (Exposure) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (Prepared) MarshalJSON() ([]byte, error) { return nil, ErrDenied }

// Metadata returns a value copy without exposing the encrypted child.
func (p *Prepared) Metadata() Intent {
	if p == nil || p.state == nil {
		return Intent{}
	}
	return p.state.intent
}

// Deliver spends the only handoff, even on failure. A successful result
// permits only the exact child under the host's final send gate. Preserve
// any possible exposure on later failure, cancellation or lost response.
func (p *Prepared) Deliver(ctx context.Context, authorize Authorize) (outergit.Envelope, error) {
	return p.DeliverChecked(ctx, authorize, func(int64) error { return nil })
}

// DeliverChecked binds the private clock to the host's monotonic timeline.
// Report each sample at the boundary, before and after the authorization
// callback. The host must preserve the greatest observed value even when
// the following step fails. The callback grants no delivery authority.
func (p *Prepared) DeliverChecked(ctx context.Context, authorize Authorize, observe func(int64) error) (outergit.Envelope, error) {
	var zero outergit.Envelope
	if p == nil || p.state == nil {
		return zero, ErrCapability
	}
	d := p.state
	if !d.used.CompareAndSwap(false, true) {
		return zero, ErrSpent
	}
	defer func() { d.envelope = zero }()
	if authorize == nil || observe == nil {
		return zero, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := clockAndIdentity(ctx, d); err != nil {
		return zero, err
	}
	start := d.clock.floor
	if observe(start) != nil {
		return zero, ErrTime
	}
	exposure, err := authorize(ctx, d.intent)
	if clockErr := d.clock.check(ctx); clockErr != nil {
		return zero, clockErr
	}
	if observe(d.clock.floor) != nil {
		return zero, ErrTime
	}
	if err != nil || exposure.Intent != d.intent || exposure.At < start || exposure.At > d.clock.floor {
		return zero, ErrDenied
	}
	return d.envelope, nil
}

func clockAndIdentity(ctx context.Context, d *delivery) error {
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	i := d.intent
	oid, err := outergit.CommitID(gitraw.ObjectFormat(i.Parent.Outer), i.Parent.Commit, d.envelope)
	if err != nil || d.envelope.Kind != outergit.Data || oid != i.Result.Commit {
		return ErrInvalid
	}
	id, err := wire.RecordID(d.envelope.Record, d.envelope.Signature)
	if err != nil || id != i.Result.Record {
		return ErrInvalid
	}
	return d.clock.check(ctx)
}
