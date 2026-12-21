//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datapublish

import (
	"context"
	"crypto/ed25519"
	"io"
	"slices"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func (p *Publisher) assemble(ctx context.Context, in Input, a *auditState, clock *window, intent *Intent) (outergit.Entry, error) {
	h := in.Parent
	b := bundle.Binding{Channel: h.Channel, Policy: h.Policy, Writer: intent.Writer}
	var providerErr error
	sealed, err := p.codec.Seal(ctx, in.Source, b, func(ctx context.Context, src io.Reader, dst io.Writer) error {
		cipher, err := p.age.Encrypt(ctx, ageprovider.Data, []string{a.epoch}, io.NopCloser(src))
		if err != nil {
			providerErr = err
			return err
		}
		defer clear(cipher)
		_, err = dst.Write(cipher)
		return err
	})
	if providerErr != nil {
		return outergit.Entry{}, failure(ctx, providerErr)
	}
	if err != nil {
		return outergit.Entry{}, failure(ctx, err)
	}
	intent.Operation = sealed.OperationID()
	if !identifier(intent.Operation, 32) {
		return outergit.Entry{}, ErrCapability
	}
	r := wire.Record{
		Binding: p.pin(), Kind: wire.Data, Sequence: h.Sequence + 1,
		Parent: h.Commit, Previous: h.Record, Policy: h.Policy, Epoch: h.Epoch, Revision: h.Revision,
	}
	files := make(map[string][]byte, len(sealed.Parts))
	left := a.remaining - ed25519.SignatureSize
	for _, part := range sealed.Parts {
		left -= part.Length
		r.Files = append(r.Files, wire.File{Path: part.Path, Size: part.Length, SHA256: part.Digest})
		files[part.Path] = part.Data
	}
	// Charge the exact canonical record and actual ciphertext before
	// entering the signing provider, even near the outer byte ceiling.
	var gate error
	raw, sig, err := p.profile.Sign(ctx, r, in.Writer, func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		if int64(len(raw)) > left {
			gate = ErrLimit
		} else {
			gate = clock.check(ctx)
		}
		if gate != nil {
			return nil, gate
		}
		return in.SignData(ctx, kind, raw)
	})
	if gate != nil {
		return outergit.Entry{}, gate
	}
	if err != nil {
		return outergit.Entry{}, failure(ctx, err)
	}
	if err := clock.check(ctx); err != nil {
		return outergit.Entry{}, err
	}
	env := outergit.Envelope{Kind: outergit.Data, Record: raw, Signature: sig, Payloads: files}
	oid, err := outergit.CommitID(in.Destination.Format, h.Commit, env)
	if err != nil {
		return outergit.Entry{}, failure(ctx, err)
	}
	id, err := wire.RecordID(raw, sig)
	if err != nil {
		return outergit.Entry{}, failure(ctx, err)
	}
	intent.Result.Commit, intent.Result.Record = oid, id
	return outergit.Entry{ID: oid, Parent: h.Commit, Envelope: env}, nil
}

// verifyCandidate consumes the assembled entry, never the pre-signing
// record or seal. Check both outer identities and the unique signer on the
// extended line before borrowing the audited epoch key for the new D.
func (p *Publisher) verifyCandidate(ctx context.Context, in Input, a *auditState, child outergit.Entry, intent Intent, clock *window) error {
	line := append(slices.Clip(in.Line), child)
	admin, err := p.profile.VerifyAdmin(ctx, p.pin(), p.limits, line)
	if err != nil {
		return failure(ctx, err)
	}
	signed, err := admin.VerifyWriters(ctx, a.writers)
	if err != nil {
		return failure(ctx, err)
	}
	parent, result := intent.Parent, intent.Result
	head := signed.Head()
	fp, ok := signed.WriterFingerprint(head.ID)
	if child.Kind != outergit.Data || !ok || fp != intent.Writer || head.Frozen ||
		head.Sequence != result.Sequence || head.OID != result.Commit || head.ID != result.Record ||
		head.PolicyID != result.Policy || head.Revision != result.Revision || head.Epoch != result.Epoch {
		return ErrInvalid
	}
	r, err := wire.ParseRecord(child.Record)
	if err != nil {
		return failure(ctx, err)
	}
	data, err := p.openData(ctx, a, signed, child, r, head.ID, in.Source)
	if err != nil {
		return err
	}
	if data.OperationID() != intent.Operation || data.Range() != intent.Range ||
		data.Range().Base.String() != parent.Tip || data.Range().Tip.String() != result.Tip {
		return ErrInvalid
	}
	if err := clock.check(ctx); err != nil {
		return err
	}
	err = signed.CheckDispatch(wire.Dispatch{Parent: parent.Commit, Previous: parent.Record,
		Now: func() (time.Time, error) { return time.Unix(clock.floor, 0), ctx.Err() }})
	if err != nil {
		return failure(ctx, err)
	}
	return nil
}
