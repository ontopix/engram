//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package genesis

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func hash(s string) string { return digest([]byte(s)) }

func TestMissingCapabilities(t *testing.T) {
	ctx := t.Context()
	admin := make(ed25519.PublicKey, ed25519.PublicKeySize)
	writer := make(ed25519.PublicKey, ed25519.PublicKeySize)
	writer[0] = 1
	in := Input{
		Binding: evidence.Binding{Channel: hash("channel")[:32], Root: digest(admin), Destination: hash("endpoint"),
			Outer: "sha1", Inner: "sha256", Ref: "refs/heads/lab"},
		Administrator: admin, Writer: writer, Scope: hash("scope"), Attempt: hash("creation")[:32],
		Age: new(ageprovider.Provider), Ring: new(access.Ring), Approval: new(access.Approval), Source: new(bundle.Verified),
		Now:               func(context.Context) (int64, error) { t.Fatal("clock called"); return 0, nil },
		SignAuthorization: func(context.Context, string, []byte) ([]byte, error) { t.Fatal("signer called"); return nil, nil },
	}
	for _, v := range []Input{{}, in} {
		if p, err := Build(ctx, v); p != nil || err != ErrCapability {
			t.Fatal("absent native profile or other capability")
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if p, err := Build(stopped, in); p != nil || err != ErrCanceled {
		t.Fatal("ignored cancellation")
	}
	for _, mutate := range []func(*Input){
		func(v *Input) { v.Binding.Channel = strings.Repeat("0", 32) },
		func(v *Input) { v.Binding.Root = hash("wrong root") },
		func(v *Input) { v.Binding.Destination = "" },
		func(v *Input) { v.Binding.Ref = "refs/heads/unsafe.lock" },
		func(v *Input) { v.Binding.Ref = "refs/heads/ambiguous./name" },
		func(v *Input) { v.Binding.Outer = "unknown" },
		func(v *Input) { v.Writer = v.Administrator },
		func(v *Input) { v.Scope = "unbound" },
	} {
		bad := in
		mutate(&bad)
		if p, err := Build(ctx, bad); p != nil || err != ErrInvalid {
			t.Fatal("bad private intent")
		}
	}
	if pair, err := new(Pending).Prepare(ctx, Release{}); pair != nil || err != ErrCapability {
		t.Fatal("empty preparation")
	}
	if got, err := new(Pair).Deliver(ctx, nil); err != ErrCapability || got[0].Record != nil || got[1].Record != nil {
		t.Fatal("empty delivery")
	}
}

func TestConfirmationRequiredBeforeSigning(t *testing.T) {
	for name, mutate := range map[string]func(*clonejournal.Comparison){
		"wrong target":   func(p *clonejournal.Comparison) { p.Head.Target = hash("other") },
		"wrong record":   func(p *clonejournal.Comparison) { p.Head.Record = hash("other") },
		"wrong endpoint": func(p *clonejournal.Comparison) { p.Head.Destination = hash("other") },
		"wrong commit":   func(p *clonejournal.Comparison) { p.Head.Commit = hash("other") },
		"wrong deadline": func(p *clonejournal.Comparison) { p.Head.Deadline++ },
		"wrong attempt":  func(p *clonejournal.Comparison) { p.Attempt = hash("other")[:32] },
		"missing digest": func(p *clonejournal.Comparison) { p.Digest = "" },
		"before build":   func(p *clonejournal.Comparison) { p.Observed = 98 },
		"future":         func(p *clonejournal.Comparison) { p.Observed = 101 },
		"expired":        func(p *clonejournal.Comparison) { p.Expires = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			d, state := gate()
			p := &Pending{stage: &staging{clock: d.clock, creation: d.creation}}
			proof := state.Exposure
			mutate(&proof)
			sign := func(context.Context, string, []byte) ([]byte, error) {
				t.Fatal("unconfirmed signature")
				return nil, nil
			}
			r := Release{
				Attempt: d.release.Attempt, Scope: d.release.Scope, Expires: d.release.Expires,
				Confirm:    func(context.Context, clonejournal.Creation) (clonejournal.Comparison, error) { return proof, nil },
				SignPolicy: sign, SignData: sign,
			}
			copy := *p
			if pair, err := p.Prepare(t.Context(), r); err != ErrDenied || pair != nil {
				t.Fatal("substituted comparison")
			}
			if pair, err := copy.Prepare(t.Context(), r); err != ErrSpent || pair != nil {
				t.Fatal("reused failed mandate")
			}
		})
	}
}

// Construct only synthetic metadata and inert markers for negative gates.
// No key provider, signatures or real delivery capabilities are substituted.
func gate() (*delivery, clonejournal.State) {
	a := evidence.Checkpoint{Sequence: 1, Commit: hash("commit"), Record: hash("record"), Target: hash("target"), Deadline: 200}
	c := clonejournal.Creation{Authorization: a, Attempt: hash("create")[:32], Operation: hash("op")[:32],
		Scope: hash("create scope"), Tip: hash("tip"), EpochFingerprint: hash("epoch"), Recipients: []string{hash("one"), hash("two")}, Expires: 200}
	r := clonejournal.Release{Attempt: hash("release")[:32], Scope: hash("scope"), PolicyCommit: hash("policy"), Expires: 160, PolicyExpires: 300}
	d := &delivery{creation: c, release: r, built: 97, observed: 99,
		clock: window{now: func(context.Context) (int64, error) { return 100, nil }, floor: 100, until: 150},
		pair:  [2]outergit.Envelope{{Record: []byte("private policy")}, {Record: []byte("private data")}},
	}
	r.Instruction = hash("instruction")
	s := clonejournal.State{Creation: cloneCreation(c), Release: r, Generation: 9, TimeFloor: 100, AuthorizedAt: 98, ExposedAt: 100,
		Holds:    []wire.Restriction{{Kind: wire.Authorize, Sequence: 1, OID: a.Commit, ID: a.Record, Target: a.Target, Deadline: a.Deadline}},
		Exposure: clonejournal.Comparison{Attempt: r.Attempt, Digest: hash("proof"), Head: a, Observed: 99, Expires: 150},
	}
	return d, s
}

func TestNoPartialOrRepeatedHandoff(t *testing.T) {
	for name, mutate := range map[string]func(*clonejournal.State){
		"exposure missing":    func(s *clonejournal.State) { s.ExposedAt = 0 },
		"missing readback":    func(s *clonejournal.State) { s.AuthorizedAt = 0 },
		"old clock":           func(s *clonejournal.State) { s.TimeFloor = 101 },
		"stale authorization": func(s *clonejournal.State) { s.RefreshRequired = true },
		"fork":                func(s *clonejournal.State) { s.Conflict = s.Holds[0] },
		"changed hold":        func(s *clonejournal.State) { s.Holds[0].ID = hash("other") },
		"wrong operation":     func(s *clonejournal.State) { s.Creation.Operation = hash("other")[:32] },
		"wrong scope":         func(s *clonejournal.State) { s.Creation.Scope = hash("other") },
		"wrong recipients":    func(s *clonejournal.State) { s.Creation.Recipients[0] = hash("other") },
		"wrong epoch":         func(s *clonejournal.State) { s.Creation.EpochFingerprint = hash("other") },
		"wrong policy":        func(s *clonejournal.State) { s.Release.PolicyCommit = hash("other") },
		"wrong data":          func(s *clonejournal.State) { s.Release.Result.Record = hash("other") },
		"missing instruction": func(s *clonejournal.State) { s.Release.Instruction = "" },
		"stale comparison":    func(s *clonejournal.State) { s.Exposure.Expires = 100 },
		"wrong proof":         func(s *clonejournal.State) { s.Exposure.Head.Target = hash("other") },
	} {
		t.Run(name, func(t *testing.T) {
			d, state := gate()
			if !d.exposed(state, d.clock.floor) {
				t.Fatal("invalid baseline")
			}
			mutate(&state)
			pair := Pair{state: d}
			alias := pair
			got, err := pair.Deliver(t.Context(), func(context.Context, clonejournal.Creation, clonejournal.Release) (clonejournal.State, error) {
				return state, nil
			})
			if err != ErrDenied || got[0].Record != nil || got[1].Record != nil {
				t.Fatal("handed off without exact exposure")
			}
			if _, err := alias.Deliver(t.Context(), nil); err != ErrSpent {
				t.Fatal("repeated handoff")
			}
		})
	}
}

func TestHandoffCancellationClockAndRedaction(t *testing.T) {
	for _, want := range []Error{ErrTime, ErrCanceled, ErrDenied} {
		d, state := gate()
		p := &Pair{state: d}
		if strings.Contains(fmt.Sprintf("%v %+v %#v", p, p, p), "private policy") {
			t.Fatal("formatted pending bytes")
		}
		ctx, cancel := context.WithCancel(t.Context())
		got, err := p.Deliver(ctx, func(context.Context, clonejournal.Creation, clonejournal.Release) (clonejournal.State, error) {
			switch want {
			case ErrTime:
				d.clock.now = func(context.Context) (int64, error) { return 99, nil }
			case ErrCanceled:
				cancel()
			case ErrDenied:
				return state, errors.New("private controller detail")
			}
			return state, nil
		})
		cancel()
		if err != want || got[0].Record != nil || got[1].Record != nil {
			t.Fatal("failure did not protect delivery")
		}
	}
}

func TestConcurrentDenialSpendsBothHandles(t *testing.T) {
	d, _ := gate()
	p := Pending{stage: &staging{clock: d.clock, creation: d.creation}}
	pair := Pair{state: d}
	var confirms, deliveries atomic.Int32
	sign := func(context.Context, string, []byte) ([]byte, error) {
		t.Error("unexpected signature")
		return nil, nil
	}
	r := Release{
		Attempt: d.release.Attempt, Scope: d.release.Scope, Expires: d.release.Expires, SignPolicy: sign, SignData: sign,
		Confirm: func(context.Context, clonejournal.Creation) (clonejournal.Comparison, error) {
			confirms.Add(1)
			return clonejournal.Comparison{}, errors.New("private comparison")
		},
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			x, y := p, pair
			if result, err := x.Prepare(t.Context(), r); result != nil || err != ErrDenied && err != ErrSpent {
				t.Error("prepare did not fail closed")
			}
			got, err := y.Deliver(t.Context(), func(context.Context, clonejournal.Creation, clonejournal.Release) (clonejournal.State, error) {
				deliveries.Add(1)
				return clonejournal.State{}, errors.New("private denial")
			})
			if got[0].Record != nil || got[1].Record != nil || err != ErrDenied && err != ErrSpent {
				t.Error("handoff did not fail closed")
			}
		})
	}
	wg.Wait()
	if confirms.Load() != 1 || deliveries.Load() != 1 {
		t.Fatal("attempts did not share one use")
	}
}
