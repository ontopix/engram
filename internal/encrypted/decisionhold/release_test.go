//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

func TestVerifiedInclusionOnly(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	prepared := f.prepare(t)
	j := f.open(t)
	g := f.state(t).Generation
	_, err := j.Confirm(ctx, g, f.r.Decision.ID)
	denied(t, err)
	marked := f.dispatch(t, prepared)
	a := marked.Last()
	must(t, j.Protected().Host.CheckDecision(ctx, f.pin, f.r))
	changed := f.r
	changed.Authority.Limits = hash("more permissions")
	denied(t, j.Protected().Host.CheckDecision(ctx, f.pin, changed))
	// An unknown attempt with no read-back or a missing D is unresolved.
	_, err = j.Protected().Dispatch(ctx, marked.Generation, a.Attempt, f.update(a), f.gate)
	denied(t, err)
	denied(t, f.reconcile(t, datajournal.Receipt{Attempt: a.Attempt}))
	f.local.Head = a.Child.Head
	_, err = j.Confirm(ctx, g, f.r.Decision.ID)
	denied(t, err)
	_, err = j.Reconsider(ctx, g, f.next(), func(context.Context, Review) (string, error) {
		t.Fatal("review of pending transfer")
		return "", private
	})
	denied(t, err)
	f.blocked(t)

	back := receipt(a)
	back.Head = policy(back.Head)
	back.PolicyExpires++
	must(t, f.reconcile(t, back))
	f.local.Head = back.Head
	f.blocked(t)
	_, err = j.Confirm(ctx, g, short("other decision"))
	denied(t, err)
	_, err = j.Reconsider(ctx, g, f.next(), approved)
	denied(t, err)
	s, err := j.Confirm(ctx, g, f.r.Decision.ID)
	must(t, err)
	if s.Active() || len(s.Closed) != 1 || s.Closed[0].Review != "" || s.Closed[0].Audit != back.Audit {
		t.Fatal("wrong inclusion release")
	}
	_, err = j.Confirm(ctx, s.Generation, f.r.Decision.ID)
	denied(t, err)
	// A later ordinary equal-tip request must check authority and observe.
	reads := 0
	_, err = f.open(t).Protected().Prepare(ctx, f.data.key.Generation, f.ordinary(true),
		func(_ context.Context, _ datajournal.Pin, r datajournal.Request) (datajournal.Proposal, error) {
			reads++
			v := f.proposal(r).View
			v.Head, v.PolicyExpires = back.Head, back.PolicyExpires
			return datajournal.Proposal{View: v}, nil
		})
	must(t, err)
	if reads != 1 {
		t.Fatal("wrong post-release observation count")
	}
}

func TestDispatchChecksOriginalDecision(t *testing.T) {
	f := newFixture(t)
	s := f.prepare(t)
	a := s.Last()
	d, ctx := f.open(t).Protected(), t.Context()
	f.local.Head = policy(f.local.Head)
	_, err := d.Dispatch(ctx, s.Generation, a.Attempt, f.update(a),
		func(context.Context, datajournal.Pin, datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
			t.Fatal("gate reached on stale policy")
			return datajournal.Proposal{}, "", datajournal.Comparison{}, private
		})
	denied(t, err)
	f.local.Head = f.r.Decision.Base
	_, err = d.Dispatch(ctx, s.Generation, a.Attempt, f.update(a),
		func(ctx context.Context, p datajournal.Pin, i datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
			f.local.Head = policy(f.local.Head)
			return f.gate(ctx, p, i)
		})
	denied(t, err)
	state, err := d.Read(ctx)
	must(t, err)
	if state.Last().Phase != datajournal.Prepared {
		t.Fatal("exposure recorded after policy change")
	}
	f.blocked(t)
}

