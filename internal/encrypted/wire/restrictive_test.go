package wire

import (
	"context"
	"strings"
	"testing"
)

// Model a protected local D1 checkpoint separately from the received stream.
func trustedD1(t *testing.T) RestrictiveFloor {
	t.Helper()
	h := genesis().signed(t).Head()
	return RestrictiveFloor{OID: h.OID, ID: h.ID, PolicyID: h.PolicyID,
		Sequence: h.Sequence, Revision: h.Revision, Epoch: h.Epoch}
}

func restrictive(t *testing.T, floor RestrictiveFloor, limits Limits) *RestrictiveVerifier {
	t.Helper()
	v, err := NewRestrictiveVerifier(binding, limits, public(rootKey), knownPoints(rootKey), floor)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Model the adapter handing over one extracted entry at a time. Record
// restrictions before reading the next entry, even on an eventual failure.
func receive(t *testing.T, v *RestrictiveVerifier, commits []Commit, want error) []Restriction {
	t.Helper()
	var held []Restriction
	for i, c := range commits {
		r, err := v.Step(t.Context(), c)
		if err != nil {
			if r != nil || err != want || i != len(commits)-1 {
				t.Fatalf("unexpected step %d result: hold=%t err=%v, want %v on last step", i+1, r != nil, err, want)
			}
			if r, retry := v.Step(t.Context(), Commit{}); r != nil || retry != err || v.Finish() != err {
				t.Fatal("resumed after failed step")
			}
			return held
		}
		if r != nil {
			held = append(held, *r)
		}
	}
	if err := v.Finish(); err != want {
		t.Fatalf("finish: got %v, want %v", err, want)
	}
	if r, err := v.Step(t.Context(), Commit{}); r != nil || err == nil {
		t.Fatal("resumed after EOF")
	}
	return held
}

func TestRestrictiveSuffixFailure(t *testing.T) {
	floor := trustedD1(t)
	for _, tc := range []struct {
		name   string
		suffix func(*fixture)
		err    error
		count  int
	}{
		{"A2 then illegal D2", func(f *fixture) { f.data(northKey) }, ErrTransition, 1},
		{"A2 then mismatched P2", func(f *fixture) { f.policyChange("other", 1, northKey) }, ErrTarget, 1},
		{"P2 then unauthenticated A3", func(f *fixture) {
			f.policyChange("add", 1, northKey)
			f.authorize("next")
			f.edit(5, southKey, func(*Record) {})
		}, ErrSignature, 2},
		{"unauthenticated A2", func(f *fixture) { f.chain[3].Signature[0] ^= 1 }, ErrSignature, 0},
		{"unauthenticated P2", func(f *fixture) {
			f.policyChange("add", 1, northKey)
			f.chain[4].Signature[0] ^= 1
		}, ErrSignature, 1},
		{"changed policy bytes", func(f *fixture) {
			f.policyChange("add", 1, northKey)
			f.chain[4].Payloads[1].Body = strings.NewReader("abcadd")
		}, ErrFiles, 1},
		{"wrong predecessor", func(f *fixture) {
			f.policyChange("add", 1, northKey)
			f.edit(4, rootKey, func(r *Record) { r.Previous = exampleTarget })
		}, ErrLink, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := func() *fixture {
				f := genesis()
				f.authorize("add")
				tc.suffix(f)
				return f
			}
			f := build()
			held := receive(t, restrictive(t, floor, budget), f.chain, tc.err)
			if len(held) != tc.count {
				t.Fatalf("got %d holds, want %d", len(held), tc.count)
			}
			if tc.count >= 1 {
				want := Restriction{Kind: Authorize, OID: f.chain[3].OID, ID: f.id(3), Sequence: 4,
					PolicyID: floor.PolicyID, Revision: 1, Epoch: 1,
					Target: must(PolicyTarget([]byte("abcadd"), []byte("xyzadd"))), Deadline: deadline}
				if held[0] != want {
					t.Fatal("lost or changed A2 hold")
				}
			}
			if tc.count == 2 {
				want := Restriction{Kind: Policy, OID: f.chain[4].OID, ID: f.id(4), Sequence: 5,
					PolicyID: f.id(4), Revision: 2, Epoch: 1}
				if held[1] != want {
					t.Fatal("lost or changed P2 hold")
				}
			}

			// A separate complete pass must still return no partial history.
			h, err := Inspect(t.Context(), binding, budget, build().chain)
			if tc.err == ErrSignature {
				if err != nil {
					t.Fatal(err)
				}
				if a, err := h.VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey)); a != nil || err != ErrSignature {
					t.Fatal("administrative pass returned partial success")
				}
			} else if h != nil || err != tc.err {
				t.Fatal("structural pass returned partial success")
			}
		})
	}
}

