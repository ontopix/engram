//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Use a separate single-range destination. The initial and final instructions
// can legitimately name the same checkpoint, but only one permits release.
// The receiver rejects a damaged pack after handoff. No test repairs this
// channel or retries its unresolved transfer.
func (x *replacementRun) rejectRelease(t *testing.T, c replacementCandidate, approved replacementRoster) {
	t.Helper()
	ctx := t.Context()
	reject := func(run *replacementRun, proposed replacementStep) {
		t.Helper()
		prior, err := x.admin.log.slot.Load(ctx)
		must(t, err)
		x.target.attempt(t, c.step.Parent, c.step.Head, x.at, run.gate(proposed), outergit.ErrBlocked, c.records...)
		after, err := x.admin.log.slot.Load(ctx)
		must(t, err)
		if prior != after {
			t.Fatal("refusal changed the migration journal")
		}
	}
	wrong := *x
	wrong.initial = x.instruct(t, "migration-final", c.step.Head)
	if wrong.initial.Subject != x.initial.Subject || wrong.initial.ID == x.initial.ID {
		t.Fatal("final instruction control did not name the same checkpoint")
	}
	reject(&wrong, c.step)
	changed := c.step
	changed.Operation = nonce()
	reject(x, changed)
	before, err := x.admin.log.read(ctx)
	must(t, err)
	if len(before.Steps) != 1 || before.ExposedAt != 0 {
		t.Fatal("unapproved release crossed the dispatch boundary")
	}

	x.target.attempt(t, c.step.Parent, c.step.Head, x.at, x.gate(c.step), outergit.ErrUncertain, c.records...)
	// Reopen from the retained external slot without the original handoff
	// arguments. The reader needs no signing, age or transport capability.
	store := replacementStore{dir: x.admin.log.dir, slot: x.admin.log.slot, local: x.admin.self, manifest: x.v.manifest}
	reopened, err := store.read(ctx)
	must(t, err)
	if len(reopened.Steps) != 2 || reopened.Steps[1] != c.step || reopened.ExposedAt != x.at ||
		reopened.Roster != approved || approved.Writer != x.target.writer.Member || approved.Reader != x.member.Grant.Recipient ||
		approved.Custodian == "" || approved.Epoch != 1 || approved.EpochKey != hash([]byte(x.epoch)) ||
		reopened.Initial != x.initial || reopened.Instruction != hash(reopened.Packets[x.initial.ID].Request) {
		t.Fatal("unconfirmed release lost recipient, epoch or instruction evidence")
	}
	if x.reconcile(ctx, 1) == nil || x.complete(ctx) || !x.v.frozen {
		t.Fatal("unchanged parent confirmed a rejected release")
	}
	forged := c.step
	forged.Audit = hash([]byte("unsolicited confirmation"))
	reject(x, forged)
	reject(x, c.step)
	final, err := store.read(ctx)
	must(t, err)
	if final.Steps[1] != c.step || final.ExposedAt != reopened.ExposedAt || final.Roster != approved {
		t.Fatal("a second handoff settled the first intent")
	}
}
