//go:build darwin && arm64

package clonejournal

import (
	"context"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Creation is the immutable A1 intent against explicit absence. Scope commits
// to the original authority, limits, audited full range and private proofs.
// Recipients includes the custodian. All keys are represented by fingerprints.
type Creation struct {
	Attempt, Operation, Scope string
	Authorization             evidence.Checkpoint
	Tip, EpochFingerprint     string
	Recipients                []string
	Expires                   int64
}

// Release is the single P1/D1 intent. Its exact A1 parent, operation,
// recipients, epoch 1 and audited range are inherited from Creation.
type Release struct {
	Attempt, Scope, Instruction string
	PolicyCommit                string
	Result                      evidence.Checkpoint
	Expires, PolicyExpires      int64
}

// Comparison references the independent observer's authenticated response
// for this release attempt, exact A1, nonce and expiration.
type Comparison struct {
	Attempt, Digest   string
	Head              evidence.Checkpoint
	Observed, Expires int64
}

// PrepareCreation must succeed before the only A1 handoff. An ambiguous
// result may never be used to retry this intent.
func (j Journal) PrepareCreation(ctx context.Context, generation uint64, c Creation) (State, error) {
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		if !j.Pin.Creation || s.Creation.Attempt != "" {
			return ErrBlocked
		}
		a := c.Authorization
		if len(c.Recipients) > wire.MaxWriters+1 {
			return ErrLimit
		}
		if !id(c.Attempt, 32) || !id(c.Operation, 32) || !hashes(c.Scope, c.EpochFingerprint, a.Record, a.Target) ||
			!oid(j.Pin.Inner, c.Tip) || a.Binding != j.Pin.Binding || !oid(a.Outer, a.Commit) ||
			a.Sequence != 1 || a.Policy != "" || a.Tip != "" || a.Revision != 0 || a.Epoch != 0 || len(c.Recipients) < 2 {
			return ErrInvalid
		}
		if s.TimeFloor >= min(a.Deadline, c.Expires) {
			return ErrTime
		}
		for i, r := range c.Recipients {
			if !hashes(r) || r == c.EpochFingerprint || i > 0 && c.Recipients[i-1] >= r {
				return ErrInvalid
			}
		}
		c.Recipients = slices.Clone(c.Recipients)
		s.Creation = c
		return t.commit()
	})
}

// PrepareRelease stores the exact pair and protected verification instruction.
// Success alone never permits a transfer. Expose is the final mandatory gate.
func (j Journal) PrepareRelease(ctx context.Context, generation uint64, r Release) (State, error) {
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		c := s.Creation
		if s.AuthorizedAt == 0 || s.RefreshRequired || s.Release.Attempt != "" || len(s.Holds) != 1 {
			return ErrBlocked
		}
		h := r.Result
		if !id(r.Attempt, 32) || r.Attempt == c.Attempt || !hashes(r.Scope, r.Instruction) ||
			!j.Pin.live(h) || h.Sequence != 3 || h.Tip != c.Tip || !oid(h.Outer, r.PolicyCommit) ||
			h.Commit == c.Authorization.Commit || r.PolicyCommit == c.Authorization.Commit || r.PolicyCommit == h.Commit {
			return ErrInvalid
		}
		if s.TimeFloor >= min(c.Expires, c.Authorization.Deadline, r.Expires, r.PolicyExpires) {
			return ErrTime
		}
		s.Release = r
		return t.commit()
	})
}

// Expose marks every recipient of the recorded epoch possibly exposed before
// any sensitive handoff. compare must independently authenticate the observer
// and recheck the actual destination, exact pending A1, authority, proofs,
// target, recipient set and prepared pair. Only one call can succeed.
func (j Journal) Expose(ctx context.Context, generation uint64, compare func(context.Context, Pin, Creation, Release) (Comparison, error)) (State, error) {
	if compare == nil {
		return State{}, ErrCapability
	}
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		c, r := s.Creation, s.Release
		if r.Attempt == "" || s.ExposedAt != 0 || s.RefreshRequired || len(s.Holds) != 1 {
			return ErrBlocked
		}
		until := min(c.Expires, c.Authorization.Deadline, r.Expires, r.PolicyExpires)
		if s.TimeFloor >= until {
			return ErrTime
		}
		c.Recipients = slices.Clone(c.Recipients)
		proof, err := compare(t.ctx, j.Pin, c, r)
		if clockErr := t.advanceClock(); clockErr != nil {
			return clockErr
		}
		if err != nil || proof.Attempt != r.Attempt || proof.Head != c.Authorization || !hashes(proof.Digest) {
			return ErrInvalid
		}
		if proof.Observed < s.AuthorizedAt || proof.Observed > s.TimeFloor || s.TimeFloor >= min(until, proof.Expires) {
			return ErrTime
		}
		s.Exposure, s.ExposedAt = proof, s.TimeFloor
		return t.commit()
	})
}

// RecheckDispatch samples protected time after the last blocking check of
// an A1 or P1/D1 handoff. The host still owns the single-use mandate. Check
// it against the returned TimeFloor without any further blocking operation.
// A failure retains the intent and all existing exposure evidence.
func (j Journal) RecheckDispatch(ctx context.Context, generation uint64, pair bool) (State, error) {
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		c, r := s.Creation, s.Release
		if !j.Pin.Creation || c.Attempt == "" || s.Receipt != "" || s.Observed.At != 0 || s.Conflict.Kind != "" {
			return ErrBlocked
		}
		until := min(c.Expires, c.Authorization.Deadline)
		if pair {
			if s.ExposedAt == 0 || s.RefreshRequired || s.AuthorizedAt == 0 || len(s.Holds) != 1 ||
				s.Holds[0].OID != c.Authorization.Commit || s.Exposure.Attempt != r.Attempt || s.Exposure.Head != c.Authorization {
				return ErrBlocked
			}
			until = min(until, r.Expires, r.PolicyExpires, s.Exposure.Expires)
		} else if s.AuthorizedAt != 0 || s.ExposedAt != 0 || r.Attempt != "" || len(s.Holds) != 0 {
			return ErrBlocked
		}
		// If persisting a newer floor crosses a second boundary, sample
		// again after that write. Never return an unpersisted time or spin
		// indefinitely on a clock/storage pair that cannot stabilize.
		for range 3 {
			before := s.TimeFloor
			if err := t.advanceClock(); err != nil {
				return err
			}
			if s.TimeFloor >= until {
				return ErrTime
			}
			if s.TimeFloor == before {
				return nil
			}
		}
		return ErrTime
	})
}
