//go:build darwin && arm64 && !ios

package adminjournal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
)

func TestCASFailureAndRestartAtBothTransferBoundaries(t *testing.T) {
	for _, phase := range []string{"A", "P"} {
		for _, fault := range []string{"put", "short", "before", "after"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				f := paused(t)
				a := f.proposal("attempt", true)
				f.addWriter(&a, "writer")
				var run func() (State, error)
				if phase == "A" {
					f.prepare(a)
					run = func() (State, error) {
						return f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(a), accept[Dispatch])
					}
				} else {
					f.authorize(a)
					r := f.prepareP()
					x := f.compare(r.Attempt, r.Parent, "expose")
					run = func() (State, error) { return f.j.Expose(f.ctx, f.s.Generation, x, accept[Comparison]) }
				}
				prior := f.s
				f.img.fault, f.slot.fault = fault, fault
				f.denied(run())
				f.img.fault, f.slot.fault = "", ""
				f.restart()
				if !f.s.Frozen() || len(f.s.Spent) != 1 {
					t.Fatal("lost obligations")
				}
				if fault != "after" {
					if !reflect.DeepEqual(f.s, prior) {
						t.Fatal("uncommitted image became authoritative")
					}
					return
				}
				c := f.s.current()
				if c.DispatchedAt == 0 || (phase == "P") != (c.ExposedAt != 0) {
					t.Fatal("uncertain handoff lost")
				}
				f.denied(run())
				f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("retry", true), accept[Approval]))
				if phase == "A" {
					f.ok(f.j.ConfirmAuthorization(f.ctx, f.s.Generation, authReadback(a), accept[Inclusion]))
				} else {
					x := f.closure("barrier")
					f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
					if len(f.s.Retired) != 3 {
						t.Fatal("lost retirement after uncertain release")
					}
				}
			})
		}
	}
}

func TestSpentProofCASAndCoherentImageRollback(t *testing.T) {
	f := paused(t)
	old := f.slot.seal
	oldBytes := bytes.Clone(f.img.data[old])
	a := f.proposal("approve", false)
	f.addWriter(&a, "member")
	f.slot.fault = "after"
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	f.slot.fault = ""
	f.restart()
	if len(f.s.Spent) != 1 || f.s.Floor != a.Parent || f.s.current().Approval.Operation != a.Operation {
		t.Fatal("proof consumption and intent were not atomic")
	}
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	current := f.slot.seal
	committed := bytes.Clone(f.img.data[current])
	// Rolling back all local bytes while the remote still has the same head
	// must not lose the off-chain consumption or recreate a virgin binding.
	f.img = &images{data: map[clonejournal.Seal][]byte{old: oldBytes}}
	f.j = f.open()
	f.denied(f.j.Read(f.ctx))
	f.denied(f.j.Create(f.ctx, base(), accept[Baseline]))
	f.img.data[current] = oldBytes
	f.denied(f.j.Read(f.ctx))
	f.img.data[current] = committed
	f.slot.fault = "lost"
	f.denied(f.j.Read(f.ctx))
	f.denied(f.j.Create(f.ctx, base(), accept[Baseline]))
	f.slot.fault = ""
	f.slot.seal.Generation++
	f.img.data[f.slot.seal] = committed
	f.denied(f.j.Read(f.ctx))
	f.slot.seal = current
	f.restart()
	f.j.Binding.Destination = digest("relocated")
	f.denied(f.j.Read(f.ctx))
	f.j = f.open()
	f.j.Branch = "refs/heads/another"
	f.denied(f.j.Read(f.ctx))
	f.restart()
	if f.s.Spent[0] != a.Proofs[0].Nonce {
		t.Fatal("wrong image restored")
	}
}

