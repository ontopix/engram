// Package labsign binds the synthetic draft.2 readers to the narrower
// Ed25519 domain shared by the local Go and Python experiments.
package labsign

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

type point = [ed25519.PublicKeySize]byte

// Profile pins one independent administrator key and one point provider.
// Supported native builds supply the constructor. The zero value fails.
type Profile struct {
	root     point
	provider func(context.Context) wire.PointValidator
	batch    func(context.Context, []point) error
}

func newProfile(ctx context.Context, root ed25519.PublicKey, provider func(context.Context) wire.PointValidator) (Profile, error) {
	if len(root) != ed25519.PublicKeySize {
		return Profile{}, wire.ErrKey
	}
	p := Profile{root: point(root), provider: provider}
	if err := p.check(ctx, p.root); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// Pass points by value. Only a definite negative verdict is a bad key.
// Unknown provider failures are redacted and never select a weaker reader.
func (p Profile) validator(ctx context.Context) wire.PointValidator {
	if p.provider == nil {
		return nil
	}
	validate := p.provider(ctx)
	if validate == nil {
		return nil
	}
	return func(k point) error {
		if ctx.Err() != nil {
			return wire.ErrCapability
		}
		err := validate(k)
		if ctx.Err() != nil || (err != nil && err != wire.ErrKey) {
			return wire.ErrCapability
		}
		return err
	}
}

func (p Profile) check(ctx context.Context, k point) error {
	return checkPoint(ctx, p.validator(ctx), k)
}

func (p Profile) checkR(ctx context.Context, sig []byte) error {
	return checkSignatureR(ctx, p.validator(ctx), sig)
}

func checkPoint(ctx context.Context, validate wire.PointValidator, k point) error {
	err := validate.Validate(k[:])
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func checkSignatureR(ctx context.Context, validate wire.PointValidator, sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		return wire.ErrSignature
	}
	err := checkPoint(ctx, validate, point(sig))
	if err == wire.ErrKey {
		return wire.ErrSignature
	}
	return err
}

// Sign checks the role split, exact record, A, equation and R before
// returning either blob. The controller must authorize the specific signer,
// record and phase independently, including membership for data.
func (p Profile) Sign(ctx context.Context, r wire.Record, key ed25519.PublicKey, sign wire.RecordSigner) ([]byte, []byte, error) {
	if p.provider == nil {
		return nil, nil, wire.ErrCapability
	}
	if len(key) != ed25519.PublicKeySize {
		return nil, nil, wire.ErrKey
	}
	adminRecord := r.Kind == wire.Authorize || r.Kind == wire.Policy
	if adminRecord != (point(key) == p.root) {
		return nil, nil, wire.ErrRole
	}
	validate := p.validator(ctx)
	raw, sig, err := r.Sign(ctx, key, validate, sign)
	if err != nil {
		return nil, nil, err
	}
	if err := checkSignatureR(ctx, validate, sig); err != nil {
		return nil, nil, err
	}
	return raw, sig, nil
}

// Codec couples key admission and both proof directions to this profile.
// Use the returned codec unchanged for Genesis, Audit, Issue and Respond.
func (p Profile) Codec(age access.Age) (access.Codec, error) {
	if p.provider == nil || age == nil {
		return access.Codec{}, access.ErrUnavailable
	}
	return access.Codec{Age: age, Signing: signingKeys{p}}, nil
}

type signingKeys struct{ profile Profile }

func (s signingKeys) ValidateSigningKey(ctx context.Context, key point) error {
	err := s.profile.check(ctx, key)
	if err == wire.ErrCapability {
		return access.ErrUnavailable
	}
	return err
}

func (s signingKeys) ValidateSignatureR(ctx context.Context, r point) error {
	return s.ValidateSigningKey(ctx, r)
}

// VerifyEvidence is the signature check for evidence.Host.Verify, including
// local self-verification in Controller.seal. Pins must come from the host's
// private role bindings. Host.Trust still checks the exact plan and roles.
func (p Profile) VerifyEvidence(ctx context.Context, pins map[evidence.Peer]ed25519.PublicKey, signer evidence.Peer, body, signature []byte) error {
	const maxPacket = 16 << 10 // evidence packet, including the detached signature
	if p.provider == nil || pins == nil {
		return wire.ErrCapability
	}
	if len(body) > maxPacket-ed25519.SignatureSize {
		return wire.ErrLimit
	}
	if len(body) == 0 || len(signature) != ed25519.SignatureSize {
		return wire.ErrSignature
	}
	if signer.Role == "" || len(signer.Role) > maxPacket || len(signer.Fingerprint) != 2*sha256.Size {
		return wire.ErrRole
	}
	key := pins[signer]
	if len(key) != ed25519.PublicKeySize {
		return wire.ErrRole
	}
	a, sig := point(key), [ed25519.SignatureSize]byte(signature)
	fp := sha256.Sum256(a[:])
	if signer.Fingerprint != hex.EncodeToString(fp[:]) || a == p.root {
		return wire.ErrRole
	}
	validate := p.validator(ctx)
	if err := checkPoint(ctx, validate, a); err != nil {
		return err
	}
	if err := checkSignatureR(ctx, validate, sig[:]); err != nil {
		return err
	}
	if !ed25519.Verify(a[:], body, sig[:]) {
		return wire.ErrSignature
	}
	return ctx.Err()
}
