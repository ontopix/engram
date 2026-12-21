package wire

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

// Probe the allowed verifier itself, independently of any injected validator.
// With A = identity, R = identity and S = 0 the equation holds for any k.
// These are public, synthetic point encodings, never usable signing keys.
func TestEd25519Capabilities(t *testing.T) {
	msg := []byte(firstRecord)
	identity := make(ed25519.PublicKey, 32)
	identity[0] = 1
	negativeZero := bytes.Clone(identity)
	negativeZero[31] = 0x80
	unreduced := must(hex.DecodeString("ee" + strings.Repeat("ff", 30) + "7f")) // y = p + 1
	sig := make([]byte, 64)
	sig[0] = 1
	for _, key := range []ed25519.PublicKey{identity, negativeZero, unreduced} {
		if !ed25519.Verify(key, msg, sig) {
			t.Fatal("Go public key behavior changed, reassess E0")
		}
		if err := PointValidator(nil).Validate(key); err != ErrCapability {
			t.Fatal("missing standalone validator was bypassed")
		}
		f := empty()
		f.authorize("")
		f.chain[0].Signature = bytes.Clone(sig)
		h := f.inspect(t)
		if a, err := h.VerifyAdmin(t.Context(), key, nil); a != nil || err != ErrCapability {
			t.Fatal("missing administrator validator was bypassed")
		}
		if a, err := h.VerifyAdmin(t.Context(), key, knownPoints(rootKey)); a != nil || err != ErrKey {
			t.Fatal("synthetic pin accepted invalid public key")
		}
	}
	// y = 2 has no point on this curve. Even policies whose keys never
	// sign have to cross the standalone validator boundary.
	offCurve := make(ed25519.PublicKey, 32)
	offCurve[0] = 2
	if ed25519.Verify(offCurve, msg, sig) {
		t.Fatal("accepted off-curve A")
	}
	for _, key := range []ed25519.PublicKey{offCurve, make([]byte, 32)} {
		if err := PointValidator(nil).Validate(key); err != ErrCapability {
			t.Fatal("missing standalone validator was bypassed")
		}
		if err := knownPoints(rootKey).Validate(key); err != ErrKey {
			t.Fatal("invalid standalone key")
		}
	}

	// R with y = 0 has order four. A cofactored equation would accept
	// this residue for A = identity and S = 0. Go's direct equation must not.
	if ed25519.Verify(identity, msg, make([]byte, 64)) {
		t.Fatal("accepted a cofactored-only equation")
	}
	for _, r := range [][]byte{negativeZero, unreduced, offCurve} {
		bad := bytes.Clone(sig)
		copy(bad[:32], r)
		if ed25519.Verify(identity, msg, bad) {
			t.Fatal("accepted invalid or noncanonical R")
		}
	}
	// S = L is congruent to zero but outside the canonical interval.
	bad := bytes.Clone(sig)
	copy(bad[32:], must(hex.DecodeString("edd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010")))
	if ed25519.Verify(identity, msg, bad) {
		t.Fatal("accepted S equal to L")
	}
}

func TestSignExactRecord(t *testing.T) {
	check := knownPoints(rootKey, northKey)
	for i, c := range genesis().chain {
		r := must(ParseRecord(c.Record))
		key := rootKey
		if r.Kind == Data {
			key = northKey
		}
		sign := func(_ context.Context, kind string, raw []byte) ([]byte, error) {
			if kind != r.Kind || !bytes.Equal(raw, c.Record) {
				t.Fatal("provider received the wrong record")
			}
			return ed25519.Sign(syntheticKey(key), raw), nil
		}
		raw, sig, err := r.Sign(t.Context(), public(key), check, sign)
		if err != nil || !bytes.Equal(raw, c.Record) || !bytes.Equal(sig, c.Signature) {
			t.Fatalf("wrong signed bytes at %d: %v", i, err)
		}
	}
	r := must(ParseRecord([]byte(firstRecord)))
	for _, tc := range []struct {
		check    PointValidator
		provider RecordSigner
		want     Error
	}{
		{nil, func(context.Context, string, []byte) ([]byte, error) {
			t.Fatal("signing before point validation")
			return nil, nil
		}, ErrCapability},
		{check, nil, ErrCapability},
		{check, func(context.Context, string, []byte) ([]byte, error) {
			return nil, errors.New("private provider failure")
		}, ErrCapability},
		{check, func(context.Context, string, []byte) ([]byte, error) {
			return make([]byte, 65), nil
		}, ErrSignature},
		{check, func(_ context.Context, _ string, raw []byte) ([]byte, error) {
			raw[0] ^= 1
			return ed25519.Sign(syntheticKey(rootKey), raw), nil
		}, ErrSignature},
		{check, func(_ context.Context, _ string, raw []byte) ([]byte, error) {
			return ed25519.Sign(syntheticKey(northKey), raw), nil
		}, ErrSignature},
	} {
		raw, sig, err := r.Sign(t.Context(), public(rootKey), tc.check, tc.provider)
		if raw != nil || sig != nil || err != tc.want {
			t.Fatalf("signing failure %v, want %v", err, tc.want)
		}
	}
}

