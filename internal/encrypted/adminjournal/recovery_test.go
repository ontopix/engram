//go:build darwin && arm64 && !ios

package adminjournal

import (
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func writerChild(parent evidence.Checkpoint) evidence.Checkpoint {
	h := parent
	h.Sequence++
	h.Record, h.Commit, h.Tip = digest("D2"), digest("D2 commit"), digest("new tip")[:40]
	return h
}

// J: an in-flight writer may win before the fence or lose to A. In either
// case retain possible disclosure of old uploads and require rotation.
func TestWriterShutdownAndRemoval(t *testing.T) {
	for _, order := range []string{"writer-first", "writer-races-A", "A-first"} {
		t.Run(order, func(t *testing.T) {
			f := start(t)
			old := f.s.Floor
			f.freeze("remove")
			pause := f.pause()
			f.denied(f.j.Pause(f.ctx, f.s.Generation, pause, reject[Pause]))
			f.restart()
			if !f.s.Frozen() || f.s.stop().PausedAt != 0 {
				t.Fatal("failed pause cleared freeze")
			}
			f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("unsafe", true), accept[Approval]))
			stale := f.proposal("stale", true)
			if order == "writer-first" {
				pause.Head = writerChild(old)
			}
			f.ok(f.j.Pause(f.ctx, f.s.Generation, pause, accept[Pause]))
			if order == "writer-races-A" {
				f.prepare(stale)
				f.ok(f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(stale), accept[Dispatch]))
				x := f.closure("all-terminal")
				x.Head = writerChild(old)
				f.denied(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
				f.restart()
				x.ChildAudit = x.Receipt
				f.denied(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
				x.ChildAudit = digest("verified D2 audit")
				f.denied(f.j.Close(f.ctx, f.s.Generation, x, reject[Closure]))
				f.restart()
				if f.s.Floor != old || f.s.current() == nil {
					t.Fatal("race resolved without closure")
				}
				f.ok(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
				f.restart()
				if f.s.Audit != x.ChildAudit || f.s.Changes[0].Closure != x {
					t.Fatal("data audit and transfer closure were not retained separately")
				}
			}
			if order != "A-first" {
				if f.s.Floor != writerChild(old) {
					t.Fatal("verified winning writer was lost")
				}
				f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, stale, accept[Approval]))
			}
			bad := f.proposal("same epoch", false)
			bad.Proposed.Members = nil
			f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, bad, accept[Approval]))
			a := f.proposal("remove writer", true)
			a.Proposed.Members = nil
			f.authorize(a)
			if order == "A-first" {
				x := f.closure("no-handoff")
				x.Head = writerChild(old)
				x.ChildAudit = digest("verified D2 audit")
				f.denied(f.j.Close(f.ctx, f.s.Generation, x, accept[Closure]))
				f.restart()
			}
			r := f.expose()
			f.restart()
			if f.s.stop().Pause.Transfers != pause.Transfers || f.s.current().ExposedAt == 0 {
				t.Fatal("missing possible disclosure")
			}
			f.denied(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), accept[Comparison]))
			result := f.keep(r)
			f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, accept[Confirmation]))
			f.resume(r)
			if f.s.Floor.Epoch != 2 || len(f.s.Active.Members) != 0 {
				t.Fatal("rotation did not verify")
			}
			f.freeze("second")
			f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
			a = f.proposal("cross-role", true)
			a.Fresh[0].Fingerprint = base().Active.Members[0].Writer
			a.Proposed.Epochs[2] = a.Fresh[0].Fingerprint
			f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
		})
	}
}

func (f *lab) replace() Approval {
	a := f.proposal("replace", true)
	a.Proposed.Members = nil
	a.Proposed.Recovery = digest("incoming custodian")
	a.Verifier = a.Proposed.Recovery
	a.Fresh = append(a.Fresh, access.Retirement{Role: access.RecoveryKey, Epoch: 2, Fingerprint: a.Verifier})
	a.Proofs = []Proof{proof(Member{Recipient: a.Verifier}, "custody", f.now)}
	a.Recovery = Recovery{Mandate: digest("one change"), Audit: digest("isolated"), Backup: digest("offline custody")}
	f.addWriter(&a, "incoming")
	return a
}

