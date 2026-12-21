//go:build darwin && arm64 && !ios

package adminjournal

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func (s State) instruction(c *Change, i Instruction) bool {
	if c.Approval.Verifier == "" {
		return i == (Instruction{})
	}
	if i.Verifier != c.Approval.Verifier || !id(i.ID, 32) || !hashes(i.Digest) ||
		i.Expires <= s.TimeFloor || i.Expires > c.Approval.Proposed.Expires {
		return false
	}
	for _, prior := range s.Changes {
		prev := prior.Release.Instruction
		if prev.ID == i.ID || prev.Digest == i.Digest {
			return false
		}
		for _, replacement := range prior.Reissues {
			if replacement.Next.ID == i.ID || replacement.Next.Digest == i.Digest {
				return false
			}
		}
	}
	return true
}

// PrepareRelease fixes the exact signed P after durable A read-back. The
// host verifies the actual two file lines and payloads against A.Target,
// the original approval, and private instruction delivery where required.
// Success does not permit handoff.
func (j Journal) PrepareRelease(ctx context.Context, g uint64, r Release, verify Verify[Release]) (State, error) {
	return change(ctx, j, g, r, verify, func(s *State, r Release) error {
		c := s.current()
		if c == nil || c.AuthorizedAt == 0 || c.PreparedAt != 0 {
			return ErrBlocked
		}
		if !s.authorized(c.Approval) {
			return ErrTime
		}
		p, h := s.Pending, r.Result
		if !s.attempt(r.Attempt) || r.Parent != p || !distinct(p, h) || !validFloor(h) || s.known(h) ||
			h.Record != h.Policy || h.Tip != p.Tip || h.Revision != p.Revision+1 ||
			h.Epoch != int64(len(c.Approval.Proposed.Epochs)) || !s.instruction(c, r.Instruction) {
			return ErrInvalid
		}
		c.Release, c.PreparedAt = r, s.TimeFloor
		return nil
	})
}

// Expose is the single P dispatch gate. Independently compare the exact
// pending A and recheck the pause, consumed proofs, recipient set, artifacts,
// instruction and authority. Only hand off after successful durable CAS.
// Negative or missing replies have no effect on this exposure.
func (j Journal) Expose(ctx context.Context, g uint64, x Comparison, verify Verify[Comparison]) (State, error) {
	return change(ctx, j, g, x, verify, func(s *State, x Comparison) error {
		c := s.current()
		if c == nil || c.PreparedAt == 0 || c.ExposedAt != 0 {
			return ErrBlocked
		}
		r := c.Release
		if !s.authorized(c.Approval) || s.TimeFloor >= r.Attempt.Expires ||
			r.Instruction.ID != "" && s.TimeFloor >= r.Instruction.Expires {
			return ErrTime
		}
		if !s.compare(x, r.Attempt.ID, s.Pending, c.AuthorizedAt) || r.Parent != s.Pending {
			return ErrInvalid
		}
		c.Exposure, c.ExposedAt = x, s.TimeFloor
		return nil
	})
}

// KeepPolicy records authenticated inclusion of P before opening its ring
// or accepting a verifier receipt. This is a denial marker only. Even a
// failed audit now precludes closure against the older A.
func (j Journal) KeepPolicy(ctx context.Context, g uint64, i Inclusion, verify Verify[Inclusion]) (State, error) {
	return change(ctx, j, g, i, verify, func(s *State, i Inclusion) error {
		c := s.current()
		if c == nil || c.ExposedAt == 0 || c.Denial.Attempt != "" {
			return ErrBlocked
		}
		if !i.exact(c.Release.Attempt, s.Pending, c.Release.Result) {
			return ErrInvalid
		}
		c.Denial, c.DeniedAt = i, s.TimeFloor
		return nil
	})
}

