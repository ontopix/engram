//go:build darwin && arm64 && !ios

package adminjournal

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// U: multiple excluded P candidates for one future epoch. The active ring
// remains identical until the exact replacement and independent checks.
func TestSupersessionRun(t *testing.T) {
	f := paused(t)
	initial := f.s.Floor
	var retired []access.Retirement
	var targets []string
	for _, label := range []string{"first", "second", "third"} {
		a := f.proposal(label, true)
		f.addWriter(&a, label)
		f.authorize(a)
		r := f.expose()
		f.restart()
		if !f.s.Frozen() || f.s.Floor != initial || f.s.Pending != a.Authorization || f.s.current().ExposedAt == 0 {
			t.Fatal("lost hold or exposure")
		}
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("too soon", true), accept[Approval]))
		f.denied(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), accept[Comparison]))
		x := f.closure("all-terminal")
		if label == "second" {
			x.Method = "barrier"
		}
		f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
		retired = append(retired, a.Fresh...)
		targets = append(targets, a.Authorization.Target)
		f.restart()
		if f.s.Pending != a.Authorization || !f.s.Frozen() || !slices.Equal(f.s.Retired, retired) ||
			!slices.Equal(f.s.Discarded, targets) || f.s.current() != nil {
			t.Fatal("closure lost obligations")
		}
		f.denied(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
		f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, r, accept[Release]))
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("unchanged", false), accept[Approval]))
	}
	for _, target := range targets {
		a := f.proposal("retry", true)
		a.Authorization.Target = target
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	}
	for _, key := range retired {
		if key.Epoch != 2 {
			t.Fatal("retirement epoch changed")
		}
		// Every key is forbidden even in a different role.
		a := f.proposal("reuse", true)
		a.Proposed.Epochs[1] = key.Fingerprint
		a.Fresh[0].Fingerprint = key.Fingerprint
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	}
	a := f.proposal("rotation", true)
	a.Independent = Comparison{}
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	a.Independent = f.compare(a.Attempt, a.Parent, "fresh")
	a.Independent.Observed = f.now - 1
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	a.Independent.Observed = f.now
	f.authorize(a)
	r := f.expose()
	x := f.keep(r)
	f.restart()
	f.denied(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), accept[Comparison]))
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, x, reject[Confirmation]))
	f.restart()
	if f.s.Floor != initial || f.s.current().Denial.Head != r.Result {
		t.Fatal("failed audit bypassed restriction")
	}
	f.denied(f.j.Close(f.ctx, f.s.Generation, f.closure("barrier"), accept[Closure]))
	f.restart()
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, x, accept[Confirmation]))
	if !f.s.Frozen() || f.s.Floor != r.Result || f.s.Floor.Epoch != 2 || f.s.Floor.Tip != initial.Tip ||
		f.s.Pending != (evidence.Checkpoint{}) || !slices.Equal(f.s.Active.Epochs, a.Proposed.Epochs) {
		t.Fatal("wrong activation")
	}
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, x, accept[Confirmation]))
	f.denied(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), reject[Comparison]))
	f.resume(r)
	f.restart()
	if !slices.Equal(f.s.Retired, retired) || len(f.s.Changes) != 4 || f.s.Frozen() {
		t.Fatal("resume lost history")
	}
	for _, c := range f.s.Changes {
		if c.ExposedAt == 0 || c.Exposure.Head != c.Approval.Authorization || c.Approval.Proposed.Epochs[0] != digest("K1") {
			t.Fatal("exposure inventory lost")
		}
	}
	// A discarded target is still forbidden after activation.
	f.freeze("again")
	f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
	a = f.proposal("later", false)
	a.Authorization.Target = targets[0]
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	a = f.proposal("later epoch", true)
	a.Proposed.Epochs[2], a.Fresh[0].Fingerprint = retired[0].Fingerprint, retired[0].Fingerprint
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
}

