package ageprovider

import (
	"bytes"
	"context"
	"io"
	"strings"
)

// These are syntax gates before reaching age's multi-format CLI. Native age
// remains responsible for checksums, decoding, key validation and derivation.
const (
	publicPrefix  = "age1pq1"
	privatePrefix = "AGE-SECRET-KEY-PQ-1"
	publicLen     = 1959
	privateLen    = 77
)

func identityShape(id []byte) bool {
	if len(id) != privateLen || !bytes.HasPrefix(id, []byte(privatePrefix)) {
		return false
	}
	for _, c := range id[len(privatePrefix):] {
		if strings.IndexByte("QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L", c) < 0 {
			return false
		}
	}
	return true
}

func recipientShape(r string) bool {
	if len(r) != publicLen || !strings.HasPrefix(r, publicPrefix) {
		return false
	}
	for i := len(publicPrefix); i < len(r); i++ {
		if strings.IndexByte("qpzry9x8gf2tvdw0s3jn54khce6mua7l", r[i]) < 0 {
			return false
		}
	}
	return true
}

// Generate creates one independent synthetic encryption identity. The caller
// owns the secret bytes (without LF) and must clear them after private use.
func (p *Provider) Generate(ctx context.Context) (identity []byte, recipient string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := p.run(ctx, keygen, []string{"-pq"}, nil, nil, 4096, ErrCapability)
	if err != nil {
		return nil, "", err
	}
	defer clear(out)
	lines := bytes.Split(out, []byte{'\n'})
	if len(lines) != 4 || len(lines[3]) != 0 || !bytes.HasPrefix(lines[0], []byte("# created: ")) ||
		!identityShape(lines[2]) {
		return nil, "", ErrCapability
	}
	recipient, err = p.Recipient(ctx, lines[2])
	if err != nil {
		return nil, "", err
	}
	if !bytes.Equal(lines[1], []byte("# public key: "+recipient)) {
		return nil, "", ErrCapability
	}
	return bytes.Clone(lines[2]), recipient, nil
}

// Recipient validates one canonical identity and derives its public recipient.
func (p *Provider) Recipient(ctx context.Context, identity []byte) (string, error) {
	if !identityShape(identity) {
		return "", ErrInvalidKey
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := p.run(ctx, keygen, []string{"-y"}, bytes.NewReader(identity), nil, publicLen+1, ErrInvalidKey)
	if err != nil {
		return "", err
	}
	defer clear(out)
	if len(out) != publicLen+1 || out[publicLen] != '\n' {
		return "", ErrCapability
	}
	recipient := string(out[:publicLen])
	if !recipientShape(recipient) {
		return "", ErrCapability
	}
	return recipient, nil
}

// ValidateRecipient asks native age to parse and use one recipient on an
// empty message. This does not establish possession or grant any role.
func (p *Provider) ValidateRecipient(ctx context.Context, recipient string) error {
	_, err := p.Encrypt(ctx, SingleControl, []string{recipient}, io.NopCloser(bytes.NewReader(nil)))
	return err
}

func recipientList(recipients []string) ([]byte, error) {
	seen := make(map[string]bool, len(recipients))
	for _, r := range recipients {
		if !recipientShape(r) || seen[r] {
			return nil, ErrInvalidKey
		}
		seen[r] = true
	}
	return []byte(strings.Join(recipients, "\n") + "\n"), nil
}