func TestRestrictedReplacementAndExpiredReceipt(t *testing.T) {
	f := paused(t)
	f.now = f.s.Active.Expires
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, f.proposal("ordinary", true), accept[Approval]))
	f.restart()
	for _, mutate := range []func(*Approval){
		func(a *Approval) { a.Recovery = Recovery{} },
		func(a *Approval) { a.Recovery.Backup = "" },
		func(a *Approval) { a.Verifier = f.s.Active.Recovery },
		func(a *Approval) { a.Independent = Comparison{} },
		func(a *Approval) { a.Proofs = a.Proofs[1:] },
		func(a *Approval) { a.Proofs[0].Nonce = a.Proofs[1].Nonce },
		func(a *Approval) {
			a.Proposed.Epochs = a.Proposed.Epochs[:1]
			a.Fresh = a.Fresh[1:]
			for i := range a.Fresh {
				a.Fresh[i].Epoch = 1
			}
		},
	} {
		a := f.replace()
		mutate(&a)
		f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
	}
	a := f.replace()
	f.authorize(a)
	for _, mutate := range []func(*Release){
		func(r *Release) { r.Instruction = Instruction{} },
		func(r *Release) { r.Instruction.Verifier = base().Active.Recovery },
		func(r *Release) { r.Instruction.Expires = a.Proposed.Expires + 1 },
		func(r *Release) { r.Instruction.Expires = f.now },
	} {
		r := f.release()
		mutate(&r)
		f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, r, accept[Release]))
	}
	r := f.expose()
	result := f.keep(r)
	f.restart()
	bad := result
	bad.Receipt = ""
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, bad, accept[Confirmation]))
	bad = result
	bad.Instruction = digest("wrong request")
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, bad, accept[Confirmation]))
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, reject[Confirmation]))
	f.restart()
	if !f.s.Frozen() || f.s.current().Approval.Recovery != a.Recovery || f.s.Floor == r.Result {
		t.Fatal("lost backup or unverified handover")
	}

	// The verifier already consumed its instruction. The host checks a
	// redelivered authenticated result from evidence.Controller.Record.
	f.now = a.Proposed.Expires
	f.slot.fault = "after"
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, accept[Confirmation]))
	f.slot.fault = ""
	f.restart()
	if f.s.Floor != r.Result || f.s.Changes[0].Confirmation != result || !f.s.Frozen() {
		t.Fatal("lost historical acceptance")
	}
	bad = result
	bad.Receipt = digest("conflicting receipt")
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, bad, accept[Confirmation]))
	f.denied(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), accept[Comparison]))
	f.freeze("renewal")
	f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
	b := f.proposal("renew", false)
	b.Recovery = a.Recovery
	b.Verifier = a.Verifier
	f.denied(f.j.PrepareAuthorization(f.ctx, f.s.Generation, b, accept[Approval]))
	b.Recovery.Mandate = digest("new single-use authority")
	b.Recovery.Audit = digest("new holder audit")
	f.authorize(b)
	second := f.release()
	second.Instruction = r.Instruction
	second.Instruction.Expires = f.now + 60
	f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, second, accept[Release]))
	second = f.expose()
	confirmed := f.keep(second)
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, confirmed, accept[Confirmation]))
	f.resume(second)
	if f.s.Floor.Epoch != 2 || f.s.Floor.Revision != 3 || !slices.Equal(f.s.Active.Epochs, a.Proposed.Epochs) ||
		f.s.Changes[0].Approval.Recovery.Backup != a.Recovery.Backup {
		t.Fatal("renewal changed history or lost backup")
	}
}

