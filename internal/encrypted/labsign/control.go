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

// VerifyControl verifies a domain-separated scoped publication. No caller
// supplied bytes can be interpreted as a draft.2 authorization.
func (p Profile) VerifyControl(ctx context.Context, key ed25519.PublicKey, body, signature []byte) error {
	if len(body) == 0 || len(signature) != ed25519.SignatureSize ||
		p.ValidatePublic(ctx, key) != nil || p.checkR(ctx, signature) != nil ||
		!ed25519.Verify(key, ControlDigest(body), signature) {
		return wire.ErrSignature
	}
	return ctx.Err()
}

func ControlDigest(body []byte) []byte {
	h := sha256.New()
	h.Write([]byte("engram-scoped/v1/signature\x00"))
	h.Write(body)
	return h.Sum(nil)
}
