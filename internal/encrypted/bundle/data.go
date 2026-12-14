package bundle

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync/atomic"

	"github.com/ontopix/engram/internal/gitraw"
)

// Binding comes from the independently verified active policy and unique
// writer signature. Policy and Writer are lowercase SHA-256 fingerprints
// of the policy record (including signature) and signing key respectively.
type Binding struct {
	Channel, Policy, Writer string
}

func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func (b Binding) valid() bool {
	return lowerHex(b.Channel, 32) && lowerHex(b.Policy, 64) && lowerHex(b.Writer, 64)
}

// Providers must be bound to the single current epoch and enforce the
// reviewed binary age profile. No default or fallback is available.
// Decrypt must return success only after authenticating the final chunk.
// Both functions are synchronous and must honor cancellation.
type Encrypt func(context.Context, io.Reader, io.Writer) error
type Decrypt func(context.Context, io.Reader, io.Writer) error

// Part carries ciphertext only. At Open, the first three fields must come
// from the signed file list, in its original order.
type Part struct {
	Path   string
	Length int64
	Digest string
	Data   []byte
}

// Sealed holds one publication attempt. Only Parts belong in the outer
// payload. The controller must persist the private operation ID with the
// exact candidate before dispatch, including for the initial P1/D1 pair.
type Sealed struct {
	Parts     []Part
	operation string
}

// OperationID returns the 128-bit ID encoded in the encrypted data header.
func (s *Sealed) OperationID() string { return s.operation }

// Opened is private authenticated staging. No objects are available until
// Verify has separately checked history, closure, continuity and operation.
type Opened struct {
	binding     Binding
	operation   string
	span        Range
	raw         []byte
	cipherBytes int64
}

// Keep private evidence and staged plaintext out of formatted diagnostics.
func (Sealed) Format(f fmt.State, _ rune)   { io.WriteString(f, "bundle.Sealed") }
func (Opened) Format(f fmt.State, _ rune)   { io.WriteString(f, "bundle.Opened") }
func (Verified) Format(f fmt.State, _ rune) { io.WriteString(f, "bundle.Verified") }

func (p *Opened) header() string {
	base := "-"
	if p.span.Base.Valid() {
		base = p.span.Base.String()
	}
	return fmt.Sprintf("engram-data/v1-draft.2\nchannel %s\npolicy %s\nwriter %s\noperation %s\ninner %s\nbase %s\ntip %s\nbundle %d %s\n\n",
		p.binding.Channel, p.binding.Policy, p.binding.Writer, p.operation, p.span.Tip.Format(), base, p.span.Tip, p.span.Length, p.span.Digest)
}

func parseData(binding Binding, plain []byte) (*Opened, error) {
	end := bytes.Index(plain[:min(len(plain), maxHeader)], []byte("\n\n"))
	if end < 0 {
		return nil, ErrInvalid
	}
	lines := strings.Split(string(plain[:end]), "\n")
	if len(lines) != 9 {
		return nil, ErrInvalid
	}
	format, err := gitraw.ParseObjectFormat(strings.TrimPrefix(lines[5], "inner "))
	if err != nil {
		return nil, ErrInvalid
	}
	p := &Opened{binding: binding, operation: strings.TrimPrefix(lines[4], "operation "), raw: plain[end+2:]}
	if !lowerHex(p.operation, 32) {
		return nil, ErrInvalid
	}
	base := strings.TrimPrefix(lines[6], "base ")
	if base != "-" {
		p.span.Base, err = gitraw.ParseOID(format, base)
		if err != nil {
			return nil, ErrInvalid
		}
	}
	p.span.Tip, err = gitraw.ParseOID(format, strings.TrimPrefix(lines[7], "tip "))
	if err != nil {
		return nil, ErrInvalid
	}
	// Re-encoding from the actual bounded body and the verified binding
	// checks order, whitespace, exact length, digest and every duplicate.
	p.span.Length = int64(len(p.raw))
	p.span.Digest = digest(p.raw)
	if p.header() != string(plain[:end+2]) {
		return nil, ErrInvalid
	}
	if _, err := p.span.pack(p.raw); err != nil {
		return nil, err
	}
	return p, nil
}

func partPath(index int) string {
	return fmt.Sprintf("parts/%08d", index)
}

func join(ctx context.Context, parts []Part, limit int64) (io.Reader, int64, error) {
	if len(parts) == 0 || len(parts) > maxParts {
		return nil, 0, ErrInvalid
	}
	var total int64
	readers := make([]io.Reader, len(parts))
	for i, p := range parts {
		if p.Path != partPath(i) || p.Length <= 0 || p.Length > partBytes || p.Length != int64(len(p.Data)) ||
			i < len(parts)-1 && p.Length != partBytes {
			return nil, 0, ErrInvalid
		}
		if p.Length > limit-total {
			return nil, 0, ErrLimit
		}
		total += p.Length
		readers[i] = bytes.NewReader(p.Data)
	}
	for _, p := range parts {
		if ctx.Err() != nil {
			return nil, 0, failure(ctx, ErrCanceled)
		}
		if p.Digest != digest(p.Data) {
			return nil, 0, ErrInvalid
		}
	}
	return io.MultiReader(readers...), total, nil
}

