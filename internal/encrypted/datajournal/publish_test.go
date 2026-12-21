//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"context"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func forbidden(t *testing.T) Build {
	t.Helper()
	return func(context.Context, Pin, Request) (Proposal, error) {
		t.Fatal("unexpected observation")
		return Proposal{}, failure
	}
}

func TestDecisionBeforeAnyObservation(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"missing-hold":  func(f *fixture) { f.held = Request{} },
		"other-hold":    func(f *fixture) { f.held.Tip = object(f.pin.Inner, "other") },
		"blocked":       func(f *fixture) { f.blocked = true },
		"automatic":     func(f *fixture) { f.r.Authority.Automatic = true },
		"unbounded":     func(f *fixture) { f.r.Authority.MaxAttempts = 2 },
		"downgrade":     func(f *fixture) { f.r.Mode = Ordinary },
		"unknown":       func(f *fixture) { f.r.Mode = "release" },
		"stale":         func(f *fixture) { f.r.Authority.Expires = f.now },
		"plaintext":     func(f *fixture) { f.r.Decision.Profile = "plain" },
		"wrong-binding": func(f *fixture) { f.r.Decision.Base.Destination = hash("elsewhere") },
		"weak":          func(f *fixture) { f.r.Authority.Freshness = Continuity },
		"absence":       func(f *fixture) { f.r.Decision = Decision{} },
		"pending":       func(f *fixture) { f.r.Decision.Base.Target = hash("freeze") },
		"bad-attempt":   func(f *fixture) { f.r.Attempt = strings.Repeat("0", 32) },
		"bad-limits":    func(f *fixture) { f.r.Authority.Limits = "" },
		"changed-tip":   func(f *fixture) { f.r.Tip = object(f.pin.Inner, "descendant") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, Guarded)
			change(f)
			_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, forbidden(t))
			if err == nil || len(f.restart(t).Attempts) != 0 {
				t.Fatal("invalid guard admitted")
			}
		})
	}
}

func TestHeldWorkAndReplay(t *testing.T) {
	for _, scenario := range []string{"interrupted", "precondition", "guarded-loss", "prepared", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, Guarded)
			ctx := t.Context()
			switch scenario {
			case "interrupted", "precondition":
				_, err := f.journal().Prepare(ctx, f.v.seal.Generation, f.r, func(_ context.Context, p Pin, r Request) (Proposal, error) {
					if r != f.held || f.pin != p {
						t.Fatal("first observation without exact hold")
					}
					if scenario == "interrupted" {
						return Proposal{}, failure
					}
					v := f.p.View
					v.Head = policy(v.Head) // same inner bytes
					return Proposal{View: v}, nil
				})
				if scenario == "interrupted" {
					reject(t, err, ErrBlocked)
				} else {
					reject(t, err, ErrBase)
				}
				if len(f.restart(t).Attempts) != 0 {
					t.Fatal("created an upload on precondition failure")
				}
			default:
				f.prepare(t)
				if scenario != "prepared" {
					f.dispatch(t)
				}
				if scenario == "guarded-loss" {
					f.now++
					r := f.receipt(child(f.p.View.Head, hash("other"), "winner"))
					s, err := f.reconcile(t, r)
					must(t, err)
					if s.Last().Phase != Lost {
						t.Fatal("expected reconciled exclusion")
					}
					_, err = f.journal().Prepare(ctx, s.Generation, f.r, forbidden(t))
					reject(t, err, ErrBlocked)
				}
			}
			s := f.restart(t)
			if f.held != f.r {
				t.Fatal("hold cleared by data journal")
			}
			for _, tip := range []string{f.r.Tip, object(f.pin.Inner, "descendant")} {
				req := Request{Attempt: short("new"), Authority: f.r.Authority, Mode: Ordinary, Tip: tip}
				req.Authority.Grant = hash("automatic")
				req.Authority.Automatic = true
				_, err := f.journal().Prepare(ctx, s.Generation, req, forbidden(t))
				reject(t, err, ErrBlocked)
				for _, onto := range []string{tip, object(f.pin.Inner, "divergence")} {
					_, err = f.journal().CheckReplay(ctx, s.Generation, Replay{f.p.View.Head.Tip, tip, onto})
					reject(t, err, ErrBlocked)
				}
			}
		})
	}
}