func TestExplicitDecisionAfterReconciliation(t *testing.T) {
	for _, stage := range []string{"reserved", "interrupted", "undispatched", "lost"} {
		t.Run(stage, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			switch stage {
			case "reserved":
				f.reserve(t)
			case "interrupted":
				_, err := f.open(t).Prepare(ctx, 1, 1, f.r, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
					return datajournal.Proposal{}, private
				})
				denied(t, err)
			case "undispatched":
				s := f.prepare(t)
				_, err := f.open(t).Protected().ClosePrepared(ctx, s.Generation, f.r.Attempt)
				must(t, err)
			case "lost":
				a := f.dispatch(t, f.prepare(t)).Last()
				back := receipt(a)
				back.Child.Operation = short("competitor")
				back.Child.Head.Commit, back.Child.Head.Record, back.Child.Head.Tip = hash("theirs"), hash("other"), commit("other").String()
				back.Child.Range.Tip = back.Child.Head.Tip
				back.Child.Range.Digest = hash("theirs")
				back.Head, back.Occurrences = back.Child.Head, 0
				f.now += 2
				// Exclusion by itself cannot close a possible dispatch.
				denied(t, f.reconcile(t, back))
				_, err := f.open(t).Reconsider(ctx, f.state(t).Generation, f.next(), approved)
				denied(t, err)
				back.Closure = datajournal.Closure{Attempt: a.Attempt, Operation: a.Child.Operation, Handle: a.Dispatch.Handle,
					Fence: hash("fence"), Method: "all-terminal", Proof: hash("proof"), ResolvedAt: f.now - 1}
				back.Comparison = datajournal.Comparison{Attempt: a.Attempt, Operation: a.Child.Operation,
					Digest: hash("comparison"), Head: back.Head, Observed: f.now, Expires: f.now + 60}
				must(t, f.reconcile(t, back))
				f.local.Head = back.Head
			}
			j, s := f.open(t), f.state(t)
			f.blocked(t)
			_, err := j.Confirm(ctx, s.Generation, f.r.Decision.ID)
			denied(t, err)
			f.local.Head = policy(f.local.Head)
			next := f.next()
			for _, bad := range []datajournal.Decision{f.r.Decision, {}, {ID: next.ID, Profile: next.Profile, Freshness: next.Freshness, Base: f.r.Decision.Base}} {
				_, err = j.Reconsider(ctx, s.Generation, bad, approved)
				denied(t, err)
			}
			for _, approve := range []Approve{nil,
				func(context.Context, Review) (string, error) { return hash("fake"), private },
				func(context.Context, Review) (string, error) { return "", nil },
			} {
				_, err = j.Reconsider(ctx, s.Generation, next, approve)
				denied(t, err)
			}
			f.blocked(t)
			got, err := j.Reconsider(ctx, s.Generation, next, func(_ context.Context, r Review) (string, error) {
				if r.Pin != f.pin || r.New != next || r.Generation != s.Generation || r.Accepted != f.local.tip() ||
					r.DataGeneration != f.data.key.Generation || r.Old != s.Hold || string(r.Attempt.Phase) != map[string]string{"lost": "lost", "undispatched": "undispatched"}[stage] {
					t.Fatal("review not bound to exact old disposition")
				}
				return hash("explicit"), nil
			})
			must(t, err)
			if got.Active() || len(got.Closed) != 1 || got.Closed[0].Review != next.ID {
				t.Fatal("missing explicit release")
			}
			d := f.open(t).Protected()
			must(t, d.Host.CheckDecision(ctx, f.pin, f.ordinary(true)))
			_, err = d.CheckReplay(ctx, f.data.key.Generation, datajournal.Replay{Base: f.local.Accepted[0].String(), Tip: f.local.tip(), Onto: f.local.Head.Tip})
			must(t, err)
			if stage == "interrupted" {
				// Neither the spent attempt nor its original grant is in E6.
				for _, reuse := range []string{"attempt", "grant"} {
					r := f.ordinary(false)
					if reuse == "attempt" {
						r.Attempt = f.r.Attempt
					} else {
						r.Authority.Grant = f.r.Authority.Grant
					}
					_, err = d.Prepare(ctx, f.data.key.Generation, r, forbidden(t))
					denied(t, err)
				}
			}
			for _, id := range []string{next.ID, s.Hold.Decision.ID} {
				d := next
				d.ID = id
				_, err = j.Reserve(ctx, got.Generation, d, f.local.tip())
				denied(t, err)
			}
		})
	}
}

func TestIndependentCannotBeDowngraded(t *testing.T) {
	f := newFixture(t)
	f.r.Decision.Freshness, f.r.Authority.Freshness = datajournal.Independent, datajournal.Independent
	f.reserve(t)
	next := f.next()
	next.Freshness = datajournal.Continuity
	_, err := f.open(t).Reconsider(t.Context(), 2, next, approved)
	denied(t, err)
	f.blocked(t)
}

func TestStaleReviewCannotRelease(t *testing.T) {
	for _, change := range []string{"policy", "checkout", "lock"} {
		f := newFixture(t)
		f.reserve(t)
		_, err := f.open(t).Reconsider(t.Context(), 2, f.next(), func(ctx context.Context, r Review) (string, error) {
			switch change {
			case "policy":
				f.local.Head = policy(f.local.Head)
			case "checkout":
				f.local.Accepted[1] = commit("replaced")
			case "lock":
				f.locked = false
			}
			return approved(ctx, r)
		})
		denied(t, err)
		if !f.state(t).Active() {
			t.Fatal("review released changed work")
		}
	}
}
