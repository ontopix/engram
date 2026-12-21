package access

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
)

// Ring owns a private copy of each validated identity. It has no generic
// plaintext exporter. Copies share a lifetime. Do not destroy during use.
type Ring struct {
	*ringData
}

type ringData struct {
	*ringManifest
	secrets [][]byte
	size    int
}

// Each parsed ring owns a distinct immutable manifest. A successful audit
// retains its identity for later data checks without retaining the secrets.
type ringManifest struct {
	scope      Scope
	recipients []string
}

func (Ring) Format(s fmt.State, _ rune) { redact(s) }

// Destroy clears the owned buffers. Callers remain responsible for their
// input and provider copies. This is not a physical erasure guarantee.
func (r *Ring) Destroy() {
	if r == nil || r.ringData == nil {
		return
	}
	for _, secret := range r.secrets {
		clear(secret)
	}
	*r.ringData = ringData{}
}

func (r *Ring) valid() bool {
	return r != nil && r.ringData != nil && r.size > 0
}

// ParseRing accepts only the latest authenticated keys.age plaintext.
// No partial ring is returned on a validation or derivation failure.
func (c Codec) ParseRing(ctx context.Context, want Scope, text []byte) (*Ring, error) {
	in := decoder(text)
	if err := in.header(ringHeader, want); err != nil {
		return nil, err
	}
	secrets := make([][]byte, want.Epoch)
	for i := range secrets {
		number, secret, ok := bytes.Cut(in.field("key"), []byte{' '})
		if !ok || decimal(number) != int64(i+1) {
			return nil, ErrFormat
		}
		secrets[i] = secret
	}
	if len(in) != 0 {
		return nil, ErrFormat
	}
	return c.NewRing(ctx, want, secrets)
}

// NewRing constructs a private proposal from ordered provider identities.
// The caller supplies K[1] through K[e], including any fresh epoch.
func (c Codec) NewRing(ctx context.Context, scope Scope, secrets [][]byte) (*Ring, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if int64(len(secrets)) != scope.Epoch {
		return nil, ErrFormat
	}
	if c.Age == nil {
		return nil, ErrUnavailable
	}
	size := len(header(ringHeader, scope))
	for i, secret := range secrets {
		size += len("key  \n") + len(strconv.Itoa(i+1))
		if len(secret) > MaxControlBytes-size {
			return nil, ErrLimit
		}
		if len(secret) == 0 {
			return nil, ErrFormat
		}
		for _, b := range secret {
			if !(b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-') {
				return nil, ErrFormat
			}
		}
		size += len(secret)
	}
	r := &Ring{&ringData{ringManifest: &ringManifest{scope: scope}, size: size}}
	seen := make(map[string]bool)
	budget := maxHistoryBytes
	for _, secret := range secrets {
		if err := checkContext(ctx); err != nil {
			r.Destroy()
			return nil, err
		}
		recipient, err := c.Age.Recipient(ctx, slices.Clip(secret))
		if err != nil {
			r.Destroy()
			return nil, ErrKey
		}
		if len(recipient) > budget {
			r.Destroy()
			return nil, ErrLimit
		}
		budget -= len(recipient)
		if err := c.recipient(ctx, recipient); err != nil {
			r.Destroy()
			return nil, err
		}
		if seen[recipient] {
			r.Destroy()
			return nil, ErrHistory
		}
		seen[recipient] = true
		r.secrets = append(r.secrets, slices.Clone(secret))
		r.recipients = append(r.recipients, recipient)
	}
	return r, nil
}

// Exactly one allocation: append never abandons a backing array containing
// secret text. Only Approval.Stage may pass this buffer to private staging.
func (r *Ring) plaintext() []byte {
	out := make([]byte, 0, r.size)
	out = append(out, header(ringHeader, r.scope)...)
	for i, secret := range r.secrets {
		out = append(out, "key "...)
		out = strconv.AppendInt(out, int64(i+1), 10)
		out = append(out, ' ')
		out = append(out, secret...)
		out = append(out, '\n')
	}
	return out
}
