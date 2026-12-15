//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package genesis constructs the two private creation attempts for the
// synthetic E4 lab. It has no transport, journal I/O or activation path.
package genesis

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Error deliberately excludes provider, clock and controller diagnostics.
type Error string

func (e Error) Error() string { return "genesis: " + string(e) }

const (
	ErrCapability Error = "missing or failed capability"
	ErrInvalid    Error = "invalid creation context"
	ErrLimit      Error = "budget exhausted"
	ErrTime       Error = "unreliable time or expired authority"
	ErrDenied     Error = "authorization denied"
	ErrSpent      Error = "attempt already consumed"
	ErrCanceled   Error = "operation canceled"
)

const timeout = 2 * time.Minute

// Input is a trusted controller decision for one audited full export.
// Binding includes the private endpoint commitment and independent root pin.
// Epoch is the approved public age recipient. Times are trusted Unix seconds.
// SignAuthorization must authorize the exact A1 before signing it.
type Input struct {
	Binding               evidence.Binding
	Profile               labsign.Profile
	Age                   *ageprovider.Provider
	Bundle                bundle.Codec
	Limits                wire.Limits
	Approval              *access.Approval
	Ring                  *access.Ring
	Source                *bundle.Verified
	Epoch                 string
	Administrator, Writer ed25519.PublicKey
	Attempt, Scope        string
	Deadline, Expires     int64
	Now                   func(context.Context) (int64, error)
	SignAuthorization     wire.RecordSigner
}

// Pending exposes only A1 and its private creation intent. Copies share a
// single preparation attempt. Keep the handle inside the controller.
type Pending struct{ stage *staging }

type staging struct {
	used          atomic.Bool
	clock         window
	pin           wire.Binding
	profile       labsign.Profile
	limits        wire.Limits
	age           ageprovider.Provider
	admin, writer ed25519.PublicKey
	roster        []wire.Writer
	epoch         string
	policyExpires int64
	seal          bundle.GenesisSeal
	creation      clonejournal.Creation
	authorization outergit.Entry
	access, keys  []byte
}

func (Input) Format(f fmt.State, _ rune)   { io.WriteString(f, "[private genesis input]") }
func (Pending) Format(f fmt.State, _ rune) { io.WriteString(f, "[private genesis staging]") }

// Authorization returns independent copies. Journal the exact intent before
// A1 handoff. This result grants no publication authority.
func (p *Pending) Authorization() (outergit.Envelope, clonejournal.Creation) {
	if p == nil || p.stage == nil {
		return outergit.Envelope{}, clonejournal.Creation{}
	}
	a := p.stage.authorization.Envelope
	a.Record, a.Signature = bytes.Clone(a.Record), bytes.Clone(a.Signature)
	return a, cloneCreation(p.stage.creation)
}

func cloneCreation(c clonejournal.Creation) clonejournal.Creation {
	c.Recipients = slices.Clone(c.Recipients)
	return c
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func identifier(s string, n int) bool {
	if len(s) != n || strings.Trim(s, "0") == "" {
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

// Also restrict wire refs to the private evidence adapter's ASCII subset.
func validRef(ref string) bool {
	if len(ref) > wire.MaxRefBytes || !strings.HasPrefix(ref, "refs/heads/") || strings.Contains(ref, "..") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
		for _, b := range part {
			if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_' || b == '.') {
				return false
			}
		}
	}
	return true
}

func failure(ctx context.Context, err error) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrLimit
	}
	switch err {
	case wire.ErrLimit, ageprovider.ErrLimit, bundle.ErrLimit, access.ErrLimit, outergit.ErrLimit:
		return ErrLimit
	case wire.ErrCapability, ageprovider.ErrCapability, ageprovider.ErrCanceled, bundle.ErrCapability, access.ErrUnavailable:
		return ErrCapability
	case wire.ErrSignature, wire.ErrRole, access.ErrReview:
		return ErrDenied
	}
	return ErrInvalid
}

type window struct {
	now          func(context.Context) (int64, error)
	floor, until int64
}

func (w *window) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	now, err := w.now(ctx)
	if ctx.Err() != nil {
		return failure(ctx, nil)
	}
	if err != nil || now <= 0 || now < w.floor || now >= w.until {
		return ErrTime
	}
	w.floor = now
	return nil
}

