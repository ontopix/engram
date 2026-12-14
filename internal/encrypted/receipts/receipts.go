//go:build darwin && arm64 && !ios

package receipts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Error excludes private evidence, paths and provider diagnostics.
type Error string

func (e Error) Error() string { return "private receipts: " + string(e) }

const (
	ErrTrust    Error = "missing or untrusted authority"
	ErrStorage  Error = "private storage unavailable"
	ErrState    Error = "missing or inconsistent protected state"
	ErrConflict Error = "conflicting or unresolved exchange"
	ErrTime     Error = "unreliable time or expired instruction"
	ErrLimit    Error = "budget exhausted"
	ErrCanceled Error = "operation canceled"
)

// Pin comes from private provisioning at each peer. Controller identifies
// this installation independently of its role key. Authority commits to the
// approved mandate and independent comparison. Obligations commits to the
// frozen inventory, including dispatch, possible exposure and backup custody.
// Those records must remain available outside this store.
type Pin struct {
	Controller             string
	Local                  evidence.Peer
	Plan                   evidence.Plan
	Authority, Obligations string
}

// Journal uses a dedicated directory and a separate, linearizable external
// slot per local controller. Only a provisioned virgin slot may return zero.
// Authenticate must independently verify the complete Pin and its references,
// including on historical retrieval. Host owns the clock and private keys.
type Journal struct {
	Dir          string
	Pin          Pin
	Anchor       clonejournal.Anchor
	Host         evidence.Host
	Authenticate func(context.Context, Pin) error
}

func (Pin) Format(f fmt.State, _ rune)       { fmt.Fprint(f, "[private receipt pin]") }
func (Pin) MarshalJSON() ([]byte, error)     { return nil, ErrTrust }
func (Journal) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private receipt journal]") }
func (Journal) MarshalJSON() ([]byte, error) { return nil, ErrTrust }

// Create binds the first instruction before any exchange. Never call it as
// a fallback for Open. A lost slot or local image requires reconciliation.
func (j Journal) Create(ctx context.Context) error {
	return j.run(ctx, create, nil)
}

// Bind registers another independently approved channel in the controller's
// ID, nonce and time domain. There is no replacement or reset operation.
func (j Journal) Bind(ctx context.Context) error {
	return j.run(ctx, bind, nil)
}

// Open rechecks the independently supplied pin. Keep both halves of the
// returned controller together. Every operation reopens protected storage.
func (j Journal) Open(ctx context.Context) (evidence.Controller, error) {
	if err := j.run(ctx, existing, nil); err != nil {
		return evidence.Controller{}, err
	}
	s := &session{journal: j}
	return evidence.Controller{Host: s, Store: s}, nil
}

// Only the session that made a fresh verifier reservation may complete it.
// Losing this capability leaves the durable reservation unresolved.
type session struct {
	journal  Journal
	reserved atomic.Bool
}

var _ evidence.Store = (*session)(nil)
var _ evidence.Host = (*session)(nil)

func (*session) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private receipt session]") }
func (*session) MarshalJSON() ([]byte, error) { return nil, ErrTrust }