// ReissueInstruction is restricted to independently reconciled inclusion.
// Verify the exact P, invalidation of the old instruction, fresh mandate
// and new authenticated request with a fresh nonce. The verifier, exposed
// inventory, signed result and original release authority cannot change.
func (j Journal) ReissueInstruction(ctx context.Context, g uint64, x Reissue, verify Verify[Reissue]) (State, error) {
	return change(ctx, j, g, x, verify, func(s *State, x Reissue) error {
		c := s.current()
		if c == nil || c.DeniedAt == 0 || c.Approval.Verifier == "" {
			return ErrBlocked
		}
		if x.Previous != c.LatestInstruction().Digest || !hashes(x.Authority, x.Invalidation) ||
			!s.instruction(c, x.Next) || !s.compare(x.Independent, c.Release.Attempt.ID, c.Release.Result, c.DeniedAt) {
			return ErrInvalid
		}
		for _, previous := range c.Reissues {
			if x.Authority == previous.Authority || x.Invalidation == previous.Invalidation || x.Independent.Observed < previous.Independent.Observed {
				return ErrInvalid
			}
		}
		c.Reissues = append(c.Reissues, x)
		return nil
	})
}

// ConfirmPolicy requires the complete §5 audit, including historical epoch
// continuity, and authenticated acceptance of the incoming receipt when
// applicable. Use evidence.Controller for single-use instructions, atomic
// receipt consumption and exact redelivery. A late receipt only advances
// historical evidence. Writer resumption is always a separate operation.
func (j Journal) ConfirmPolicy(ctx context.Context, g uint64, x Confirmation, verify Verify[Confirmation]) (State, error) {
	return change(ctx, j, g, x, verify, func(s *State, x Confirmation) error {
		c := s.current()
		if c == nil || c.Denial.Attempt == "" {
			return ErrBlocked
		}
		r := c.Release
		if !x.exact(r.Attempt, s.Pending, r.Result) || x.Instruction != c.LatestInstruction().Digest ||
			x.Instruction == "" && x.Receipt != "" || x.Instruction != "" && !hashes(x.Receipt) {
			return ErrInvalid
		}
		if x.Receipt != "" {
			for _, prior := range s.Changes {
				if prior.Confirmation.Receipt == x.Receipt {
					return ErrInvalid
				}
			}
		}
		c.Confirmation, c.ConfirmedAt = x, s.TimeFloor
		s.Active, s.Floor, s.Audit = c.Approval.Proposed, r.Result, x.Audit
		s.Pending = evidence.Checkpoint{}
		return nil
	})
}

// Resume consumes a fresh comparison while still frozen. The trusted
// clock readings bracketing that CAS must both precede the comparison
// and policy deadlines. Only then can a second CAS record that decision.
// An interrupted attempt without its receipt requires a fresh comparison.
// A lost receipt acknowledgement can leave a completed, valid decision.
//
// ResumedAt is the post-check time, not a real-time guarantee about when
// the receipt reaches storage or a writer acts. The host must check live
// time, policy, permissions and the current fence at the actual effect.
func (j Journal) Resume(ctx context.Context, g uint64, x Comparison, verify Verify[Comparison]) (State, error) {
	if g == 0 {
		return State{}, ErrChanged
	}
	receipt := func(s *State, x Comparison) {
		stop := s.stop()
		stop.Resume, stop.ResumedAt = x, s.TimeFloor
	}
	return update(ctx, j, g, x, verify, receipt, func(s *State, x Comparison) error {
		stop := s.stop()
		if stop == nil || s.Pending.Sequence != 0 || len(s.Changes) == 0 {
			return ErrBlocked
		}
		c := s.Changes[len(s.Changes)-1]
		if c.Freeze != stop.Freeze.ID || c.ConfirmedAt == 0 {
			return ErrBlocked
		}
		if s.TimeFloor >= s.Active.Expires {
			return ErrTime
		}
		if !s.compare(x, c.Release.Attempt.ID, s.Floor, c.ConfirmedAt) {
			return ErrInvalid
		}
		stop.ResumeAttempts = append(stop.ResumeAttempts, x)
		return nil
	})
}