func TestClosureRequiresCompleteIndependentEvidence(t *testing.T) {
	f := paused(t)
	f.authorize(f.proposal("lost P", true))
	r := f.expose()
	x := f.closure("all-terminal")
	f.denied(f.j.Close(f.ctx, f.s.Generation, x, reject[Closure]))
	f.restart()
	for _, mutate := range []func(*Closure){
		func(x *Closure) { x.Receipt = "" },
		func(x *Closure) { x.ChildAudit = digest("no competing data child") },
		func(x *Closure) { x.Operator = "" },
		func(x *Closure) { x.Attempt = short("other") },
		func(x *Closure) { x.Authorization.Target = digest("other") },
		func(x *Closure) { x.Scope = digest("reduced") },
		func(x *Closure) { x.Transfers = digest("missing handle") },
		func(x *Closure) { x.Writers = digest("missing writer") },
		func(x *Closure) { x.IntendedPolicy = digest("other") },
		func(x *Closure) { x.Fence = "" },
		func(x *Closure) { x.Proof = "" },
		func(x *Closure) { x.Method = "rejected" },
		func(x *Closure) { x.Comparison = "" },
		func(x *Closure) { x.Comparison = f.s.current().Exposure.Digest },
		func(x *Closure) { x.ComparedAt = x.ResolvedAt },
		func(x *Closure) { x.ResolvedAt = f.s.current().ExposedAt - 1 },
		func(x *Closure) { x.ComparedAt = f.now + 1 },
		func(x *Closure) { x.Expires = f.now },
		func(x *Closure) { x.Head = r.Result },
		func(x *Closure) { x.Head.Commit = digest("different A") },
	} {
		bad := x
		mutate(&bad)
		f.denied(f.j.Close(f.ctx, f.s.Generation, bad, accept[Closure]))
	}
	f.restart()
	if f.s.current() == nil || f.s.current().ExposedAt == 0 || len(f.s.Retired) != 0 {
		t.Fatal("incorrect closure")
	}
	f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
}

func TestInterruptedAuthorizationAndAbandonment(t *testing.T) {
	f := paused(t)
	a := f.proposal("lost A", false)
	f.addWriter(&a, "new")
	f.prepare(a)
	f.denied(f.j.ConfirmAuthorization(f.ctx, f.s.Generation, authReadback(a), accept[Inclusion]))
	f.denied(f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(a), reject[Dispatch]))
	f.ok(f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(a), accept[Dispatch]))
	f.restart()
	f.denied(f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(a), accept[Dispatch]))
	f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, f.release(), accept[Release]))
	i := authReadback(a)
	i.Head.Deadline++
	f.denied(f.j.ConfirmAuthorization(f.ctx, f.s.Generation, i, accept[Inclusion]))
	f.now = a.Authorization.Deadline
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("premature", true), accept[Approval]))
	f.restart()
	f.ok(f.j.ConfirmAuthorization(f.ctx, f.s.Generation, authReadback(a), accept[Inclusion]))
	f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, f.release(), accept[Release]))
	x := f.closure("no-handoff")
	f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
	f.restart()
	if !f.s.Frozen() || f.s.Pending != a.Authorization || f.s.Changes[0].ExposedAt != 0 || !slices.Equal(f.s.Retired, a.Fresh) {
		t.Fatal("unexpected disposition after A-only closure")
	}
	f.authorize(f.proposal("replacement", true))
}

