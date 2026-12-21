//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

// Confirm the pilot against the independent reader's own complete walk.
// A valid observation of the original D1 is now only a historical prefix.
func (a cutoverAuthority) resume(ctx context.Context, pilot datajournal.Attempt, client membershipClient, got Result, trail *auditTrail) error {
	s, err := a.read(ctx)
	if err != nil || s.Phase != cutoverChecking || !s.included(pilot) || pilot.Receipt != s.Pilot ||
		s.Pilot.Parent != s.Seed.Head || s.Pilot.Head != got.Checkpoint || s.Pilot.Child.Head != got.Checkpoint ||
		s.Pilot.Occurrences != 1 || got.Data == nil || trail == nil || len(trail.positions) != 4 ||
		trail.positions[2].head != s.Seed.Head || !s.Seed.covers(s.Source, trail.positions[2].span) ||
		trail.positions[2].operation != s.Seed.Operation || got.Data.OperationID() != s.Pilot.Operation ||
		client.log.Pin.Grant.Recipient != s.Seed.Verifier || client.log.Pin.Minimum != s.Seed.Head {
		return ErrTrust
	}
	held, err := client.log.Read(ctx)
	if err != nil || !exactObservation(held, got) {
		return ErrTrust
	}
	receipt, err := trail.receipt(pilot.Intent, got)
	if err != nil || receipt != s.Pilot || client.reader.CheckHead(ctx, got.Checkpoint) != nil ||
		time.Now().Unix() >= s.Pilot.PolicyExpires {
		return ErrAudit
	}
	next := s
	next.Phase = cutoverLive
	return a.advance(ctx, s, next)
}

// A fresh private invitation, installed checkout and E7 physical grant
// precede each writer's reviewed direct child. No old grant is imported.
func cutoverResume(t *testing.T, a cutoverAuthority, switched cutoverState, f *fixture, admin adminjournal.Journal,
	check func(cutoverPhase) cutoverState) {
	t.Helper()
	ctx, seed := t.Context(), switched.Seed
	approved, err := admin.Read(ctx)
	must(t, err)
	if switched.Phase != cutoverSwitched || len(switched.Reply) == 0 || switched.Comparison == "" ||
		approved.Frozen() || approved.Floor != seed.Head || membershipDigest("cutover policy", approved.Active) != seed.Roster ||
		f.cfg.Binding != seed.Head.Binding || f.cfg.Identity != seed.Physical || time.Now().Unix() >= switched.Plan.Expires {
		t.Fatal("invalid activation base")
	}
	// The operator has switched but has not resumed either writer. A
	// failed restart without the independent slot cannot reopen plaintext.
	lost := cutoverAuthority{dir: a.dir, slot: &witness{}}
	if _, err := lost.read(ctx); err == nil {
		t.Fatal("missing external approval silently bootstrapped")
	}
	check(cutoverSwitched)
	receipt := hash(switched.Reply)
	reader := membershipInvite(t, f.cfg, f.member, seed.Head, receipt, f.expires-60)
	start, err := reader.log.Read(ctx)
	must(t, err)
	var first *auditTrail
	before, prefix, err := reader.reader.receive(ctx, reader.log, start.Generation, reader.key, nil, &first)
	must(t, err)
	if !exactObservation(before, prefix) || prefix.Digest != seed.Audit || prefix.Data == nil ||
		first == nil || len(first.positions) != 3 || !seed.covers(switched.Source, prefix.Data.Range()) {
		t.Fatal("migrated reader missed the verified checkpoint")
	}

	pilot := cutoverInterrupt(t, a, switched, f, admin, check)
	check(cutoverChecking)
	if a.resume(ctx, pilot, reader, prefix, first) == nil {
		t.Fatal("valid old prefix released the remaining writer")
	}
	check(cutoverChecking)
	var trail *auditTrail
	_, got, err := reader.reader.receive(ctx, reader.log, before.Generation, reader.key, nil, &trail)
	must(t, err)
	changed := pilot
	changed.Dispatch.Handle = hash([]byte(nonce()))
	if a.resume(ctx, changed, reader, got, trail) == nil {
		t.Fatal("different exposure released a second writer")
	}
	must(t, a.resume(ctx, pilot, reader, got, trail))
	live := check(cutoverLive)
	if !live.allows(f.cfg.Binding.Destination, f.additional.material.Grant.Recipient) {
		t.Fatal("remaining writer not explicitly resumed")
	}
	// B starts from the independently confirmed D2 minimum. Confirm its
	// separate D3 from the same reader and preserve all D1/D2 evidence.
	two, err := cutoverOpen(t, a, live, f.cfg, admin, *f.additional, Open)
	must(t, err)
	writer, initial := two.install(t, *f.additional)
	second := writer.publish(t, initial, additionalWriter{})
	_, last, err := reader.membershipRead(ctx, second.Receipt.Head)
	must(t, err)
	if second.Receipt.Parent != got.Checkpoint || second.Receipt.Head.Sequence != 5 ||
		second.Authority.Member != seed.Writers[1] || second.Receipt.Occurrences != 1 ||
		last.Data.OperationID() != second.Receipt.Operation || last.Data.Range().Base.String() != got.Checkpoint.Tip {
		t.Fatal("remaining writer did not extend the confirmed pilot")
	}
	inspectOuter(t, reader.reader, last.Checkpoint, []byte("E8 private deletion"), []byte("Private update by an authorized restored writer"),
		[]byte(seed.Head.Tip), []byte(got.Checkpoint.Tip), switched.Reply)
	check(cutoverLive)
}