// Close reconciles exactly one excluded attempt. Verify the signed receipt,
// original scope, complete handle and writer inventories, fence against all
// retries, and independent authoritative line after the last terminal result
// or barrier. Unchanged Git state or a provider rejection is insufficient.
// For a winning D, verify ChildAudit against both links and the complete
// audited inner history of Head independently of the closure receipt.
// Inclusion follows ConfirmAuthorization or KeepPolicy instead.
func (j Journal) Close(ctx context.Context, g uint64, x Closure, verify Verify[Closure]) (State, error) {
	return change(ctx, j, g, x, verify, func(s *State, x Closure) error {
		c := s.current()
		if c == nil || c.Denial.Attempt != "" {
			return ErrBlocked
		}
		a := c.Approval
		attempt, intended := a.Attempt, a.Authorization.Target
		possible := c.DispatchedAt != 0 && c.AuthorizedAt == 0
		if c.PreparedAt != 0 {
			attempt, intended = c.Release.Attempt, c.Release.Result.Record
			possible = c.ExposedAt != 0
		}
		if x.Attempt != attempt.ID || x.Scope != attempt.Scope || x.Transfers != attempt.Transfers ||
			x.Writers != s.stop().Pause.Writers || x.Authorization != a.Authorization || x.IntendedPolicy != intended ||
			!hashes(x.Fence, x.Proof, x.Receipt, x.Operator) {
			return ErrInvalid
		}
		if x.Method != "no-handoff" && (!possible || x.Method != "all-terminal" && x.Method != "barrier") {
			return ErrInvalid
		}
		competing := x.Head != s.head()
		if competing {
			if c.AuthorizedAt != 0 || x.Head.Commit == a.Authorization.Commit ||
				x.Head.Record == a.Authorization.Record || !dataChild(a.Parent, x.Head) ||
				!hashes(x.ChildAudit) || x.ChildAudit == x.Receipt {
				return ErrInvalid
			}
		} else if x.ChildAudit != "" {
			return ErrInvalid
		}
		latest := max(c.ApprovedAt, c.DispatchedAt, c.AuthorizedAt, c.PreparedAt, c.ExposedAt)
		comparison := Comparison{Attempt: x.Attempt, Head: x.Head, Digest: x.Comparison, Observed: x.ComparedAt, Expires: x.Expires}
		if x.ResolvedAt < latest || x.ComparedAt <= x.ResolvedAt || !s.compare(comparison, attempt.ID, x.Head, latest) {
			return ErrInvalid
		}
		for _, previous := range s.Changes {
			if previous.Closure.Receipt == x.Receipt {
				return ErrInvalid
			}
		}
		if c.AuthorizedAt != 0 {
			// Conservatively exclude even unexposed abandoned applicants.
			// These are fresh keys only, never the accepted historical ring.
			if len(s.Discarded) >= maxEntries {
				return ErrLimit
			}
			s.Discarded = append(s.Discarded, a.Authorization.Target)
			s.Retired = append(s.Retired, a.Fresh...)
		} else if competing {
			s.Floor, s.Audit = x.Head, x.ChildAudit
		}
		c.Closure, c.ClosedAt = x, s.TimeFloor
		return nil
	})
}

// Block preserves an authenticated conflicting line or unexpected signed
// restriction without promoting it. This lab has no local reset. Independent
// recovery of the complete obligations is outside the journal.
func (j Journal) Block(ctx context.Context, g uint64, h evidence.Checkpoint, verify Verify[evidence.Checkpoint]) (State, error) {
	return change(ctx, j, g, h, verify, func(s *State, h evidence.Checkpoint) error {
		if h.Binding != j.Binding || h == s.head() || h.Sequence < 3 || !hashes(h.Record, h.Policy) ||
			!oid(h.Outer, h.Commit) || !oid(h.Inner, h.Tip) ||
			(h.Target != "" && (!hashes(h.Target) || h.Deadline <= 0)) || (h.Target == "" && h.Deadline != 0) {
			return ErrInvalid
		}
		s.Conflict = h
		return nil
	})
}
