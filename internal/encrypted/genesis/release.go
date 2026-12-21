//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package genesis

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"slices"
	"sync/atomic"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Release is a separate, one-attempt mandate. Confirm must authenticate
// independent evidence for Attempt and the exact durable pending A1, recheck
// the private approval and source, and authorize preparation under Scope.
// The two providers must separately authorize their exact record bytes.
type Release struct {
	Attempt, Scope       string
	Expires              int64
	Confirm              func(context.Context, clonejournal.Creation) (clonejournal.Comparison, error)
	SignPolicy, SignData wire.RecordSigner
}

// Pair retains P1 and D1 together until an explicit, journaled handoff.
type Pair struct{ state *delivery }

type delivery struct {
	used     atomic.Bool
	clock    window
	built    int64
	observed int64
	creation clonejournal.Creation
	release  clonejournal.Release
	pair     [2]outergit.Envelope
}

func (Release) Format(f fmt.State, _ rune) { io.WriteString(f, "[private genesis mandate]") }
func (Pair) Format(f fmt.State, _ rune)    { io.WriteString(f, "[private genesis pair]") }

// Metadata returns the exact private intent except for Instruction. The
// host authenticates the verification instruction covering this pair and
// fills its digest before calling the journal's PrepareRelease.
func (p *Pair) Metadata() clonejournal.Release {
	if p == nil || p.state == nil {
		return clonejournal.Release{}
	}
	return p.state.release
}

func (s *staging) sign(ctx context.Context, r wire.Record, payloads map[string][]byte, key ed25519.PublicKey, signer wire.RecordSigner) (outergit.Entry, string, error) {
	// Check trusted time again after point validation, at the actual call
	// to the signing capability. No provider diagnostics cross this boundary.
	var gate error
	raw, sig, err := s.profile.Sign(ctx, r, key, func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		if gate = s.clock.check(ctx); gate != nil {
			return nil, gate
		}
		return signer(ctx, kind, raw)
	})
	if gate != nil {
		return outergit.Entry{}, "", gate
	}
	if err != nil {
		return outergit.Entry{}, "", failure(ctx, err)
	}
	if err := s.clock.check(ctx); err != nil {
		return outergit.Entry{}, "", err
	}
	env := outergit.Envelope{Kind: outergit.Kind(r.Kind), Record: raw, Signature: sig, Payloads: payloads}
	oid, err := outergit.CommitID(gitraw.ObjectFormat(s.pin.Outer), r.Parent, env)
	if err != nil {
		return outergit.Entry{}, "", failure(ctx, err)
	}
	id, err := wire.RecordID(raw, sig)
	if err != nil {
		return outergit.Entry{}, "", failure(ctx, err)
	}
	return outergit.Entry{ID: oid, Parent: r.Parent, Envelope: env}, id, nil
}

func matches(proof clonejournal.Comparison, a evidence.Checkpoint, attempt string, earliest, now int64) bool {
	return proof.Attempt == attempt && proof.Head == a && identifier(proof.Digest, 64) &&
		proof.Observed >= earliest && proof.Observed <= now && now < proof.Expires
}

// Prepare consumes the single preparation attempt even on denial or error.
// P1 and D1 are signed only after confirmation, then reverified as a unit.
func (p *Pending) Prepare(ctx context.Context, r Release) (*Pair, error) {
	if p == nil || p.stage == nil {
		return nil, ErrCapability
	}
	s := p.stage
	if !s.used.CompareAndSwap(false, true) {
		return nil, ErrSpent
	}
	defer func() { s.access, s.keys, s.seal = nil, nil, nil }()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.Confirm == nil || r.SignPolicy == nil || r.SignData == nil {
		return nil, ErrCapability
	}
	if !identifier(r.Attempt, 32) || r.Attempt == s.creation.Attempt || !identifier(r.Scope, 64) {
		return nil, ErrInvalid
	}
	built := s.clock.floor
	s.clock.until = min(s.clock.until, r.Expires)
	if err := s.clock.check(ctx); err != nil {
		return nil, err
	}
	a := s.creation.Authorization
	proof, err := r.Confirm(ctx, cloneCreation(s.creation))
	if clockErr := s.clock.check(ctx); clockErr != nil {
		return nil, clockErr
	}
	if err != nil || !matches(proof, a, r.Attempt, built, s.clock.floor) {
		return nil, ErrDenied
	}
	s.clock.until = min(s.clock.until, proof.Expires)
	target, err := wire.PolicyTarget(s.access, s.keys)
	if err != nil || target != a.Target || digest([]byte(s.epoch)) != s.creation.EpochFingerprint {
		return nil, ErrInvalid
	}
	policy := wire.Record{
		Binding: s.pin, Kind: wire.Policy, Sequence: 2, Revision: 1, Epoch: 1, Parent: a.Commit, Previous: a.Record,
		Files: []wire.File{
			{Path: "access.age", Size: int64(len(s.access)), SHA256: digest(s.access)},
			{Path: "keys.age", Size: int64(len(s.keys)), SHA256: digest(s.keys)},
		},
	}
	files := map[string][]byte{"access.age": s.access, "keys.age": s.keys}
	p1, policyID, err := s.sign(ctx, policy, files, s.admin, r.SignPolicy)
	if err != nil {
		return nil, err
	}
	d1, dataID, err := s.data(ctx, p1.ID, policyID, r.SignData)
	if err != nil {
		return nil, err
	}
	authorities, err := s.profile.VerifyAdmin(ctx, s.pin, s.limits, []outergit.Entry{s.authorization, p1, d1})
	if err != nil {
		return nil, failure(ctx, err)
	}
	signed, err := authorities.VerifyWriters(ctx, map[string][]wire.Writer{policyID: s.roster})
	if err != nil {
		return nil, failure(ctx, err)
	}
	head := signed.Head()
	fp, ok := signed.WriterFingerprint(dataID)
	if !ok || fp != digest(s.writer) || head.OID != d1.ID || head.ID != dataID || head.PolicyID != policyID {
		return nil, ErrInvalid
	}
	if err := s.clock.check(ctx); err != nil {
		return nil, err
	}
	intent := clonejournal.Release{
		Attempt: r.Attempt, Scope: r.Scope, Expires: r.Expires, PolicyExpires: s.policyExpires,
		PolicyCommit: p1.ID,
		Result: evidence.Checkpoint{
			Binding: a.Binding, Sequence: head.Sequence, Revision: head.Revision, Epoch: head.Epoch,
			Commit: head.OID, Record: head.ID, Policy: head.PolicyID, Tip: s.creation.Tip,
		},
	}
	return &Pair{state: &delivery{
		clock: s.clock, built: built, observed: proof.Observed, creation: s.creation, release: intent,
		pair: [2]outergit.Envelope{p1.Envelope, d1.Envelope},
	}}, nil
}

