package labsign

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func roundTrip(t *testing.T, s *story, p Profile) {
	t.Helper()
	ctx := t.Context()
	v := require(p.NewReceiver(ctx, binding, budget, s.floor()))
	var holds []int64
	for i, e := range s.line {
		r := require(wire.ParseRecord(e.Record))
		signer := byte(1)
		if r.Kind == wire.Data {
			signer = byte(r.Revision + 1)
		}
		raw, sig, err := p.Sign(ctx, r, pub(signer), func(_ context.Context, kind string, raw []byte) ([]byte, error) {
			if kind != r.Kind || !bytes.Equal(raw, e.Record) {
				t.Fatal("wrong signing request")
			}
			return ed25519.Sign(key(signer), raw), nil
		})
		if err != nil || !bytes.Equal(raw, e.Record) || !bytes.Equal(sig, e.Signature) {
			t.Fatalf("changed record %d: %v", i+1, err)
		}
		if h := require(v.Step(ctx, e)); h != nil {
			if h.PreventiveOnly || h.ID != s.id(i) || h.OID != e.ID {
				t.Fatal("wrong administrative evidence")
			}
			holds = append(holds, h.Sequence)
		}
	}
	if v.Finish() != nil || v.Finish() == nil || !slices.Equal(holds, []int64{4, 5}) {
		t.Fatal("wrong holds or EOF")
	}
	admin := require(p.VerifyAdmin(ctx, binding, budget, s.line))
	signed := require(admin.VerifyWriters(ctx, s.rosters))
	for i, writer := range map[int]byte{2: 2, 5: 3} {
		if fp, ok := signed.WriterFingerprint(s.id(i)); !ok || fp != digest(pub(writer)) {
			t.Fatal("wrong historical signer")
		}
	}
}

func TestRoundTripAndHistoricalWriters(t *testing.T) {
	ctx, s := t.Context(), fixture()
	p := s.profile(t)
	roundTrip(t, s, p)
	admin := require(p.VerifyAdmin(ctx, binding, budget, s.line))
	s.points[point(pub(2))] = wire.ErrKey
	if h, err := admin.VerifyWriters(ctx, s.rosters); h != nil || err != wire.ErrKey {
		t.Fatal("historical key escaped admission")
	}
	s.points[point(pub(2))] = nil
	s.rosters[s.id(1)] = s.rosters[s.id(4)]
	if h, err := admin.VerifyWriters(ctx, s.rosters); h != nil || err != wire.ErrSignature {
		t.Fatal("current writer substituted for a historical writer")
	}
	s = fixture()
	s.rosters[s.id(4)] = append(s.rosters[s.id(4)], wire.Writer{Member: digest([]byte("unused")), Key: pub(4)})
	if h, err := admin.VerifyWriters(ctx, s.rosters); h != nil || err != wire.ErrKey {
		t.Fatal("unchecked unused writer")
	}
	last := &s.line[5]
	last.Signature[63] ^= 1
	last.ID = require(outergit.CommitID(gitraw.SHA256, last.Parent, last.Envelope))
	admin = require(p.VerifyAdmin(ctx, binding, budget, s.line))
	if h, err := admin.VerifyWriters(ctx, fixture().rosters); h != nil || err != wire.ErrSignature {
		t.Fatal("point checks replaced the data equation")
	}
}

func TestRejectEveryRBeforeSigningVerificationAndHold(t *testing.T) {
	ctx := t.Context()
	for i := range 6 {
		s := fixture()
		p := s.profile(t)
		e := s.line[i]
		s.points[point(e.Signature)] = wire.ErrKey // a valid equation alone cannot pass
		r := require(wire.ParseRecord(e.Record))
		signer := byte(1)
		if r.Kind == wire.Data {
			signer = byte(r.Revision + 1)
		}
		raw, sig, err := p.Sign(ctx, r, pub(signer), func(context.Context, string, []byte) ([]byte, error) {
			return e.Signature, nil
		})
		if raw != nil || sig != nil || err != wire.ErrSignature {
			t.Fatalf("released record %d with excluded R: %v", i+1, err)
		}
		if h, err := p.VerifyAdmin(ctx, binding, budget, s.line); h != nil || err != wire.ErrSignature {
			t.Fatalf("accepted excluded R at %d: %v", i+1, err)
		}
		assertStopped(t, s, p, i, wire.ErrSignature)
	}
}

