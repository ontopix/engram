//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"context"
	"encoding/hex"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func (r Request) valid(p Pin) bool {
	a, d := r.Authority, r.Decision
	if !id(r.Attempt, 32) || !oid(p.Inner, r.Tip) || !hashes(a.Grant, a.Limits, a.Member, a.Writer) ||
		a.Writer == p.Root || a.Member == a.Writer || a.Expires <= 0 ||
		a.MaxAttempts < 1 || a.MaxAttempts > MaxAttempts ||
		a.Freshness != Continuity && a.Freshness != Independent {
		return false
	}
	switch r.Mode {
	case Ordinary:
		return d == (Decision{}) && (r.RetryOf == "" || id(r.RetryOf, 32))
	case Guarded:
		return !a.Automatic && r.RetryOf == "" && a.MaxAttempts == 1 &&
			id(d.ID, 32) && d.Profile == wire.Profile && d.Freshness == a.Freshness &&
			live(p.Binding, d.Base) && d.Base.Tip != r.Tip
	}
	return false
}

func (t *transaction) decision(r Request) error {
	if t.state.TimeFloor >= r.Authority.Expires {
		return ErrTime
	}
	err := t.Host.CheckDecision(t.ctx, t.Pin, r)
	if e := t.clock(); e != nil {
		return e
	}
	if err != nil {
		return ErrBlocked
	}
	if t.state.TimeFloor >= r.Authority.Expires {
		return ErrTime
	}
	return nil
}

// preflight runs before the first observation. Only a new, bounded attempt
// immediately following proven ordinary loss may reuse a logical grant.
func (t *transaction) preflight(r Request) error {
	last := t.state.Last()
	if last.Pending() {
		return ErrBlocked
	}
	if len(t.state.Attempts) >= maxHistory {
		return ErrLimit
	}
	if !r.valid(t.Pin) {
		return ErrInvalid
	}
	for _, old := range t.state.Attempts {
		if old.Attempt == r.Attempt || old.Child.Operation == r.Attempt ||
			r.Mode == Guarded && old.Decision.ID == r.Decision.ID ||
			r.RetryOf == "" && old.Authority.Grant == r.Authority.Grant {
			return ErrBlocked
		}
	}
	if r.RetryOf != "" {
		if last.Phase != Lost || last.Attempt != r.RetryOf || last.Mode != Ordinary ||
			last.Authority != r.Authority || last.Receipt.Head.Policy != last.View.Head.Policy ||
			last.Receipt.Head.Epoch != last.View.Head.Epoch {
			return ErrBlocked
		}
		if last.Number >= r.Authority.MaxAttempts {
			return ErrLimit
		}
	}
	return t.decision(r)
}

// CheckReplay is a local gate BEFORE planning and again before transforming
// work. It does not compute a replay, acquire a lock or release a decision.
func (j Journal) CheckReplay(ctx context.Context, generation uint64, r Replay) (State, error) {
	return j.run(ctx, generation, func(t *transaction) error {
		if t.state.Last().Pending() {
			return ErrBlocked
		}
		if !oid(j.Pin.Inner, r.Base) || !oid(j.Pin.Inner, r.Tip) || !oid(j.Pin.Inner, r.Onto) ||
			r.Base == r.Tip {
			return ErrInvalid
		}
		err := j.Host.CheckReplay(ctx, j.Pin, r)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil {
			return ErrBlocked
		}
		return nil
	})
}

// Build performs a fresh §5 observation through every protected floor,
// rechecks membership and credentials even for equal tips, then audits the
// accepted range and assembled D locally. It must not transfer, integrate or
// replay, or substitute a new base for a guard. Return an error on divergence.
type Build func(context.Context, Pin, Request) (Proposal, error)

