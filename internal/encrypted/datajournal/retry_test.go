//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"fmt"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func (f *fixture) race(t *testing.T, label string) Attempt {
	t.Helper()
	f.prepare(t)
	a := f.dispatch(t).Last()
	f.now += 2
	r := f.receipt(child(a.View.Head, hash("competitor"), label))
	r.Closure.Method = "barrier"
	s, err := f.reconcile(t, r)
	must(t, err)
	if s.Last().Phase != Lost || s.Last().Dispatch != a.Dispatch || s.Last().Receipt != r {
		t.Fatal("wrong race disposition")
	}
	return f.restart(t).Last()
}

func (f *fixture) rebuild(a Attempt, label string) {
	f.r.RetryOf = a.Attempt
	f.r.Attempt = short("retry" + label)
	f.p.View.Head = a.Receipt.Head
	f.p.View.Audit = hash("new view" + label)
	f.p.Child = child(a.Receipt.Head, a.Authority.Writer, "rebuilt"+label)
	f.r.Tip = f.p.Child.Head.Tip
	f.p.Audit = hash("new audit" + label)
}

func TestBoundedOrdinaryRebuild(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.r.Authority.Automatic = true
	for i := 1; i <= MaxAttempts; i++ {
		label := fmt.Sprint(i)
		lost := f.race(t, label)
		if lost.Number != i {
			t.Fatal("lost retry counter")
		}
		_, err := f.journal().CheckReplay(t.Context(), f.v.seal.Generation, Replay{lost.View.Head.Tip, lost.Tip, lost.Receipt.Head.Tip})
		must(t, err)
		f.rebuild(lost, label)
	}
	_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, forbidden(t))
	reject(t, err, ErrLimit)
	if len(f.restart(t).Attempts) != MaxAttempts {
		t.Fatal("retry budget reset")
	}
}

func TestNoReusedUploadOrChangedRetryAuthority(t *testing.T) {
	f := newFixture(t, Ordinary)
	a := f.race(t, "winner")
	f.rebuild(a, "next")
	for _, change := range []func(*Request){
		func(r *Request) { r.RetryOf = "" },
		func(r *Request) { r.RetryOf = short("wrong") },
		func(r *Request) { r.Attempt = a.Attempt },
		func(r *Request) { r.Authority.Grant = hash("other") },
		func(r *Request) { r.Authority.Limits = hash("other") },
		func(r *Request) { r.Authority.Writer = hash("other") },
		func(r *Request) { r.Authority.Member = hash("other") },
		func(r *Request) { r.Authority.MaxAttempts-- },
		func(r *Request) { r.Authority.Automatic = true },
		func(r *Request) { r.Authority.Expires++ },
		func(r *Request) { r.Authority.Freshness = Independent },
	} {
		r := f.r
		change(&r)
		_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, r, forbidden(t))
		reject(t, err, ErrBlocked)
	}
	good := f.p
	for _, change := range []func(*Proposal){
		func(p *Proposal) { *p = a.Proposal },
		func(p *Proposal) { p.View.Head = policy(p.View.Head) },
		func(p *Proposal) { p.View.PolicyExpires++ },
		func(p *Proposal) { p.View.EpochKey = hash("other") },
		func(p *Proposal) { p.Child.Operation = a.Child.Operation },
		func(p *Proposal) { p.Child.Head.Record = a.Child.Head.Record },
		func(p *Proposal) { p.Child.Head.Commit = a.Child.Head.Commit },
	} {
		f.p = good
		change(&f.p)
		_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, f.build)
		if err != ErrChanged && err != ErrBlocked {
			t.Fatal("bad retry outcome")
		}
	}
	f.p = good
	f.prepare(t)
	f.dispatch(t)
	done, err := f.reconcile(t, f.receipt(f.p.Child))
	must(t, err)
	if done.Attempts[0] != a || done.Last().Phase != Confirmed || done.Last().Number != 2 {
		t.Fatal("prior attempt overwritten")
	}
}

func TestPolicyRaceRequiresReview(t *testing.T) {
	for _, mode := range []Mode{Ordinary, Guarded} {
		f := newFixture(t, mode)
		f.prepare(t)
		a := f.dispatch(t).Last()
		f.now++
		p := a.View.Head
		freeze := p
		freeze.Sequence++
		freeze.Commit, freeze.Record = hash("A2"), hash("A2 record")
		freeze.Target, freeze.Deadline = hash("signed target"), 300
		r := f.receipt(Child{Parent: p.Commit, Previous: p.Record, Head: freeze})
		_, err := f.reconcile(t, r)
		reject(t, err, ErrUnknown)
		r.Head = policy(p)
		r.Head.Epoch++
		r.Comparison = comparison(a.Intent, r.Head, f.now)
		done, err := f.reconcile(t, r)
		must(t, err)
		if done.Last().Phase != Lost || done.Last().Dispatch != a.Dispatch {
			t.Fatal("missing policy race")
		}
		f.rebuild(f.restart(t).Last(), "new policy")
		f.r.Mode = Ordinary
		f.r.Decision = Decision{}
		_, err = f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, forbidden(t))
		reject(t, err, ErrBlocked)
	}
}

func TestFreshGrantCannotRegressKnownLine(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	a := f.dispatch(t).Last()
	_, err := f.reconcile(t, f.receipt(a.Child))
	must(t, err)
	f.restart(t)
	f.r.Authority.Grant = hash("new authority")
	f.r.Attempt = short("new attempt")
	for _, head := range []evidence.Checkpoint{
		a.View.Head, child(a.View.Head, hash("other"), "fork").Head,
	} {
		f.p.View.Head = head
		f.p.Child = child(head, a.Authority.Writer, "second")
		f.r.Tip = f.p.Child.Head.Tip
		_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, f.build)
		reject(t, err, ErrChanged)
	}
	f.p.View.Head = policy(a.Child.Head)
	f.p.Child = child(f.p.View.Head, a.Authority.Writer, "second")
	f.r.Tip = f.p.Child.Head.Tip
	f.prepare(t)
}
