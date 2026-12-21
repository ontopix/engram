//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package datajournal models protected incremental D attempts in the local
// draft.2 laboratory. It has no transport, key material or checkout access.
// Ordinary builds on Darwin arm64 and Linux amd64/arm64 require a host
// Store with durable compare-and-swap and a separately protected Anchor.
// The ed25519lab incremental test also requires ENGRAM_TEST_NATIVE_CROSS=1.
//
// The host holds the operation lock across local checks, observation and
// handoff. Supply the verified E4 floor and restrictions to every audit and
// keep the E7 decision inventory outside this journal. Use Prepare before
// contacting the destination, Dispatch only at the conditional update gate,
// and Reconcile even after an apparently successful update. On any failure
// reopen with Read. A prepared attempt can be closed locally. Unknown can
// only be reconciled, never dispatched again.
//
// All inputs and results are private. Use nonzero lowercase hex identifiers
// (32 characters for attempts, operations, channels and decisions, 64 for
// fingerprints and SHA-256 commitments). The host keeps and authenticates
// the referenced evidence. Never supply secrets or raw endpoint names.
package datajournal

import (
	"context"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

type Error string

func (e Error) Error() string { return "data journal: " + string(e) }

const (
	ErrCapability Error = "missing capability"
	ErrInvalid    Error = "invalid evidence"
	ErrStorage    Error = "protected state unavailable"
	ErrChanged    Error = "generation or subject changed"
	ErrTime       Error = "unreliable time or expired authority"
	ErrBlocked    Error = "outstanding obligation or denied access"
	ErrBase       Error = "decision base changed"
	ErrUnknown    Error = "unresolved publication"
	ErrLimit      Error = "budget exhausted"
)

type Mode string
type Freshness string
type Phase string

const (
	Ordinary    Mode      = "ordinary"
	Guarded     Mode      = "guarded"
	Continuity  Freshness = "continuity"
	Independent Freshness = "independent"

	Prepared     Phase = "prepared"
	Unknown      Phase = "unknown"
	Undispatched Phase = "undispatched"
	Confirmed    Phase = "confirmed"
	Lost         Phase = "lost"

	// A logical request gets at most two automatic retries in this lab.
	MaxAttempts = 3
)

// Pin is independently provisioned. Checkout and Destination commit to the
// approved local installation and exact endpoint. Both refs are full names.
type Pin struct {
	evidence.Binding
	Checkout, Branch string
}

// Authority references the immutable original permission and limits in host
// custody. Grant identifies one logical publication, including all retries.
// Member and Writer are the encryption and signing fingerprints respectively.
type Authority struct {
	Grant, Limits, Member, Writer string
	Expires                       int64
	Freshness                     Freshness
	Automatic                     bool
	MaxAttempts                   int
}

// Decision is exactly zero for ordinary work. The host checks a durable
// reservation for this decision, pin and accepted range through Request.Tip.
type Decision struct {
	ID, Profile string
	Base        evidence.Checkpoint
	Freshness   Freshness
}

type Request struct {
	Attempt, RetryOf string
	Mode             Mode
	Authority        Authority
	Decision         Decision
	Tip              string
}

// View is a fresh, successful host audit under §5. It includes the current
// eligible writer and the single epoch recipient for data. Audit references
// the protected transcript, independent of the time the check was repeated.
type View struct {
	Head                            evidence.Checkpoint
	PolicyExpires                   int64
	Member, Writer, EpochKey, Audit string
}

// Proposal fixes the checked, signed D artifact by content. For equal inner
// tips the host must return the live View and leave Child and Audit empty.
type Proposal struct {
	View  View
	Child Child
	Audit string
}

type Intent struct {
	Request
	Proposal
}

// Comparison references a freshly authenticated §3.4 transcript. The host
// verifies purpose, peers, nonce, expiry, exact scope and retained ancestry.
type Comparison struct {
	Attempt, Operation, Digest string
	Head                       evidence.Checkpoint
	Observed, Expires          int64
}

// Dispatch records possible transfer to the epoch recipient in View. Handle
// commits to the protected transfer inventory, even if the caller crashes
// before handoff. No return value from a provider can erase this evidence.
type Dispatch struct {
	Handle     string
	At         int64
	Comparison Comparison
}

type Attempt struct {
	Intent
	Number     int
	PreparedAt int64
	Phase      Phase
	Dispatch   Dispatch
	// Keep an audited first child even when independent closure is missing.
	// A conflicting child or operation freezes this attempt for review.
	Witness               Child
	WitnessHead, Conflict evidence.Checkpoint
	Receipt               Receipt
	ClosedAt              int64
}

func (a Attempt) Pending() bool { return a.Phase == Prepared || a.Phase == Unknown }

// State is private historical evidence. The last entry is the only one
// that can be pending. No cached value is permission to transfer or replay.
type State struct {
	Generation uint64
	TimeFloor  int64
	Attempts   []Attempt
}

func (s State) Last() Attempt {
	if len(s.Attempts) == 0 {
		return Attempt{}
	}
	return s.Attempts[len(s.Attempts)-1]
}

// Replay identifies the complete range BEFORE any computation, continuation
// or transformation, including dropping already-satisfied changes.
type Replay struct{ Base, Tip, Onto string }

// Host callbacks are local, synchronous and mandatory. The host serializes
// the whole operation across users of this binding. CheckDecision checks
// that lock, pin, current checkout, exact accepted tip, original permission,
// credentials, trust, and absence of pending pull, replay, recovery, denial,
// authorization or unrelated transfers. It verifies the durable E7 hold for
// guarded work and excludes held ranges AND descendants for ordinary work.
// CheckReplay enforces holds and local blockers for the requested transform.
// CheckObservation requires separate permission for a fresh read-only audit.
// A missing obligation inventory, lost trust or known restore must fail closed.
type Host interface {
	Now(context.Context) (int64, error)
	CheckDecision(context.Context, Pin, Request) error
	CheckReplay(context.Context, Pin, Replay) error
	CheckObservation(context.Context, Pin, Intent) error
}

type Journal struct {
	Pin    Pin
	Anchor Anchor
	Store  Store
	Host   Host
}

func (Journal) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private data journal]") }
func (Journal) MarshalJSON() ([]byte, error) { return nil, ErrBlocked }
func (State) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private data journal]") }
func (State) MarshalJSON() ([]byte, error)   { return nil, ErrBlocked }
func (Attempt) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private data attempt]") }
func (Intent) Format(f fmt.State, _ rune)    { fmt.Fprint(f, "[private data intent]") }
func (Request) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private data request]") }
func (Receipt) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private data receipt]") }