func TestAdminExactBytesAndCapability(t *testing.T) {
	f := empty()
	f.authorize("")
	h := f.inspect(t)
	for _, tc := range []struct {
		key   ed25519.PublicKey
		check PointValidator
		want  Error
	}{
		{public(rootKey), nil, ErrCapability},
		{public(rootKey), func(publicKey) error { return ErrCapability }, ErrCapability},
		{public(rootKey), func(publicKey) error { return errors.New("private") }, ErrKey},
		{nil, knownPoints(rootKey), ErrKey},
		{public(rootKey)[:31], knownPoints(rootKey), ErrKey},
		{append(public(rootKey), 0), knownPoints(rootKey), ErrKey},
		{public(southKey), knownPoints(southKey), ErrSignature},
	} {
		if a, err := h.VerifyAdmin(t.Context(), tc.key, tc.check); a != nil || err != tc.want {
			t.Fatalf("administrator error %v, want %v", err, tc.want)
		}
	}
	// Mutating caller-owned buffers after inspection must not substitute
	// bytes for either verification pass.
	f.chain[0].Record[0] ^= 1
	f.chain[0].Signature[0] ^= 1
	must(h.VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey)))

	priv := syntheticKey(rootKey)
	raw := []byte(firstRecord)
	sum := sha512.Sum512(raw)
	for name, sig := range map[string][]byte{
		"missing LF": ed25519.Sign(priv, raw[:len(raw)-1]),
		"prehash":    must(priv.Sign(nil, sum[:], &ed25519.Options{Hash: crypto.SHA512})),
		"context":    must(priv.Sign(nil, raw, &ed25519.Options{Context: "different"})),
		"writer":     ed25519.Sign(syntheticKey(northKey), raw),
		"invalid R":  make([]byte, 64),
	} {
		t.Run(name, func(t *testing.T) {
			f := empty()
			f.authorize("")
			f.chain[0].Signature = sig
			h := f.inspect(t)
			if a, err := h.VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey)); a != nil || err != ErrSignature {
				t.Fatal("accepted wrong signature")
			}
		})
	}
}

func TestSeparateSignaturePasses(t *testing.T) {
	for _, index := range []int{0, 1, 2} {
		f := empty()
		f.authorize("")
		if index == 0 {
			f.chain[0].Signature[0] ^= 1
		}
		f.policyChange("", 1, northKey)
		if index == 1 {
			f.chain[1].Signature[0] ^= 1
			f.policy = f.id(1)
		}
		f.data(northKey)
		if index == 2 {
			f.chain[2].Signature[0] ^= 1
		}
		// All later records bind the corrupted record ID and are signed.
		f.authorize("later")
		f.policyChange("later", 2, southKey)
		f.data(southKey)
		h := f.inspect(t)
		a, err := h.VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey, northKey, southKey))
		if index < 2 {
			if a != nil || err != ErrSignature {
				t.Fatal("ignored invalid administrative prefix")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if s, err := a.VerifyWriters(t.Context(), f.rosters); s != nil || err != ErrSignature {
			t.Fatal("ignored invalid data prefix")
		}
	}
}

