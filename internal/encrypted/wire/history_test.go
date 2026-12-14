package wire

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestHistory(t *testing.T) {
	for _, outer := range []string{"sha1", "sha256"} {
		t.Run(outer, func(t *testing.T) {
			f := empty()
			f.pin.Outer = outer
			f.pin.Ref = "refs/heads/α/transport"
			f.authorize("")
			h := f.signed(t).Head()
			if !h.Frozen || h.Sequence != 1 || h.Target != exampleTarget || h.Deadline != deadline ||
				h.DataID != "" || h.PolicyID != "" || h.Revision != 0 || h.Epoch != 0 {
				t.Fatal("wrong pending genesis")
			}
			f.policyChange("", 1, northKey)
			f.data(northKey)
			f.authorize("add")
			f.policyChange("add", 1, northKey, southKey)
			f.data(southKey)
			f.authorize("remove")
			f.policyChange("remove", 2, northKey)
			f.data(northKey)
			s := f.signed(t)
			h = s.Head()
			if h.Frozen || h.Sequence != 9 || h.PolicyID != f.id(7) || h.DataID != f.id(8) ||
				h.ID != f.id(8) || h.OID != f.chain[8].OID || h.Revision != 3 || h.Epoch != 2 {
				t.Fatal("wrong head after rotation")
			}
			for i, key := range map[int]byte{2: northKey, 5: southKey, 8: northKey} {
				if got, ok := s.WriterFingerprint(f.id(i)); !ok || got != hash(public(key)) {
					t.Fatalf("wrong historical signer at %d", i)
				}
			}
			if _, ok := s.WriterFingerprint(f.id(7)); ok {
				t.Fatal("policy signed by writer")
			}
		})
	}
}

func TestFrozenAndSuperseded(t *testing.T) {
	for _, replacements := range []int{0, 1, 2, 7} {
		f := genesis()
		f.authorize("abandoned")
		label := "abandoned"
		for range replacements {
			label += "x"
			f.authorize(label)
		}
		h := f.signed(t).Head()
		if !h.Frozen || h.RotationRequired != (replacements > 0) || h.DataID != f.id(2) ||
			h.PolicyID != f.id(1) || h.Revision != 1 || h.Epoch != 1 || h.Deadline != deadline ||
			h.Target != must(PolicyTarget([]byte("abc"+label), []byte("xyz"+label))) {
			t.Fatal("lost freeze, target or accepted state")
		}
		f = genesis()
		f.authorize("abandoned")
		for i := range replacements {
			f.authorize("abandoned" + strings.Repeat("x", i+1))
		}
		f.policyChange(label, 2, southKey)
		h = f.signed(t).Head()
		if h.Frozen || h.RotationRequired || h.Target != "" || h.Deadline != 0 ||
			h.DataID != f.id(2) || h.PolicyID != f.policy || h.Epoch != 2 {
			t.Fatal("wrong policy-only head after rotation")
		}
	}

	f := genesis()
	f.authorize("rotate")
	f.policyChange("rotate", 2, northKey)
	f.authorize("abandoned")
	f.authorize("also abandoned")
	f.authorize("replacement")
	f.policyChange("replacement", 3, southKey)
	f.data(southKey)
	h := f.signed(t).Head()
	if h.Frozen || h.RotationRequired || h.Epoch != 3 || h.Revision != 3 || h.DataID != h.ID {
		t.Fatal("data did not resume under the rotated replacement")
	}
}