func TestConcurrentReleaseOnlyOneWinner(t *testing.T) {
	f := paused(t)
	f.authorize(f.proposal("race", true))
	r := f.prepareP()
	x := f.compare(r.Attempt, r.Parent, "same comparison")
	generation := f.s.Generation
	var ready sync.WaitGroup
	ready.Add(2)
	result := make(chan error, 2)
	verify := func(context.Context, State, Comparison) error {
		ready.Done()
		ready.Wait()
		return nil
	}
	for range 2 {
		go func() {
			_, err := f.open().Expose(f.ctx, generation, x, verify)
			result <- err
		}()
	}
	if first, second := <-result, <-result; (first == nil) == (second == nil) {
		t.Fatal("expected exactly one successful CAS")
	}
	f.restart()
	if f.s.Generation != generation+1 || f.s.current().Exposure != x {
		t.Fatal("wrong CAS result")
	}
	f.denied(f.j.Expose(f.ctx, generation, x, accept[Comparison]))
	f.denied(f.j.Expose(f.ctx, f.s.Generation, x, accept[Comparison]))
}

func TestClockAndAuthorityAtHandoff(t *testing.T) {
	for _, phase := range []string{"during verification", "during commit", "regression", "missing clock", "cancellation"} {
		t.Run(phase, func(t *testing.T) {
			f := paused(t)
			a := f.proposal("expiry", true)
			f.authorize(a)
			r := f.prepareP()
			x := f.compare(r.Attempt, r.Parent, "fresh")
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			switch phase {
			case "during commit":
				f.slot.onSwap = func() { f.now = x.Expires }
			case "regression":
				f.now--
			case "missing clock":
				f.j.Now = func(context.Context) (int64, error) { return 0, privateError }
			}
			f.denied(f.j.Expose(ctx, f.s.Generation, x, func(context.Context, State, Comparison) error {
				if phase == "during verification" {
					f.now = x.Expires
				}
				if phase == "cancellation" {
					cancel()
				}
				return nil
			}))
			f.restart()
			if !f.s.Frozen() || (f.s.current().ExposedAt != 0) != (phase == "during commit") {
				t.Fatal("unexpected exposure after failed gate")
			}
			if phase == "during verification" || phase == "during commit" {
				if f.s.TimeFloor != x.Expires {
					t.Fatal("lost high time on failed operation")
				}
				f.now--
				f.denied(f.j.Expose(f.ctx, f.s.Generation, x, accept[Comparison]))
			}
		})
	}
}

func TestBootstrapBoundsAndDiagnosticPrivacy(t *testing.T) {
	f := start(t)
	if _, err := json.Marshal(f.s); err == nil {
		t.Fatal("state exported")
	}
	if fmt.Sprintf("%+v", f.s) != "[private admin journal]" || fmt.Sprintf("%#v", f.j) != "[private admin journal]" {
		t.Fatal("private evidence in diagnostics")
	}
	f.denied(f.j.Freeze(f.ctx, 0, Freeze{}, accept[Freeze]))
	f.denied(f.j.Freeze(f.ctx, f.s.Generation, Freeze{}, nil))
	f.j.Anchor = nil
	f.denied(f.j.Read(f.ctx))
	f.slot = new(anchor)
	f.j = f.open()
	for _, mutate := range []func(*Baseline){
		func(b *Baseline) { b.Retired = nil },
		func(b *Baseline) { b.Spent = nil },
		func(b *Baseline) { b.Discarded = nil },
		func(b *Baseline) { b.Floor.Sequence = 1 },
		func(b *Baseline) { b.Floor.Target = digest("pending") },
		func(b *Baseline) { b.Floor.Tip = digest("wrong format") },
		func(b *Baseline) { b.Active.Recovery = b.Active.Epochs[0] },
		func(b *Baseline) { b.Active.Members = make([]Member, access.MaxMembers+1) },
		func(b *Baseline) { b.Spent = []string{digest("spent"), digest("spent")} },
		func(b *Baseline) {
			b.Retired = []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: b.Active.Recovery}}
		},
	} {
		b := base()
		mutate(&b)
		f.denied(f.j.Create(f.ctx, b, accept[Baseline]))
	}
	f.denied(f.j.Create(f.ctx, base(), reject[Baseline]))
	f.ok(f.j.Create(f.ctx, base(), accept[Baseline]))
	f.denied(f.j.Create(f.ctx, base(), accept[Baseline]))
}