func assertStopped(t *testing.T, s *story, p Profile, at int, want error) {
	t.Helper()
	ctx := t.Context()
	v := require(p.NewReceiver(ctx, binding, budget, wire.RestrictiveFloor{Creation: true}))
	alias := *v
	var saved []int64
	for _, e := range s.line[:at] {
		h := require(v.Step(ctx, e))
		if h != nil {
			if h.PreventiveOnly != (h.Sequence > 1) || h.ID != s.id(int(h.Sequence)-1) {
				t.Fatal("unverified data granted authority or changed evidence")
			}
			saved = append(saved, h.Sequence)
		}
	}
	if h, err := v.Step(ctx, s.line[at]); h != nil || err != want {
		t.Fatalf("bad step %d returned hold=%t, err=%v, want %v", at+1, h != nil, err, want)
	}
	if h, err := alias.Step(ctx, fixture().line[at]); h != nil || err != want || v.Finish() != want {
		t.Fatal("resumed after failed conversion, provider or signature check")
	}
	// With a creation floor P1 is reported only after structural D1.
	expected := [][]int64{nil, {1}, {1}, {1, 2}, {1, 2, 4}, {1, 2, 4, 5}}
	if !slices.Equal(saved, expected[at]) {
		t.Fatalf("lost earlier evidence at %d: %v", at+1, saved)
	}
}

func TestInventoryAndLinkage(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		i    int
		edit func(*outergit.Entry)
		want error
	}{
		{"kind", 3, func(e *outergit.Entry) { e.Kind = outergit.Data }, wire.ErrFiles},
		{"hidden authorization file", 3, func(e *outergit.Entry) { e.Payloads["keys.age"] = nil }, wire.ErrFiles},
		{"extra policy file", 4, func(e *outergit.Entry) { e.Payloads["record"] = e.Record }, wire.ErrFiles},
		{"missing policy file", 4, func(e *outergit.Entry) { delete(e.Payloads, "keys.age") }, wire.ErrFiles},
		{"same count different file", 4, func(e *outergit.Entry) { e.Payloads["other"] = e.Payloads["keys.age"]; delete(e.Payloads, "keys.age") }, wire.ErrFiles},
		{"different part", 5, func(e *outergit.Entry) { e.Payloads = map[string][]byte{"parts/00000001": []byte("data2")} }, wire.ErrFiles},
		{"size", 5, func(e *outergit.Entry) { e.Payloads["parts/00000000"] = nil }, wire.ErrFiles},
		{"digest", 5, func(e *outergit.Entry) { e.Payloads["parts/00000000"][0] ^= 1 }, wire.ErrFiles},
		{"oid", 3, func(e *outergit.Entry) { e.ID = e.Parent }, wire.ErrLink},
		{"parent", 3, func(e *outergit.Entry) { e.Parent = "" }, wire.ErrLink},
		{"signature", 3, func(e *outergit.Entry) { e.Signature = e.Signature[:32] }, wire.ErrSignature},
		{"record limit", 3, func(e *outergit.Entry) { e.Record = make([]byte, wire.MaxRecordBytes+1) }, wire.ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture()
			p := s.profile(t)
			tc.edit(&s.line[tc.i])
			if c, err := Commit(ctx, s.line[tc.i]); err != tc.want || c.OID != "" || c.Record != nil || c.Signature != nil || c.Payloads != nil {
				t.Fatalf("partial conversion or wrong failure: %v", err)
			}
			// A full walk must reject the inventory before touching a provider.
			noCalls := p
			noCalls.provider = func(context.Context) wire.PointValidator { t.Fatal("provider reached"); return nil }
			if h, err := noCalls.VerifyAdmin(ctx, binding, budget, s.line); h != nil || err != tc.want {
				t.Fatalf("invalid history: %v", err)
			}
			assertStopped(t, s, p, tc.i, tc.want)
		})
	}
	e := fixture().line[1]
	c := require(Commit(ctx, e))
	for i, path := range []string{"access.age", "keys.age"} {
		if c.Payloads[i].Path != path || !bytes.Equal(require(io.ReadAll(c.Payloads[i].Body)), e.Payloads[path]) {
			t.Fatal("wrong payload projection")
		}
	}
}

