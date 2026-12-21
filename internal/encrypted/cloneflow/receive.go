//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Confirmation returns the authenticated private verification receipt digest
// for the exact initial pair after independent read-back. Do not call into
// this journal recursively. It holds the controller lock during the scan.
type Confirmation func(context.Context, evidence.Checkpoint, string) (string, error)

// inbound joins the signed record cursor with synchronous journal writes.
// The final data tail belongs only to a successful full audit.
type inbound struct {
	receiver      *labsign.Receiver
	keep          clonejournal.Keep
	floor, cursor int64
	links         []clonejournal.Link
}

func (s *inbound) step(ctx context.Context, entry outergit.Entry) error {
	hold, e := s.receiver.Step(ctx, entry)
	if e != nil {
		return ErrAudit
	}
	record, e := wire.ParseRecord(entry.Record)
	if e != nil {
		return ErrAudit
	}
	if record.Sequence > s.floor {
		id, e := wire.RecordID(entry.Record, entry.Signature)
		if e != nil {
			return ErrAudit
		}
		s.links = append(s.links, clonejournal.Link{Kind: record.Kind, Commit: entry.ID, Record: id, Parent: entry.Parent, Previous: record.Previous})
	}
	if hold != nil {
		// P1 is reported only when D1 completes the pair. Keep the link
		// to D1 in the tail so P1 never becomes an eligible clone tip.
		n := hold.Sequence - s.cursor
		if n < 1 || n > int64(len(s.links)) {
			return ErrAudit
		}
		if err := s.keep(*hold, s.links[:n:n]); err != nil {
			return ErrAudit
		}
		s.cursor = hold.Sequence
		s.links = s.links[n:]
	}
	return nil
}

// scan passes only authenticated administrative restrictions to Keep.
// The full verifier runs separately, including on the invited reader.
func (r *Reader) scan(ctx context.Context, floor wire.RestrictiveFloor, keep clonejournal.Keep, authorization, expected string, m Material, now int64, capture bool) (verifiedLine, []clonejournal.Link, error) {
	var zero verifiedLine
	transport, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return zero, nil, ErrTrust
	}
	var stream *inbound
	var v verifiedLine
	anchor := floor.OID
	if floor.Creation {
		// Before activation, only the approved A1 is trusted. The proposed
		// D1 may be absent from an observed suffix. Requiring D1 ancestry
		// here would discard an authenticated administrative prefix.
		anchor = authorization
	}
	begin := func(ctx context.Context, b outergit.Binding, oid string) (outergit.Step, error) {
		if stream != nil || b != r.dst || oid != anchor || keep == nil {
			return nil, ErrTrust
		}
		recv, e := r.profile.NewReceiver(ctx, r.wirePin(), limits(), floor)
		if e != nil {
			return nil, ErrAudit
		}
		stream = &inbound{receiver: recv, keep: keep, floor: floor.Sequence, cursor: floor.Sequence}
		return stream.step, nil
	}
	verify := func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if b != r.dst || stream == nil || stream.receiver.Finish() != nil {
			return ErrAudit
		}
		if expected != "" && (len(line) == 0 || line[len(line)-1].ID != expected) {
			return ErrChanged
		}
		checked, e := r.audit(ctx, line, floor, m, now)
		if e != nil {
			return e
		}
		if capture && checked.trail != nil {
			// Outer Git owns the borrowed buffers only until this callback
			// returns. Copy after verifying the bounded canonical inventory.
			checked.trail.entries = make([]outergit.Entry, len(line))
			for i, e := range line {
				copy := e
				copy.Record = bytes.Clone(e.Record)
				copy.Signature = bytes.Clone(e.Signature)
				copy.Payloads = make(map[string][]byte, len(e.Payloads))
				for path, b := range e.Payloads {
					copy.Payloads[path] = bytes.Clone(b)
				}
				checked.trail.entries[i] = copy
			}
		}
		v = checked
		return nil
	}
	client := outergit.Client{Binding: r.dst, Transport: transport, Verify: verify}
	tip, err := client.Receive(ctx, anchor, begin)
	if err != nil || tip != v.result.Checkpoint.Commit || tip == "" {
		return zero, nil, ErrAudit
	}
	return v, stream.links, nil
}

// Receive binds an audited observation to the caller's protected generation.
// Pending genesis returns no data. Only an authorized creator can confirm a
// pair. Neither an unverified prefix nor a failed final CAS yields a Result.
// A verified post-genesis authorization returns clonejournal.ErrPending.
// Read the private journal for the administrative receipt and retained holds.
func (r *Reader) Receive(ctx context.Context, j clonejournal.Journal, generation uint64, m Material, confirm Confirmation) (clonejournal.State, Result, error) {
	return r.receive(ctx, j, generation, m, confirm, nil)
}