func TestUnresolvedBlocksWithoutHostHold(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	for _, phase := range []Phase{Prepared, Unknown} {
		if phase == Unknown {
			f.dispatch(t)
		}
		s := f.restart(t)
		req := newFixture(t, Guarded).r
		req.Attempt = short("different")
		req.Authority.Grant = hash("different")
		f.held = req
		_, err := f.journal().Prepare(t.Context(), s.Generation, req, forbidden(t))
		reject(t, err, ErrBlocked)
		f.held = Request{}
		_, err = f.journal().CheckReplay(t.Context(), s.Generation, Replay{f.p.View.Head.Tip, f.r.Tip, f.r.Tip})
		reject(t, err, ErrBlocked)
	}
	f.denyRead = true
	_, err := f.journal().Reconcile(t.Context(), f.v.seal.Generation, f.r.Attempt, func(context.Context, Pin, Intent, Dispatch) (Receipt, error) {
		t.Fatal("observation without separate permission")
		return Receipt{}, failure
	})
	reject(t, err, ErrBlocked)
}

func TestEqualTipsStillRequireLiveRole(t *testing.T) {
	for _, scenario := range []string{"authorized", "revoked", "pending", "expired", "stale-member", "new-binding", "no-audit", "data"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, Ordinary)
			v := f.p.View
			v.Head = policy(v.Head)
			f.r.Tip = v.Head.Tip
			p := Proposal{View: v}
			switch scenario {
			case "revoked":
				p.View.Writer = ""
			case "pending":
				p.View.Head.Target = hash("authorization")
			case "expired":
				p.View.PolicyExpires = f.now
			case "stale-member":
				p.View.Member = hash("other")
			case "new-binding":
				p.View.Head.Channel = short("elsewhere")
			case "no-audit":
				p.View.Audit = ""
			case "data":
				p.Child = f.p.Child
			}
			calls := 0
			s, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, func(context.Context, Pin, Request) (Proposal, error) {
				calls++
				return p, nil
			})
			if (err == nil) != (scenario == "authorized") || calls != 1 || s.Last().Pending() || len(f.restart(t).Attempts) != 0 {
				t.Fatal("equal-tip authorization bypass")
			}
		})
	}
}

func TestCandidatePreconditions(t *testing.T) {
	for name, change := range map[string]func(*Proposal){
		"parent":         func(p *Proposal) { p.Child.Parent = hash("other") },
		"previous":       func(p *Proposal) { p.Child.Previous = hash("other") },
		"revision":       func(p *Proposal) { p.Child.Head.Revision++ },
		"epoch":          func(p *Proposal) { p.Child.Head.Epoch++ },
		"signed-policy":  func(p *Proposal) { p.Child.Head.Policy = hash("other") },
		"signed-target":  func(p *Proposal) { p.Child.Head.Target = hash("other") },
		"height":         func(p *Proposal) { p.Child.Head.Sequence++ },
		"writer":         func(p *Proposal) { p.Child.Writer = hash("other") },
		"operation":      func(p *Proposal) { p.Child.Operation = hash("bad width") },
		"artifact":       func(p *Proposal) { p.Audit = "" },
		"full":           func(p *Proposal) { p.Child.Range.Base = "" },
		"format":         func(p *Proposal) { p.Child.Range.Format = "sha256" },
		"base":           func(p *Proposal) { p.Child.Range.Base = object("sha1", "other") },
		"tip":            func(p *Proposal) { p.Child.Range.Tip = object("sha1", "other") },
		"digest":         func(p *Proposal) { p.Child.Range.Digest = "" },
		"length":         func(p *Proposal) { p.Child.Range.Length = 0 },
		"oversize":       func(p *Proposal) { p.Child.Range.Length = 1<<30 + 1 },
		"not-descending": func(p *Proposal) { p.Child.Range.Tip = p.Child.Range.Base },
		"no-epoch-key":   func(p *Proposal) { p.View.EpochKey = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, Ordinary)
			change(&f.p)
			_, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, f.build)
			reject(t, err, ErrInvalid)
			if f.restart(t).Last().Pending() {
				t.Fatal("invalid intent persisted")
			}
		})
	}
}