func TestImmutableReviewAndProofConsumption(t *testing.T) {
	f := paused(t)
	a := f.proposal("grant", false)
	f.addWriter(&a, "new")
	for _, mutate := range []func(*Approval){
		func(a *Approval) { a.Parent.Tip = digest("stale")[:40] },
		func(a *Approval) { a.Authorization.Tip = digest("other")[:40] },
		func(a *Approval) { a.Authorization.Epoch++ },
		func(a *Approval) { a.Authorization.Binding.Root = digest("new root") },
		func(a *Approval) { a.Fresh = a.Fresh[:1] },
		func(a *Approval) { a.Fresh[0].Role = access.RecoveryKey },
		func(a *Approval) { a.Fresh[0].Epoch++ },
		func(a *Approval) { a.Proofs = nil },
		func(a *Approval) { a.Proofs[0].Expires = f.now },
		func(a *Approval) { a.Proofs[0].Writer = "" },
		func(a *Approval) { a.Proofs[0].Recipient = digest("other") },
		func(a *Approval) { a.Proofs[0].Receipt = "" },
		func(a *Approval) { a.Proposed.Epochs[0] = digest("new K1") },
		func(a *Approval) { a.Proposed.Members[0].Writer = a.Proposed.Members[1].Writer },
	} {
		bad := f.proposal("grant", false)
		f.addWriter(&bad, "new")
		mutate(&bad)
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, bad, accept[Approval]))
	}
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, reject[Approval]))
	f.restart()
	if len(f.s.Spent) != 0 {
		t.Fatal("partial mutation")
	}
	expected := f.proposal("grant", false)
	f.addWriter(&expected, "new")
	f.ok(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, func(_ context.Context, before State, x Approval) error {
		if !reflect.DeepEqual(expected, x) {
			t.Fatal("verifier saw a different intent")
		}
		x.Proofs[0].Nonce = ""
		x.Proposed.Members[0].Writer = ""
		before.Active.Epochs[0] = ""
		a.Proposed.Members[0].Recipient = ""
		return nil
	}))
	f.s.current().Approval.Proposed.Epochs[0] = ""
	f.restart()
	if !reflect.DeepEqual(f.s.current().Approval, expected) || !slices.Equal(f.s.Spent, []string{expected.Proofs[0].Nonce}) {
		t.Fatal("review changed or proof not consumed")
	}
	x := f.closure("no-handoff")
	f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
	f.restart()
	b := f.proposal("new grant", false)
	f.addWriter(&b, "new")
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, b, accept[Approval]))
	b.Proofs[0].Nonce = digest("new nonce")
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, b, accept[Approval]))
	b.Proofs[0].Receipt = digest("new receipt")
	f.authorize(b)
	r := f.expose()
	result := f.keep(r)
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, accept[Confirmation]))
	f.resume(r)
	if f.s.Floor.Epoch != 1 || !slices.Equal(f.s.Active.Epochs, base().Active.Epochs) {
		t.Fatal("grant changed historical keys")
	}
}

func TestAbandonedCustodianAndCrossRoleReuse(t *testing.T) {
	f := paused(t)
	a := f.replace()
	f.authorize(a)
	f.expose()
	x := f.closure("barrier")
	f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
	f.restart()
	if !slices.Equal(f.s.Retired, a.Fresh) || len(f.s.Retired) != 4 {
		t.Fatal("missing epoch, custodian, member or writer retirement")
	}
	for _, key := range f.s.Retired {
		next := f.proposal("new custody", true)
		next.Proposed.Recovery = key.Fingerprint
		next.Verifier = key.Fingerprint
		next.Fresh = append(next.Fresh, access.Retirement{Role: access.RecoveryKey, Epoch: 2, Fingerprint: key.Fingerprint})
		next.Proofs = []Proof{proof(Member{Recipient: key.Fingerprint}, "new custodian", f.now)}
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, next, accept[Approval]))
	}
	// A replacement may keep the active keys, including the old custodian.
	f.authorize(f.proposal("preserve accepted", true))
}

func TestWriterKeyChangeAndDemotionPreserveEpoch(t *testing.T) {
	f := paused(t)
	old := f.s.Active.Members[0]
	a := f.proposal("change signing key", false)
	m := &a.Proposed.Members[0]
	m.Writer = digest("replacement writer")
	a.Fresh = []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: m.Writer}}
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	a.Proofs = []Proof{proof(*m, "new writer", f.now)}
	f.authorize(a)
	r := f.expose()
	x := f.keep(r)
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, x, accept[Confirmation]))
	f.resume(r)
	f.freeze("demote")
	f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
	b := f.proposal("demotion", false)
	b.Proposed.Members[0].Writer = ""
	f.authorize(b)
	r = f.expose()
	x = f.keep(r)
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, x, accept[Confirmation]))
	f.resume(r)
	f.restart()
	if f.s.Floor.Epoch != 1 || f.s.Active.Members[0].Writer != "" {
		t.Fatal("demotion changed epoch or retained writer")
	}
	f.freeze("promote")
	f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
	for _, writer := range []string{old.Writer, m.Writer} {
		c := f.proposal("promote", false)
		c.Proposed.Members[0].Writer = writer
		c.Fresh = []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: writer}}
		c.Proofs = []Proof{proof(c.Proposed.Members[0], "new proof", f.now)}
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, c, accept[Approval]))
	}
}
