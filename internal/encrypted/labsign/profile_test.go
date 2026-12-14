package labsign

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestMissingProviderAndCancellation(t *testing.T) {
	ctx, s := t.Context(), fixture()
	for _, provider := range []func(context.Context) wire.PointValidator{
		nil,
		func(context.Context) wire.PointValidator { return nil },
		func(context.Context) wire.PointValidator {
			return func(point) error { return errors.New("private") }
		},
	} {
		if _, err := newProfile(ctx, pub(1), provider); err != wire.ErrCapability {
			t.Fatal("unavailable provider")
		}
	}
	if _, err := newProfile(ctx, pub(4), s.provider); err != wire.ErrKey {
		t.Fatal("untrusted root")
	}
	var zero Profile
	if _, err := zero.Codec(symbols{}); err != access.ErrUnavailable {
		t.Fatal("uninitialized codec")
	}
	if _, err := zero.NewReceiver(ctx, binding, budget, s.floor()); err != wire.ErrCapability {
		t.Fatal("uninitialized receiver")
	}
	if h, err := zero.VerifyAdmin(ctx, binding, budget, s.line); h != nil || err != wire.ErrCapability {
		t.Fatal("uninitialized verification")
	}
	r := require(wire.ParseRecord(s.line[0].Record))
	noSign := func(context.Context, string, []byte) ([]byte, error) {
		t.Fatal("unexpected signing request")
		return nil, nil
	}
	p := s.profile(t)
	for _, tc := range []struct {
		profile Profile
		key     ed25519.PublicKey
		want    error
	}{
		{zero, pub(1), wire.ErrCapability},
		{p, pub(2), wire.ErrRole},
		{p, nil, wire.ErrKey},
	} {
		if raw, sig, err := tc.profile.Sign(ctx, r, tc.key, noSign); raw != nil || sig != nil || err != tc.want {
			t.Fatal("invalid signing key or provider")
		}
	}
	s.points[point(pub(1))] = wire.ErrCapability
	if raw, sig, err := p.Sign(ctx, r, pub(1), noSign); raw != nil || sig != nil || err != wire.ErrCapability {
		t.Fatal("previous key admission bypassed unavailable provider")
	}
	s.points[point(pub(1))] = nil
	s.points[point(s.line[0].Signature)] = errors.New("private provider failure")
	if raw, sig, err := p.Sign(ctx, r, pub(1), func(context.Context, string, []byte) ([]byte, error) {
		return s.line[0].Signature, nil
	}); raw != nil || sig != nil || err != wire.ErrCapability {
		t.Fatal("R provider failure released bytes or diagnostics")
	}
	s.points[point(s.line[0].Signature)] = nil
	v := require(p.NewReceiver(ctx, binding, budget, s.floor()))
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if h, err := v.Step(stopped, s.line[0]); h != nil || err != context.Canceled || v.Finish() != err {
		t.Fatal("continued canceled stream")
	}
	if h, err := p.VerifyAdmin(stopped, binding, budget, s.line); h != nil || err != context.Canceled {
		t.Fatal("verified canceled history")
	}
	during, stop := context.WithCancel(ctx)
	defer stop()
	p.provider = func(ctx context.Context) wire.PointValidator {
		return func(k point) error {
			if k == point(s.line[0].Signature) {
				stop()
			}
			return s.provider(ctx)(k)
		}
	}
	if raw, sig, err := p.Sign(during, r, pub(1), func(context.Context, string, []byte) ([]byte, error) {
		return s.line[0].Signature, nil
	}); raw != nil || sig != nil || err != context.Canceled {
		t.Fatal("canceled R check released bytes")
	}
}

func evidenceRoundTrip(t *testing.T, p Profile) {
	t.Helper()
	ctx := t.Context()
	peer := evidence.Peer{Role: "observer", Fingerprint: digest(pub(4))}
	pins := map[evidence.Peer]ed25519.PublicKey{peer: pub(4)}
	body := []byte("synthetic private evidence")
	sig := ed25519.Sign(key(4), body)
	if err := p.VerifyEvidence(ctx, pins, peer, body, sig); err != nil {
		t.Fatal(err)
	}
	other := peer
	other.Role = "operator"
	if p.VerifyEvidence(ctx, pins, other, body, sig) != wire.ErrRole ||
		p.VerifyEvidence(ctx, pins, peer, body, sig[:63]) != wire.ErrSignature ||
		p.VerifyEvidence(ctx, pins, peer, make([]byte, 16<<10), sig) != wire.ErrLimit ||
		p.VerifyEvidence(ctx, pins, peer, body[:1], sig) != wire.ErrSignature {
		t.Fatal("evidence binding, size or equation bypass")
	}
	pins[peer] = pub(3)
	if p.VerifyEvidence(ctx, pins, peer, body, sig) != wire.ErrRole {
		t.Fatal("wrong fingerprint")
	}
}