func TestReleaseBindsExactApprovalAndReadback(t *testing.T) {
	f := paused(t)
	a := f.proposal("ordinary", false)
	f.authorize(a)
	for _, mutate := range []func(*Release){
		func(r *Release) { r.Parent.Record = digest("other A") },
		func(r *Release) { r.Attempt.ID = a.Attempt.ID },
		func(r *Release) { r.Attempt.Expires = f.now },
		func(r *Release) { r.Result.Epoch++ },
		func(r *Release) { r.Result.Tip = digest("other")[:40] },
		func(r *Release) { r.Result.Revision++ },
		func(r *Release) { r.Result.Commit = a.Parent.Commit },
		func(r *Release) { r.Result.Sequence++ },
		func(r *Release) { r.Result.Destination = digest("other") },
		func(r *Release) { r.Result.Policy = digest("other") },
		func(r *Release) { r.Instruction.ID = short("unrequested") },
	} {
		r := f.release()
		mutate(&r)
		f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, r, accept[Release]))
	}
	r := f.prepareP()
	f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, r, accept[Release]))
	good := f.compare(r.Attempt, r.Parent, "expose")
	f.denied(f.j.Expose(f.ctx, f.s.Generation, good, nil))
	f.denied(f.j.Expose(f.ctx, f.s.Generation, good, reject[Comparison]))
	for _, mutate := range []func(*Comparison){
		func(c *Comparison) { c.Attempt = a.Attempt.ID },
		func(c *Comparison) { c.Digest = "" },
		func(c *Comparison) { c.Observed-- },
		func(c *Comparison) { c.Observed++ },
		func(c *Comparison) { c.Expires = f.now },
		func(c *Comparison) { c.Head.Target = digest("other") },
		func(c *Comparison) { c.Head.Deadline++ },
		func(c *Comparison) { c.Head.Commit = digest("other") },
	} {
		bad := good
		mutate(&bad)
		f.denied(f.j.Expose(f.ctx, f.s.Generation, bad, accept[Comparison]))
	}
	f.restart()
	if f.s.current().ExposedAt != 0 {
		t.Fatal("exposed without comparison")
	}
	f.ok(f.j.Expose(f.ctx, f.s.Generation, good, accept[Comparison]))
	f.denied(f.j.Expose(f.ctx, f.s.Generation, good, accept[Comparison]))
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, Confirmation{}, accept[Confirmation]))
	result := f.keep(r)
	result.Head.Commit = digest("other result")
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, accept[Confirmation]))
}

func TestAuthenticatedForkBlocksBothLines(t *testing.T) {
	f := paused(t)
	a := f.proposal("fork", true)
	f.authorize(a)
	fork := a.Authorization
	fork.Commit = digest("fork commit")
	f.denied(f.j.Block(f.ctx, f.s.Generation, fork, reject[evidence.Checkpoint]))
	f.ok(f.j.Block(f.ctx, f.s.Generation, fork, accept[evidence.Checkpoint]))
	f.restart()
	if f.s.Conflict != fork || f.s.Pending != a.Authorization || f.s.Floor != a.Parent || !f.s.Frozen() {
		t.Fatal("fork chose a line")
	}
	f.denied(f.j.PrepareRelease(f.ctx, f.s.Generation, f.release(), accept[Release]))
	f.denied(f.j.Close(f.ctx, f.s.Generation, f.closure("no-handoff"), accept[Closure]))
}

func TestLostVerifierReservationRequiresIndependentReissue(t *testing.T) {
	f := paused(t)
	a := f.replace()
	f.authorize(a)
	r := f.expose()
	old := f.keep(r)
	f.now = r.Instruction.Expires
	replacement := Reissue{
		Previous: r.Instruction.Digest, Authority: digest("one reissue"), Invalidation: digest("reserved without result"),
		Independent: f.compare(r.Attempt, r.Result, "reconciled"),
		Next:        Instruction{ID: short("new request"), Digest: digest("replacement"), Verifier: a.Verifier, Expires: f.now + 60},
	}
	for _, mutate := range []func(*Reissue){
		func(x *Reissue) { x.Previous = digest("wrong previous") },
		func(x *Reissue) { x.Invalidation = "" },
		func(x *Reissue) { x.Authority = "" },
		func(x *Reissue) { x.Independent.Head = r.Parent },
		func(x *Reissue) { x.Next.ID = r.Instruction.ID },
		func(x *Reissue) { x.Next.Digest = r.Instruction.Digest },
		func(x *Reissue) { x.Next.Verifier = digest("substituted") },
	} {
		bad := replacement
		mutate(&bad)
		f.denied(f.j.ReissueInstruction(f.ctx, f.s.Generation, bad, accept[Reissue]))
		f.restart()
	}
	f.denied(f.j.ReissueInstruction(f.ctx, f.s.Generation, replacement, reject[Reissue]))
	f.ok(f.j.ReissueInstruction(f.ctx, f.s.Generation, replacement, accept[Reissue]))
	f.restart()
	c := f.s.current()
	if c.Release != r || c.LatestInstruction() != replacement.Next || c.ExposedAt == 0 {
		t.Fatal("reissue changed release intent")
	}
	f.denied(f.j.ConfirmPolicy(f.ctx, f.s.Generation, old, accept[Confirmation]))
	f.denied(f.j.Expose(f.ctx, f.s.Generation, c.Exposure, accept[Comparison]))
	result := old
	result.Instruction, result.Receipt = replacement.Next.Digest, digest("replacement receipt")
	f.ok(f.j.ConfirmPolicy(f.ctx, f.s.Generation, result, accept[Confirmation]))
	f.resume(r)
}