func TestRestrictiveDataOnlyAllowsPrevention(t *testing.T) {
	build := func() *fixture {
		f := genesis()
		f.data(southKey) // The writer is not authorized by P1.
		f.authorize("abandoned")
		f.authorize("replace")
		f.policyChange("replace", 2, northKey)
		f.authorize("next")
		return f
	}
	f := build()
	held := receive(t, restrictive(t, trustedD1(t), budget), f.chain, nil)
	if len(held) != 4 {
		t.Fatal("wrong number of holds across unaudited data")
	}
	for i, hold := range held {
		if !hold.PreventiveOnly || hold.Sequence != int64(5+i) || hold.ID != f.id(i+4) {
			t.Fatal("intervening D was forgotten or treated as verified")
		}
	}
	if held[2].Kind != Policy || held[2].Epoch != 2 || held[3].PolicyID != held[2].ID {
		t.Fatal("wrong replacement policy context")
	}
	other := build()
	if s, err := other.admin(t).VerifyWriters(t.Context(), other.rosters); s != nil || err != ErrSignature {
		t.Fatal("expected independent writer rejection")
	}
}

func TestRestrictiveFailureIsTerminal(t *testing.T) {
	f := genesis()
	f.authorize("add")
	f.edit(3, southKey, func(*Record) {})
	// This P2 correctly binds the forged authorization by both identifiers.
	f.policyChange("add", 1, northKey)
	v := restrictive(t, trustedD1(t), budget)
	for _, c := range f.chain[:3] {
		if hold, err := v.Step(t.Context(), c); hold != nil || err != nil {
			t.Fatal("unexpected prefix result")
		}
	}
	alias := *v
	if hold, err := v.Step(t.Context(), f.chain[3]); hold != nil || err != ErrSignature {
		t.Fatal("accepted forged A2")
	}
	if hold, err := alias.Step(t.Context(), f.chain[4]); hold != nil || err != ErrSignature {
		t.Fatal("continued past forged A2 through a copied verifier")
	}
}

func TestRestrictivePendingFloorPreservesSupersession(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		f := genesis()
		f.authorize("abandoned")
		f.authorize("replacement")
		floor := RestrictiveFloor{OID: f.chain[4].OID, ID: f.id(4), Sequence: 5,
			PolicyID: f.policy, Revision: 1, Epoch: 1}
		want := ErrTransition
		if repeat {
			f.authorize("abandoned")
			want = ErrTarget
		} else {
			f.policyChange("replacement", 1, northKey)
		}
		if held := receive(t, restrictive(t, floor, budget), f.chain, want); len(held) != 0 {
			t.Fatal("forgot a superseded target or required rotation at the floor")
		}
	}
}