func (s *staging) data(ctx context.Context, parent, policyID string, sign wire.RecordSigner) (outergit.Entry, string, error) {
	b := bundle.Binding{Channel: s.pin.Channel, Policy: policyID, Writer: digest(s.writer)}
	var providerErr error
	sealed, err := s.seal(ctx, b, func(ctx context.Context, in io.Reader, out io.Writer) error {
		cipher, err := s.age.Encrypt(ctx, ageprovider.Data, []string{s.epoch}, io.NopCloser(in))
		if err != nil {
			providerErr = err
			return err
		}
		defer clear(cipher)
		_, err = out.Write(cipher)
		return err
	})
	if providerErr != nil {
		return outergit.Entry{}, "", failure(ctx, providerErr)
	}
	if err != nil {
		return outergit.Entry{}, "", failure(ctx, err)
	}
	if sealed.OperationID() != s.creation.Operation {
		return outergit.Entry{}, "", ErrInvalid
	}
	r := wire.Record{
		Binding: s.pin, Kind: wire.Data, Sequence: 3, Revision: 1, Epoch: 1,
		Parent: parent, Previous: policyID, Policy: policyID,
	}
	files := make(map[string][]byte, len(sealed.Parts))
	for _, part := range sealed.Parts {
		if ctx.Err() != nil || int64(len(part.Data)) != part.Length || digest(part.Data) != part.Digest {
			return outergit.Entry{}, "", failure(ctx, nil)
		}
		r.Files = append(r.Files, wire.File{Path: part.Path, Size: part.Length, SHA256: part.Digest})
		files[part.Path] = part.Data
	}
	return s.sign(ctx, r, files, s.writer, sign)
}

// Deliver consumes the only handoff, including on failure. The controller
// must recheck authority and the exact completed instruction and return the
// successful Expose state. Only the two envelopes together can leave custody.
func (p *Pair) Deliver(ctx context.Context, authorize func(context.Context, clonejournal.Creation, clonejournal.Release) (clonejournal.State, error)) ([2]outergit.Envelope, error) {
	var empty [2]outergit.Envelope
	if p == nil || p.state == nil {
		return empty, ErrCapability
	}
	d := p.state
	if !d.used.CompareAndSwap(false, true) {
		return empty, ErrSpent
	}
	defer func() { d.pair = empty }()
	if authorize == nil {
		return empty, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	prepared := d.clock.floor
	if err := d.clock.check(ctx); err != nil {
		return empty, err
	}
	state, err := authorize(ctx, cloneCreation(d.creation), d.release)
	if clockErr := d.clock.check(ctx); clockErr != nil {
		return empty, clockErr
	}
	if err != nil || !d.exposed(state, prepared) {
		return empty, ErrDenied
	}
	return d.pair, nil
}

func (d *delivery) exposed(s clonejournal.State, prepared int64) bool {
	c, want := s.Creation, d.creation
	if c.Attempt != want.Attempt || c.Operation != want.Operation || c.Scope != want.Scope ||
		c.Authorization != want.Authorization || c.Tip != want.Tip || c.EpochFingerprint != want.EpochFingerprint ||
		c.Expires != want.Expires || !slices.Equal(c.Recipients, want.Recipients) {
		return false
	}
	r := d.release
	r.Instruction = s.Release.Instruction
	a := c.Authorization
	hold := wire.Restriction{Kind: wire.Authorize, Sequence: 1, OID: a.Commit, ID: a.Record, Target: a.Target, Deadline: a.Deadline}
	return identifier(r.Instruction, 64) && r == s.Release && s.Generation > 0 &&
		!s.Receiving && !s.RefreshRequired && s.Conflict == (wire.Restriction{}) &&
		len(s.Holds) == 1 && s.Holds[0] == hold && s.Receipt == "" && s.Observed == (clonejournal.Observation{}) &&
		s.AuthorizedAt >= d.built && s.AuthorizedAt <= d.observed &&
		s.ExposedAt >= prepared && s.ExposedAt <= s.TimeFloor && s.TimeFloor <= d.clock.floor &&
		s.Exposure.Observed <= s.ExposedAt && matches(s.Exposure, a, r.Attempt, d.observed, d.clock.floor)
}
