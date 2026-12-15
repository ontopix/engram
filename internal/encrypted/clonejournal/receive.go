//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"sync"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

const (
	maxLinks = 65536
	maxHolds = 1024
)

// Link comes from the caller's validated raw outer commit and signed record.
// Both parent identifiers must lead back to the last retained position.
type Link struct {
	Kind, Commit, Record, Parent, Previous string
}

// Keep synchronously records each non-nil wire restriction. Supply the
// validated links AFTER the preceding hold (initially the trusted floor)
// through this record inclusive. P1 ends at P1 even when emitted at D1.
type Keep func(wire.Restriction, []Link) error

// Audit is the caller's result after Finish, full §5 verification and final
// destination, tip and local rechecks. Floor must be reconstructed from
// the verified line, including the inner tip. Tail contains all remaining
// links after the last Keep. For A1 alone supply only Head after read-back.
// Receipt references the authenticated creation verifier's exact response.
type Audit struct {
	Floor, Head     evidence.Checkpoint
	Tail            []Link
	Digest, Receipt string
	PolicyExpires   int64
}

// Observation is an audited checkpoint. At is local verification time.
type Observation struct {
	Head              evidence.Checkpoint
	Digest            string
	PolicyExpires, At int64
}

// PendingAudit is a private receipt for a verified prefix ending at a
// post-genesis A. It grants no data access or publication authority.
// The authorization deadline may have expired while the freeze remains.
type PendingAudit struct {
	Head              evidence.Checkpoint
	Digest            string
	PolicyExpires, At int64
}

// Receive holds the directory lock across one synchronous scan. Use the
// supplied floor with wire.NewRestrictiveVerifier. Call Keep serially before
// processing the next record. A failed scan cannot undo a prior hold.
func (j Journal) Receive(ctx context.Context, generation uint64, scan func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error)) (State, error) {
	if scan == nil {
		return State{}, ErrCapability
	}
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		if j.Pin.Creation && s.Creation.Attempt == "" || s.Installation.pending() || s.Conflict.Kind != "" {
			return ErrBlocked
		}
		floor := s.Observed.Head
		if floor.Sequence == 0 {
			floor = j.Pin.Minimum
		}
		f := wire.RestrictiveFloor{
			Creation: floor.Sequence == 0, OID: floor.Commit, ID: floor.Record, PolicyID: floor.Policy,
			Sequence: floor.Sequence, Revision: floor.Revision, Epoch: floor.Epoch,
		}
		// If a write fails or the process dies between authentication and
		// persistence, no later call may silently use the earlier snapshot.
		// Invalidate the prior scan receipt, never its durable holds.
		s.Pending = PendingAudit{}
		s.Receiving, s.RefreshRequired = true, true
		if err := t.commit(); err != nil {
			return err
		}
		r := &reception{
			transaction: t, base: floor, cursor: f,
			commits: map[string]bool{floor.Commit: true},
			records: map[string]bool{floor.Record: true, floor.Policy: true},
		}
		a, scanErr := scan(t.ctx, f, r.keep)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.closed = true
		// Keep is called only for authenticated restrictions. A missing
		// link, insufficient capacity or a failed write leaves the durable
		// receiving marker in place. A known fork has its own durable block.
		if r.failed != nil && (r.failed != ErrLine || s.Conflict.Kind == "") {
			return r.failed
		}
		if err := t.tick(); err != nil {
			return err
		}
		err := r.failed
		if err == nil {
			if scanErr != nil {
				err = ErrInvalid
			} else {
				err = r.finish(a)
			}
		}
		s.Receiving = false
		s.RefreshRequired = err != nil
		if writeErr := t.commit(); writeErr != nil {
			return writeErr
		}
		return err
	})
}

type reception struct {
	*transaction
	base             evidence.Checkpoint
	cursor           wire.RestrictiveFloor
	commits, records map[string]bool
	data             bool
	count            int
	mu               sync.Mutex
	closed           bool
	failed           error
}

// All but a possible final administrative record must be data. No missing
// hold can be bypassed by presenting only a higher counter or a final tip.
func (r *reception) path(links []Link, kind, commit, record string, seq int64) error {
	c := r.cursor
	if len(links) > maxLinks || seq > maxLinks {
		return ErrLimit
	}
	if seq != c.Sequence+int64(len(links)) {
		return ErrLine
	}
	for i, l := range links {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		want := wire.Data
		if i == len(links)-1 {
			want = kind
		}
		if l.Kind != want || l.Parent != c.OID || l.Previous != c.ID ||
			!oid(r.Pin.Outer, l.Commit) || !hashes(l.Record) || r.commits[l.Commit] || r.records[l.Record] {
			return ErrLine
		}
		r.commits[l.Commit], r.records[l.Record] = true, true
		r.data = r.data || l.Kind == wire.Data
		c.OID, c.ID = l.Commit, l.Record
	}
	if c.OID != commit || c.ID != record {
		return ErrLine
	}
	return nil
}

func (r *reception) keep(h wire.Restriction, links []Link) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrBlocked
	}
	if r.failed == nil {
		r.failed = r.retain(h, links)
	}
	return r.failed
}

