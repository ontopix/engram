//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

// Restrict the administrative view consumed by the E6 writer at each
// CheckDecision, including the last transport gate. A pilot session loses
// its authorization as soon as the operator advances the authority image.
type cutoverAccess struct {
	images              adminjournal.Images
	operator            cutoverAuthority
	phase               cutoverPhase
	destination, writer string
}

func (g cutoverAccess) Get(ctx context.Context, seal clonejournal.Seal) ([]byte, error) {
	s, err := g.operator.read(ctx)
	if err != nil || s.Phase != g.phase || !s.allows(g.destination, g.writer) || time.Now().Unix() >= s.Seed.PolicyExpires {
		return nil, ErrTrust
	}
	return g.images.Get(ctx, seal)
}

func (cutoverAccess) Put(context.Context, clonejournal.Seal, []byte) error { return ErrTrust }

func (a cutoverAuthority) writer(admin adminjournal.Journal, phase cutoverPhase, who string) adminjournal.Journal {
	admin.Images = cutoverAccess{admin.Images, a, phase, admin.Binding.Destination, who}
	return admin
}

// Confirm the pilot against the independent reader's own complete walk.
// A valid observation of the original D1 is now only a historical prefix.
func (a cutoverAuthority) resume(ctx context.Context, pilot datajournal.Attempt, client membershipClient, got Result, trail *auditTrail) error {
	s, err := a.read(ctx)
	if err != nil || s.Phase != cutoverChecking || pilot.Phase != datajournal.Confirmed || pilot.Receipt != s.Pilot ||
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

	one := a.writer(admin, cutoverPilot, f.author.Grant.Recipient)
	two := a.writer(admin, cutoverLive, f.additional.material.Grant.Recipient)
	if _, err := one.Read(ctx); err == nil {
		t.Fatal("switch alone enabled publication")
	}
	reserved := switched
	reserved.Phase = cutoverPilot
	must(t, a.advance(ctx, switched, reserved))
	permit := check(cutoverPilot)
	if _, err := a.writer(admin, cutoverPilot, seed.Writers[1]).Read(ctx); err == nil {
		t.Fatal("pilot grant leaked to the second writer")
	}
	pilot := publishFromInstallation(t, f.cfg, additionalWriter{signing: f.writer, material: f.author},
		seed.Head, receipt, seed.Head, one, f.expires, true)
	if pilot.Phase != datajournal.Confirmed || pilot.Receipt.Parent != seed.Head ||
		pilot.Receipt.Head.Sequence != 4 || pilot.Authority.Member != seed.Writers[0] {
		t.Fatal("pilot publication did not confirm the expected child")
	}
	wait := permit
	wait.Phase, wait.Pilot = cutoverChecking, pilot.Receipt
	must(t, a.advance(ctx, permit, wait))
	check(cutoverChecking)
	for _, writer := range []adminjournal.Journal{one, two} {
		if _, err := writer.Read(ctx); err == nil {
			t.Fatal("unconfirmed pilot left a writer authorized")
		}
	}
	if a.resume(ctx, pilot, reader, prefix, first) == nil {
		t.Fatal("valid old prefix released the remaining writer")
	}
	check(cutoverChecking)
	var trail *auditTrail
	_, got, err := reader.reader.receive(ctx, reader.log, before.Generation, reader.key, nil, &trail)
	must(t, err)
	must(t, a.resume(ctx, pilot, reader, got, trail))
	live := check(cutoverLive)
	if _, err := one.Read(ctx); err == nil || !live.allows(f.cfg.Binding.Destination, f.additional.material.Grant.Recipient) {
		t.Fatal("remaining writer not explicitly resumed")
	}
	// B starts from the independently confirmed D2 minimum. Confirm its
	// separate D3 from the same reader and preserve all D1/D2 evidence.
	second := publishFromInstallation(t, f.cfg, *f.additional, got.Checkpoint, pilot.Receipt.Audit,
		got.Checkpoint, two, f.expires, true)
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
