//go:build darwin && arm64 && !ios

package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

const maxPacket = 16 << 10 // E0 frame, including the detached signature

func packet(raw []byte) bool {
	return len(raw) > ed25519.SignatureSize && len(raw) <= maxPacket
}

// Use E0's own redelivery reader for both peers. Receive with a nil check
// authenticates the canonical request before consulting Load. For a pending
// reservation only that specific lookup followed by ErrUnresolved is valid.
// A completed receipt must pass the full response, result and digest checks.
// The reader cannot sign, reserve, change state or run an audit.
func (s *session) check(ctx context.Context, e *entry, now int64) error {
	p := s.journal.Pin.Plan
	r := &reader{plan: p, now: now, entry: e, verify: s.Verify}
	c := evidence.Controller{Host: r, Store: r}
	raw, err := c.Receive(ctx, p, e.Request, nil)
	if !r.loaded || ctx.Err() != nil {
		return ErrTrust
	}
	if e.Reply == nil {
		if err != evidence.ErrUnresolved || raw != nil {
			return ErrTrust
		}
	} else if err != nil || !bytes.Equal(raw, e.Reply) {
		return ErrTrust
	}
	// The separate Store argument must match the signed nonce. Decode
	// only this projection after E0 has rejected ambiguous encodings.
	var fields struct{ Nonce string }
	if json.Unmarshal(e.Request[:len(e.Request)-ed25519.SignatureSize], &fields) != nil || fields.Nonce != e.Nonce {
		return ErrConflict
	}
	return nil
}

type reader struct {
	plan   evidence.Plan
	now    int64
	entry  *entry
	verify func(context.Context, evidence.Peer, []byte, []byte) error
	loaded bool
}

// The actual local role and authority have already passed Journal.authenticate.
// Here the decoder checks an exact transcript from the audience's perspective.
func (r *reader) Trust(_ context.Context, local evidence.Peer, p evidence.Plan) error {
	if local != r.plan.Audience || p != r.plan {
		return ErrTrust
	}
	return nil
}

func (r *reader) Now(context.Context) (int64, error) { return r.now, nil }
func (r *reader) Verify(ctx context.Context, who evidence.Peer, body, sig []byte) error {
	return r.verify(ctx, who, body, sig)
}
func (r *reader) Load(_ context.Context, id string) ([]byte, []byte, error) {
	if id != r.entry.ID || r.loaded {
		return nil, nil, ErrConflict
	}
	r.loaded = true
	return bytes.Clone(r.entry.Request), bytes.Clone(r.entry.Reply), nil
}
func (*reader) Sign(context.Context, evidence.Peer, []byte) ([]byte, error)   { return nil, ErrTrust }
func (*reader) Reserve(context.Context, string, string, []byte) (bool, error) { return false, ErrTrust }
func (*reader) Complete(context.Context, string, []byte, []byte) error        { return ErrTrust }
