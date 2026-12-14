package evidence

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMigrationReceiptsArePhaseSpecific(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run([]string{"single", "incremental"}[count-1], func(t *testing.T) {
			ctx := t.Context()
			a, b, p := setup(t, Instruction)
			p.Subject = checkpoint("target")
			p.Verification = Verification{"migration-initial", genesis(), instant + 60}
			p.Migration = inventory(t, count)
			initial := p
			final := initial
			final.ID = id("final")
			final.Verification.Phase = "migration-final"
			if count == 2 {
				final.Subject.Sequence, final.Subject.Tip = 4, p.Migration.Source.Tip
				final.Subject.Record, final.Subject.Commit = hash("target-D2"), hash("target-outer2")
			}

			firstReq := issue(t, a, b, initial)
			first, err := b.controller().Receive(ctx, initial, firstReq, audit)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.controller().Record(ctx, initial, first); err != nil {
				t.Fatal(err)
			}
			finalReq := issue(t, a, b, final)
			if decode(t, firstReq).Nonce == decode(t, finalReq).Nonce {
				t.Fatal("nonce reused across phases")
			}
			for _, wrong := range []Plan{initial, final} {
				packet := firstReq
				if wrong == initial {
					packet = finalReq
				}
				raw, err := b.controller().Receive(ctx, wrong, packet, audit)
				rejected(t, raw, err)
			}
			rejected(t, nil, a.controller().Record(ctx, final, first))
			r := decode(t, first)
			r.Plan = responsePlan(final)
			r.Nonce = decode(t, finalReq).Nonce
			r.Result.Actual = final.Subject
			rejected(t, nil, a.controller().Record(ctx, final, b.signFrame(t, r)))

			for _, change := range []func(*frame){
				func(f *frame) { f.Migration.Manifest = hash("other") },
				func(f *frame) { f.Migration.Source.Commit = hash("other") },
				func(f *frame) { f.Migration.Mandate = hash("other") },
				func(f *frame) { f.Migration.First.Digest = hash("other") },
				func(f *frame) { f.Migration.Count++ },
				func(f *frame) { f.Verification.Phase = "migration-initial" },
			} {
				f := decode(t, finalReq)
				change(&f)
				raw, err := b.controller().Receive(ctx, final, a.signFrame(t, f), audit)
				rejected(t, raw, err)
			}
			last, err := b.controller().Receive(ctx, final, finalReq, audit)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.controller().Record(ctx, final, last); err != nil {
				t.Fatal(err)
			}
			rejected(t, nil, a.controller().Record(ctx, initial, last))
			if bytes.Equal(first, last) {
				t.Fatal("shared receipt")
			}
		})
	}
}

func TestOrderedManifest(t *testing.T) {
	want := inventory(t, 2)
	for _, change := range []func([]Range){
		func(r []Range) { r[0], r[1] = r[1], r[0] },
		func(r []Range) { r[0].Base = r[1].Tip },
		func(r []Range) { r[1].Base = hash("gap")[:40] },
		func(r []Range) { r[1].Tip = hash("different")[:40] },
		func(r []Range) { r[1].Number = 3 },
		func(r []Range) { r[1].Record = r[0].Record },
		func(r []Range) { r[1].Record = hash("wrong-last-record") },
		func(r []Range) { r[0].Length = 1<<30 + 1 },
		func(r []Range) { r[1].Length = 0 },
		func(r []Range) { r[0].Digest = "" },
	} {
		r := ranges()
		change(r)
		if _, err := BindManifest(want.Source, want.Target, want.Mandate, r); err != ErrInvalid {
			t.Fatal("invalid original inventory accepted")
		}
	}
	for _, r := range [][]Range{nil, ranges()[:1], make([]Range, maxRanges+1)} {
		if _, err := BindManifest(want.Source, want.Target, want.Mandate, r); err != ErrInvalid {
			t.Fatal("invalid range count accepted")
		}
	}
	r := ranges()
	r[1].Digest = hash("other-increment")
	changed, err := BindManifest(want.Source, want.Target, want.Mandate, r)
	if err != nil || changed.Manifest == want.Manifest {
		t.Fatal("digest did not bind incremental bytes")
	}
	r[0].Length, r[1].Length = 1<<30, 1<<30
	if _, err := BindManifest(want.Source, want.Target, want.Mandate, r); err != nil {
		t.Fatal("individual bound applied to total history")
	}
}

