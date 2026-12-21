//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/gitraw"
)

func policy(h evidence.Checkpoint) evidence.Checkpoint {
	h.Sequence += 2
	h.Revision++
	h.Commit, h.Policy = hash("renewed"), hash("P2")
	h.Record = h.Policy
	return h
}

func (f *fixture) reserve(t *testing.T) Reservation {
	t.Helper()
	r, err := f.open(t).Reserve(t.Context(), 1, f.r.Decision, f.local.tip())
	must(t, err)
	return r
}

func TestReserveAcceptBind(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.local.Accepted = f.local.Accepted[:2]
	base := f.local.tip()
	token := f.reserve(t)
	reserved := f.state(t)
	if reserved.Hold != (Hold{Decision: f.r.Decision, Base: base}) {
		t.Fatal("wrong pre-acceptance reservation")
	}
	f.blocked(t)
	// Local acceptance has occurred. The ref already moved but the
	// uncertain range still fences this branch and every later tip.
	f.local.Accepted = append(f.local.Accepted, commit("tip"))
	f.blocked(t)
	_, err := f.open(t).Prepare(ctx, reserved.Generation, 1, f.r, forbidden(t))
	denied(t, err)
	bound, err := token.Bind(ctx, f.r.Tip)
	must(t, err)
	if bound.Hold != (Hold{Decision: f.r.Decision, Base: base, Tip: f.r.Tip}) {
		t.Fatal("wrong accepted range")
	}
	_, err = token.Bind(ctx, f.r.Tip)
	denied(t, err)
	f.blocked(t)
	for _, change := range []func(*datajournal.Request){
		func(r *datajournal.Request) { r.Decision.ID = short("other") },
		func(r *datajournal.Request) { r.Decision.Base = policy(r.Decision.Base) },
		func(r *datajournal.Request) {
			r.Authority.Freshness, r.Decision.Freshness = datajournal.Independent, datajournal.Independent
		},
		func(r *datajournal.Request) { r.Tip = base },
	} {
		r := f.r
		change(&r)
		_, err = f.open(t).Prepare(ctx, bound.Generation, 1, r, forbidden(t))
		denied(t, err)
	}
	f.prepare(t)
	if got := f.state(t).Hold; got.Request != f.r || got.Base != base {
		t.Fatal("intent replaced accepted range")
	}
}

func TestInterruptedAcceptance(t *testing.T) {
	for _, fault := range []string{"before-ref", "after-ref", "extra-child", "wrong-child", "before", "after"} {
		t.Run(fault, func(t *testing.T) {
			f := newFixture(t)
			f.local.Accepted = f.local.Accepted[:2]
			r := f.reserve(t)
			if fault != "before-ref" {
				f.local.Accepted = append(f.local.Accepted, commit("tip"))
			}
			switch fault {
			case "extra-child":
				f.local.Accepted = append(f.local.Accepted, commit("descendant"))
			case "wrong-child":
				f.local.Accepted[1] = commit("replaced parent")
			case "before", "after":
				f.holds.fault = fault
			}
			if fault != "after-ref" {
				_, err := r.Bind(t.Context(), f.local.tip())
				denied(t, err)
			}
			f.holds.fault = ""
			s := f.state(t)
			if !s.Active() || (s.Hold.Tip != "") != (fault == "after") {
				t.Fatal("lost uncertain range")
			}
			f.blocked(t)
			f.local.Accepted = append(f.local.Accepted, commit("later"))
			f.blocked(t)
			_, err := f.open(t).Reserve(t.Context(), s.Generation, f.next(), f.local.tip())
			denied(t, err)
		})
	}
}

func TestOneShotBeforeFirstObservation(t *testing.T) {
	for _, outcome := range []string{"interrupted", "policy-only", "ordinary-data", "branch-deleted", "lost-local-evidence"} {
		t.Run(outcome, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			reads := 0
			_, err := f.open(t).Prepare(ctx, 1, 1, f.r, func(ctx context.Context, p datajournal.Pin, r datajournal.Request) (datajournal.Proposal, error) {
				reads++
				// Reopen BOTH file stores before returning from the first read.
				h := f.state(t).Hold
				if h != (Hold{Decision: r.Decision, Base: r.Decision.Base.Tip, Tip: r.Tip, Request: r}) || p != f.pin || r != f.r {
					t.Fatal("observation without exact durable hold")
				}
				data, e := f.open(t).Data.Read(ctx)
				must(t, e)
				if len(data.Attempts) != 0 {
					t.Fatal("intent preceded observation")
				}
				proposal := f.proposal(r)
				switch outcome {
				case "policy-only":
					proposal.View.Head = policy(f.local.Head)
				case "ordinary-data":
					proposal.View.Head = proposal.Child.Head
				case "branch-deleted":
					f.local.Accepted = nil
				case "lost-local-evidence":
					f.locked = false
				default:
					return datajournal.Proposal{}, private
				}
				return proposal, nil
			})
			denied(t, err)
			if reads != 1 {
				t.Fatal("wrong observation count")
			}
			d, e := f.open(t).Data.Read(ctx)
			must(t, e)
			if len(d.Attempts) != 0 {
				t.Fatal("committed after failed precondition")
			}
			if f.local.Accepted == nil {
				f.local.Accepted = []gitraw.OID{commit("base"), commit("local"), commit("tip")}
			}
			f.locked = true
			f.blocked(t)
			_, err = f.open(t).Prepare(ctx, f.state(t).Generation, d.Generation, f.r, forbidden(t))
			denied(t, err)
			_, err = f.open(t).Protected().Prepare(ctx, d.Generation, f.r, forbidden(t))
			denied(t, err)
			f.local.Head = policy(f.local.Head)
			f.local.Accepted = append(f.local.Accepted, commit("descendant"))
			f.blocked(t)
			r := datajournal.Replay{Base: f.r.Tip, Tip: f.local.tip(), Onto: f.local.Head.Tip}
			denied(t, f.open(t).CheckReplay(ctx, f.pin, r))
			// A replacement history cannot rediscover protection by ID.
			f.local.Accepted = []gitraw.OID{commit("base"), commit("rewritten")}
			f.blocked(t)
		})
	}
}