// Exercise the same entry point as the successful writer. A failed gate
// must return before even issuing the invitation that enables the read.
func cutoverRefuse(t *testing.T, g *cutoverAccess, keys additionalWriter, p cutoverPermit) {
	t.Helper()
	err := g.launch(t.Context(), keys, p, func() error {
		t.Fatal("unauthorized credentials reached observation, signing or dispatch")
		return nil
	})
	if err != ErrTrust {
		t.Fatal("missing explicit cutover denial")
	}
}

func cutoverInterrupt(t *testing.T, a cutoverAuthority, switched cutoverState, f *fixture, admin adminjournal.Journal,
	check func(cutoverPhase) cutoverState) datajournal.Attempt {
	t.Helper()
	ctx := t.Context()
	alice, bob := additionalWriter{f.writer, f.author}, *f.additional
	forged := bob.material
	forged.Grant = alice.material.Grant
	denied := []additionalWriter{bob, {bob.signing, alice.material}, {alice.signing, forged}}
	for _, keys := range denied {
		got, err := cutoverOpen(t, a, switched, f.cfg, admin, keys, func(context.Context, Config) (*Reader, error) {
			t.Fatal("unauthorized credentials reached the first service advertisement")
			return nil, ErrTrust
		})
		if got != nil || err != ErrTrust {
			t.Fatal("failed to reject credentials before opening the pilot")
		}
		check(cutoverSwitched)
	}
	one, err := cutoverOpen(t, a, switched, f.cfg, admin, alice, Open)
	must(t, err)
	check(cutoverPilot)
	for _, keys := range denied {
		cutoverRefuse(t, one, keys, one.permit)
	}
	swapped := one.permit
	swapped.Authority.Member, swapped.Authority.Writer = switched.Seed.Writers[1], switched.Seed.Signers[1]
	cutoverRefuse(t, one, bob, swapped)
	reopened := *one
	reopened.capability = ""
	cutoverRefuse(t, &reopened, alice, reopened.permit)

	host, initial := one.install(t, alice)
	stale := *one
	recovery := cutoverRecovery{operator: a, log: host.writer.acquisition, member: f.author, disk: one.disk, slot: one.slot}
	host.publish(t, initial, bob)
	// Interrupt immediately after dispatch. Drop every writer-side handle,
	// including the candidate, private signer and original response.
	host, one = nil, nil
	pending := check(cutoverExposed)
	if stale.check(ctx, alice, stale.permit, pending.Decision) == nil {
		t.Fatal("cached pilot session survived exposure")
	}
	cutoverRefuse(t, &reopened, alice, pending.Permit)
	cutoverRefuse(t, &reopened, bob, pending.Permit)
	clear(f.writer)
	cfg := f.cfg
	cfg.Scratch = private(t)
	seal, err := recovery.slot.Load(ctx)
	must(t, err)
	for _, change := range []func(*cutoverRecovery){
		func(r *cutoverRecovery) { r.member.Identity = bob.material.Identity },
		func(r *cutoverRecovery) { r.slot = &witness{} },
		func(r *cutoverRecovery) { r.log.Anchor = &witness{} },
		func(r *cutoverRecovery) { r.operator.slot = &witness{} },
	} {
		invalid := recovery
		change(&invalid)
		reader, err := invalid.connect(ctx, cfg, func(context.Context, Config) (*Reader, error) {
			t.Fatal("unauthorized recovery reached the first service advertisement")
			return nil, ErrTrust
		})
		if reader != nil || err != ErrTrust {
			t.Fatal("recovery without the original identity or anchors was admitted")
		}
		current, err := recovery.slot.Load(ctx)
		must(t, err)
		if current != seal || check(cutoverExposed).Flight != pending.Flight {
			t.Fatal("refusal changed the uncertain pilot attempt")
		}
	}
	recovery.reader, err = recovery.connect(ctx, cfg, Open)
	must(t, err)
	check(cutoverExposed)
	t.Log("R · interrupted after D2 dispatch, both writers denied, only the original attempt can reconcile")
	return recovery.reconcile(t, pending, cfg)
}
