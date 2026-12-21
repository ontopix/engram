//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datapublish

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// auditState lives only through local verification. In particular a
// Prepared handle has no ring, signing capability or plaintext range data.
type auditState struct {
	history   *access.History
	ring      *access.Ring
	writers   map[string][]wire.Writer
	epoch     string
	expires   int64
	previous  *bundle.Verified
	dataCount int
	remaining int64
}

func (p *Publisher) pin() wire.Binding {
	return wire.Binding{Channel: p.binding.Channel, Ref: p.binding.Ref, Outer: p.binding.Outer}
}

func scope(r wire.Record) access.Scope {
	return access.Scope{Channel: r.Channel, Revision: r.Revision, Epoch: r.Epoch}
}

// audit accepts only the host's exact previously observed line. Rebuild
// the private data cursor from A1 so a same-tip policy advance cannot
// substitute a different predecessor or discard the operation inventory.
func (p *Publisher) audit(ctx context.Context, in Input, now int64) (*auditState, error) {
	admin, err := p.profile.VerifyAdmin(ctx, p.pin(), p.limits, in.Line)
	if err != nil {
		return nil, failure(ctx, err)
	}
	h := in.Parent
	a := &auditState{remaining: p.limits.Bytes}
	records := make([]wire.Record, len(in.Line))
	ids := make([]string, len(in.Line))
	var policies []access.Policy
	controls := make(map[string]outergit.Entry)
	for i, entry := range in.Line {
		r, err := wire.ParseRecord(entry.Record)
		if err != nil {
			return nil, failure(ctx, err)
		}
		id, err := wire.RecordID(entry.Record, entry.Signature)
		if err != nil {
			return nil, failure(ctx, err)
		}
		records[i], ids[i] = r, id
		// VerifyAdmin already bounded the complete inventory and checked
		// exact lengths. Charge repeated payloads on every reference.
		a.remaining -= int64(len(entry.Record) + len(entry.Signature))
		for _, file := range r.Files {
			a.remaining -= file.Size
		}
		switch r.Kind {
		case wire.Data:
			a.dataCount++
		case wire.Policy:
			keys, err := ageprovider.StanzaCount(entry.Payloads["keys.age"])
			if err != nil {
				return nil, failure(ctx, err)
			}
			directory, err := ageprovider.StanzaCount(entry.Payloads["access.age"])
			if err != nil || directory != 1 {
				return nil, failure(ctx, err)
			}
			policies = append(policies, access.Policy{
				Scope: scope(r), ID: id, KeyStanzas: keys, AccessStanzas: directory,
				Superseded: i >= 2 && records[i-2].Kind == wire.Authorize,
			})
			controls[id] = entry
		}
	}
	last := policies[len(policies)-1] // VerifyAdmin established A1, P1 and D1.
	if ids[len(ids)-1] != h.Record || last.ID != h.Policy || last.Revision != h.Revision || last.Epoch != h.Epoch {
		return nil, ErrInvalid
	}
	if a.dataCount > p.codec.Limits.Records {
		return nil, ErrLimit
	}
	if err := p.access(ctx, in, now, policies, controls, a); err != nil {
		return nil, err
	}
	if err := p.verifyPrefix(ctx, in, a, admin, records, ids); err != nil {
		a.ring.Destroy()
		return nil, err
	}
	return a, nil
}

func (p *Publisher) access(ctx context.Context, in Input, now int64, policies []access.Policy, controls map[string]outergit.Entry, a *auditState) error {
	member, err := p.age.Recipient(ctx, in.Identity)
	if err != nil {
		return failure(ctx, err)
	}
	if digest([]byte(member)) != in.Grant.Recipient {
		return ErrDenied
	}
	codec, err := p.profile.Codec(p.age)
	if err != nil {
		return failure(ctx, err)
	}
	last := policies[len(policies)-1]
	raw, err := p.age.Decrypt(ctx, ageprovider.Keyring, last.KeyStanzas, in.Identity,
		io.NopCloser(bytes.NewReader(controls[last.ID].Payloads["keys.age"])))
	if err != nil {
		return failure(ctx, err)
	}
	ring, err := codec.ParseRing(ctx, last.Scope, raw)
	clear(raw)
	if err != nil {
		return failure(ctx, err)
	}
	trust := access.Trust{Channel: last.Channel, Administrator: p.admin, Retired: in.Retired}
	view := access.View{Recipient: member, Now: now}
	history, err := codec.Audit(ctx, trust, ring, policies, view, func(ctx context.Context, policy access.Policy, key []byte) ([]byte, error) {
		plain, err := p.age.Decrypt(ctx, ageprovider.SingleControl, 1, key,
			io.NopCloser(bytes.NewReader(controls[policy.ID].Payloads["access.age"])))
		if err != nil {
			return nil, err
		}
		if policy.ID == last.ID {
			// Audit independently checks this recipient against K[e].
			d, err := codec.ParseDirectory(ctx, last.Scope, plain)
			if err != nil {
				clear(plain)
				return nil, err
			}
			a.epoch, a.expires = d.Recipient, d.Expires
		}
		return plain, nil
	})
	if err != nil {
		ring.Destroy()
		return failure(ctx, err)
	}
	a.history, a.ring = history, ring
	return nil
}