func TestNoObservationOnPreflightError(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	for _, alter := range []func(*datajournal.Request){
		func(r *datajournal.Request) { r.Mode = datajournal.Ordinary },
		func(r *datajournal.Request) { r.Decision.Profile = "destination:commit" },
		func(r *datajournal.Request) { r.Decision.ID = "" },
		func(r *datajournal.Request) { r.Decision.Base.Destination = hash("other") },
		func(r *datajournal.Request) { r.Decision.Base.Target = hash("pending") },
		func(r *datajournal.Request) { r.Authority.Automatic = true },
		func(r *datajournal.Request) { r.Authority.MaxAttempts = 2 },
		func(r *datajournal.Request) { r.RetryOf = short("old") },
		func(r *datajournal.Request) { r.Authority.Freshness = datajournal.Independent },
		func(r *datajournal.Request) { r.Authority.Expires = f.now },
		func(r *datajournal.Request) { r.Tip = commit("local").String() },
	} {
		r := f.r
		alter(&r)
		_, err := f.open(t).Prepare(ctx, 1, 1, r, forbidden(t))
		denied(t, err)
	}
	for _, alter := range []func(*Journal){
		func(j *Journal) { j.Inspect = nil },
		func(j *Journal) { j.Images = nil },
		func(j *Journal) { j.Anchor = nil },
		func(j *Journal) { j.Data.Pin.Checkout = hash("moved") },
		func(j *Journal) { j.Data.Pin.Branch = "refs/heads/changed" },
		func(j *Journal) { j.Data.Pin.Destination = hash("changed") },
		func(j *Journal) { j.Data.Host = nil },
	} {
		j := f.open(t)
		alter(&j)
		_, err := j.Prepare(ctx, 1, 1, f.r, forbidden(t))
		denied(t, err)
	}
	j := f.open(t)
	f.authorized = false
	_, err := j.Prepare(ctx, 1, 1, f.r, forbidden(t))
	denied(t, err)
	f.authorized = true
	f.locked = false
	_, err = j.Prepare(ctx, 1, 1, f.r, forbidden(t))
	denied(t, err)
	f.locked = true
	_, err = j.Prepare(ctx, 2, 1, f.r, forbidden(t))
	denied(t, err)
	_, err = j.Prepare(ctx, 1, 2, f.r, forbidden(t))
	denied(t, err)
	f.local.Accepted = []gitraw.OID{commit("unrelated"), commit("tip")}
	_, err = j.Prepare(ctx, 1, 1, f.r, forbidden(t))
	denied(t, err)
	if f.state(t).Active() {
		t.Fatal("invalid request acquired a hold")
	}
}

func TestEarlierAttemptBlocksBeforeNewHold(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		f := newFixture(t)
		j, ctx := f.open(t), t.Context()
		s, err := j.Protected().Prepare(ctx, 1, f.ordinary(false), f.build)
		must(t, err)
		if unknown {
			s = f.dispatch(t, s)
		}
		_, err = j.Prepare(ctx, 1, s.Generation, f.r, forbidden(t))
		denied(t, err)
		_, err = j.Reserve(ctx, 1, f.r.Decision, f.r.Tip)
		denied(t, err)
		if f.state(t).Active() {
			t.Fatal("retroactive protection of pending transfer")
		}
		f.blocked(t)
	}
}

func TestKnownPolicyMismatchStillProtectsExistingWork(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.local.Head = policy(f.local.Head)
	j := f.open(t)
	_, err := j.Reserve(ctx, 1, f.r.Decision, f.local.tip())
	denied(t, err)
	_, err = j.Prepare(ctx, 1, 1, f.r, forbidden(t))
	denied(t, err)
	if f.state(t).Hold.Request != f.r {
		t.Fatal("local precondition failure dropped the request")
	}
	f.blocked(t)
}

func TestLocalEvidenceChangesDuringClaim(t *testing.T) {
	f := newFixture(t)
	j := f.open(t)
	j.Inspect = func(ctx context.Context, p datajournal.Pin) (Local, error) {
		if f.holds.key.Generation > 1 {
			return Local{}, private
		}
		return f.inspect(ctx, p)
	}
	_, err := j.Prepare(t.Context(), 1, 1, f.r, forbidden(t))
	denied(t, err)
	f.blocked(t)
}