func (r *reception) retain(h wire.Restriction, links []Link) error {
	if r.count >= maxHolds {
		return ErrLimit
	}
	if len(links) == 0 {
		return ErrLine
	}
	if err := r.path(links, h.Kind, h.OID, h.ID, h.Sequence); err != nil {
		return err
	}
	s, c := &r.state, r.cursor
	pending := r.count > 0 && s.Holds[r.count-1].Kind == wire.Authorize
	preventive := r.count > 0 && s.Holds[r.count-1].PreventiveOnly
	switch h.Kind {
	case wire.Authorize:
		if !hashes(h.Target) || h.Deadline < 0 || h.PolicyID != c.PolicyID || h.Epoch != c.Epoch || h.Revision != c.Revision ||
			(c.Sequence == 0 && h.Sequence != 1) || (c.Sequence != 0 && h.Sequence < 4) || (pending && len(links) != 1) {
			return ErrLine
		}
	case wire.Policy:
		if !pending || len(links) != 1 || h.Target != "" || h.Deadline != 0 || h.PolicyID != h.ID ||
			h.Revision != c.Revision+1 || h.Epoch < 1 || h.Epoch > wire.MaxEpoch ||
			h.Epoch < c.Epoch || h.Epoch > c.Epoch+1 {
			return ErrLine
		}
	default:
		return ErrInvalid
	}
	if h.PreventiveOnly != (preventive || len(links) > 1 || h.Sequence == 2) {
		return ErrLine
	}
	if r.count < len(s.Holds) {
		// Replaying a verified prefix after a failed scan never removes it.
		if h != s.Holds[r.count] {
			s.Conflict = h
			if err := r.commit(); err != nil {
				return err
			}
			return ErrLine
		}
	} else {
		s.Holds = append(s.Holds, h)
		if err := r.commit(); err != nil {
			return err
		}
	}
	r.cursor = wire.RestrictiveFloor{OID: h.OID, ID: h.ID, PolicyID: h.PolicyID, Sequence: h.Sequence, Revision: h.Revision, Epoch: h.Epoch}
	r.count++
	return nil
}

func (r *reception) finish(a Audit) error {
	s, c, h := &r.state, r.cursor, a.Head
	if r.count != len(s.Holds) || a.Floor != r.base || h.Binding != r.Pin.Binding {
		return ErrLine
	}
	if err := r.path(a.Tail, wire.Data, h.Commit, h.Record, h.Sequence); err != nil {
		return err
	}
	if r.count > 0 && s.Holds[r.count-1].Kind == wire.Authorize {
		if h.Sequence > 1 {
			return r.freeze(a, s.Holds[r.count-1])
		}
		if h.Sequence != 1 || h != s.Creation.Authorization || h.Target != s.Holds[0].Target || h.Deadline != s.Holds[0].Deadline ||
			a.Digest != "" || a.Receipt != "" || a.PolicyExpires != 0 {
			return ErrBlocked
		}
		// Exact A1 read-back confirms only the authorization. Its hold stays.
		s.AuthorizedAt = s.TimeFloor
		return nil
	}
	if !r.Pin.live(h) || !hashes(a.Digest) || h.Policy != c.PolicyID || h.Revision != c.Revision || h.Epoch != c.Epoch ||
		(h.Sequence == r.base.Sequence && h != r.base) || (!r.data && h.Tip != r.base.Tip) {
		return ErrLine
	}
	if a.PolicyExpires <= s.TimeFloor {
		return ErrTime
	}
	if h.Policy == s.Observed.Head.Policy && a.PolicyExpires != s.Observed.PolicyExpires {
		return ErrInvalid
	}
	if r.Pin.Creation && s.Receipt == "" {
		if s.ExposedAt == 0 || !hashes(a.Receipt) || h != s.Release.Result || a.PolicyExpires != s.Release.PolicyExpires ||
			len(s.Holds) != 2 || s.Holds[1].OID != s.Release.PolicyCommit {
			return ErrBlocked
		}
		s.Receipt = a.Receipt
	} else if a.Receipt != "" {
		return ErrInvalid
	}
	s.Observed = Observation{Head: h, Digest: a.Digest, At: s.TimeFloor, PolicyExpires: a.PolicyExpires}
	s.Holds = nil
	return nil
}

// freeze records a completed audit without discharging any holds or
// advancing the live observation. Receive commits this even on ErrPending.
func (r *reception) freeze(a Audit, hold wire.Restriction) error {
	s, h := &r.state, a.Head
	if r.base.Sequence < 3 || len(a.Tail) != 0 || a.Receipt != "" || h.Sequence != hold.Sequence ||
		h.Commit != hold.OID || h.Record != hold.ID || h.Policy != hold.PolicyID || h.Revision != hold.Revision ||
		h.Epoch != hold.Epoch || h.Target != hold.Target || h.Deadline != hold.Deadline ||
		!oid(h.Inner, h.Tip) || !hashes(a.Digest) || !r.data && h.Tip != r.base.Tip {
		return ErrLine
	}
	if a.PolicyExpires <= s.TimeFloor {
		return ErrTime
	}
	if h.Policy == s.Observed.Head.Policy && a.PolicyExpires != s.Observed.PolicyExpires {
		return ErrInvalid
	}
	s.Pending = PendingAudit{Head: h, Digest: a.Digest, At: s.TimeFloor, PolicyExpires: a.PolicyExpires}
	return ErrPending
}