func transform(ctx context.Context, fn func(context.Context, io.Reader, io.Writer) error, in io.Reader, n, limit int64) ([]byte, error) {
	if fn == nil {
		return nil, ErrCapability
	}
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	r := &streamReader{ctx: ctx, r: in, left: n}
	w := limitedBuffer{ctx: ctx, limit: limit}
	out, err := w.result(fn(ctx, r, &w), ErrAuthentication)
	if err != nil {
		return nil, err
	}
	if !r.eof || r.left != 0 || len(out) == 0 {
		return nil, ErrAuthentication
	}
	return out, nil
}

// Open requires prior outer authentication. No plaintext parser, Git
// process or callback observes tentative output from the provider.
func (c Codec) Open(ctx context.Context, binding Binding, parts []Part, decrypt Decrypt) (*Opened, error) {
	if !c.Limits.valid() || decrypt == nil {
		return nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	if !binding.valid() {
		return nil, ErrInvalid
	}
	in, n, err := join(ctx, parts, c.Limits.PackageBytes)
	if err != nil {
		return nil, err
	}
	plain, err := transform(ctx, decrypt, in, n, n-1)
	if err != nil {
		return nil, err
	}
	p, err := parseData(binding, plain)
	if err != nil || ctx.Err() != nil {
		return nil, failure(ctx, ErrInvalid)
	}
	p.cipherBytes = n
	return p, nil
}

// Seal emits a fresh operation from an audited export. Retain the exact
// result across uncertain outcomes. Calling Seal again starts a new attempt.
func (c Codec) Seal(ctx context.Context, v *Verified, binding Binding, encrypt Encrypt) (*Sealed, error) {
	if v == nil || v.cipherBytes != 0 {
		return nil, ErrInvalid
	}
	return c.seal(ctx, v, binding, encrypt, "")
}

// GenesisSeal binds a single attempt (including failure) to the reserved
// operation and exact full export. Supply the actual signed P1 binding later.
type GenesisSeal func(context.Context, Binding, Encrypt) (*Sealed, error)

// ReserveGenesis fixes D1's private operation before A1, without encrypting
// anything or requiring a speculative policy ID. Copies share the same use.
func (c Codec) ReserveGenesis(ctx context.Context, v *Verified) (string, GenesisSeal, error) {
	if !c.Limits.valid() {
		return "", nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	if ctx.Err() != nil {
		return "", nil, failure(ctx, ErrCanceled)
	}
	if v == nil || v.cipherBytes != 0 || v.span.Base.Valid() || len(v.objects) == 0 {
		return "", nil, ErrInvalid
	}
	export := *v
	if int64(len(export.raw)) >= c.Limits.PackageBytes {
		return "", nil, ErrLimit
	}
	if _, err := export.span.pack(export.raw); err != nil {
		return "", nil, err
	}
	if ctx.Err() != nil {
		return "", nil, failure(ctx, ErrCanceled)
	}
	op := newOperation()
	var used atomic.Bool
	return op, func(ctx context.Context, b Binding, encrypt Encrypt) (*Sealed, error) {
		if !used.CompareAndSwap(false, true) {
			return nil, ErrInvalid
		}
		return c.seal(ctx, &export, b, encrypt, op)
	}, nil
}

func newOperation() string {
	var nonce [16]byte
	rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

// Reissue takes the next protected manifest entry and a verified source
// record. It never regenerates the Git pack. The controller must retain
// the encrypted originals and check the complete ordered manifest and
// both checkpoints independently before any cutover.
func (c Codec) Reissue(ctx context.Context, v *Verified, expected Range, binding Binding, encrypt Encrypt) (*Sealed, error) {
	if v == nil || v.cipherBytes == 0 || v.span != expected || binding.Channel == v.source.Channel ||
		binding.Policy == v.source.Policy || binding.Writer == v.source.Writer {
		return nil, ErrInvalid
	}
	return c.seal(ctx, v, binding, encrypt, "")
}

func (c Codec) seal(ctx context.Context, v *Verified, binding Binding, encrypt Encrypt, operation string) (*Sealed, error) {
	if !c.Limits.valid() || encrypt == nil {
		return nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	if !binding.valid() || len(v.objects) == 0 {
		return nil, ErrInvalid
	}
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	if _, err := v.span.pack(v.raw); err != nil {
		return nil, err
	}
	if operation == "" {
		operation = newOperation()
	}
	p := Opened{binding: binding, operation: operation, span: v.span}
	if v.operations[p.operation] {
		return nil, ErrInvalid
	}
	header := p.header()
	n := int64(len(header)) + v.span.Length
	if len(header) > maxHeader || n > c.Limits.PackageBytes || v.cipherBytes > c.Limits.PackageBytes {
		return nil, ErrLimit
	}
	in := io.MultiReader(strings.NewReader(header), bytes.NewReader(v.raw))
	cipher, err := transform(ctx, encrypt, in, n, c.Limits.PackageBytes)
	if err != nil {
		return nil, err
	}
	size := int64(len(cipher))
	if size <= n || v.cipherBytes != 0 && size != v.cipherBytes {
		return nil, ErrInvalid
	}
	var parts []Part
	for len(cipher) > 0 {
		end := min(len(cipher), partBytes)
		data := cipher[:end:end]
		parts = append(parts, Part{Path: partPath(len(parts)), Length: int64(end), Digest: digest(data), Data: data})
		cipher = cipher[end:]
	}
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	return &Sealed{Parts: parts, operation: p.operation}, nil
}
