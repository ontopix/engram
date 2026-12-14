// Package access implements the isolated, synthetic draft.2 private policy
// checks. Inputs from the outer verifier must already be authenticated. This
// package cannot authorize a transfer, activate a policy or establish freshness.
package access

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

const (
	MaxMembers = 256
	MaxEpochs  = 4096
	// A necessary plaintext ceiling. The provider must separately bound the
	// entire ciphertext, including stanzas and framing, to the same limit.
	MaxControlBytes = 2 << 20
)

// Error is a closed set of diagnostic categories. Never wrap provider,
// persistence, input or callback errors, which may contain private bytes.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrFormat      Error = "access: invalid encoding"
	ErrLimit       Error = "access: limit exceeded"
	ErrUnavailable Error = "access: required capability unavailable"
	ErrKey         Error = "access: invalid or unavailable key"
	ErrHistory     Error = "access: invalid policy history"
	ErrDenied      Error = "access: access denied"
	ErrProof       Error = "access: invalid or spent proof"
	ErrExpired     Error = "access: expired or invalid time"
	ErrReview      Error = "access: approval required"
	ErrPrivateIO   Error = "access: private operation failed"
	ErrCanceled    Error = "access: canceled"
)

func checkContext(ctx context.Context) error {
	if ctx.Err() != nil {
		return ErrCanceled
	}
	return nil
}

// Age must accept only canonical native hybrid mlkem768x25519 material.
// Recipient must validate the entire canonical secret and return its
// canonical public recipient. The borrowed secret must not be retained.
type Age interface {
	ValidateRecipient(ctx context.Context, recipient string) error
	Recipient(ctx context.Context, secret []byte) (string, error)
}

// SigningKeys must reject malformed, noncanonical and small-order public
// points. A length check or a successful signature check is insufficient.
type SigningKeys interface {
	ValidateSigningKey(context.Context, [ed25519.PublicKeySize]byte) error
}

// Codec has no default providers.
type Codec struct {
	Age     Age
	Signing SigningKeys
}

// Scope comes from a verified policy record or an explicit private proposal.
type Scope struct {
	Channel         string
	Revision, Epoch int64
}

func (s Scope) validate() error {
	if s.Epoch > MaxEpochs {
		return ErrLimit
	}
	if !lowerHex(s.Channel, 32) || s.Epoch < 1 || s.Revision < s.Epoch {
		return ErrFormat
	}
	return nil
}

type Role string

const (
	Reader   Role = "reader"
	Writer   Role = "writer"
	Recovery Role = "recovery"
)

// Member uses an empty WriterKey for a reader. On the wire this is "-".
type Member struct {
	Recipient string
	Role      Role
	WriterKey string
}

type Directory struct {
	Scope
	Recipient string // current epoch
	Expires   int64
	Recovery  string
	Members   []Member
}

func (d Directory) clone() Directory {
	d.Members = slices.Clone(d.Members)
	return d
}

func (d Directory) member(recipient string) (Member, bool) {
	for _, m := range d.Members {
		if m.Recipient == recipient {
			return m, true
		}
	}
	return Member{}, false
}

// Avoid implicit exports of private associations and proof responses.
// The controller must explicitly select the fields for protected storage.
func (Directory) Format(s fmt.State, _ rune) { redact(s) }
func (Member) Format(s fmt.State, _ rune)    { redact(s) }
func (View) Format(s fmt.State, _ rune)      { redact(s) }

func (Directory) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (Evidence) MarshalJSON() ([]byte, error)  { return nil, ErrDenied }
func (View) MarshalJSON() ([]byte, error)      { return nil, ErrDenied }

func redact(s fmt.State) { _, _ = s.Write([]byte("[redacted]")) }

func lowerHex(s string, size int) bool {
	if len(s) != size {
		return false
	}
	for i := range len(s) {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

func hashText(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (c Codec) recipient(ctx context.Context, value string) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if c.Age == nil {
		return ErrUnavailable
	}
	if len(value) > MaxControlBytes {
		return ErrLimit
	}
	if value == "" {
		return ErrFormat
	}
	for i := range len(value) {
		b := value[i]
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9') {
			return ErrFormat
		}
	}
	if c.Age.ValidateRecipient(ctx, value) != nil {
		return ErrKey
	}
	return checkContext(ctx)
}

func (c Codec) signingKey(ctx context.Context, encoded string) ([ed25519.PublicKeySize]byte, error) {
	var key [ed25519.PublicKeySize]byte
	if err := checkContext(ctx); err != nil {
		return key, err
	}
	if c.Signing == nil {
		return key, ErrUnavailable
	}
	if !lowerHex(encoded, 2*len(key)) {
		return key, ErrFormat
	}
	_, _ = hex.Decode(key[:], []byte(encoded))
	return key, pointResult(ctx, c.Signing.ValidateSigningKey(ctx, key), ErrKey)
}

// Keep provider diagnostics private and distinguish unavailable checks
// from negative verdicts for public keys and proof signatures.
func pointResult(ctx context.Context, err error, invalid Error) error {
	if ctx.Err() != nil {
		return ErrCanceled
	}
	if err != nil && err != ErrUnavailable {
		return invalid
	}
	return err
}

func (c Codec) validateMember(ctx context.Context, m Member) error {
	switch m.Role {
	case Reader, Recovery:
		if m.WriterKey != "" {
			return ErrFormat
		}
	case Writer:
		if _, err := c.signingKey(ctx, m.WriterKey); err != nil {
			return err
		}
	default:
		return ErrFormat
	}
	return c.recipient(ctx, m.Recipient)
}
