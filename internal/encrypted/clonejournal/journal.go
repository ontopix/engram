//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package clonejournal records private evidence for the local E4 experiment.
// It never grants access, drives a transport or installs a checkout.
package clonejournal

import (
	"context"
	"fmt"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Error excludes provider diagnostics, paths, identifiers and private evidence.
type Error string

func (e Error) Error() string { return "clone journal: " + string(e) }

const (
	ErrCapability Error = "missing capability"
	ErrInvalid    Error = "invalid evidence"
	ErrState      Error = "missing or inconsistent protected state"
	ErrStorage    Error = "private storage unavailable"
	ErrChanged    Error = "concurrent change"
	ErrBlocked    Error = "unresolved obligation"
	ErrPending    Error = "pending administrative authorization"
	ErrLine       Error = "incompatible history"
	ErrTime       Error = "unreliable time or expired authority"
	ErrLimit      Error = "budget exceeded"
)

// Seal commits to the entire local snapshot, including unresolved obligations.
type Seal struct {
	Generation uint64
	Digest     [32]byte
}

// Anchor is a separately protected, durable, linearizable slot provisioned
// for this controller BEFORE bootstrap. Only a virgin slot returns zero.
// Loss, known restore or uncertainty must return an error, never a new slot.
type Anchor interface {
	Load(context.Context) (Seal, error)
	CompareAndSwap(ctx context.Context, old, next Seal) error
}

// Pin is supplied independently on every open. Destination and Checkout are
// commitments to the approved endpoint and local installation respectively.
// Approval references the authenticated creation order or private invitation.
type Pin struct {
	evidence.Binding
	Branch, Checkout, Approval string
	Creation                   bool
	Minimum                    evidence.Checkpoint
	Grant                      evidence.Grant
}

// Journal uses a dedicated pre-existing directory outside both repositories.
// Now supplies reliable Unix seconds. All callbacks must respect cancellation.
type Journal struct {
	Dir    string
	Pin    Pin
	Anchor Anchor
	Now    func(context.Context) (int64, error)
}

// State is private historical evidence. Only a successful operation is a
// receipt for that operation. Reading a snapshot never refreshes authority.
type State struct {
	Generation                 uint64
	TimeFloor                  int64
	Creation                   Creation
	AuthorizedAt               int64
	Release                    Release
	Exposure                   Comparison
	ExposedAt                  int64
	Receipt                    string
	Receiving, RefreshRequired bool
	Holds                      []wire.Restriction
	Conflict                   wire.Restriction
	Observed                   Observation
	Pending                    PendingAudit `json:",omitzero"`
	Installation               Installation
}

func (State) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private clone journal]") }
func (State) MarshalJSON() ([]byte, error) { return nil, ErrBlocked }
func (Journal) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private clone journal]") }

// Create pins independently authenticated trust exactly once. authenticate
// must check the private transcript, role, time and host approvals (§3.4).
func (j Journal) Create(ctx context.Context, authenticate func(context.Context, Pin) error) (State, error) {
	if authenticate == nil {
		return State{}, ErrCapability
	}
	return j.run(ctx, 0, func(t *transaction) error {
		if authenticate(t.ctx, j.Pin) != nil {
			return ErrInvalid
		}
		t.state.RefreshRequired = true
		return t.commit()
	})
}

// Read reopens anchored state, including any interrupted installation.
func (j Journal) Read(ctx context.Context) (State, error) {
	return j.run(ctx, 0, nil)
}

func (j Journal) change(ctx context.Context, generation uint64, apply func(*transaction) error) (State, error) {
	if generation == 0 {
		return State{}, ErrChanged
	}
	return j.run(ctx, generation, apply)
}

func (p Pin) valid() bool {
	if !id(p.Channel, 32) || !hashes(p.Root, p.Destination, p.Checkout, p.Approval) ||
		!ref(p.Ref) || !ref(p.Branch) ||
		(p.Outer != "sha1" && p.Outer != "sha256") || (p.Inner != "sha1" && p.Inner != "sha256") {
		return false
	}
	if p.Creation {
		return p.Minimum == (evidence.Checkpoint{}) && p.Grant == (evidence.Grant{})
	}
	return p.live(p.Minimum) && hashes(p.Grant.Recipient) &&
		(p.Grant.Access == "reader" || p.Grant.Access == "writer")
}

// live checks shape only. An exact audit and expiry check are mandatory.
func (p Pin) live(c evidence.Checkpoint) bool {
	return c.Binding == p.Binding && c.Target == "" && c.Deadline == 0 &&
		c.Sequence >= 3 && c.Revision <= (c.Sequence-1)/2 && c.Revision >= c.Epoch &&
		c.Epoch >= 1 && c.Epoch <= wire.MaxEpoch && (c.Record != c.Policy || c.Revision > 1) &&
		oid(p.Outer, c.Commit) && oid(p.Inner, c.Tip) && hashes(c.Policy, c.Record)
}

func id(s string, n int) bool {
	if len(s) != n {
		return false
	}
	nonzero := false
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func hashes(values ...string) bool {
	for _, s := range values {
		if !id(s, 64) {
			return false
		}
	}
	return true
}

func oid(format, s string) bool {
	return format == "sha1" && id(s, 40) || format == "sha256" && id(s, 64)
}

// Same restricted ASCII subset as the E0 private evidence adapter.
func ref(s string) bool {
	if len(s) > wire.MaxRefBytes || !strings.HasPrefix(s, "refs/heads/") {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}
