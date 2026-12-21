//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"context"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func TestLostAcknowledgment(t *testing.T) {
	for _, mode := range []Mode{Ordinary, Guarded} {
		for _, suffix := range []string{"exact", "data", "policy"} {
			t.Run(string(mode)+"/"+suffix, func(t *testing.T) {
				f := newFixture(t, mode)
				ctx := t.Context()
				prepared := f.prepare(t).Last()
				if f.restart(t).Last() != prepared {
					t.Fatal("preconditions changed on restart")
				}
				pending := f.dispatch(t).Last()
				if f.restart(t).Last() != pending || pending.Intent != prepared.Intent {
					t.Fatal("changed dispatch")
				}
				_, err := f.journal().Dispatch(ctx, f.v.seal.Generation, f.r.Attempt, f.update(), f.gate)
				reject(t, err, ErrChanged)
				_, err = f.journal().ClosePrepared(ctx, f.v.seal.Generation, f.r.Attempt)
				reject(t, err, ErrChanged)

				// Either the provider failed before acceptance or the reply
				// was lost. Even a verified unchanged parent cannot decide.
				f.now++
				_, err = f.journal().Reconcile(ctx, f.v.seal.Generation, f.r.Attempt, func(context.Context, Pin, Intent, Dispatch) (Receipt, error) {
					return Receipt{}, failure
				})
				reject(t, err, ErrUnknown)
				parent := f.receipt(f.p.Child)
				parent.Child, parent.Head, parent.Occurrences = Child{}, parent.Parent, 0
				_, err = f.reconcile(t, parent)
				reject(t, err, ErrUnknown)
				if f.restart(t).Last() != pending {
					t.Fatal("invented outcome or lost exposure")
				}

				f.now++
				r := f.receipt(f.p.Child)
				switch suffix {
				case "data":
					r.Head = child(r.Head, hash("other"), "later").Head
				case "policy":
					r.Head = policy(r.Head)
					r.Head.Epoch++
					r.PolicyExpires++
				}
				if mode == Guarded {
					r.Comparison = comparison(pending.Intent, r.Head, f.now)
				}
				s, err := f.reconcile(t, r)
				must(t, err)
				done := s.Last()
				if done.Phase != Confirmed || done.Receipt != r || done.Intent != prepared.Intent ||
					done.Dispatch != pending.Dispatch || done.ClosedAt != f.now || f.restart(t).Last() != done {
					t.Fatal("lost exact inclusion")
				}
				_, err = f.reconcile(t, r)
				reject(t, err, ErrChanged)
				if len(f.restart(t).Attempts) != 1 {
					t.Fatal("duplicated publication")
				}
			})
		}
	}
}

func TestInterruptedCAS(t *testing.T) {
	for _, phase := range []Phase{Prepared, Unknown, Confirmed, Lost, Undispatched} {
		for _, fault := range []string{"before", "after"} {
			t.Run(string(phase)+"/"+fault, func(t *testing.T) {
				f := newFixture(t, Guarded)
				if phase != Prepared {
					f.prepare(t)
				}
				if phase == Confirmed || phase == Lost {
					f.dispatch(t)
					// Advance the clock before targeting the receipt CAS.
					f.now++
					_, err := f.reconcile(t, Receipt{})
					reject(t, err, ErrUnknown)
				}
				before := f.restart(t).Last()
				f.v.fault = fault
				j, g, ctx := f.journal(), f.v.seal.Generation, t.Context()
				var s State
				var err error
				switch phase {
				case Prepared:
					s, err = j.Prepare(ctx, g, f.r, f.build)
				case Unknown:
					s, err = j.Dispatch(ctx, g, f.r.Attempt, f.update(), f.gate)
				case Confirmed:
					s, err = f.reconcile(t, f.receipt(f.p.Child))
				case Lost:
					s, err = f.reconcile(t, f.receipt(child(f.p.View.Head, hash("other"), "competitor")))
				case Undispatched:
					s, err = j.ClosePrepared(ctx, g, f.r.Attempt)
				}
				reject(t, err, ErrStorage)
				if s.Generation != 0 || len(s.Attempts) != 0 {
					t.Fatal("partial success")
				}
				got := f.restart(t).Last()
				if fault == "before" {
					if got != before {
						t.Fatal("uncommitted write took effect")
					}
				} else if got.Phase != phase || got.Intent != (Intent{f.r, f.p}) ||
					phase != Prepared && phase != Undispatched && got.Dispatch.At == 0 {
					t.Fatal("did not recover committed write")
				}
				if got.Phase == Unknown {
					done, err := f.reconcile(t, f.receipt(f.p.Child))
					must(t, err)
					if done.Last().Phase != Confirmed {
						t.Fatal("recovery failed")
					}
				}
			})
		}
	}
}

