//go:build darwin && arm64 && !ios

// Package decisionhold implements the private draft.2 §7.4 and case O
// interlock for one synthetic managed branch on macOS ARM64. No network,
// checkout writes, clock, signing, or authorization are provided here.
//
// The host serializes ALL operations on this binding, including acceptance,
// across users and installations. Keep the operation lock through Reserve,
// local acceptance and Bind. Never repeat acceptance on error. For existing
// work, Prepare establishes the exact hold inside E6 preflight. Use Protected
// for ordinary attempts, dispatch, reconciliation and replay. With ed25519lab
// use Guard as offlinepull.Bridge.Guard alongside Authorize and Final.
//
// Retain the same independently provisioned pin, directory and external slot
// across restart. Never provision replacements on loss, relocation, restore
// or a changed destination. Recover obligations independently under §7.1.
// All results and callback arguments are private local evidence.
package decisionhold

import (
	"context"
	"errors"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/gitraw"
)

var (
	ErrCapability = errors.New("decision hold: missing local capability")
	ErrStorage    = errors.New("decision hold: private state unavailable or commit uncertain")
	ErrChanged    = errors.New("decision hold: generation or subject changed")
	ErrBlocked    = errors.New("decision hold: protected or unresolved work")
	ErrInvalid    = errors.New("decision hold: invalid evidence")
	ErrLimit      = errors.New("decision hold: budget exhausted")
)

// Local is an independently verified, current LOCAL view under the lock.
// Head is the retained eligible checkpoint. Accepted is the complete audited
// original inner line, root first, on Pin.Branch (never a private replay HEAD).
type Local struct {
	Head     evidence.Checkpoint
	Accepted []gitraw.OID
}

// Data is the underlying E6 journal with its own local authority checks.
// Pass journalstore.Admin on a dedicated private directory as Images and
// a distinct durable clonejournal.Anchor slot as Anchor. Only that slot's
// CAS commits a hold. Never share either with E4, E5, E6 or another pin.
//
// Inspect must verify lock ownership, pin, checkout and branch continuity,
// protected time, policy, trust and all other local blockers, including
// unresolved transfers outside Data. For recovery inspect only the exact
// authorized operation. It must neither observe remotely nor mutate state.
// Data.Host retains responsibility for grants, credentials and read access.
type Journal struct {
	Data    datajournal.Journal
	Images  adminjournal.Images
	Anchor  clonejournal.Anchor
	Inspect func(context.Context, datajournal.Pin) (Local, error)
}

// Hold covers (Base, Tip] on the pinned original linear history. A blank
// Tip with a decision reserves the entire uncertain range. Request fixes
// the single publication attempt before the first observation. Its absence
// never weakens a reservation or releases an accepted commit.
type Hold struct {
	Decision  datajournal.Decision
	Base, Tip string
	Request   datajournal.Request
}

// Release retains spent identifiers, including an attempt that failed
// before E6 wrote an intent. Review is empty only for verified inclusion.
type Release struct {
	Decision, Attempt, Grant, Review, Audit string
}

type State struct {
	Generation, DataGeneration uint64
	Hold                       Hold
	Closed                     []Release
}

func (s State) Active() bool { return s.Hold.Decision.ID != "" }

func (Journal) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private decision journal]") }
func (State) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private decision state]") }
func (Hold) Format(f fmt.State, _ rune)      { fmt.Fprint(f, "[private decision hold]") }
func (Release) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private decision release]") }
func (Local) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private local evidence]") }
func (Journal) MarshalJSON() ([]byte, error) { return nil, ErrBlocked }
func (State) MarshalJSON() ([]byte, error)   { return nil, ErrBlocked }
func (Local) MarshalJSON() ([]byte, error)   { return nil, ErrBlocked }

// Reservation is valid only in the original locked operation. It cannot
// be reconstructed from Read. Discard it on any interruption or error.
type Reservation struct {
	j    Journal
	seal clonejournal.Seal
}

func (Reservation) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private reservation]") }
func (Reservation) MarshalJSON() ([]byte, error) { return nil, ErrBlocked }

// Reserve must succeed before local acceptance may move the branch.
// accepted is the exact current local parent. It can already contain
// unpublished work beyond the verified decision base.
func (j Journal) Reserve(ctx context.Context, generation uint64, d datajournal.Decision, accepted string) (Reservation, error) {
	t, err := j.begin(ctx, generation)
	if err != nil {
		return Reservation{}, err
	}
	if err := t.available(d); err != nil {
		return Reservation{}, err
	}
	if d.Base != t.local.Head || t.local.tip() != accepted || t.local.index(d.Base.Tip) < 0 {
		return Reservation{}, ErrChanged
	}
	t.state.Hold = Hold{Decision: d, Base: accepted}
	seal, err := t.save(ctx)
	if err != nil {
		return Reservation{}, err
	}
	return Reservation{j, seal}, nil
}

// Bind records exactly the just-accepted direct child. Failure leaves
// either the whole reservation or the exact held range in force.
func (r Reservation) Bind(ctx context.Context, tip string) (State, error) {
	t, err := r.j.begin(ctx, r.seal.Generation)
	if err != nil {
		return State{}, err
	}
	h := &t.state.Hold
	line := t.local.Accepted
	if t.seal != r.seal || !t.state.Active() || h.Tip != "" || h.Decision.Base != t.local.Head ||
		t.data.Last().Pending() || t.data.Generation != t.state.DataGeneration ||
		len(line) < 2 || line[len(line)-2].String() != h.Base || t.local.tip() != tip ||
		t.local.index(h.Decision.Base.Tip) < 0 {
		return State{}, ErrChanged
	}
	h.Tip = tip
	return t.commit(ctx)
}

func (t *transaction) available(d datajournal.Decision) error {
	if t.state.Active() || t.data.Last().Pending() || t.spent(d.ID) {
		return ErrBlocked
	}
	if len(t.state.Closed) >= maxClosed {
		return ErrLimit
	}
	if !validDecision(t.j.Data.Pin, d) {
		return ErrInvalid
	}
	return nil
}

func (t *transaction) spent(id string) bool {
	for _, a := range t.data.Attempts {
		if a.Decision.ID == id {
			return true
		}
	}
	for _, r := range t.state.Closed {
		if r.Decision == id || r.Review == id {
			return true
		}
	}
	return false
}