func TestComparisonChallenge(t *testing.T) {
	for _, kind := range []string{"creation", "extension", "fork", "stale", "missing-floor", "unequal-head", "unconfirmed"} {
		t.Run(kind, func(t *testing.T) {
			a, b, p := setup(t, Comparison)
			p.Subject = pending()
			if kind == "creation" {
				p.Subject = genesis()
			}
			req := issue(t, a, b, p)
			r := Result{Outcome: "extension", Floor: checkpoint("target"), Actual: p.Subject, Observed: instant}
			switch kind {
			case "creation":
				r.Outcome, r.Floor = "creation", Checkpoint{}
			case "fork":
				r.Floor = p.Subject
				r.Floor.Commit = hash("fork")
			case "stale":
				r.Observed--
			case "missing-floor":
				r.Floor = Checkpoint{}
			case "unequal-head":
				r.Actual.Record = hash("other")
			case "unconfirmed":
				r.Outcome = "unknown"
			}
			reply, err := b.controller().Receive(t.Context(), p, req, func(context.Context, Plan) (Result, error) { return r, nil })
			if kind != "creation" && kind != "extension" {
				rejected(t, reply, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f := decode(t, reply)
			f.RequestDigest = hash("different-challenge")
			rejected(t, nil, a.controller().Record(t.Context(), p, b.signFrame(t, f)))
			a.clock = p.Expires
			rejected(t, nil, a.controller().Record(t.Context(), p, reply))
		})
	}
}

func TestPurposeRequirements(t *testing.T) {
	for _, tc := range []struct {
		name, purpose string
		change        func(*Plan)
	}{
		{"role alias", Invitation, func(p *Plan) { p.Audience.Fingerprint = p.Issuer.Fingerprint }},
		{"transport key alias", Invitation, func(p *Plan) { p.Subject.Root = p.Issuer.Fingerprint }},
		{"recipient key alias", Invitation, func(p *Plan) { p.Grant.Recipient = p.Audience.Fingerprint }},
		{"unknown role", Invitation, func(p *Plan) { p.Grant.Access = "owner" }},
		{"absent recipient", Invitation, func(p *Plan) { p.Grant.Recipient = "" }},
		{"pending grant", Invitation, func(p *Plan) { p.Subject = pending() }},
		{"mixed grant", Instruction, func(p *Plan) { p.Grant = Grant{hash("recipient"), "reader"} }},
		{"missing target", Instruction, func(p *Plan) { p.Verification.Authorization.Target = "" }},
		{"different previous tip", Instruction, func(p *Plan) { p.Verification.Authorization.Tip = hash("wrong")[:40] }},
		{"policy expires first", Instruction, func(p *Plan) { p.Verification.PolicyExpires = p.Expires - 1 }},
		{"receipt as request", Instruction, func(p *Plan) { p.Purpose = Receipt }},
		{"missing proof", Closure, func(p *Plan) { p.Closure.Proof = "" }},
		{"missing writers", Closure, func(p *Plan) { p.Closure.Writers = "" }},
		{"missing transfer", Closure, func(p *Plan) { p.Closure.Transfers = "" }},
		{"missing fence", Closure, func(p *Plan) { p.Closure.Fence = "" }},
		{"stale comparison", Closure, func(p *Plan) { p.Closure.ComparedAt = p.Closure.ResolvedAt }},
		{"timeout", Closure, func(p *Plan) { p.Closure.Method = "timeout" }},
		{"unknown mandate", Order, func(p *Plan) { p.Migration.Mandate = "" }},
		{"missing manifest", Order, func(p *Plan) { p.Migration.Manifest = "" }},
		{"same root", Order, func(p *Plan) { p.Migration.Source.Root = p.Subject.Root }},
		{"redirected", Order, func(p *Plan) { p.Subject.Destination = hash("other") }},
		{"ref too long", Comparison, func(p *Plan) { p.Subject.Ref = "refs/heads/" + strings.Repeat("x", 1024) }},
		{"missing ref", Comparison, func(p *Plan) { p.Subject.Ref = "refs/heads/" }},
		{"bad format", Comparison, func(p *Plan) { p.Subject.Inner = "sha256" }},
		{"mixed purpose", Comparison, func(p *Plan) { p.Verification.Phase = "creation" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, p := setup(t, tc.purpose)
			tc.change(&p)
			a.plans[p] = true
			raw, err := a.controller().Issue(t.Context(), p)
			if raw != nil || err != ErrInvalid {
				t.Fatal("invalid plan accepted")
			}
		})
	}
}

func TestHostEvidenceCannotBeReplacedByOneSignature(t *testing.T) {
	for _, purpose := range []string{Order, Closure, Invitation} {
		t.Run(purpose, func(t *testing.T) {
			a, b, p := setup(t, purpose)
			req := issue(t, a, b, p)
			// A valid operator signature cannot stand in for local evidence.
			delete(b.plans, p)
			reply, err := b.controller().Receive(t.Context(), p, req, audit)
			rejected(t, reply, err)
			if err != ErrTrust {
				t.Fatal("missing host evidence did not block authentication")
			}
			if _, _, err := b.Load(t.Context(), p.ID); err == nil {
				t.Fatal("unreviewed operation persisted")
			}
			if purpose == Order {
				rejected(t, nil, a.controller().Record(t.Context(), p, req))
				b.plans[p] = true
				reply, err = b.controller().Receive(t.Context(), p, req, func(context.Context, Plan) (Result, error) {
					return Result{Outcome: "approved"}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				rejected(t, nil, a.controller().Record(t.Context(), p, a.signFrame(t, decode(t, reply))))
			}
		})
	}
}