func token(s string, size int) bool {
	if len(s) != size || strings.Trim(s, "0") == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (j Journal) authenticate(ctx context.Context) error {
	p := j.Pin
	plan := p.Plan
	if ctx == nil || j.Host == nil || j.Anchor == nil || j.Authenticate == nil ||
		!token(p.Controller, 64) || !token(p.Authority, 64) || !token(p.Obligations, 64) ||
		!token(plan.ID, 32) || !token(plan.Subject.Channel, 32) ||
		plan.Purpose != evidence.Instruction || plan.Verification.Phase != "handover" ||
		plan.Issuer.Role != "administrator" || plan.Audience.Role != "verifier" ||
		!token(plan.Issuer.Fingerprint, 64) || !token(plan.Audience.Fingerprint, 64) ||
		plan.Issuer.Fingerprint == plan.Audience.Fingerprint ||
		(p.Local != plan.Issuer && p.Local != plan.Audience) ||
		plan.Expires <= 0 || plan.Verification.PolicyExpires < plan.Expires {
		return ErrTrust
	}
	if ctx.Err() != nil {
		return ErrCanceled
	}
	if j.Authenticate(ctx, p) != nil || j.Host.Trust(ctx, p.Local, plan) != nil {
		return ErrTrust
	}
	return nil
}

// Persist only a commitment until evidence.Controller has authenticated a
// complete packet. A plan alone cannot supply an instruction or receipt.
func (p Pin) commitment() [32]byte {
	type private Pin
	body, _ := json.Marshal(private(p)) // closed value types
	return sha256.Sum256(body)
}

func (s *session) Trust(ctx context.Context, local evidence.Peer, plan evidence.Plan) error {
	j := s.journal
	if local != j.Pin.Local || plan != j.Pin.Plan {
		return ErrTrust
	}
	return j.authenticate(ctx)
}

// Each time returned to Controller is already covered by the external slot,
// even when Controller subsequently rejects an expired request or audit.
func (s *session) Now(ctx context.Context) (int64, error) {
	var now int64
	err := s.journal.run(ctx, existing, func(_ context.Context, _ *entry, floor int64) (bool, error) {
		now = floor
		return false, nil
	})
	if err != nil {
		return 0, err
	}
	return now, nil
}

func (s *session) Sign(ctx context.Context, local evidence.Peer, body []byte) ([]byte, error) {
	j := s.journal
	if local != j.Pin.Local || len(body) == 0 || len(body) > maxPacket {
		return nil, ErrTrust
	}
	// Refuse a new signature once the request is recorded. The
	// verifier can sign only in the session that just reserved the ID.
	err := j.run(ctx, existing, func(_ context.Context, e *entry, now int64) (bool, error) {
		if now >= j.Pin.Plan.Expires {
			return false, ErrTime
		}
		if local == j.Pin.Plan.Issuer {
			if e.Request != nil {
				return false, ErrConflict
			}
		} else if !s.reserved.Load() || e.Request == nil || e.Reply != nil {
			return false, ErrConflict
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	sig, err := j.Host.Sign(ctx, local, bytes.Clone(body))
	if err != nil || ctx.Err() != nil {
		return nil, ErrTrust
	}
	return bytes.Clone(sig), nil
}

func (s *session) Verify(ctx context.Context, who evidence.Peer, body, signature []byte) error {
	j := s.journal
	if (who != j.Pin.Plan.Issuer && who != j.Pin.Plan.Audience) ||
		len(body) > maxPacket || len(signature) > maxPacket ||
		j.Host.Verify(ctx, who, bytes.Clone(body), bytes.Clone(signature)) != nil || ctx.Err() != nil {
		return ErrTrust
	}
	return nil
}

func (s *session) Reserve(ctx context.Context, id, nonce string, request []byte) (bool, error) {
	j := s.journal
	if id != j.Pin.Plan.ID || !token(nonce, 64) || !packet(request) {
		return false, ErrConflict
	}
	req := bytes.Clone(request)
	fresh := false
	err := j.run(ctx, existing, func(ctx context.Context, e *entry, now int64) (bool, error) {
		if e.Request != nil {
			if e.Nonce != nonce || !bytes.Equal(e.Request, req) {
				return false, ErrConflict
			}
			return false, nil
		}
		if now >= j.Pin.Plan.Expires {
			return false, ErrTime
		}
		e.Nonce, e.Request, e.Digest, e.ReservedAt = nonce, req, sha256.Sum256(req), now
		if err := s.check(ctx, e, now); err != nil {
			return false, err
		}
		fresh = true
		return true, nil
	})
	if err != nil {
		return false, err
	}
	if fresh && j.Pin.Local == j.Pin.Plan.Audience {
		s.reserved.Store(true)
	}
	return fresh, nil
}

func (s *session) Load(ctx context.Context, id string) ([]byte, []byte, error) {
	if id != s.journal.Pin.Plan.ID {
		return nil, nil, ErrConflict
	}
	var request, reply []byte
	err := s.journal.run(ctx, existing, func(ctx context.Context, e *entry, now int64) (bool, error) {
		if e.Request == nil {
			return false, ErrConflict
		}
		if err := s.check(ctx, e, now); err != nil {
			return false, err
		}
		request, reply = bytes.Clone(e.Request), bytes.Clone(e.Reply)
		return false, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return request, reply, nil
}

func (s *session) Complete(ctx context.Context, id string, request, reply []byte) error {
	j := s.journal
	if id != j.Pin.Plan.ID || !packet(request) || !packet(reply) {
		return ErrConflict
	}
	req, result := bytes.Clone(request), bytes.Clone(reply)
	return j.run(ctx, existing, func(ctx context.Context, e *entry, now int64) (bool, error) {
		if !bytes.Equal(req, e.Request) {
			return false, ErrConflict
		}
		if e.Reply != nil {
			if !bytes.Equal(e.Reply, result) {
				return false, ErrConflict
			}
			return false, nil
		}
		if j.Pin.Local == j.Pin.Plan.Audience {
			if !s.reserved.CompareAndSwap(true, false) {
				return false, ErrConflict
			}
			if now >= j.Pin.Plan.Expires {
				return false, ErrTime
			}
		}
		e.Reply, e.CompletedAt = result, now
		return true, s.check(ctx, e, now)
	})
}