func TestDispatchBindsActualUpdate(t *testing.T) {
	f := newFixture(t, Guarded)
	a := f.prepare(t).Last()
	for _, change := range []func(*outergit.Update){
		func(u *outergit.Update) { u.Expected = "" },
		func(u *outergit.Update) { u.Expected = hash("other") },
		func(u *outergit.Update) { u.Tip = hash("other") },
		func(u *outergit.Update) { u.Kind = outergit.Policy },
		func(u *outergit.Update) { u.Intermediate = hash("other") },
		func(u *outergit.Update) { u.Ref = "refs/heads/other" },
		func(u *outergit.Update) { u.Destination[0] ^= 1 },
		func(u *outergit.Update) { u.Format = "sha1" },
	} {
		u := f.update()
		change(&u)
		_, err := f.journal().Dispatch(t.Context(), f.v.seal.Generation, a.Attempt, u, f.gate)
		reject(t, err, ErrChanged)
		if f.restart(t).Last() != a {
			t.Fatal("changed on failed gate")
		}
	}
}

func TestDispatchRevalidates(t *testing.T) {
	for _, scenario := range []string{"policy", "role", "range", "operation", "denial", "missing-hold", "expired", "regression", "comparison", "foreign-proof", "no-handle", "error"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, Guarded)
			s := f.prepare(t)
			_, err := f.journal().Dispatch(t.Context(), s.Generation, f.r.Attempt, f.update(), func(ctx context.Context, p Pin, i Intent) (Proposal, string, Comparison, error) {
				v, h, c, err := f.gate(ctx, p, i)
				switch scenario {
				case "policy":
					v.View.Head = policy(v.View.Head)
				case "role":
					v.View.Writer = ""
				case "range":
					v.Child.Range.Digest = hash("other")
				case "operation":
					v.Child.Operation = short("other")
				case "denial":
					f.blocked = true
				case "missing-hold":
					f.held = Request{}
				case "expired":
					f.now = i.View.PolicyExpires
				case "regression":
					f.now--
				case "comparison":
					c = Comparison{}
				case "foreign-proof":
					c.Operation = short("other")
				case "no-handle":
					h = ""
				case "error":
					err = failure
				}
				return v, h, c, err
			})
			if err == nil || err == failure || f.restart(t).Last() != s.Last() {
				t.Fatal("dispatch bypass")
			}
		})
	}
}

func TestProtectStagingClockBeforeHandoff(t *testing.T) {
	f := newFixture(t, Ordinary)
	f.prepare(t)
	s := f.dispatch(t)
	if s.TimeFloor != 100 {
		t.Fatal("unexpected baseline")
	}
	f.now = 110
	_, err := f.journal().ProtectTime(t.Context(), s.Generation, f.r.Attempt, 120)
	reject(t, err, ErrTime)
	after, err := f.journal().Read(t.Context())
	must(t, err)
	if after.TimeFloor != 120 || after.Last() != s.Last() || after.Last().Phase != Unknown {
		t.Fatal("regression lost clock or exposure")
	}
	_, err = f.journal().ProtectTime(t.Context(), s.Generation, f.r.Attempt, 130)
	reject(t, err, ErrChanged)
	f.now = 121
	checked, err := f.journal().ProtectTime(t.Context(), after.Generation, f.r.Attempt, 120)
	must(t, err)
	if checked.Last() != s.Last() || checked.TimeFloor != 121 {
		t.Fatal("time protection changed disposition")
	}
}

func TestRetainTimeOnDeniedDelivery(t *testing.T) {
	for _, phase := range []Phase{Prepared, Unknown} {
		f := newFixture(t, Ordinary)
		s := f.prepare(t)
		if phase == Unknown {
			s = f.dispatch(t)
		}
		intent := s.Last().Intent
		j, ctx := f.journal(), t.Context()
		wrong := intent
		wrong.Child.Operation = short("other attempt")
		reject(t, j.RetainTime(ctx, wrong, 201), ErrChanged)
		reject(t, j.RetainTime(ctx, intent, 0), ErrTime)
		must(t, j.RetainTime(ctx, intent, 200))
		must(t, j.RetainTime(ctx, intent, 190))
		restored, err := f.journal().Read(ctx)
		must(t, err)
		if restored.Generation != s.Generation+1 || restored.TimeFloor != 200 || restored.Last() != s.Last() {
			t.Fatal("delivery refusal lost the deadline or changed exposure")
		}
		f.now = 190
		if phase == Prepared {
			_, err = j.Dispatch(ctx, restored.Generation, intent.Attempt, f.update(), f.gate)
		} else {
			_, err = j.ProtectTime(ctx, restored.Generation, intent.Attempt, 200)
		}
		reject(t, err, ErrTime)
	}
}