func TestRestrictiveAnchor(t *testing.T) {
	floor := trustedD1(t)
	if got := receive(t, restrictive(t, floor, budget), genesis().chain, nil); len(got) != 0 {
		t.Fatal("emitted evidence at or before the floor")
	}
	for name, mutate := range map[string]func(*RestrictiveFloor){
		"commit":        func(f *RestrictiveFloor) { f.OID = strings.Repeat("a", 40) },
		"record":        func(f *RestrictiveFloor) { f.ID = exampleTarget },
		"policy":        func(f *RestrictiveFloor) { f.PolicyID = exampleTarget },
		"revision":      func(f *RestrictiveFloor) { f.Revision++ },
		"epoch":         func(f *RestrictiveFloor) { f.Revision++; f.Epoch++ },
		"missing floor": func(f *RestrictiveFloor) { f.Sequence++ },
	} {
		t.Run(name, func(t *testing.T) {
			other := floor
			mutate(&other)
			if held := receive(t, restrictive(t, other, budget), genesis().chain, ErrLink); len(held) != 0 {
				t.Fatal("issued evidence on an unanchored stream")
			}
		})
	}
	bad := genesis()
	bad.chain[1].Signature[0] ^= 1
	if held := receive(t, restrictive(t, floor, budget), bad.chain[:2], ErrSignature); len(held) != 0 {
		t.Fatal("ignored invalid prefix signature")
	}
	for _, invalid := range []RestrictiveFloor{{}, {Creation: true, Sequence: 1}, {Sequence: 2, OID: floor.OID, ID: floor.ID}} {
		if v, err := NewRestrictiveVerifier(binding, budget, public(rootKey), knownPoints(rootKey), invalid); v != nil || err != ErrLink {
			t.Fatal("accepted invalid floor")
		}
	}
	if v, err := NewRestrictiveVerifier(binding, budget, public(rootKey), nil, floor); v != nil || err != ErrCapability {
		t.Fatal("admitted root without point validation")
	}
	pin := binding
	pin.Ref += "/other"
	v := must(NewRestrictiveVerifier(pin, budget, public(rootKey), knownPoints(rootKey), floor))
	receive(t, v, genesis().chain[:1], ErrBinding)
}

func TestRestrictiveGenesis(t *testing.T) {
	create := RestrictiveFloor{Creation: true}
	receive(t, restrictive(t, create, budget), nil, ErrTransition)
	f := genesis()
	held := receive(t, restrictive(t, create, budget), f.chain[:2], ErrTransition)
	if len(held) != 1 || held[0].ID != f.id(0) || held[0].Kind != Authorize || held[0].Target != exampleTarget ||
		held[0].PolicyID != "" || held[0].PreventiveOnly {
		t.Fatal("isolated P1 produced a hold or displaced A1")
	}
	a1 := RestrictiveFloor{Sequence: 1, OID: f.chain[0].OID, ID: f.id(0)}
	f = genesis()
	f.chain[2].Payloads[0].Body = strings.NewReader("corrupt")
	if held := receive(t, restrictive(t, a1, budget), f.chain, ErrFiles); len(held) != 0 {
		t.Fatal("emitted P1 before validating D1")
	}
	f = genesis()
	held = receive(t, restrictive(t, a1, budget), f.chain, nil)
	want := Restriction{Kind: Policy, Sequence: 2, OID: f.chain[1].OID, ID: f.id(1), PolicyID: f.id(1),
		Revision: 1, Epoch: 1, PreventiveOnly: true}
	if len(held) != 1 || held[0] != want {
		t.Fatal("wrong P1 hold at D1")
	}
}

func TestRestrictiveBudgets(t *testing.T) {
	floor := trustedD1(t)
	build := func() *fixture {
		f := genesis()
		f.authorize("add")
		f.policyChange("add", 1, northKey)
		return f
	}
	var total int64
	for _, c := range build().chain {
		total += int64(len(c.Record) + len(c.Signature))
		for _, file := range must(ParseRecord(c.Record)).Files {
			total += file.Size
		}
	}
	for _, limit := range []Limits{{4, total}, {5, total - 1}} {
		held := receive(t, restrictive(t, floor, limit), build().chain, ErrLimit)
		if len(held) != 1 || held[0].Sequence != 4 {
			t.Fatal("aggregate budget bypassed or hold lost")
		}
	}
	if held := receive(t, restrictive(t, floor, Limits{5, total}), build().chain, nil); len(held) != 2 {
		t.Fatal("exact cumulative limits rejected")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	v := restrictive(t, floor, budget)
	if r, err := v.Step(ctx, genesis().chain[0]); r != nil || err != context.Canceled || v.Finish() != context.Canceled {
		t.Fatal("ignored cancellation")
	}
}