func TestWrongEvidenceCannotConfirm(t *testing.T) {
	cases := map[string]func(*Receipt){
		"attempt":            func(r *Receipt) { r.Attempt = short("other") },
		"operation":          func(r *Receipt) { r.Operation = short("other") },
		"floor":              func(r *Receipt) { r.Parent.Record = hash("other") },
		"binding":            func(r *Receipt) { r.Head.Destination = hash("other") },
		"missing-head":       func(r *Receipt) { r.Head = evidence.Checkpoint{} },
		"child-parent":       func(r *Receipt) { r.Child.Parent = hash("other") },
		"child-previous":     func(r *Receipt) { r.Child.Previous = hash("other") },
		"sequence":           func(r *Receipt) { r.Child.Head.Sequence++; r.Head = r.Child.Head },
		"policy":             func(r *Receipt) { r.Child.Head.Policy = hash("other"); r.Head = r.Child.Head },
		"epoch":              func(r *Receipt) { r.Child.Head.Epoch++; r.Head = r.Child.Head },
		"tip":                func(r *Receipt) { r.Head.Tip = r.Parent.Tip },
		"expiry":             func(r *Receipt) { r.PolicyExpires++ },
		"range":              func(r *Receipt) { r.Child.Range.Digest = hash("other") },
		"length":             func(r *Receipt) { r.Child.Range.Length++ },
		"base":               func(r *Receipt) { r.Child.Range.Base = r.Child.Range.Tip },
		"sender":             func(r *Receipt) { r.Child.Writer = hash("other") },
		"duplicate":          func(r *Receipt) { r.Occurrences = 2 },
		"no-operation":       func(r *Receipt) { r.Occurrences = 0 },
		"other-operation":    func(r *Receipt) { r.Child.Operation = short("other") },
		"audit":              func(r *Receipt) { r.Audit = "" },
		"stale-comparison":   func(r *Receipt) { r.Comparison.Expires = 100 },
		"missing-comparison": func(r *Receipt) { r.Comparison = Comparison{} },
		"wrong-comparison":   func(r *Receipt) { r.Comparison.Head = r.Parent },
		"foreign-closure":    func(r *Receipt) { r.Closure.Method = "barrier" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, Guarded)
			f.prepare(t)
			a := f.dispatch(t).Last()
			r := f.receipt(a.Child)
			change(&r)
			_, err := f.reconcile(t, r)
			reject(t, err, ErrUnknown)
			got := f.restart(t).Last()
			if got.Phase != Unknown || got.Dispatch != a.Dispatch || got.Intent != a.Intent || got.Receipt != (Receipt{}) {
				t.Fatal("failed open")
			}
		})
	}
}

func TestClosureAndConflictingViews(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	a := f.dispatch(t).Last()
	f.now += 10
	other := child(a.View.Head, hash("other"), "winner")
	receipt := f.receipt(other)
	for _, change := range []func(*Receipt){
		func(r *Receipt) { r.Closure = Closure{} },
		func(r *Receipt) { r.Closure.Attempt = short("other") },
		func(r *Receipt) { r.Closure.Operation = short("other") },
		func(r *Receipt) { r.Closure.Handle = hash("other") },
		func(r *Receipt) { r.Closure.Method = "local-closed" },
		func(r *Receipt) { r.Closure.Proof = "" },
		func(r *Receipt) { r.Closure.Fence = "" },
		func(r *Receipt) { r.Closure.ResolvedAt = a.Dispatch.At - 1 },
		func(r *Receipt) { r.Closure.ResolvedAt = r.Comparison.Observed },
		func(r *Receipt) { r.Comparison = Comparison{} },
		func(r *Receipt) { r.Comparison.Head = a.Child.Head },
	} {
		r := receipt
		change(&r)
		_, err := f.reconcile(t, r)
		reject(t, err, ErrUnknown)
		if f.restart(t).Last().Witness != other {
			t.Fatal("forgot verified competitor")
		}
	}
	_, err := f.reconcile(t, f.receipt(a.Child))
	reject(t, err, ErrUnknown)
	if f.restart(t).Last().Conflict != a.Child.Head {
		t.Fatal("fork erased")
	}
	_, err = f.reconcile(t, receipt)
	reject(t, err, ErrUnknown)
}

func TestDuplicateOperationAgainstCompetitor(t *testing.T) {
	for _, later := range []bool{false, true} {
		f := newFixture(t, Ordinary)
		f.prepare(t)
		a := f.dispatch(t).Last()
		f.now++
		r := f.receipt(child(a.View.Head, hash("other"), "winner"))
		if later {
			r.Head = child(r.Head, hash("other"), "suffix").Head
			r.Comparison = comparison(a.Intent, r.Head, f.now)
		} else {
			r.Child.Operation = a.Child.Operation
		}
		r.Occurrences = 1
		_, err := f.reconcile(t, r)
		reject(t, err, ErrUnknown)
		if f.restart(t).Last().Conflict == (evidence.Checkpoint{}) {
			t.Fatal("operation collision ignored")
		}
	}
}

func TestConflictingSuffixAfterMissingClosure(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	a := f.dispatch(t).Last()
	f.now += 2
	winner := child(a.View.Head, hash("other"), "competitor")
	r := f.receipt(winner)
	r.Head = child(winner.Head, hash("other"), "suffix one").Head
	r.Comparison = Comparison{}
	_, err := f.reconcile(t, r)
	reject(t, err, ErrUnknown)
	if f.restart(t).Last().WitnessHead != r.Head {
		t.Fatal("lost verified head")
	}
	r.Head = child(winner.Head, hash("other"), "suffix two").Head
	r.Comparison = comparison(a.Intent, r.Head, f.now)
	_, err = f.reconcile(t, r)
	reject(t, err, ErrUnknown)
	if f.restart(t).Last().Conflict != r.Head {
		t.Fatal("selected a conflicting line")
	}
}

func TestObservationPermissionWithdrawnDuringAudit(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	s := f.dispatch(t)
	_, err := f.journal().Reconcile(t.Context(), s.Generation, f.r.Attempt, func(context.Context, Pin, Intent, Dispatch) (Receipt, error) {
		f.denyRead = true
		return f.receipt(f.p.Child), nil
	})
	reject(t, err, ErrBlocked)
	if f.restart(t).Last() != s.Last() {
		t.Fatal("unauthorized receipt")
	}
}
