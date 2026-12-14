//go:build darwin && arm64 && !ios && ed25519lab

// Package cloneflow exercises the local, synthetic E4 receiver. It exposes
// no command, network access, key storage, or authority to publish. The host
// supplies the trusted private binding and owns the exclusive operation lock.
package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

var (
	ErrTrust   = errors.New("cloneflow: unverified host binding")
	ErrAudit   = errors.New("cloneflow: incomplete protected audit")
	ErrChanged = errors.New("cloneflow: checkpoint changed")
	// Private distinction during verification only. The transport boundary
	// still collapses a failed audit to an opaque failure.
	errInnerHistory = errors.New("cloneflow: invalid authenticated inner lineage")
)

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Config comes from the test controller. Neither a Git advertisement nor
// a remote blob may populate it. The lab pins one private bare directory.
type Config struct {
	Binding                      evidence.Binding
	Root                         ed25519.PublicKey
	Bare                         string
	Identity                     localbare.Identity
	AgeDir, PointHelper, Scratch string
	PointPin                     [32]byte
}

func (Config) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "[private E4 binding]") }
func (Config) MarshalJSON() ([]byte, error) { return nil, ErrTrust }

// Reader is specific to one binding. Each call observes a new private
// transport. No cached source object or inner checkout participates.
type Reader struct {
	binding  evidence.Binding
	dst      outergit.Binding
	bare     string
	identity localbare.Identity
	age      *ageprovider.Provider
	profile  labsign.Profile
	admin    string
	data     bundle.Codec
}

func (Reader) MarshalJSON() ([]byte, error) { return nil, ErrTrust }
func (Reader) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "[private E4 reader]") }

func Open(ctx context.Context, c Config) (*Reader, error) {
	if len(c.Root) != ed25519.PublicKeySize || hash(c.Root) != c.Binding.Root || c.Binding.Destination != hash([]byte(c.Bare)) {
		return nil, ErrTrust
	}
	if _, err := gitraw.ParseObjectFormat(c.Binding.Inner); err != nil {
		return nil, ErrTrust
	}
	outer, err := gitraw.ParseObjectFormat(c.Binding.Outer)
	if err != nil {
		return nil, ErrTrust
	}
	dst := outergit.Binding{Format: outer, Ref: c.Binding.Ref, Destination: sha256.Sum256([]byte(c.Bare))}
	if _, err := localbare.Open(ctx, c.Bare, dst, c.Identity); err != nil {
		return nil, ErrTrust
	}
	profile, err := labsign.NewNative(ctx, c.Root, c.PointHelper, c.PointPin, 3*time.Second)
	if err != nil {
		return nil, ErrTrust
	}
	age, err := ageprovider.Open(ctx, c.AgeDir)
	if err != nil {
		return nil, ErrTrust
	}
	return &Reader{c.Binding, dst, c.Bare, c.Identity, age, profile, hex.EncodeToString(c.Root),
		bundle.Codec{Scratch: c.Scratch, Limits: bundle.SyntheticLimits()}}, nil
}

func (r *Reader) wirePin() wire.Binding {
	return wire.Binding{Channel: r.binding.Channel, Ref: r.binding.Ref, Outer: r.binding.Outer}
}

func limits() wire.Limits { return wire.Limits{Records: 512, Bytes: 96 << 20} }

// Material is borrowed for one receive. Supplying an explicitly empty
// retired-key log is an assertion by the host. A missing log fails closed.
type Material struct {
	Identity []byte
	Grant    evidence.Grant
	Retired  []access.Retirement
}

func (Material) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "[private E4 opener]") }
func (Material) MarshalJSON() ([]byte, error) { return nil, ErrTrust }

// Result is released only after the stable remote read and durable receipt.
// Checkout authority and final installation remain separate.
type Result struct {
	Checkpoint evidence.Checkpoint
	Data       *bundle.Verified
	Digest     string
	Expires    int64
}

func (Result) MarshalJSON() ([]byte, error) { return nil, ErrTrust }
func (Result) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "[private E4 result]") }

// These private projections are produced by the same verification pass
// that authenticates the data. A position alone grants no permission.
type linePosition struct {
	head              evidence.Checkpoint
	operation, writer string
	span              bundle.Range
}

