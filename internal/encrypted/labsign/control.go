package labsign

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

// ValidatePublic uses the same restricted point domain as VerifyControl,
// including before a public key ever supplies a signature.
func (p Profile) ValidatePublic(ctx context.Context, key ed25519.PublicKey) error {
	if len(key) != ed25519.PublicKeySize {
		return wire.ErrKey
	}
	return p.check(ctx, point(key))
}

// ValidatePoints checks public A and R encodings together. Signatures and
// their authority still require an independent check for every record.
func (p Profile) ValidatePoints(ctx context.Context, keys [][32]byte) error {
	if p.batch != nil {
		for len(keys) > 0 {
			n := min(1024, len(keys))
			if err := p.batch(ctx, keys[:n]); err != nil {
				return err
			}
			keys = keys[n:]
		}
		return ctx.Err()
	}
	for _, k := range keys {
		if err := p.check(ctx, k); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// VerifyControl verifies a domain-separated scoped publication. No caller
// supplied bytes can be interpreted as a draft.2 authorization.
func (p Profile) VerifyControl(ctx context.Context, key ed25519.PublicKey, body, signature []byte) error {
	if len(key) != ed25519.PublicKeySize {
		return wire.ErrSignature
	}
	return p.VerifyControls(ctx, []Control{{point(key), body, signature}}, nil)
}

type Control struct {
	Key             [ed25519.PublicKeySize]byte
	Body, Signature []byte
}

// VerifyControls validates a complete suffix. Batch only the point domain
// checks. Every signature equation is still checked against its own bytes.
func (p Profile) VerifyControls(ctx context.Context, controls []Control, keys [][32]byte) error {
	if len(controls) == 0 {
		return wire.ErrSignature
	}
	points := make([]point, 0, len(keys)+2*len(controls))
	points = append(points, keys...)
	for _, c := range controls {
		if len(c.Body) == 0 || len(c.Signature) != ed25519.SignatureSize {
			return wire.ErrSignature
		}
		points = append(points, c.Key, point(c.Signature))
	}
	if err := p.ValidatePoints(ctx, points); err != nil {
		if err == wire.ErrCapability {
			return err
		}
		return wire.ErrSignature
	}
	for _, c := range controls {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !ed25519.Verify(c.Key[:], ControlDigest(c.Body), c.Signature) {
			return wire.ErrSignature
		}
	}
	return nil
}

func ControlDigest(body []byte) []byte {
	h := sha256.New()
	h.Write([]byte("engram-scoped/v1/signature\x00"))
	h.Write(body)
	return h.Sum(nil)
}