// A final policy cannot mask any bad predecessor. All synthetic mutations
// that change public transitions preserve canonical framing and are signed.
func TestRejectTransition(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fixture)
		want   Error
	}{
		{"empty", func(f *fixture) { f.chain = nil }, ErrTransition},
		{"P1 tip", func(f *fixture) { f.chain = f.chain[:2] }, ErrTransition},
		{"A1 superseded", func(f *fixture) {
			f.chain = f.chain[:1]
			f.revision, f.epoch, f.policy = 1, 1, ""
			f.authorize("other")
		}, ErrTransition},
		{"P1 followed by A", func(f *fixture) { f.chain = f.chain[:2]; f.authorize("later") }, ErrTransition},
		{"P without A", func(f *fixture) { f.policyChange("later", 1) }, ErrTransition},
		{"D during freeze", func(f *fixture) { f.authorize("later"); f.data(northKey) }, ErrTransition},
		{"D during replacement", func(f *fixture) {
			f.authorize("a")
			f.authorize("b")
			f.data(northKey)
		}, ErrTransition},
		{"same target", func(f *fixture) { f.authorize("a"); f.authorize("a") }, ErrTarget},
		{"nonadjacent target", func(f *fixture) {
			f.authorize("a")
			f.authorize("b")
			f.authorize("a")
		}, ErrTarget},
		{"earlier target after rotation", func(f *fixture) {
			f.authorize("a")
			f.authorize("b")
			f.policyChange("b", 2)
			f.authorize("a")
		}, ErrTarget},
		{"superseded P", func(f *fixture) {
			f.authorize("a")
			f.authorize("b")
			f.authorize("c")
			f.policyChange("a", 2)
		}, ErrTarget},
		{"substitution", func(f *fixture) { f.authorize("a"); f.policyChange("b", 1) }, ErrTarget},
		{"unrotated P", func(f *fixture) {
			f.authorize("a")
			f.authorize("b")
			f.authorize("c")
			f.policyChange("c", 1)
		}, ErrTransition},
		{"rotation from last accepted epoch", func(f *fixture) {
			f.authorize("a")
			f.policyChange("a", 2)
			f.authorize("b")
			f.authorize("c")
			f.policyChange("c", 2)
		}, ErrTransition},
		{"skipped revision", func(f *fixture) { f.authorize("a"); f.revision++; f.policyChange("a", 1) }, ErrTransition},
		{"skipped epoch", func(f *fixture) {
			f.authorize("a")
			f.policyChange("a", 1)
			f.authorize("b")
			f.policyChange("b", 3)
		}, ErrTransition},
		{"old epoch", func(f *fixture) {
			f.authorize("a")
			f.policyChange("a", 2)
			f.authorize("b")
			f.policyChange("b", 1)
		}, ErrTransition},
		{"A advances revision", func(f *fixture) { f.revision++; f.authorize("a") }, ErrTransition},
		{"stale data epoch", func(f *fixture) { f.authorize("a"); f.policyChange("a", 2); f.epoch--; f.data(northKey) }, ErrTransition},
		{"stale data revision", func(f *fixture) { f.authorize("a"); f.policyChange("a", 1); f.revision--; f.data(northKey) }, ErrTransition},
		{"old policy", func(f *fixture) {
			old := f.policy
			f.authorize("a")
			f.policyChange("a", 1)
			f.policy = old
			f.data(northKey)
		}, ErrLink},
		{"wrong policy on A", func(f *fixture) { f.policy = exampleTarget; f.authorize("a") }, ErrLink},
		{"wrong policy on P", func(f *fixture) { f.authorize("a"); f.policy = exampleTarget; f.policyChange("a", 1) }, ErrLink},
		{"wrong parent", func(f *fixture) { f.edit(2, northKey, func(r *Record) { r.Parent = f.chain[0].OID }) }, ErrLink},
		{"wrong raw parent", func(f *fixture) { f.chain[1].Parent = f.chain[2].OID }, ErrLink},
		{"wrong previous", func(f *fixture) { f.edit(2, northKey, func(r *Record) { r.Previous = f.id(0) }) }, ErrLink},
		{"sequence gap", func(f *fixture) { f.edit(2, northKey, func(r *Record) { r.Sequence++ }) }, ErrLink},
		{"cycle", func(f *fixture) { f.chain[2].OID = f.chain[0].OID }, ErrLink},
		{"wrong OID width", func(f *fixture) { f.chain[2].OID = exampleTarget }, ErrLink},
		{"wrong channel", func(f *fixture) { f.pin.Channel = strings.Repeat("b", 32) }, ErrBinding},
		{"wrong ref", func(f *fixture) { f.pin.Ref += "/other" }, ErrBinding},
		{"wrong format", func(f *fixture) { f.pin.Outer = "sha256" }, ErrBinding},
		{"changed channel", func(f *fixture) { f.edit(2, northKey, func(r *Record) { r.Channel = strings.Repeat("a", 32) }) }, ErrBinding},
		{"draft 1", func(f *fixture) {
			f.chain[0].Record = bytes.Replace(f.chain[0].Record, []byte("draft.2"), []byte("draft.1"), 1)
		}, ErrProfile},
		{"mixed drafts", func(f *fixture) {
			f.chain[1].Record = bytes.Replace(f.chain[1].Record, []byte("draft.2"), []byte("draft.1"), 1)
		}, ErrProfile},
		{"short signature", func(f *fixture) { f.chain[2].Signature = f.chain[2].Signature[1:] }, ErrSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := genesis()
			tc.mutate(f)
			h, err := Inspect(t.Context(), f.pin, budget, f.chain)
			if err != tc.want || h != nil {
				t.Fatalf("got history=%t err=%v, want %v", h != nil, err, tc.want)
			}
		})
	}
}

