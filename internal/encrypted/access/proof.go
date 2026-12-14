package access

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
)

const (
	challengeHeader = "engram-enrollment/v1-draft.2"
	responsePrefix  = "engram-proof/v1-draft.2 "
	lineSize        = len(responsePrefix) + 64 + 1
	maxChallenge    = 512 // fixed grammar, including a 19-digit deadline
	maxLifetime     = 600
)

// Request contains only the public application. It carries no authority.
// Recovery uses an empty writer key just like Reader.
type Request struct {
	Channel string
	Member
}

// Enrollment adds the locally expected policy ID ("-" only at creation).
type Enrollment struct {
	Request
	PolicyID string
}

// ProofStore is a protected controller capability. Reserve copies the
// challenge and rejects reuse of nonceID (SHA-256 of the raw nonce).
// Pending returns an owned copy keyed by SHA-256 of the exact challenge.
// Consume must atomically recheck ALL pending
// entries and their deadlines against trusted time and durably spend all or
// none across processes and restarts. A lost result cannot authorize retry.
// Never store a challenge in a repository or a public receipt.
type ProofStore interface {
	Reserve(ctx context.Context, nonceID [32]byte, expires int64, challenge []byte) error
	Pending(ctx context.Context, digest [32]byte) ([]byte, error)
	Consume(ctx context.Context, digests [][32]byte) error
}

// SealChallenge must encrypt exclusively to the specified recipient. The
// input is borrowed. Return a separate, validated binary age ciphertext.
type SealChallenge func(ctx context.Context, recipient string, challenge []byte) ([]byte, error)

// SignProof receives only a checked domain-separated proof line. It must
// use the independently provisioned key for the pending application.
type SignProof func(ctx context.Context, writerKey string, line []byte) ([]byte, error)

// The caller has already checked the canonical public key.
func signingFingerprint(key string) string {
	raw, _ := hex.DecodeString(key)
	return hashText(raw)
}

func (c Codec) proofPrefix(ctx context.Context, e Enrollment) ([]byte, error) {
	if !lowerHex(e.Channel, 32) || e.PolicyID != "-" && !lowerHex(e.PolicyID, 64) {
		return nil, ErrFormat
	}
	if err := c.validateMember(ctx, e.Member); err != nil {
		return nil, err
	}
	writer := "-"
	if e.Role == Writer {
		writer = signingFingerprint(e.WriterKey)
	}
	return fmt.Appendf(make([]byte, 0, maxChallenge), "%s\nchannel %s\npolicy %s\nrole %s\nrecipient %s\nwriter %s\n",
		challengeHeader, e.Channel, e.PolicyID, e.Role, hashText([]byte(e.Recipient)), writer), nil
}

func validWindow(now, expires int64) bool {
	return now > 0 && expires > now && expires-now <= maxLifetime
}

// Issue creates a fresh private challenge, retaining it before returning
// only its sealed form. Times are trusted Unix seconds.
func (c Codec) Issue(ctx context.Context, e Enrollment, now, expires int64, store ProofStore, seal SealChallenge) ([]byte, error) {
	if store == nil || seal == nil {
		return nil, ErrUnavailable
	}
	if !validWindow(now, expires) {
		return nil, ErrExpired
	}
	b, err := c.proofPrefix(ctx, e)
	if err != nil {
		return nil, err
	}
	b = append(b, "expires "...)
	b = strconv.AppendInt(b, expires, 10)
	b = append(b, "\nnonce "...)
	var nonce [32]byte
	defer clear(nonce[:])
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, ErrUnavailable
	}
	b = hex.AppendEncode(b, nonce[:])
	b = append(b, '\n')
	defer clear(b)
	if store.Reserve(ctx, sha256.Sum256(nonce[:]), expires, b) != nil {
		return nil, ErrProof
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	sealed, err := seal(ctx, e.Recipient, b)
	if err != nil || len(sealed) == 0 || len(sealed) > MaxControlBytes || bytes.Contains(sealed, b) {
		return nil, ErrPrivateIO
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	return sealed, nil
}

func (c Codec) proofLine(ctx context.Context, e Enrollment, challenge []byte, now int64) ([]byte, error) {
	if len(challenge) > maxChallenge {
		return nil, ErrLimit
	}
	prefix, err := c.proofPrefix(ctx, e)
	if err != nil {
		return nil, err
	}
	rest, ok := bytes.CutPrefix(challenge, prefix)
	if !ok {
		return nil, ErrProof
	}
	in := decoder(rest)
	if !validWindow(now, decimal(in.field("expires"))) {
		return nil, ErrExpired
	}
	nonce := in.field("nonce")
	if len(nonce) != 64 || len(in) != 0 {
		return nil, ErrProof
	}
	for _, b := range nonce {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return nil, ErrProof
		}
	}
	return []byte(responsePrefix + hashText(challenge) + "\n"), nil
}

// Respond is for the applicant. Supply its own pending enrollment and only
// the fully authenticated challenge opened with that environment's key.
func (c Codec) Respond(ctx context.Context, pending Enrollment, challenge []byte, now int64, sign SignProof) ([]byte, error) {
	line, err := c.proofLine(ctx, pending, challenge, now)
	if err != nil || pending.Role != Writer {
		return line, err
	}
	if sign == nil {
		return nil, ErrUnavailable
	}
	sig, err := sign(ctx, pending.WriterKey, bytes.Clone(line))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrProof
	}
	signature := [ed25519.SignatureSize]byte(sig)
	if err := c.checkSignature(ctx, pending.WriterKey, line, signature); err != nil {
		return nil, err
	}
	return append(line, signature[:]...), nil
}

// A signing provider can require a narrower domain for R in both directions.
// The base proof reader still checks the equation for every provider.
type signaturePoints interface {
	ValidateSignatureR(context.Context, [ed25519.PublicKeySize]byte) error
}

// proofPrefix already checked A. Both callers enforce the exact signature size.
func (c Codec) checkSignature(ctx context.Context, key string, line []byte, sig [ed25519.SignatureSize]byte) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if points, ok := c.Signing.(signaturePoints); ok {
		verdict := points.ValidateSignatureR(ctx, [ed25519.PublicKeySize]byte(sig[:]))
		if err := pointResult(ctx, verdict, ErrProof); err != nil {
			return err
		}
	}
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != ed25519.PublicKeySize || !ed25519.Verify(raw, line, sig[:]) {
		return ErrProof
	}
	return checkContext(ctx)
}

func (c Codec) verifyProof(ctx context.Context, e Enrollment, response []byte, now int64, store ProofStore) ([32]byte, error) {
	var digest [32]byte
	size := lineSize
	if e.Role == Writer {
		size += ed25519.SignatureSize
	}
	if len(response) != size {
		return digest, ErrProof
	}
	if _, err := hex.Decode(digest[:], response[len(responsePrefix):lineSize-1]); err != nil {
		return digest, ErrProof
	}
	b, err := store.Pending(ctx, digest)
	defer clear(b)
	if err != nil || len(b) > maxChallenge || sha256.Sum256(b) != digest {
		return digest, ErrProof
	}
	line, err := c.proofLine(ctx, e, b, now)
	if err != nil {
		return digest, err
	}
	if subtle.ConstantTimeCompare(line, response[:lineSize]) != 1 {
		return digest, ErrProof
	}
	if e.Role == Writer {
		return digest, c.checkSignature(ctx, e.WriterKey, line, [ed25519.SignatureSize]byte(response[lineSize:]))
	}
	return digest, checkContext(ctx)
}