// Prepare enters Build only after local checks (including an existing durable
// hold for guarded work). Success without a pending attempt means equal tips.
// A preparation is never a dispatch permit.
func (j Journal) Prepare(ctx context.Context, generation uint64, r Request, build Build) (State, error) {
	if build == nil {
		return State{}, ErrCapability
	}
	return j.run(ctx, generation, func(t *transaction) error {
		if err := t.preflight(r); err != nil {
			return err
		}
		p, err := build(ctx, j.Pin, r)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil {
			return ErrBlocked
		}
		if err := t.decision(r); err != nil {
			return err
		}
		v, a := p.View, r.Authority
		if !live(j.Pin.Binding, v.Head) || !hashes(v.Audit, v.EpochKey) || v.Member != a.Member ||
			v.Writer != a.Writer || v.EpochKey == a.Member || v.EpochKey == a.Writer {
			return ErrInvalid
		}
		if t.state.TimeFloor >= v.PolicyExpires {
			return ErrTime
		}
		if r.Mode == Guarded && r.Decision.Base != v.Head {
			return ErrBase
		}
		last := t.state.Last()
		if len(t.state.Attempts) != 0 {
			floor, expires := last.View.Head, last.View.PolicyExpires
			if last.Receipt != (Receipt{}) {
				floor, expires = last.Receipt.Head, last.Receipt.PolicyExpires
			}
			if !compatible(floor, v.Head) ||
				v.Head.Policy == floor.Policy && v.PolicyExpires != expires ||
				v.Head.Epoch == last.View.Head.Epoch && v.EpochKey != last.View.EpochKey {
				return ErrChanged
			}
		}
		number := 1
		if r.RetryOf != "" {
			// A further movement or changed authority requires explicit review.
			if v.Head != last.Receipt.Head {
				return ErrChanged
			}
			number = last.Number + 1
		}
		c := p.Child
		if v.Head.Tip == r.Tip {
			if c != (Child{}) || p.Audit != "" {
				return ErrInvalid
			}
			return nil
		}
		if !hashes(p.Audit) || !c.dataAfter(v.Head) || c.Writer != a.Writer ||
			c.Head.Tip != r.Tip || c.Operation == r.Attempt {
			return ErrInvalid
		}
		for _, old := range t.state.Attempts {
			if c.Operation == old.Child.Operation || c.Operation == old.Attempt || c.Operation == old.Witness.Operation ||
				c.Head.Commit == old.Child.Head.Commit || c.Head.Record == old.Child.Head.Record {
				return ErrBlocked
			}
		}
		t.state.Attempts = append(t.state.Attempts, Attempt{
			Intent: Intent{r, p}, Number: number, PreparedAt: t.state.TimeFloor, Phase: Prepared,
		})
		return t.commit()
	})
}

// Gate must check the actual staged bytes, local state, credentials, expiry,
// exact live policy, destination and current remote tip again. Return the
// independently reconstructed proposal, the transfer inventory commitment
// and, where required, a fresh comparison. No handoff inside the callback.
type Gate func(context.Context, Pin, Intent) (Proposal, string, Comparison, error)