func TestBudgetAndTerminalFailures(t *testing.T) {
	ctx, s := t.Context(), fixture()
	p := s.profile(t)
	var total int64
	for _, e := range s.line {
		total += int64(len(e.Record) + len(e.Signature))
		for _, b := range e.Payloads {
			total += int64(len(b))
		}
	}
	require(p.VerifyAdmin(ctx, binding, wire.Limits{Records: 6, Bytes: total}, s.line))
	for _, l := range []wire.Limits{{Records: 5, Bytes: total}, {Records: 6, Bytes: total - 1}} {
		if h, err := p.VerifyAdmin(ctx, binding, l, s.line); h != nil || err != wire.ErrLimit {
			t.Fatal("history limit")
		}
		v := require(p.NewReceiver(ctx, binding, l, s.floor()))
		for _, e := range s.line[:5] {
			require(v.Step(ctx, e))
		}
		if h, err := v.Step(ctx, s.line[5]); h != nil || err != wire.ErrLimit || v.Finish() != wire.ErrLimit {
			t.Fatal("stream limit")
		}
	}
	bad := s.floor()
	bad.ID = s.id(0)
	v := require(p.NewReceiver(ctx, binding, budget, bad))
	for _, e := range s.line[:2] {
		require(v.Step(ctx, e))
	}
	if h, err := v.Step(ctx, s.line[2]); h != nil || err != wire.ErrLink {
		t.Fatal("unbound floor")
	}
	s.points[point(s.line[4].Signature)] = errors.New("private provider failure")
	assertStopped(t, s, p, 4, wire.ErrCapability)
	s.points[point(s.line[4].Signature)] = nil
	s.line[4].Signature[63] ^= 1
	s.line[4].ID = require(outergit.CommitID(gitraw.SHA256, s.line[4].Parent, s.line[4].Envelope))
	assertStopped(t, s, p, 4, wire.ErrSignature)
	if h, err := p.VerifyAdmin(ctx, binding, budget, s.line[:5]); h != nil || err != wire.ErrSignature {
		t.Fatal("admin equation skipped")
	}
}

func TestWrongSignedLinkAndTruncatedPair(t *testing.T) {
	ctx, s := t.Context(), fixture()
	p := s.profile(t)
	v := require(p.NewReceiver(ctx, binding, budget, wire.RestrictiveFloor{Creation: true}))
	if h := require(v.Step(ctx, s.line[0])); h == nil || h.Kind != wire.Authorize {
		t.Fatal("missing pending genesis")
	}
	if h := require(v.Step(ctx, s.line[1])); h != nil || v.Finish() != wire.ErrTransition {
		t.Fatal("P1 alone became eligible")
	}
	if h, err := p.VerifyAdmin(ctx, binding, budget, s.line[:2]); h != nil || err != wire.ErrTransition {
		t.Fatal("accepted a partial P1/D1 pair")
	}

	// All Git identities and the A2 equation are valid. Only the signed
	// record link skips D1. No hold may be emitted for this authorization.
	e := &s.line[3]
	r := require(wire.ParseRecord(e.Record))
	r.Previous = s.id(1)
	e.Record = require(r.MarshalText())
	e.Signature = ed25519.Sign(key(1), e.Record)
	s.points[point(e.Signature)] = nil
	e.ID = require(outergit.CommitID(gitraw.SHA256, e.Parent, e.Envelope))
	assertStopped(t, s, p, 3, wire.ErrLink)
	if h, err := p.VerifyAdmin(ctx, binding, budget, s.line[:4]); h != nil || err != wire.ErrLink {
		t.Fatal("accepted a skipped record")
	}
}

func TestOneValidatorPerHistory(t *testing.T) {
	ctx, s := t.Context(), fixture()
	p := s.profile(t)
	var starts, calls int
	p.provider = func(ctx context.Context) wire.PointValidator {
		starts++
		return func(k point) error {
			calls++
			return s.provider(ctx)(k)
		}
	}
	for i := 1; i <= 2; i++ {
		admin := require(p.VerifyAdmin(ctx, binding, budget, s.line))
		require(admin.VerifyWriters(ctx, s.rosters))
		if starts != i || calls != i*(len(s.line)+1+len(s.rosters)) {
			t.Fatalf("audit %d: validators %d, point checks %d", i, starts, calls)
		}
	}
}