func TestBlobVerification(t *testing.T) {
	const private = "private-marker"
	for name, mutate := range map[string]func([]Commit){
		"A leak":               func(c []Commit) { c[0].Payloads = c[1].Payloads },
		"missing":              func(c []Commit) { c[1].Payloads = c[1].Payloads[:1] },
		"duplicate":            func(c []Commit) { c[1].Payloads[1] = c[1].Payloads[0] },
		"extra":                func(c []Commit) { c[2].Payloads = append(c[2].Payloads, Blob{Path: private}) },
		"wrong path":           func(c []Commit) { c[2].Payloads[0].Path = private },
		"changed policy bytes": func(c []Commit) { c[1].Payloads[0].Body = strings.NewReader("abd") },
		"changed data bytes":   func(c []Commit) { c[2].Payloads[0].Body = strings.NewReader("PAYLOAD") },
		"short":                func(c []Commit) { c[2].Payloads[0].Body = strings.NewReader("pay") },
		"long":                 func(c []Commit) { c[2].Payloads[0].Body = strings.NewReader("payload!") },
		"nil reader":           func(c []Commit) { c[2].Payloads[0].Body = nil },
		"late read failure": func(c []Commit) {
			c[2].Payloads[0].Body = io.MultiReader(strings.NewReader("payload"), iotest.ErrReader(errors.New(private)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := genesis()
			mutate(f.chain)
			h, err := Inspect(t.Context(), f.pin, budget, f.chain)
			if h != nil || err != ErrFiles || strings.Contains(err.Error(), private) {
				t.Fatalf("expected redacted payload failure, got %v", err)
			}
		})
	}
	f := genesis()
	f.chain[1].Payloads[0].Body = iotest.OneByteReader(strings.NewReader("abc"))
	f.chain[2].Payloads[0].Body = iotest.DataErrReader(strings.NewReader("payload"))
	f.signed(t)
}

func TestLocalBudgetsAndCancellation(t *testing.T) {
	if !errors.Is(ErrProfile, ErrCapability) || !errors.Is(ErrLimit, ErrCapability) ||
		errors.Is(ErrSignature, ErrCapability) {
		t.Fatal("wrong capability classification")
	}
	f := genesis()
	total := int64(len("abcxyzpayload"))
	for _, c := range f.chain {
		total += int64(len(c.Record) + len(c.Signature))
	}
	for _, lim := range []Limits{{}, {2, total}, {3, total - 1}, {3, 1}} {
		if h, err := Inspect(t.Context(), f.pin, lim, genesis().chain); h != nil || err != ErrLimit {
			t.Fatalf("bad local limit result %v", err)
		}
	}
	h := must(Inspect(t.Context(), f.pin, Limits{3, total}, f.chain))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if v, err := Inspect(ctx, f.pin, budget, genesis().chain); v != nil || err != context.Canceled {
		t.Fatal("inspection ignored cancellation")
	}
	if a, err := h.VerifyAdmin(ctx, public(rootKey), knownPoints(rootKey)); a != nil || err != context.Canceled {
		t.Fatal("administrator check ignored cancellation")
	}
	a := must(h.VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey, northKey)))
	if s, err := a.VerifyWriters(ctx, f.rosters); s != nil || err != context.Canceled {
		t.Fatal("writer check ignored cancellation")
	}
}

// Changing even one bit of the history must fail a check before the
// controller gets a signed result. A mutation can still be valid syntax.
func FuzzAuthenticatedHistory(f *testing.F) {
	for i := range 7 {
		f.Add(uint8(i), uint16(0), uint8(1), false)
		f.Add(uint8(i), uint16(63), uint8(7), true)
	}
	check := knownPoints(rootKey, northKey, southKey)
	f.Fuzz(func(t *testing.T, index uint8, offset uint16, bit uint8, signature bool) {
		fixture := genesis()
		fixture.authorize("abandoned")
		fixture.authorize("replacement")
		fixture.policyChange("replacement", 2, southKey)
		fixture.data(southKey)
		c := fixture.chain[int(index)%len(fixture.chain)]
		raw := c.Record
		if signature {
			raw = c.Signature
		}
		raw[int(offset)%len(raw)] ^= 1 << (bit % 8)
		h, err := Inspect(t.Context(), fixture.pin, budget, fixture.chain)
		if err != nil {
			return
		}
		a, err := h.VerifyAdmin(t.Context(), public(rootKey), check)
		if err != nil {
			return
		}
		if s, err := a.VerifyWriters(t.Context(), fixture.rosters); s != nil || err == nil {
			t.Fatal("authenticated a modified transcript")
		}
	})
}
