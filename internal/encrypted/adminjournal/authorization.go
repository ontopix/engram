//go:build darwin && arm64 && !ios

package adminjournal

import (
	"context"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Create requires an authenticated clean baseline and complete external
// inventories. It cannot replace a missing image under a used anchor.
func (j Journal) Create(ctx context.Context, b Baseline, verify Verify[Baseline]) (State, error) {
	return update(ctx, j, 0, b, verify, nil, func(s *State, b Baseline) error {
		if len(b.Spent) > maxEntries || len(b.Retired) > maxEntries || len(b.Discarded) > maxEntries {
			return ErrLimit
		}
		if !ref(j.Branch) || !validFloor(b.Floor) || b.Floor.Binding != j.Binding ||
			b.Active.Epochs == nil || int64(len(b.Active.Epochs)) != b.Floor.Epoch ||
			b.Retired == nil || b.Spent == nil || b.Discarded == nil || !hashes(b.Audit) ||
			!inventory(b.Active, j.Binding.Root, b.Retired) || !unique(b.Spent) || !unique(b.Discarded) {
			return ErrInvalid
		}
		s.Baseline = b
		s.Initial = b.Active
		return nil
	})
}

// Freeze must commit before contacting writers. A confirmed policy which
// expired before resumption needs a fresh restricted cycle under the hold.
func (j Journal) Freeze(ctx context.Context, g uint64, f Freeze, verify Verify[Freeze]) (State, error) {
	return change(ctx, j, g, f, verify, func(s *State, f Freeze) error {
		if s.stop() != nil {
			if len(s.Changes) == 0 {
				return ErrBlocked
			}
			c := s.Changes[len(s.Changes)-1]
			if c.Freeze != s.stop().Freeze.ID || c.ConfirmedAt == 0 || s.TimeFloor < s.Active.Expires {
				return ErrBlocked
			}
		}
		if !id(f.ID, 32) || !hashes(f.Scope) || f.Parent != s.Floor {
			return ErrInvalid
		}
		for _, previous := range s.Stops {
			if previous.Freeze.ID == f.ID {
				return ErrInvalid
			}
		}
		s.Stops = append(s.Stops, Stop{Freeze: f, FrozenAt: s.TimeFloor})
		return nil
	})
}

// A writer may have won the race before shutdown. This lab accepts one
// directly linked, fully audited data child. The callback must verify both
// links, the inner range, authority, independent line and writer outcomes.
func dataChild(parent, h evidence.Checkpoint) bool {
	return parent.Target == "" && distinct(parent, h) && validFloor(h) && h.Tip != parent.Tip &&
		h.Policy == parent.Policy && h.Epoch == parent.Epoch && h.Revision == parent.Revision
}

// Pause records a complete accounting, including potentially delivered
// prior uploads. A timeout or an unaccounted writer leaves Freeze in force.
func (j Journal) Pause(ctx context.Context, g uint64, p Pause, verify Verify[Pause]) (State, error) {
	return change(ctx, j, g, p, verify, func(s *State, p Pause) error {
		stop := s.stop()
		if stop == nil || stop.PausedAt != 0 || s.current() != nil || s.Pending.Sequence != 0 {
			return ErrBlocked
		}
		if p.Freeze != stop.Freeze.ID || !hashes(p.Writers, p.Transfers, p.Fence, p.Audit) ||
			p.Head != s.Floor && !dataChild(s.Floor, p.Head) {
			return ErrInvalid
		}
		stop.Pause, stop.PausedAt = p, s.TimeFloor
		s.Floor, s.Audit = p.Head, p.Audit
		return nil
	})
}

func (s State) compare(c Comparison, attempt string, head evidence.Checkpoint, earliest int64) bool {
	if c.Attempt != attempt || c.Head != head || !hashes(c.Digest) ||
		c.Observed < earliest || c.Observed > s.TimeFloor || c.Expires <= s.TimeFloor {
		return false
	}
	for _, previous := range s.Changes {
		if c.Digest == previous.Approval.Independent.Digest || c.Digest == previous.Exposure.Digest ||
			c.Digest == previous.Closure.Comparison {
			return false
		}
		for _, replacement := range previous.Reissues {
			if c.Digest == replacement.Independent.Digest {
				return false
			}
		}
	}
	for _, stop := range s.Stops {
		if c.Digest == stop.Resume.Digest {
			return false
		}
		for _, attempt := range stop.ResumeAttempts {
			if c.Digest == attempt.Digest {
				return false
			}
		}
	}
	return true
}

func (s State) attempt(a Attempt) bool {
	if !id(a.ID, 32) || !hashes(a.Scope, a.Transfers) || a.Expires <= s.TimeFloor {
		return false
	}
	for _, c := range s.Changes {
		if c.Approval.Attempt.ID == a.ID || c.Release.Attempt.ID == a.ID {
			return false
		}
	}
	return true
}

// Neither coordinate of an earlier candidate can identify a new one.
func (s State) known(h evidence.Checkpoint) bool {
	matches := func(other evidence.Checkpoint) bool {
		return h.Commit == other.Commit || h.Record == other.Record
	}
	if matches(s.Floor) {
		return true
	}
	for _, c := range s.Changes {
		if matches(c.Approval.Parent) || matches(c.Approval.Authorization) || matches(c.Release.Result) {
			return true
		}
	}
	return false
}

func (s State) authorized(a Approval) bool {
	now := s.TimeFloor
	return now < min(a.Attempt.Expires, a.Authorization.Deadline, a.Proposed.Expires) &&
		(a.Recovery != (Recovery{}) || now < s.Active.Expires)
}

// PrepareAuthorization atomically retains the consumed proof receipts and
// the only A intent. Verify access.History.Approve, full-history review,
// staged target and unchanged parent. On supersession independently verify
// the reconciled pending A and explicit decision to supersede it.
func (j Journal) PrepareAuthorization(ctx context.Context, g uint64, a Approval, verify Verify[Approval]) (State, error) {
	return change(ctx, j, g, a, verify, func(s *State, a Approval) error {
		stop := s.stop()
		if stop == nil || stop.PausedAt == 0 || s.current() != nil {
			return ErrBlocked
		}
		if !s.authorized(a) {
			return ErrTime
		}
		if !id(a.Operation, 32) || !s.attempt(a.Attempt) || a.Parent != s.head() ||
			!authorization(a.Parent, a.Authorization) || s.known(a.Authorization) || slices.Contains(s.Discarded, a.Authorization.Target) {
			return ErrInvalid
		}
		for _, prior := range s.Changes {
			if prior.Freeze == stop.Freeze.ID && prior.ConfirmedAt != 0 {
				return ErrBlocked
			}
			if prior.Approval.Operation == a.Operation || prior.Approval.Authorization.Target == a.Authorization.Target ||
				a.Recovery != (Recovery{}) && a.Recovery.Mandate == prior.Approval.Recovery.Mandate {
				return ErrInvalid
			}
		}
		if err := s.policyChange(a); err != nil {
			return err
		}
		s.Changes = append(s.Changes, Change{Freeze: stop.Freeze.ID, Approval: a, ApprovedAt: s.TimeFloor})
		return nil
	})
}

// DispatchAuthorization is the one-shot handoff gate for A only. Verify
// exact parent, current authority, writer fence and clean transfer context.
// On any error withhold the artifact and reopen. Never resend from Read.
func (j Journal) DispatchAuthorization(ctx context.Context, g uint64, d Dispatch, verify Verify[Dispatch]) (State, error) {
	return change(ctx, j, g, d, verify, func(s *State, d Dispatch) error {
		c := s.current()
		if c == nil || c.DispatchedAt != 0 {
			return ErrBlocked
		}
		a := c.Approval
		if d.Attempt != a.Attempt.ID || !hashes(d.Evidence) || a.Parent != s.head() {
			return ErrInvalid
		}
		if !s.authorized(a) || a.Independent != (Comparison{}) && s.TimeFloor >= a.Independent.Expires {
			return ErrTime
		}
		c.Dispatch, c.DispatchedAt = d, s.TimeFloor
		return nil
	})
}

func (i Inclusion) exact(a Attempt, parent, head evidence.Checkpoint) bool {
	return i.Attempt == a.ID && i.Parent == parent && i.Head == head && hashes(i.Audit)
}

// ConfirmAuthorization pins the exact signed pending head, including on
// recovery after a lost response. Late read-back cannot extend the deadline.
func (j Journal) ConfirmAuthorization(ctx context.Context, g uint64, i Inclusion, verify Verify[Inclusion]) (State, error) {
	return change(ctx, j, g, i, verify, func(s *State, i Inclusion) error {
		c := s.current()
		if c == nil || c.DispatchedAt == 0 || c.AuthorizedAt != 0 {
			return ErrBlocked
		}
		if !i.exact(c.Approval.Attempt, s.head(), c.Approval.Authorization) {
			return ErrInvalid
		}
		c.Authorization, c.AuthorizedAt = i, s.TimeFloor
		s.Pending = i.Head
		return nil
	})
}
