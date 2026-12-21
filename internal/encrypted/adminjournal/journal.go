//go:build darwin && arm64 && !ios

// Package adminjournal models post-genesis draft.2 administration in the
// synthetic lab. It has no transport, secrets, signing or live access path.
// All state and callback inputs are private. Pass only canonical fingerprints,
// IDs and commitments to protected artifacts, never the artifacts themselves.
//
// The host must serialize writer and dispatcher effects with these gates.
// Commit Freeze before shutdown, Pause after fencing, then prepare and
// dispatch A alone. ConfirmAuthorization precedes PrepareRelease. Only a
// successful Expose can precede a P handoff. KeepPolicy records inclusion
// before full verification. ConfirmPolicy and Resume are separate gates.
// Reopen on any error and reconcile uncertain attempts before continuing.
// Close permits a new review. It never removes a pending A or lifts a freeze.
package adminjournal

import (
	"context"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

type Error string

func (e Error) Error() string { return "admin journal: " + string(e) }

const (
	ErrCapability Error = "missing capability"
	ErrInvalid    Error = "invalid evidence"
	ErrState      Error = "missing or inconsistent protected state"
	ErrChanged    Error = "generation changed"
	ErrStorage    Error = "storage or commit uncertain"
	ErrBlocked    Error = "unresolved obligation"
	ErrTime       Error = "unreliable time or expired authority"
	ErrLimit      Error = "budget exceeded"
)

// Images stores immutable, private snapshots outside both repositories.
// Put copies the bytes durably before returning. Identical writes are safe.
// Get returns an owned copy for the exact seal. Never fall back to another
// generation or promote a staged image on restart.
type Images interface {
	Put(context.Context, clonejournal.Seal, []byte) error
	Get(context.Context, clonejournal.Seal) ([]byte, error)
}

// Journal needs a separate, linearizable anchor per binding, outside the
// image restore domain. Only an explicitly provisioned virgin slot reads
// zero. Loss or suspected restore must fail closed. Branch is the inner ref.
// Now supplies reliable non-regressing Unix seconds. Use a single shared
// controller slot for all writers. A full rollback including the external
// slot and trusted clock is outside this model's detection capability.
type Journal struct {
	Binding evidence.Binding
	Branch  string
	Images  Images
	Anchor  clonejournal.Anchor
	Now     func(context.Context) (int64, error)
}

// Verify authenticates the exact operation against independent private
// records, current permissions, destination, ancestry and local obligations.
// It receives a private copy of the preceding state and the proposed input.
// Run only checks here. A concurrent CAS may still lose. Never dispatch,
// issue grants or perform a one-shot effect inside a callback.
type Verify[T any] func(context.Context, State, T) error

// Member holds canonical public fingerprints. Writer is empty for readers.
type Member struct{ Recipient, Writer string }

// Policy covers the entire ring in epoch order and the full distribution
// set (members sorted by recipient fingerprint plus the sole custodian).
type Policy struct {
	Epochs   []string
	Recovery string
	Members  []Member
	Expires  int64
}

// Baseline is a clean handoff from an audited controller, never a restore.
// Require explicit inventories even when empty. Spent contains protected
// nonce fingerprints. Discarded contains earlier superseded targets.
type Baseline struct {
	Floor            evidence.Checkpoint
	Active           Policy
	Audit            string
	Retired          []access.Retirement
	Spent, Discarded []string
}

// Freeze suspends normal and automatic use before starting writer shutdown.
type Freeze struct {
	ID, Scope string
	Parent    evidence.Checkpoint
}

// Pause commits to every writer's disposition, all prior transfers (including
// possible disclosure), disabled stale grants and the continuing fence.
type Pause struct {
	Freeze                           string
	Head                             evidence.Checkpoint
	Writers, Transfers, Fence, Audit string
}

type Stop struct {
	Freeze   Freeze
	FrozenAt int64
	Pause    Pause
	PausedAt int64
	// Each attempt consumes one comparison while writers remain frozen.
	// Only a separate receipt for a time-checked attempt sets ResumedAt.
	ResumeAttempts []Comparison
	Resume         Comparison
	ResumedAt      int64
}

// Attempt binds the original authority and limits and the exact inventory
// of transfer handles. IDs are single use even if nothing was handed off.
type Attempt struct {
	ID, Scope, Transfers string
	Expires              int64
}

// Proof references a consumed access proof for the exact new recipient or
// writer. Nonce is the fingerprint of the nonce, never the challenge itself.
type Proof struct {
	Recipient, Writer, Nonce, Receipt string
	Expires                           int64
}

// Comparison references an authenticated, fresh §7.1 comparison relative
// to the independent observer's own retained floor.
type Comparison = clonejournal.Comparison

// Recovery binds a separately authorized, isolated audit and the retained
// offline backup (including a working opener) to this single approval.
type Recovery struct {
	Mandate, Audit, Backup string
}

// Approval fixes the complete reviewed decision, A and the intended policy.
// Fresh must match access.Approval.OnAbandon. Verifier is the fingerprint
// of an eligible opener, mandatory on recovery or a change of custody.
type Approval struct {
	Operation             string
	Attempt               Attempt
	Parent, Authorization evidence.Checkpoint
	Proposed              Policy
	Proofs                []Proof
	Fresh                 []access.Retirement
	Independent           Comparison
	Recovery              Recovery
	Verifier              string
}

// Dispatch is the final A-only check in a clean outer context.
type Dispatch struct{ Attempt, Evidence string }

// Inclusion attests to both parent links, exact read-back and audit.
type Inclusion struct {
	Attempt      string
	Parent, Head evidence.Checkpoint
	Audit        string
}

// Instruction commits to the authenticated handover instruction for this
// exact A, expected P, prior inner tip and designated incoming opener.
type Instruction struct {
	ID, Digest, Verifier string
	Expires              int64
}

type Release struct {
	Attempt        Attempt
	Parent, Result evidence.Checkpoint
	Instruction    Instruction
}

// Reissue replaces a lost verification request, never the P attempt.
// Invalidation references explicit reconciliation of the previous request,
// including any unresolved reservation held by the verifier.
type Reissue struct {
	Previous, Authority, Invalidation string
	Independent                       Comparison
	Next                              Instruction
}

// Confirmation binds the incoming verifier's authenticated persisted reply
// to the exact instruction. Both digest fields are empty for ordinary audit.
type Confirmation struct {
	Inclusion
	Instruction, Receipt string
}

// Closure binds the independent operator's receipt to the exact attempt.
// Before a signed P exists, IntendedPolicy commits to A.Target and only the
// A attempt exists. After A inclusion without a prepared P require explicit
// proof of no P handoff. With a prepared P use its exact record and attempt.
// ChildAudit is the digest of the independently verified data child's
// audit, required only when that child won the race against A.
type Closure struct {
	evidence.Reconciliation
	Scope, Operator, Receipt string
	ChildAudit               string
	Authorization, Head      evidence.Checkpoint
	Expires                  int64
}

// Change keeps immutable inputs separate from progress. ExposedAt covers
// every member and the custodian for EVERY epoch of Approval.Proposed.
// No rejection, closure, confirmation or subsequent change clears it.
type Change struct {
	Freeze        string
	Approval      Approval
	ApprovedAt    int64
	Dispatch      Dispatch
	DispatchedAt  int64
	Authorization Inclusion
	AuthorizedAt  int64
	Release       Release
	PreparedAt    int64
	Exposure      Comparison
	ExposedAt     int64
	Denial        Inclusion
	DeniedAt      int64
	Reissues      []Reissue
	Confirmation  Confirmation
	ConfirmedAt   int64
	Closure       Closure
	ClosedAt      int64
}

// LatestInstruction is the sole request eligible for receipt acceptance.
func (c *Change) LatestInstruction() Instruction {
	if n := len(c.Reissues); n != 0 {
		return c.Reissues[n-1].Next
	}
	return c.Release.Instruction
}

// State is historical evidence only. A matching remote head cannot
// reconstruct or discharge any of these local obligations.
type State struct {
	Generation uint64
	TimeFloor  int64
	Baseline
	Initial  Policy
	Pending  evidence.Checkpoint
	Stops    []Stop
	Changes  []Change
	Conflict evidence.Checkpoint
}

// Frozen reports known holds at the recorded time. False never substitutes
// for a fresh clock, grant, verified head and check of other journals.
func (s State) Frozen() bool {
	return s.Generation == 0 || s.TimeFloor >= s.Active.Expires || s.Pending.Sequence != 0 ||
		s.Conflict.Sequence != 0 || s.stop() != nil
}

func (s *State) stop() *Stop {
	if len(s.Stops) == 0 || s.Stops[len(s.Stops)-1].ResumedAt != 0 {
		return nil
	}
	return &s.Stops[len(s.Stops)-1]
}

func (s *State) current() *Change {
	if len(s.Changes) == 0 {
		return nil
	}
	c := &s.Changes[len(s.Changes)-1]
	if c.ClosedAt != 0 || c.ConfirmedAt != 0 {
		return nil
	}
	return c
}

func (s State) head() evidence.Checkpoint {
	if s.Pending.Sequence != 0 {
		return s.Pending
	}
	return s.Floor
}

func (State) Format(f fmt.State, _ rune)    { fmt.Fprint(f, "[private admin journal]") }
func (State) MarshalJSON() ([]byte, error)  { return nil, ErrBlocked }
func (Journal) Format(f fmt.State, _ rune)  { fmt.Fprint(f, "[private admin journal]") }
func (Approval) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private admin approval]") }
func (Change) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private admin change]") }