// Only the private sender requests a full trail. Nothing can escape on
// failure, including when the final protected write is unsuccessful.
func (r *Reader) receive(ctx context.Context, j clonejournal.Journal, generation uint64, m Material, confirm Confirmation, out **auditTrail) (clonejournal.State, Result, error) {
	var trail *auditTrail
	if out != nil {
		*out = nil
	}
	var empty clonejournal.State
	if r == nil || j.Pin.Binding != r.binding || j.Now == nil || (!j.Pin.Creation && m.Grant != j.Pin.Grant) {
		return empty, Result{}, ErrTrust
	}
	prior, err := j.Read(ctx)
	if err != nil || prior.Generation != generation {
		return empty, Result{}, ErrChanged
	}
	var expected *evidence.Checkpoint
	if j.Pin.Creation && prior.Receipt == "" {
		if prior.ExposedAt > 0 {
			if confirm == nil {
				return empty, Result{}, ErrTrust
			}
			expected = &prior.Release.Result
		} else {
			if confirm != nil || prior.Creation.Attempt == "" {
				return empty, Result{}, ErrTrust
			}
			expected = &prior.Creation.Authorization
		}
	} else if confirm != nil {
		return empty, Result{}, ErrTrust
	}
	var result Result
	state, err := j.Receive(ctx, generation, func(ctx context.Context, floor wire.RestrictiveFloor, keep clonejournal.Keep) (clonejournal.Audit, error) {
		var zero clonejournal.Audit
		now, e := j.Now(ctx)
		if e != nil || now <= 0 {
			return zero, ErrTrust
		}
		want := ""
		if expected != nil {
			want = expected.Commit
		}
		v, tail, e := r.scan(ctx, floor, keep, prior.Creation.Authorization.Commit, want, m, now, out != nil)
		if e != nil {
			return zero, e
		}
		head := v.result.Checkpoint
		if expected != nil && head != *expected {
			return zero, ErrChanged
		}
		audit := clonejournal.Audit{Floor: v.floor, Head: head, Tail: tail, Digest: v.result.Digest, PolicyExpires: v.result.Expires}
		if confirm != nil {
			if v.result.Data == nil || v.result.Data.OperationID() != prior.Creation.Operation {
				return zero, ErrAudit
			}
			audit.Receipt, e = confirm(ctx, head, audit.Digest)
			if e != nil {
				return zero, ErrAudit
			}
		}
		if e := r.CheckHead(ctx, head); e != nil {
			return zero, e
		}
		result = v.result
		trail = v.trail
		return audit, nil
	})
	if err != nil {
		return empty, Result{}, err
	}
	if out != nil {
		*out = trail
	}
	return state, result, nil
}

// CheckHead checks continuity with an already audited checkpoint only.
// It cannot authorize installation or change a protected observation.
func (r *Reader) CheckHead(ctx context.Context, expected evidence.Checkpoint) error {
	if r == nil || expected.Binding != r.binding || expected.Sequence < 1 || expected.Commit == "" {
		return ErrTrust
	}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return ErrTrust
	}
	a, err := tx.Advertise(ctx, r.dst)
	if err != nil || a.Binding != r.dst || a.VerifiedEmpty || a.Refs != expected.Commit+"\t"+r.dst.Ref+"\n" {
		return ErrChanged
	}
	return nil
}

// CheckAuthorization is a separate observer's bounded read of the exact A1
// against the privately agreed creation order. It grants no data access.
func (r *Reader) CheckAuthorization(ctx context.Context, want evidence.Checkpoint, now int64) error {
	if r == nil || want.Sequence != 1 || want.Binding != r.binding {
		return ErrTrust
	}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return ErrTrust
	}
	c := outergit.Client{Binding: r.dst, Transport: tx, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if b != r.dst || len(line) != 1 {
			return ErrTrust
		}
		v, e := r.audit(ctx, line, wire.RestrictiveFloor{Creation: true}, Material{}, now)
		if e != nil || v.result.Checkpoint != want || v.result.Data != nil {
			return ErrAudit
		}
		return nil
	}}
	tip, err := c.Observe(ctx, want.Commit)
	if err != nil || tip != want.Commit {
		return ErrAudit
	}
	return nil
}

// Recheck repeats the full audit of one previously observed live head under
// the installation lock. Never follow a changed ref here. New observations
// need Receive so that restrictive evidence reaches the journal. The host
// checks the invitation, local approval, expiry and destination separately.
func (r *Reader) Recheck(ctx context.Context, expected Result, m Material, at int64) error {
	h := expected.Checkpoint
	if r == nil || h.Binding != r.binding || h.Sequence < 3 || h.Target != "" || expected.Data == nil ||
		expected.Digest == "" || at <= 0 || at >= expected.Expires {
		return ErrTrust
	}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return ErrTrust
	}
	floor := wire.RestrictiveFloor{OID: h.Commit, ID: h.Record, PolicyID: h.Policy,
		Sequence: h.Sequence, Revision: h.Revision, Epoch: h.Epoch}
	verify := func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if b != r.dst || int64(len(line)) != h.Sequence || line[len(line)-1].ID != h.Commit {
			return ErrChanged
		}
		v, err := r.audit(ctx, line, floor, m, at)
		if err != nil || v.floor != h || v.result.Checkpoint != h || v.result.Expires != expected.Expires ||
			v.result.Digest != expected.Digest || v.result.Data == nil ||
			v.result.Data.OperationID() != expected.Data.OperationID() || v.result.Data.Range() != expected.Data.Range() {
			return ErrAudit
		}
		return nil
	}
	client := outergit.Client{Binding: r.dst, Transport: tx, Verify: verify}
	if oid, err := client.Observe(ctx, h.Commit); err != nil || oid != h.Commit {
		return ErrAudit
	}
	return nil
}