type auditTrail struct {
	epochKey, activeWriter string
	positions              []linePosition
	entries                []outergit.Entry
}

func (auditTrail) Format(s fmt.State, _ rune) { fmt.Fprint(s, "[private audit trail]") }

type verifiedLine struct {
	result Result
	floor  evidence.Checkpoint
	trail  *auditTrail
}

// audit replays the full verification order. It never advances a host floor.
func (r *Reader) audit(ctx context.Context, line []outergit.Entry, floor wire.RestrictiveFloor, m Material, now int64) (verifiedLine, error) {
	var zero verifiedLine
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
	if err != nil || len(line) == 0 {
		return zero, ErrAudit
	}
	records := make([]wire.Record, len(line))
	ids := make([]string, len(line))
	var policies []access.Policy
	pos := map[string]int{}
	for i, e := range line {
		rec, err := wire.ParseRecord(e.Record)
		if err != nil {
			return zero, ErrAudit
		}
		id, err := wire.RecordID(e.Record, e.Signature)
		if err != nil {
			return zero, ErrAudit
		}
		records[i], ids[i] = rec, id
		if rec.Kind != wire.Policy {
			continue
		}
		kc, err := ageprovider.StanzaCount(e.Payloads["keys.age"])
		if err != nil {
			return zero, ErrAudit
		}
		ac, err := ageprovider.StanzaCount(e.Payloads["access.age"])
		if err != nil || ac != 1 {
			return zero, ErrAudit
		}
		pos[id] = i
		policies = append(policies, access.Policy{
			Scope: access.Scope{Channel: rec.Channel, Revision: rec.Revision, Epoch: rec.Epoch},
			ID:    id, KeyStanzas: kc, AccessStanzas: ac,
			Superseded: i >= 2 && records[i-2].Kind == wire.Authorize,
		})
	}
	if len(line) == 1 {
		a := records[0]
		pending := evidence.Checkpoint{Binding: r.binding, Sequence: 1, Commit: line[0].ID, Record: ids[0], Target: a.Target, Deadline: a.Deadline}
		if !floor.Creation || now <= 0 || now >= a.Deadline {
			return zero, ErrAudit
		}
		return verifiedLine{result: Result{Checkpoint: pending}}, nil
	}
	pending := records[len(records)-1].Kind == wire.Authorize
	if len(policies) == 0 || m.Retired == nil || now <= 0 {
		return zero, ErrAudit
	}
	opener, err := r.age.Recipient(ctx, m.Identity)
	if err != nil || m.Grant.Recipient != hash([]byte(opener)) {
		return zero, ErrTrust
	}
	last := policies[len(policies)-1]
	codec, err := r.profile.Codec(r.age)
	if err != nil {
		return zero, ErrTrust
	}
	raw, err := r.age.Decrypt(ctx, ageprovider.Keyring, last.KeyStanzas, m.Identity,
		io.NopCloser(bytes.NewReader(line[pos[last.ID]].Payloads["keys.age"])))
	if err != nil {
		return zero, ErrAudit
	}
	ring, err := codec.ParseRing(ctx, last.Scope, raw)
	clear(raw)
	if err != nil {
		return zero, ErrAudit
	}
	defer ring.Destroy()
	trust := access.Trust{Channel: r.binding.Channel, Administrator: r.admin, Retired: m.Retired}
	var expires int64
	trail := &auditTrail{positions: make([]linePosition, len(line))}
	history, err := codec.Audit(ctx, trust, ring, policies, access.View{Recipient: opener, Now: now}, func(ctx context.Context, p access.Policy, key []byte) ([]byte, error) {
		raw, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, key, io.NopCloser(bytes.NewReader(line[pos[p.ID]].Payloads["access.age"])))
		if err != nil {
			return nil, ErrAudit
		}
		if p.ID == last.ID || p.ID == floor.PolicyID {
			directory, err := codec.ParseDirectory(ctx, p.Scope, raw)
			if err != nil {
				clear(raw)
				return nil, ErrAudit
			}
			match := false
			for _, member := range directory.Members {
				if member.Recipient == opener && string(member.Role) == m.Grant.Access {
					match = true
				}
			}
			if !match {
				clear(raw)
				return nil, ErrTrust
			}
			if p.ID == last.ID {
				expires = directory.Expires
				trail.epochKey = hash([]byte(directory.Recipient))
			}
		}
		return raw, nil
	})
	if err != nil || expires <= now {
		return zero, ErrAudit
	}
	writers := make(map[string][]wire.Writer, len(policies))
	for id, keys := range history.WritersByPolicy() {
		writers[id] = make([]wire.Writer, len(keys))
		for j, w := range keys {
			writers[id][j] = wire.Writer{Member: w.Member, Key: w.Key}
			if id == last.ID && w.Member == m.Grant.Recipient {
				trail.activeWriter = hash(w.Key)
			}
		}
	}
	signed, err := admin.VerifyWriters(ctx, writers)
	if err != nil || signed.Head().Frozen != pending {
		return zero, ErrAudit
	}
	var v verifiedLine
	var previous *bundle.Verified
	var policy, tip string
	sum := sha256.New()
	fmt.Fprintln(sum, "engram-e4-private-audit", r.binding.Channel, r.binding.Destination)
	for i, rec := range records {
		if rec.Kind == wire.Policy {
			policy = ids[i]
		}
		if rec.Kind == wire.Data {
			fp, ok := signed.WriterFingerprint(ids[i])
			if !ok || rec.Policy != policy {
				return zero, ErrAudit
			}
			data := access.VerifiedData{Scope: access.Scope{Channel: rec.Channel, Revision: rec.Revision, Epoch: rec.Epoch}, PolicyID: policy, RecordID: ids[i], WriterFingerprint: fp}
			lookup := func(_ context.Context, id string) (access.VerifiedData, error) {
				if id != data.RecordID {
					return access.VerifiedData{}, ErrTrust
				}
				return data, nil
			}
			var invalidHistory bool
			err = history.OpenData(ctx, ring, ids[i], lookup, func(ctx context.Context, d access.VerifiedData, key []byte) error {
				parts := make([]bundle.Part, len(rec.Files))
				for j, f := range rec.Files {
					parts[j] = bundle.Part{Path: f.Path, Length: f.Size, Digest: f.SHA256, Data: line[i].Payloads[f.Path]}
				}
				binding := bundle.Binding{Channel: d.Channel, Policy: d.PolicyID, Writer: d.WriterFingerprint}
				opened, err := r.data.Open(ctx, binding, parts, func(ctx context.Context, in io.Reader, out io.Writer) error {
					plain, err := r.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
					if err != nil {
						return ErrAudit
					}
					defer clear(plain)
					_, err = out.Write(plain)
					return err
				})
				if err != nil {
					return ErrAudit
				}
				verified, err := r.data.Verify(ctx, opened, previous, nil)
				invalidHistory = errors.Is(err, bundle.ErrHistory)
				if err != nil || string(verified.Range().Format()) != r.binding.Inner {
					return ErrAudit
				}
				previous = verified
				span := verified.Range()
				trail.positions[i] = linePosition{operation: verified.OperationID(), writer: d.WriterFingerprint, span: span}
				tip = span.Tip.String()
				fmt.Fprintln(sum, ids[i], verified.OperationID(), span.Base.String(), tip, span.Digest, span.Length)
				return nil
			})
			if invalidHistory {
				return zero, errInnerHistory
			}
			if err != nil {
				return zero, ErrAudit
			}
		}
		cp := evidence.Checkpoint{Binding: r.binding, Sequence: rec.Sequence, Commit: line[i].ID, Record: ids[i], Policy: policy, Revision: rec.Revision, Epoch: rec.Epoch, Tip: tip, Target: rec.Target, Deadline: rec.Deadline}
		trail.positions[i].head = cp
		if rec.Sequence == floor.Sequence {
			v.floor = cp
		}
		v.result.Checkpoint = cp
	}
	if previous == nil || v.result.Checkpoint.Sequence < floor.Sequence {
		return zero, ErrAudit
	}
	fmt.Fprintln(sum, v.result.Checkpoint.Record, policy)
	// A later A blocks the release of plaintext, but only after every
	// prior policy, writer, ciphertext and inner transition has been checked.
	if !pending {
		v.result.Data = previous
		v.trail = trail
	}
	v.result.Expires = expires
	v.result.Digest = hex.EncodeToString(sum.Sum(nil))
	return v, nil
}
