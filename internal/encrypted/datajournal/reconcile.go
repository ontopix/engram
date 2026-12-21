//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Closure references a private, independently verified reconciliation of
// ALL outstanding updates. Fence covers every dispatcher. Proof accounts
// for every terminal transfer or an independently verified effective barrier.
// No local adapter result, rejection or elapsed timeout qualifies.
type Closure struct {
	Attempt, Operation, Handle string
	Fence, Method, Proof       string
	ResolvedAt                 int64
}

// Receipt projects one full verified line. Parent and Child are reconstructed
// at the expected parent height and the very next position. Occurrences counts
// the intended operation across the ENTIRE line, including later descendants.
// Audit binds this attempt, the exact observed head and authenticated read-back.
type Receipt struct {
	Attempt, Operation string
	Parent             evidence.Checkpoint
	Child              Child
	Head               evidence.Checkpoint
	Occurrences        int
	PolicyExpires      int64
	Audit              string
	Closure            Closure
	Comparison         Comparison
}

// Inspect must complete the host's restrictive §5 walk through every saved
// floor and authenticate referenced receipts under §3.4. Retain denials,
// conflicts and clock evidence in the shared controller even on failure.
// It may observe only. Never hand off, reaccept, replay or release a hold.
type Inspect func(context.Context, Pin, Intent, Dispatch) (Receipt, error)

func (p Comparison) valid(a Attempt, head evidence.Checkpoint, since, now int64, level Freshness) bool {
	if level == Continuity {
		return p == (Comparison{})
	}
	return level == Independent && p.Attempt == a.Attempt && p.Operation == a.Child.Operation &&
		p.Head == head && hashes(p.Digest) && p.Observed >= since && p.Observed <= now && now < p.Expires
}

func (c Closure) valid(a Attempt, comparison Comparison) bool {
	return c.Attempt == a.Attempt && c.Operation == a.Child.Operation && c.Handle == a.Dispatch.Handle &&
		hashes(c.Fence, c.Proof) && (c.Method == "all-terminal" || c.Method == "barrier" || c.Method == "no-handoff") &&
		c.ResolvedAt >= a.Dispatch.At && c.ResolvedAt < comparison.Observed
}

// The signed line, its entire suffix and the inner audit are the host's
// responsibility. Never infer inclusion or a race from a counter or tip.
func (r Receipt) validLine(a Attempt, now int64) bool {
	p, c, h := r.Parent, r.Child, r.Head
	if r.Attempt != a.Attempt || r.Operation != a.Child.Operation || p != a.View.Head ||
		!live(p.Binding, h) || !hashes(r.Audit) || !c.follows(p) || r.PolicyExpires <= now ||
		h.Sequence < c.Head.Sequence || !compatible(p, h) ||
		h.Policy == p.Policy && r.PolicyExpires != a.View.PolicyExpires {
		return false
	}
	if c.Head.Target != "" {
		// The immediate competitor may be a freeze followed by a new live
		// policy. A pending head itself cannot resolve the attempt here.
		return hashes(c.Head.Target) && c.Head.Deadline >= 0 && c.Head.Tip == p.Tip &&
			c.Operation == "" && c.Writer == "" && c.Range == (Span{}) &&
			h.Sequence > c.Head.Sequence && h.Revision > p.Revision &&
			h.Commit != c.Head.Commit && h.Record != c.Head.Record
	}
	return c.dataAfter(p) && compatible(c.Head, h) && h.Tip != p.Tip
}

func (t *transaction) unresolved(a Attempt) error {
	if a != t.state.Last() {
		if err := t.replace(a); err != nil {
			return err
		}
	}
	return ErrUnknown
}

// Reconcile never resends. A missing acknowledgment, unchanged parent or
// incomplete proof leaves Unknown. Exact inclusion closes once. A competing
// child needs independent comparison AFTER transfer closure, even for an
// ordinary attempt. A guard is never released by losing a race.
func (j Journal) Reconcile(ctx context.Context, generation uint64, attempt string, inspect Inspect) (State, error) {
	if inspect == nil {
		return State{}, ErrCapability
	}
	return j.run(ctx, generation, func(t *transaction) error {
		a := t.state.Last()
		if a.Phase != Unknown || a.Attempt != attempt {
			return ErrChanged
		}
		if a.Conflict != (evidence.Checkpoint{}) {
			return ErrUnknown
		}
		err := j.Host.CheckObservation(ctx, j.Pin, a.Intent)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil {
			return ErrBlocked
		}
		r, err := inspect(ctx, j.Pin, a.Intent, a.Dispatch)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil {
			return ErrUnknown
		}
		err = j.Host.CheckObservation(ctx, j.Pin, a.Intent)
		if e := t.clock(); e != nil {
			return e
		}
		if err != nil {
			return ErrBlocked
		}
		now := t.state.TimeFloor
		if !r.validLine(a, now) {
			return ErrUnknown
		}

		c := r.Child
		if a.Witness == (Child{}) {
			a.Witness = c
		}
		included := c == a.Child
		if a.Witness != c || a.WitnessHead.Sequence != 0 && !compatible(a.WitnessHead, r.Head) ||
			included && r.Occurrences != 1 ||
			!included && (r.Occurrences != 0 || c.Operation == a.Child.Operation ||
				c.Head.Commit == a.Child.Head.Commit || c.Head.Record == a.Child.Head.Record) {
			a.Conflict = r.Head
			return t.unresolved(a)
		}
		a.WitnessHead = r.Head
		level := a.Authority.Freshness
		if !included {
			level = Independent
		}
		if !r.Comparison.valid(a, r.Head, a.Dispatch.At, now, level) ||
			level == Independent && r.Comparison.Digest == a.Dispatch.Comparison.Digest {
			return t.unresolved(a)
		}
		if included {
			if r.Closure != (Closure{}) {
				return t.unresolved(a)
			}
			a.Phase = Confirmed
		} else {
			if !r.Closure.valid(a, r.Comparison) {
				return t.unresolved(a)
			}
			a.Phase = Lost
		}
		a.Receipt, a.ClosedAt = r, now
		return t.replace(a)
	})
}