// Build consumes Approval.Stage once. It reserves D1, checks the staged
// policy and signs only A1. No signing handle or plaintext ring is retained.
func Build(ctx context.Context, in Input) (*Pending, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil, failure(ctx, nil)
	}
	if in.Now == nil || in.Age == nil || in.Approval == nil || in.Ring == nil ||
		in.Source == nil || in.SignAuthorization == nil {
		return nil, ErrCapability
	}
	b := in.Binding
	if len(in.Administrator) != ed25519.PublicKeySize || len(in.Writer) != ed25519.PublicKeySize ||
		bytes.Equal(in.Administrator, in.Writer) || b.Root != digest(in.Administrator) ||
		!identifier(b.Channel, 32) || !identifier(b.Destination, 64) || !validRef(b.Ref) ||
		gitraw.ObjectFormat(b.Outer).RawWidth() == 0 || !identifier(in.Attempt, 32) || !identifier(in.Scope, 64) {
		return nil, ErrInvalid
	}
	s := &staging{
		clock:   window{now: in.Now, until: min(in.Deadline, in.Expires)},
		pin:     wire.Binding{Channel: b.Channel, Ref: b.Ref, Outer: b.Outer},
		profile: in.Profile, limits: in.Limits, age: *in.Age,
		admin: bytes.Clone(in.Administrator), writer: bytes.Clone(in.Writer), epoch: in.Epoch,
	}
	codec, err := s.profile.Codec(epochProvider{&s.age, in.Epoch})
	if err != nil {
		return nil, ErrCapability
	}
	span := in.Source.Range()
	if !span.Tip.Valid() || span.Base.Valid() || string(span.Format()) != b.Inner || in.Source.OperationID() != "" {
		return nil, ErrInvalid
	}
	// Conservative preflight for the lab's 64 MiB ceiling. Allow a 4 KiB
	// header, 2 KiB single-stanza framing and up to 1024 age chunk tags.
	const overhead = 24 << 10
	size := span.Length + overhead
	// At most two file lines per record at this ceiling. Reserve 2 KiB
	// for fixed fields, file lines and signature plus the hex-encoded ref.
	lineSize := size + 3*int64(2048+2*len(b.Ref))
	if size > min(in.Bundle.Limits.PackageBytes, 64<<20) || in.Limits.Records < 3 || lineSize > in.Limits.Bytes {
		return nil, ErrLimit
	}
	op, seal, err := in.Bundle.ReserveGenesis(ctx, in.Source)
	if err != nil {
		return nil, failure(ctx, err)
	}
	if !identifier(op, 32) {
		return nil, ErrCapability
	}
	s.seal = seal
	s.creation = clonejournal.Creation{
		Attempt: in.Attempt, Scope: in.Scope, Expires: in.Expires, Operation: op,
		Tip: span.Tip.String(), Authorization: evidence.Checkpoint{Binding: b, Sequence: 1, Deadline: in.Deadline},
	}
	if err := s.clock.check(ctx); err != nil {
		return nil, err
	}
	// Stage redacts callback errors. Preserve only our own closed category.
	var result error
	err = in.Approval.Stage(ctx, in.Ring, func(ctx context.Context, epoch string, directory []byte, recipients []string, ring []byte) error {
		result = s.controls(ctx, codec, epoch, directory, recipients, ring)
		return result
	})
	if result != nil {
		return nil, result
	}
	if err != nil {
		return nil, failure(ctx, err)
	}
	if lineSize+int64(len(s.access)+len(s.keys)) > s.limits.Bytes {
		return nil, ErrLimit
	}
	a := &s.creation.Authorization
	a.Target, err = wire.PolicyTarget(s.access, s.keys)
	if err != nil {
		return nil, failure(ctx, err)
	}
	r := wire.Record{Binding: s.pin, Sequence: 1, Kind: wire.Authorize, Target: a.Target, Deadline: a.Deadline}
	s.authorization, a.Record, err = s.sign(ctx, r, nil, s.admin, in.SignAuthorization)
	if err != nil {
		return nil, err
	}
	a.Commit = s.authorization.ID
	if _, err := s.profile.VerifyAdmin(ctx, s.pin, s.limits, []outergit.Entry{s.authorization}); err != nil {
		return nil, failure(ctx, err)
	}
	if err := s.clock.check(ctx); err != nil {
		return nil, err
	}
	return &Pending{stage: s}, nil
}

// Re-derive K[1] with the real provider while access parses the staged
// plaintext. Even an incoming Ring with an inconsistent manifest fails.
type epochProvider struct {
	*ageprovider.Provider
	want string
}

func (p epochProvider) Recipient(ctx context.Context, secret []byte) (string, error) {
	got, err := p.Provider.Recipient(ctx, secret)
	if err != nil || got != p.want {
		return "", access.ErrKey
	}
	return got, nil
}

func (s *staging) controls(ctx context.Context, codec access.Codec, epoch string, directory []byte, recipients []string, ring []byte) error {
	scope := access.Scope{Channel: s.pin.Channel, Revision: 1, Epoch: 1}
	if epoch != s.epoch {
		return ErrInvalid
	}
	d, err := codec.ParseDirectory(ctx, scope, directory)
	if err != nil {
		return failure(ctx, err)
	}
	if d.Recipient != epoch || len(recipients) != len(d.Members)+1 || recipients[len(d.Members)] != d.Recovery {
		return ErrInvalid
	}
	s.policyExpires = d.Expires
	s.clock.until = min(s.clock.until, d.Expires)
	if err := s.clock.check(ctx); err != nil {
		return err
	}
	s.creation.EpochFingerprint = digest([]byte(epoch))
	found := false
	for i, m := range d.Members {
		if recipients[i] != m.Recipient {
			return ErrInvalid
		}
		if m.Role == access.Writer {
			key, err := hex.DecodeString(m.WriterKey)
			if err != nil || bytes.Equal(key, s.admin) {
				return ErrInvalid
			}
			found = found || bytes.Equal(key, s.writer)
			s.roster = append(s.roster, wire.Writer{Member: digest([]byte(m.Recipient)), Key: key})
		}
	}
	if !found {
		return ErrDenied
	}
	for _, recipient := range recipients {
		s.creation.Recipients = append(s.creation.Recipients, digest([]byte(recipient)))
	}
	slices.Sort(s.creation.Recipients)
	checked, err := codec.ParseRing(ctx, scope, ring)
	if err != nil {
		return failure(ctx, err)
	}
	checked.Destroy()
	s.access, err = s.age.Encrypt(ctx, ageprovider.SingleControl, []string{epoch}, io.NopCloser(bytes.NewReader(directory)))
	if err != nil {
		return failure(ctx, err)
	}
	s.keys, err = s.age.Encrypt(ctx, ageprovider.Keyring, recipients, io.NopCloser(bytes.NewReader(ring)))
	if err != nil {
		return failure(ctx, err)
	}
	return nil
}