func TestWriterHistory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fixture)
		want   Error
	}{
		{"missing policy", func(f *fixture) { delete(f.rosters, f.policy) }, ErrRole},
		{"substitution", func(f *fixture) { delete(f.rosters, f.policy); f.rosters[exampleTarget] = []Writer{writer(northKey)} }, ErrRole},
		{"empty genesis", func(f *fixture) { f.rosters[f.policy] = nil }, ErrRole},
		{"too many", func(f *fixture) { f.rosters[f.policy] = make([]Writer, MaxWriters+1) }, ErrLimit},
		{"duplicate key", func(f *fixture) {
			w := writer(northKey)
			w.Member = writer(southKey).Member
			f.rosters[f.policy] = append(f.rosters[f.policy], w)
		}, ErrRole},
		{"duplicate member", func(f *fixture) {
			w := writer(southKey)
			w.Member = writer(northKey).Member
			f.rosters[f.policy] = append(f.rosters[f.policy], w)
		}, ErrRole},
		{"administrator", func(f *fixture) { f.authorize("new"); f.policyChange("new", 1, rootKey) }, ErrRole},
		{"invalid unused key", func(f *fixture) {
			f.authorize("new")
			f.policyChange("new", 1, northKey, southKey)
			f.rosters[f.policy][1].Key = make([]byte, 32)
		}, ErrKey},
		{"owner transfer", func(f *fixture) {
			f.authorize("new")
			f.policyChange("new", 1, northKey)
			f.rosters[f.policy][0].Member = writer(southKey).Member
		}, ErrRole},
		{"return after suspension", func(f *fixture) {
			f.authorize("2")
			f.policyChange("2", 1)
			f.authorize("3")
			f.policyChange("3", 1, northKey)
		}, ErrRole},
		{"return to another owner", func(f *fixture) {
			f.authorize("2")
			f.policyChange("2", 1, southKey)
			f.authorize("3")
			f.policyChange("3", 2)
			f.authorize("4")
			f.policyChange("4", 2, northKey)
			f.rosters[f.policy][0].Member = writer(southKey).Member
		}, ErrRole},
		{"administrator signs D", func(f *fixture) { f.data(rootKey) }, ErrSignature},
		{"suspended", func(f *fixture) { f.authorize("new"); f.policyChange("new", 1); f.data(northKey) }, ErrSignature},
		{"revoked", func(f *fixture) { f.authorize("new"); f.policyChange("new", 2, southKey); f.data(northKey) }, ErrSignature},
		{"future writer", func(f *fixture) { f.data(southKey); f.authorize("new"); f.policyChange("new", 1, southKey) }, ErrSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := genesis()
			tc.mutate(f)
			a := f.admin(t)
			if s, err := a.VerifyWriters(t.Context(), f.rosters); s != nil || err != tc.want {
				t.Fatalf("writer failure %v, want %v", err, tc.want)
			}
		})
	}
	f := genesis()
	f.authorize("suspend")
	f.policyChange("suspend", 1)
	f.signed(t)

	f = genesis()
	f.authorize("replace")
	f.policyChange("replace", 1, southKey)
	f.rosters[f.policy][0].Member = writer(northKey).Member
	f.data(southKey)
	f.signed(t)

	f = genesis()
	check := func(k publicKey) error {
		if k != publicKey(public(rootKey)) {
			return ErrCapability
		}
		return nil
	}
	a := must(f.inspect(t).VerifyAdmin(t.Context(), public(rootKey), check))
	if s, err := a.VerifyWriters(t.Context(), f.rosters); s != nil || err != ErrCapability {
		t.Fatal("missing writer key capability was bypassed")
	}
}

func clockAt(sec int64) func() (time.Time, error) {
	return func() (time.Time, error) { return time.Unix(sec, 0), nil }
}

func (f *fixture) after(i int) Dispatch {
	return Dispatch{Parent: f.chain[i].OID, Previous: f.id(i), Now: clockAt(deadline - 1)}
}

func TestDispatch(t *testing.T) {
	f := empty()
	f.authorize("")
	s := f.signed(t)
	create := Dispatch{Create: true, Now: clockAt(deadline - 1)}
	if err := s.CheckDispatch(create); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckDispatch(Dispatch{Now: create.Now}); err != ErrDispatch {
		t.Fatal("implicit creation")
	}
	create.Now = clockAt(deadline)
	if err := s.CheckDispatch(create); err != ErrDeadline {
		t.Fatal("stale genesis")
	}

	f = genesis()
	s = f.signed(t)
	if err := s.CheckDispatch(f.after(0)); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckDispatch(f.after(1)); err != ErrDispatch {
		t.Fatal("split P1/D1")
	}
	if err := s.CheckDispatch(create); err != ErrDispatch {
		t.Fatal("combined A1/P1/D1")
	}
	update := f.after(0)
	update.Previous = exampleTarget
	if err := s.CheckDispatch(update); err != ErrDispatch {
		t.Fatal("wrong observed ID")
	}
	update = f.after(0)
	update.Now = clockAt(deadline)
	if err := s.CheckDispatch(update); err != ErrDeadline {
		t.Fatal("late P1/D1")
	}

	f = genesis()
	f.authorize("add")
	f.policyChange("add", 1, northKey)
	s = f.signed(t)
	if err := s.CheckDispatch(f.after(2)); err != ErrDispatch {
		t.Fatal("combined A and P")
	}
	update = f.after(3)
	if err := s.CheckDispatch(update); err != nil {
		t.Fatal(err)
	}
	update.Now = clockAt(deadline + 1)
	if err := s.CheckDispatch(update); err != ErrDeadline {
		t.Fatal("late P")
	}
	update.Now = nil
	if err := s.CheckDispatch(update); err != ErrCapability {
		t.Fatal("missing clock")
	}
	update.Now = func() (time.Time, error) { return time.Unix(1, 0), errors.New("private clock error") }
	if err := s.CheckDispatch(update); err != ErrCapability {
		t.Fatal("clock error")
	}

	f = genesis()
	f.authorize("abandon")
	f.authorize("replacement")
	f.edit(4, rootKey, func(r *Record) { r.Deadline = deadline + 10 })
	update = f.after(3)
	update.Now = clockAt(deadline + 1)
	if err := f.signed(t).CheckDispatch(update); err != nil {
		t.Fatal(err)
	}

	f = genesis()
	f.data(northKey)
	update = f.after(2)
	update.Now = clockAt(deadline + 100)
	if err := f.signed(t).CheckDispatch(update); err != nil {
		t.Fatal("historical deadline invalidated data")
	}
}