func TestEvidence(t *testing.T) {
	s := fixture()
	p := s.profile(t)
	peer := evidence.Peer{Role: "observer", Fingerprint: digest(pub(4))}
	pins := map[evidence.Peer]ed25519.PublicKey{peer: pub(4)}
	body := []byte("synthetic private evidence")
	sig := ed25519.Sign(key(4), body)
	for _, tc := range []struct {
		k    point
		want error
	}{{point(pub(4)), wire.ErrKey}, {point(sig), wire.ErrSignature}} {
		if err := p.VerifyEvidence(t.Context(), pins, peer, body, sig); err != tc.want {
			t.Fatal("accepted excluded evidence point")
		}
		s.points[tc.k] = nil
	}
	evidenceRoundTrip(t, p)
	s.points[point(sig)] = wire.ErrCapability
	if err := p.VerifyEvidence(t.Context(), pins, peer, body, sig); err != wire.ErrCapability {
		t.Fatal("missing R capability")
	}
}

// Only symbolic recipients and an in-memory proof ledger participate.
type symbols struct{}

func (symbols) ValidateRecipient(_ context.Context, r string) error {
	switch r {
	case "member1", "recovery1", "epoch1":
		return nil
	}
	return access.ErrKey
}

func (symbols) Recipient(context.Context, []byte) (string, error) { return "", access.ErrUnavailable }

type ledger map[[32]byte][]byte

func (l ledger) Reserve(_ context.Context, _ [32]byte, _ int64, b []byte) error {
	l[sha256.Sum256(b)] = bytes.Clone(b)
	return nil
}

func (l ledger) Pending(_ context.Context, id [32]byte) ([]byte, error) {
	return bytes.Clone(l[id]), nil
}

func (l ledger) Consume(_ context.Context, ids [][32]byte) error {
	for _, id := range ids {
		if l[id] == nil {
			return access.ErrProof
		}
	}
	for _, id := range ids {
		delete(l, id)
	}
	return nil
}

func TestProofBothDirections(t *testing.T) {
	s := fixture()
	proofRoundTrip(t, s.profile(t), s)
}

func proofRoundTrip(t *testing.T, p Profile, s *story) {
	t.Helper()
	ctx := t.Context()
	c := require(p.Codec(symbols{}))
	h := require(c.Genesis(ctx, access.Trust{Channel: binding.Channel, Administrator: hex.EncodeToString(pub(1)), Retired: []access.Retirement{}}))
	writer := access.Member{Role: access.Writer, Recipient: "member1", WriterKey: hex.EncodeToString(pub(2))}
	recovery := access.Member{Role: access.Recovery, Recipient: "recovery1"}
	review := access.Review{
		Parent: access.Parent{PolicyID: "-", RecordID: "-", CommitID: "-"}, FullHistoryApproved: true, Verifier: writer.Recipient,
		Proposed: access.Directory{Scope: access.Scope{Channel: binding.Channel, Revision: 1, Epoch: 1}, Recipient: "epoch1", Expires: 200, Recovery: recovery.Recipient, Members: []access.Member{writer}},
	}
	l := make(ledger)
	for _, m := range []access.Member{recovery, writer} {
		e := access.Enrollment{Request: access.Request{Channel: binding.Channel, Member: m}, PolicyID: "-"}
		var challenge []byte
		require(c.Issue(ctx, e, 100, 150, l, func(_ context.Context, _ string, b []byte) ([]byte, error) {
			challenge = bytes.Clone(b)
			return []byte("opaque"), nil
		}))
		sign := func(_ context.Context, name string, line []byte) ([]byte, error) {
			if name != writer.WriterKey {
				t.Fatal("wrong proof signer")
			}
			return ed25519.Sign(key(2), line), nil
		}
		if s != nil && m.Role == access.Writer {
			// Approve only the exact R generated for this fresh challenge.
			line := []byte("engram-proof/v1-draft.2 " + digest(challenge) + "\n")
			r := point(ed25519.Sign(key(2), line))
			for _, tc := range []struct {
				k             point
				verdict, want error
			}{
				{point(pub(2)), wire.ErrKey, access.ErrKey},
				{point(pub(2)), wire.ErrCapability, access.ErrUnavailable},
				{r, wire.ErrKey, access.ErrProof},
				{r, wire.ErrCapability, access.ErrUnavailable},
			} {
				s.points[tc.k] = tc.verdict
				if got, err := c.Respond(ctx, e, challenge, 101, sign); got != nil || err != tc.want {
					t.Fatalf("proof signing: %v", err)
				}
				s.points[tc.k] = nil
			}
		}
		response := require(c.Respond(ctx, e, challenge, 101, sign))
		review.Evidence = append(review.Evidence, access.Evidence{Request: e.Request, OperatorVerified: true, Response: response})
	}
	response := review.Evidence[1].Response
	expectFailure := func(want error) {
		t.Helper()
		if a, err := h.Approve(ctx, review.Parent, review, 102, l); a != nil || err != want || len(l) != 2 {
			t.Fatalf("approval returned %v or spent an unchecked proof", err)
		}
	}
	if s != nil {
		r := point(response[len(response)-ed25519.SignatureSize:])
		s.points[r] = wire.ErrKey
		expectFailure(access.ErrProof)
		s.points[r] = wire.ErrCapability
		expectFailure(access.ErrUnavailable)
		s.points[r] = nil
	}
	response[len(response)-1] ^= 1
	expectFailure(access.ErrProof)
	response[len(response)-1] ^= 1
	if a := require(h.Approve(ctx, review.Parent, review, 102, l)); a == nil || len(l) != 0 {
		t.Fatal("valid proofs not consumed together")
	}
}