// Dispatch is the final outergit.Prepare gate. Only a nil error allows a
// single immediate conditional handoff of THIS update under the same lock.
// A restart, cancellation or any uncertain return never grants a second try.
func (j Journal) Dispatch(ctx context.Context, generation uint64, attempt string, u outergit.Update, gate Gate) (State, error) {
	if gate == nil {
		return State{}, ErrCapability
	}
	return j.run(ctx, generation, func(t *transaction) error {
		a := t.state.Last()
		if a.Phase != Prepared || a.Attempt != attempt {
			return ErrChanged
		}
		if u.Kind != outergit.Data || u.Intermediate != "" || u.Expected != a.View.Head.Commit ||
			u.Tip != a.Child.Head.Commit || u.Ref != j.Pin.Ref || string(u.Format) != j.Pin.Outer ||
			hex.EncodeToString(u.Destination[:]) != j.Pin.Destination {
			return ErrChanged
		}
		if t.state.TimeFloor >= a.View.PolicyExpires {
			return ErrTime
		}
		if err := t.decision(a.Request); err != nil {
			return err
		}
		p, handle, proof, err := gate(ctx, j.Pin, a.Intent)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil || p != a.Proposal || !hashes(handle) {
			return ErrChanged
		}
		if err := t.decision(a.Request); err != nil {
			return err
		}
		now := t.state.TimeFloor
		if now >= a.View.PolicyExpires {
			return ErrTime
		}
		if !proof.valid(a, a.View.Head, a.PreparedAt, now, a.Authority.Freshness) {
			return ErrInvalid
		}
		for _, old := range t.state.Attempts {
			if old.Dispatch.Handle == handle {
				return ErrBlocked
			}
		}
		a.Phase = Unknown
		a.Dispatch = Dispatch{Handle: handle, At: now, Comparison: proof}
		if err := t.replace(a); err != nil {
			return err
		}
		// Persistence itself may have crossed a deadline. An installed
		// marker always remains possible exposure, even on this error.
		if err := t.clock(); err != nil {
			return err
		}
		if t.state.TimeFloor >= min(a.View.PolicyExpires, a.Authority.Expires) ||
			proof.Expires != 0 && t.state.TimeFloor >= proof.Expires {
			return ErrTime
		}
		return nil
	})
}

func (t *transaction) replace(a Attempt) error {
	t.state.Attempts[len(t.state.Attempts)-1] = a
	return t.commit()
}

// ClosePrepared proves non-dispatch by CAS against the pre-handoff phase.
// It cannot clear a later exposure marker or an independently held range.
func (j Journal) ClosePrepared(ctx context.Context, generation uint64, attempt string) (State, error) {
	return j.run(ctx, generation, func(t *transaction) error {
		a := t.state.Last()
		if a.Phase != Prepared || a.Attempt != attempt {
			return ErrChanged
		}
		a.Phase, a.ClosedAt = Undispatched, t.state.TimeFloor
		return t.replace(a)
	})
}

// RetainTime preserves a trusted sample when private delivery was denied.
// The callback may have failed before Dispatch or lost its acknowledgement
// after recording exposure. Reload the exact pending intent, and change
// only its clock floor. Success never grants permission to transfer.
func (j Journal) RetainTime(ctx context.Context, expected Intent, high int64) error {
	t, err := j.open(ctx)
	if err != nil {
		return err
	}
	a := t.state.Last()
	if !a.Pending() || a.Intent != expected {
		return ErrChanged
	}
	if high <= 0 {
		return ErrTime
	}
	if high <= t.state.TimeFloor {
		return nil
	}
	t.state.TimeFloor = high
	return t.commit()
}

// ProtectTime persists the highest trusted sample from private staging
// before checking the final clock. It neither performs nor authorizes a
// dispatch. This is only for the same in-process, already marked attempt.
// The external verifier itself remains free of journal side effects.
func (j Journal) ProtectTime(ctx context.Context, g uint64, attempt string, high int64) (State, error) {
	t, err := j.open(ctx)
	if err != nil {
		return State{}, err
	}
	a := t.state.Last()
	if g == 0 || g != t.seal.Generation || a.Phase != Unknown || a.Attempt != attempt {
		return State{}, ErrChanged
	}
	if high < t.state.TimeFloor {
		return State{}, ErrTime
	}
	if high > t.state.TimeFloor {
		t.state.TimeFloor = high
		if e := t.commit(); e != nil {
			return State{}, e
		}
	}
	// No write or other blocking callback may separate the final sample
	// from the return. A clock advancing faster than persistence fails closed.
	for range 3 {
		before := t.state.TimeFloor
		if err := t.clock(); err != nil {
			return State{}, err
		}
		if t.state.TimeFloor >= min(a.View.PolicyExpires, a.Authority.Expires) ||
			a.Dispatch.Comparison.Expires != 0 && t.state.TimeFloor >= a.Dispatch.Comparison.Expires {
			return State{}, ErrTime
		}
		if before == t.state.TimeFloor {
			return t.state, ctx.Err()
		}
	}
	return State{}, ErrTime
}