func (p *Publisher) verifyPrefix(ctx context.Context, in Input, a *auditState, admin *wire.AdminHistory, records []wire.Record, ids []string) error {
	h := in.Parent
	a.writers = make(map[string][]wire.Writer)
	for id, roster := range a.history.WritersByPolicy() {
		keys := make([]wire.Writer, len(roster))
		for i, w := range roster {
			keys[i] = wire.Writer{Member: w.Member, Key: w.Key}
		}
		a.writers[id] = keys
	}
	// A historical signature or another current member's signing key is
	// insufficient. The actual opener must own this exact current grant.
	if a.history.CheckWriter(h.Revision, h.Policy, hex.EncodeToString(in.Writer)) != nil ||
		!slices.ContainsFunc(a.writers[h.Policy], func(w wire.Writer) bool {
			return w.Member == in.Grant.Recipient && bytes.Equal(w.Key, in.Writer)
		}) {
		return ErrDenied
	}
	signed, err := admin.VerifyWriters(ctx, a.writers)
	if err != nil {
		return failure(ctx, err)
	}
	head := signed.Head()
	if head.Frozen || head.OID != h.Commit || head.ID != h.Record || head.PolicyID != h.Policy ||
		head.Sequence != h.Sequence || head.Revision != h.Revision || head.Epoch != h.Epoch {
		return ErrInvalid
	}
	for i, r := range records {
		if r.Kind == wire.Data {
			v, err := p.openData(ctx, a, signed, in.Line[i], r, ids[i], in.Source)
			if err != nil {
				return err
			}
			a.previous = v
		}
	}
	if a.previous == nil || a.previous.Range().Tip.String() != h.Tip {
		return ErrInvalid
	}
	return nil
}

// openData uses the verified record's own signature and ordered file list.
// The export is only a comparison oracle. Reconstruction must succeed from
// the ciphertext and the preceding verified data closure alone.
func (p *Publisher) openData(ctx context.Context, a *auditState, signed *wire.SignedHistory, e outergit.Entry, r wire.Record, id string, source *bundle.Verified) (*bundle.Verified, error) {
	lookup := func(_ context.Context, requested string) (access.VerifiedData, error) {
		fp, ok := signed.WriterFingerprint(requested)
		if !ok || requested != id {
			return access.VerifiedData{}, ErrDenied
		}
		return access.VerifiedData{Scope: scope(r), RecordID: id, PolicyID: r.Policy, WriterFingerprint: fp}, nil
	}
	var verified *bundle.Verified
	var operationErr error
	err := a.history.OpenData(ctx, a.ring, id, lookup, func(ctx context.Context, data access.VerifiedData, key []byte) error {
		parts := make([]bundle.Part, len(r.Files))
		for i, f := range r.Files {
			parts[i] = bundle.Part{Path: f.Path, Length: f.Size, Digest: f.SHA256, Data: e.Payloads[f.Path]}
		}
		b := bundle.Binding{Channel: data.Channel, Policy: data.PolicyID, Writer: data.WriterFingerprint}
		opened, err := p.codec.Open(ctx, b, parts, func(ctx context.Context, in io.Reader, out io.Writer) error {
			plain, err := p.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
			if err != nil {
				return err
			}
			defer clear(plain)
			_, err = out.Write(plain)
			return err
		})
		if err == nil {
			verified, err = p.codec.Verify(ctx, opened, a.previous, source)
		}
		operationErr = err
		return err
	})
	if operationErr != nil {
		return nil, failure(ctx, operationErr)
	}
	if err != nil || verified == nil || string(verified.Range().Format()) != p.binding.Inner {
		return nil, failure(ctx, err)
	}
	return verified, nil
}
