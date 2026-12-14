// Package ageprovider is an isolated synthetic experiment for
// engram-encrypted-git/v1-draft.2. It grants no authority, stores no keys,
// and has no access to controller state, repositories or the network.
package ageprovider

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// Error is a closed diagnostic category. Never wrap helper or source errors.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrCapability     Error = "age provider unavailable"
	ErrInvalidKey     Error = "invalid hybrid key"
	ErrFormat         Error = "invalid hybrid envelope"
	ErrAuthentication Error = "age authentication failed"
	ErrLimit          Error = "age resource limit exceeded"
	ErrCanceled       Error = "age operation canceled or timed out"
	ErrInput          Error = "age input failed"
)

// FileKind selects limits and stanza rules. No default permits encryption.
type FileKind uint8

const (
	SingleControl FileKind = iota + 1 // Directory or enrollment challenge.
	Keyring                           // Approved members plus the offline custodian.
	Data                              // One complete package for the current epoch.

	maxControl = 2 << 20
	maxData    = 64 << 20 // Local quarantine budget below the draft's 1 GiB ceiling.
)

func (kind FileKind) limit(n int) (int, error) {
	if n > maxStanzas {
		return 0, ErrLimit
	}
	switch {
	case kind == SingleControl && n == 1, kind == Keyring && n >= 1:
		return maxControl, nil
	case kind == Data && n == 1:
		return maxData, nil
	default:
		return 0, ErrFormat
	}
}

// Encrypt streams one message to age. Only the complete checked ciphertext
// is returned. A prepared keyring remains private until authorized release.
//
// Encrypt and Decrypt take ownership of src. Close must unblock a concurrent
// Read. For in-memory sources use io.NopCloser with a nonblocking reader.
func (p *Provider) Encrypt(ctx context.Context, kind FileKind, recipients []string, src io.ReadCloser) ([]byte, error) {
	n := len(recipients)
	return stream(ctx, src, kind, n, func(ctx context.Context, in *source) ([]byte, error) {
		list, err := recipientList(recipients)
		if err != nil {
			return nil, err
		}
		out, err := p.run(ctx, age, []string{"-e", "-R", keyFD}, in, list, in.limit, ErrInvalidKey)
		if err != nil {
			return nil, err
		}
		if count, err := StanzaCount(out); err != nil || count != n || len(out) != encryptedSize(in.n, n) {
			return nil, ErrCapability
		}
		return out, nil
	})
}

// Decrypt requires an exact stanza count. The caller must first verify the
// signed context and digests. It owns and must clear any returned plaintext.
// No plaintext is returned on partial reads, failed authentication or timeout.
func (p *Provider) Decrypt(ctx context.Context, kind FileKind, expected int, identity []byte, src io.ReadCloser) ([]byte, error) {
	return stream(ctx, src, kind, expected, func(ctx context.Context, in *source) ([]byte, error) {
		if !identityShape(identity) {
			return nil, ErrInvalidKey
		}
		key := bytes.Clone(identity)
		defer clear(key)
		header := make([]byte, headerSize(expected))
		if _, err := io.ReadFull(in, header); err != nil {
			return nil, ErrFormat
		}
		if count, err := countHeader(header); err != nil || count != expected {
			return nil, ErrFormat
		}
		input := io.MultiReader(bytes.NewReader(header), in)
		out, err := p.run(ctx, age, []string{"-d", "-i", keyFD}, input, key, in.limit, ErrAuthentication)
		if err != nil {
			return nil, err
		}
		if in.n != encryptedSize(len(out), expected) {
			clear(out)
			return nil, ErrFormat
		}
		return out, nil
	})
}

func stream(ctx context.Context, src io.ReadCloser, kind FileKind, n int, fn func(context.Context, *source) ([]byte, error)) ([]byte, error) {
	if src == nil {
		return nil, ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	closeSrc := sync.OnceValue(src.Close)
	defer closeSrc()
	stop := context.AfterFunc(ctx, func() { closeSrc() })
	defer stop()
	if ctx.Err() != nil {
		return nil, ErrCanceled
	}
	limit, err := kind.limit(n)
	if err != nil {
		return nil, err
	}
	in := &source{r: src, limit: limit}
	out, err := fn(ctx, in)
	closeErr := closeSrc()
	switch {
	case ctx.Err() != nil:
		err = ErrCanceled
	case in.err != nil:
		err = in.err
	case err == nil && (!in.eof || closeErr != nil):
		err = ErrInput
	}
	if err != nil {
		clear(out)
		return nil, err
	}
	return out, nil
}

// source probes one byte past the budget. A LimitReader alone could turn
// truncation into successful encryption of a prefix.
type source struct {
	r        io.Reader
	n, limit int
	eof      bool
	err      error
}

func (s *source) Read(b []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if s.eof {
		return 0, io.EOF
	}
	b = b[:min(len(b), s.limit-s.n+1)]
	n, err := s.r.Read(b)
	switch {
	case n < 0 || n > len(b) || (n == 0 && err == nil):
		s.err = ErrInput
	case n > s.limit-s.n:
		s.err = ErrLimit
	case err != nil && err != io.EOF:
		s.err = ErrInput
	default:
		s.n += n
		s.eof = err == io.EOF
		return n, err
	}
	return 0, s.err
}
