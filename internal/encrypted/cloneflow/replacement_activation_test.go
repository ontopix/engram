//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/receipts"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// The synthetic clock is stationary for this serialized rehearsal.
// Reopening a store supplies the original slot, role and manifest.
type replacementRun struct {
	v                     *replacementVault
	admin, verifier       *replacementPeer
	order, initial, final evidence.Plan
	target                replacementWire
	observer              replacementWire
	member                Material
	epoch                 string
	roster                replacementRoster
	expiry, at            int64
}

func (x *replacementRun) scope() string {
	return membershipDigest("sealed replacement", x.v.mandate, x.v.manifest, x.v.audit, x.verifier.self,
		x.target.writer.Member, hash(x.target.writer.Key), x.member.Grant, hash([]byte(x.epoch)), x.roster, x.expiry)
}

func (x *replacementRun) authorize(t *testing.T) {
	t.Helper()
	ctx, v := t.Context(), x.v
	m := v.mandate
	for _, p := range []*replacementPeer{v.owner, x.admin, x.verifier} {
		p.bind(t, v.manifest, v.ranges)
	}
	x.order = evidence.Plan{Purpose: evidence.Order, ID: nonce(), Operation: m.Operation, Subject: m.Target, Migration: v.manifest,
		Issuer: m.Owner, Audience: m.Administrator, Scope: x.scope(), Expires: m.Expires}
	from, _ := v.owner.controller(x.order, x.at)
	to, _ := x.admin.controller(x.order, x.at)
	raw, err := from.Issue(ctx, x.order)
	must(t, err)
	msg := message{from: from, to: to, plan: x.order, raw: raw}
	_, err = msg.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		img, err := x.admin.log.read(ctx)
		if err != nil || p != x.order || p.Migration != img.Manifest || p.Audience != x.admin.self || p.Subject.Binding != x.target.r.binding ||
			!slices.Equal(img.Ranges, v.ranges) || v.allow(ctx, m.Source, p.Subject, x.at) != nil {
			return evidence.Result{}, ErrTrust
		}
		return evidence.Result{Outcome: "approved"}, nil
	})
	must(t, err)
}

// Both peers must retain identical signed bytes. Revalidate the entire
// transcript before relying on an old completion after interruption.
func (x *replacementRun) accepted(ctx context.Context, p evidence.Plan) (replacementPacket, error) {
	from, to := x.admin, x.verifier
	if p.Purpose == evidence.Order {
		from, to = x.v.owner, x.admin
	}
	var zero replacementPacket
	if p.ID == "" || p.Migration != x.v.manifest || p.Operation != x.order.Operation || p.Issuer != from.self || p.Audience != to.self ||
		p.Scope != x.order.Scope || x.at >= p.Expires {
		return zero, ErrTrust
	}
	a, err := from.log.read(ctx)
	if err != nil {
		return zero, ErrTrust
	}
	b, err := to.log.read(ctx)
	req, reply := a.Packets[p.ID], b.Packets[p.ID]
	if err != nil || req.Nonce == "" || req.Nonce != reply.Nonce || len(req.Reply) == 0 || !bytes.Equal(req.Request, reply.Request) ||
		!bytes.Equal(req.Reply, reply.Reply) {
		return zero, ErrTrust
	}
	issuer, _ := from.controller(p, x.at)
	if issuer.Record(ctx, p, req.Reply) != nil {
		return zero, ErrTrust
	}
	return req, nil
}

func (x *replacementRun) permitted(ctx context.Context, n int) error {
	v := x.v
	if !v.intact(ctx) || v.allow(ctx, v.mandate.Source, x.order.Subject, x.at) != nil || x.order.Subject.Binding != x.target.r.binding ||
		x.order.Scope != x.scope() || x.at >= x.expiry || n < 0 || n > v.manifest.Count {
		return ErrTrust
	}
	if _, err := x.accepted(ctx, x.order); err != nil {
		return err
	}
	if n > 0 {
		img, err := x.admin.log.read(ctx)
		if err != nil || img.Roster != x.roster || img.Initial != x.initial || img.Instruction == "" ||
			x.initial.Verification.Phase != "migration-initial" || len(img.Approved) != v.manifest.Count ||
			len(img.Steps) > 1 && (img.ExposedAt == 0 || img.ExposedAt > x.at) {
			return ErrTrust
		}
	}
	if n > 1 {
		if x.initial.Verification.Phase != "migration-initial" {
			return ErrTrust
		}
		if _, err := x.accepted(ctx, x.initial); err != nil {
			return err
		}
	}
	return nil
}

// Start at the accepted root on each read. Compare the entire verified
// prefix, including ciphertext lengths and fresh operations, before using
// this result for either reconciliation or a verification receipt.
func (x *replacementRun) audit(ctx context.Context, n int) (string, error) {
	img, err := x.admin.log.read(ctx)
	if err != nil || n < 1 || len(img.Steps) != n+1 || n > len(img.Ranges) || img.Steps[0].Head != x.order.Subject {
		return "", ErrTrust
	}
	head := img.Steps[n].Head
	line, err := x.observer.fetch(ctx, head)
	if err != nil || line[0].ID != x.order.Subject.Commit {
		return "", ErrAudit
	}
	got, err := x.observer.r.audit(ctx, line, wire.RestrictiveFloor{Creation: true}, x.member, x.at)
	if err != nil || got.result.Checkpoint != head || got.result.Expires != x.expiry || got.result.Data == nil ||
		got.trail == nil || len(got.trail.positions) != n+2 {
		return "", ErrAudit
	}
	for i, pos := range got.trail.positions[2:] {
		expected, step := img.Ranges[i], img.Steps[i+1]
		var size int64
		for _, part := range line[i+2].Payloads {
			size += int64(len(part))
		}
		if pos.head != step.Head || pos.operation != step.Operation || pos.writer != hash(x.target.writer.Key) ||
			pos.head.Record == expected.Record || replacementRange(i+1, expected.Record, pos.span) != expected ||
			size != x.v.cipherSizes[i] || step.Parent != img.Steps[i].Head || i < n-1 && step.Audit == "" {
			return "", ErrChanged
		}
	}
	src := x.v.originals[n-1]
	if src == nil {
		return "", ErrAudit
	}
	objects, err := gitraw.AuditLineage(ctx, replacementObjects{src, got.result.Data}, src.Range().Tip)
	if err != nil || !objects.Complete || len(objects.Findings) != 0 || len(objects.Commits) == 0 || objects.Tip.String() != head.Tip ||
		x.observer.r.CheckHead(ctx, head) != nil {
		return "", ErrAudit
	}
	return membershipDigest("verified original ranges", img.Manifest, head, n, got.result.Digest, len(objects.Commits)), nil
}

func (x *replacementRun) reconcile(ctx context.Context, n int) error {
	img, err := x.admin.log.read(ctx)
	if err != nil || len(img.Steps) != n+1 || x.permitted(ctx, n) != nil {
		return ErrTrust
	}
	step := img.Steps[n]
	digest, err := x.audit(ctx, n)
	if err != nil || step.Audit != "" {
		return ErrAudit
	}
	step.Audit = digest
	return x.admin.log.confirm(ctx, step)
}

// Provision and authenticate the initial-only instruction before P1/D1.
// The final instruction is a new transaction after the last reconciliation.
func (x *replacementRun) instruct(t *testing.T, phase string, head evidence.Checkpoint) evidence.Plan {
	t.Helper()
	ctx := t.Context()
	p := evidence.Plan{Purpose: evidence.Instruction, ID: nonce(), Operation: x.order.Operation, Issuer: x.admin.self, Audience: x.verifier.self,
		Subject: head, Migration: x.v.manifest, Scope: x.order.Scope, Expires: x.order.Expires,
		Verification: evidence.Verification{Phase: phase, Authorization: x.order.Subject, PolicyExpires: x.expiry}}
	from, _ := x.admin.controller(p, x.at)
	to, _ := x.verifier.controller(p, x.at)
	// The W journal accepts handover only. Never relabel a migration.
	pin := receipts.Pin{Controller: x.admin.self.Fingerprint, Local: x.admin.self, Plan: p, Authority: p.Scope, Obligations: p.Migration.Manifest}
	j := receipts.Journal{Dir: private(t), Anchor: &witness{}, Host: from.Host, Pin: pin, Authenticate: func(ctx context.Context, got receipts.Pin) error {
		if got != pin {
			return ErrTrust
		}
		return ctx.Err()
	}}
	if err := j.Create(ctx); err != receipts.ErrTrust {
		t.Fatal("handover journal accepted a migration phase")
	}
	raw, err := from.Issue(ctx, p)
	must(t, err)
	n := len(raw) - ed25519.SignatureSize
	if n <= 0 || to.Host.Trust(ctx, p.Audience, p) != nil || to.Host.Verify(ctx, p.Issuer, raw[:n], raw[n:]) != nil {
		t.Fatal("unverified private instruction")
	}
	if phase == "migration-initial" {
		// Commit to the exact authenticated Issue result before exposing the
		// ring. Reconstructing the subject alone would also admit a final
		// instruction in a channel with only one data record.
		must(t, x.admin.log.transaction(ctx, false, func(img *replacementImage) (bool, error) {
			if img.Initial.ID != "" || len(img.Steps) != 1 || img.Steps[0].Audit == "" ||
				len(img.Approved) == 0 || img.Approved[0].Head != p.Subject ||
				!bytes.Equal(img.Packets[p.ID].Request, raw) {
				return false, ErrTrust
			}
			img.Initial, img.Instruction = p, hash(raw)
			return true, nil
		}))
	}
	return p
}

func (x *replacementRun) checkInitial(ctx context.Context, s replacementStep) error {
	p := x.initial
	img, err := x.admin.log.read(ctx)
	if err != nil || p != img.Initial || p.Purpose != evidence.Instruction || p.Verification.Phase != "migration-initial" ||
		p.Verification.Authorization != x.order.Subject || p.Subject != s.Head || p.Migration != img.Manifest ||
		p.Operation != x.order.Operation || p.Scope != x.order.Scope || p.Issuer != x.admin.self || p.Audience != x.verifier.self ||
		x.at >= min(p.Expires, p.Verification.PolicyExpires) {
		return ErrTrust
	}
	packet := img.Packets[p.ID]
	raw := packet.Request
	n := len(raw) - ed25519.SignatureSize
	to, _ := x.verifier.controller(p, x.at)
	if n <= 0 || packet.Reply != nil || hash(raw) != img.Instruction || to.Host.Trust(ctx, p.Audience, p) != nil ||
		to.Host.Verify(ctx, p.Issuer, raw[:n], raw[n:]) != nil {
		return ErrTrust
	}
	return ctx.Err()
}

func (x *replacementRun) verify(t *testing.T, final bool) {
	t.Helper()
	ctx := t.Context()
	n := 1
	if final {
		n = x.v.manifest.Count
		if _, err := x.accepted(ctx, x.initial); err != nil {
			t.Fatal("missing initial verification")
		}
	}
	must(t, x.permitted(ctx, n))
	img, err := x.admin.log.read(ctx)
	must(t, err)
	if len(img.Steps) != n+1 || img.Steps[n].Audit == "" {
		t.Fatal("unconfirmed prefix")
	}
	p := x.initial
	if final {
		x.final = x.instruct(t, "migration-final", img.Steps[n].Head)
		p = x.final
	}
	from, _ := x.admin.controller(p, x.at)
	to, host := x.verifier.controller(p, x.at)
	raw, reply, err := from.Store.Load(ctx, p.ID)
	must(t, err)
	if p.Subject != img.Steps[n].Head || reply != nil {
		t.Fatal("unexpected instruction or duplicate verification")
	}
	calls := 0
	check := func(ctx context.Context, plan evidence.Plan) (evidence.Result, error) {
		calls++
		in, err := x.verifier.log.read(ctx)
		if err != nil || plan != p || plan.Migration != in.Manifest || !slices.Equal(in.Ranges, img.Ranges) ||
			!bytes.Equal(in.Packets[p.ID].Request, raw) || in.Packets[p.ID].Reply != nil || x.permitted(ctx, n) != nil {
			return evidence.Result{}, ErrTrust
		}
		digest, err := x.audit(ctx, n)
		if err != nil || digest != img.Steps[n].Audit {
			return evidence.Result{}, ErrAudit
		}
		host.request = hash(raw)
		host.result = evidence.Result{Outcome: "verified", Actual: p.Subject, Audit: digest}
		return host.result, nil
	}
	if final {
		// A genuine administrator signature over a different manifest must
		// fail before reservation, even when both physical tips coincide.
		body := bytes.Replace(raw[:len(raw)-ed25519.SignatureSize], []byte(p.Migration.Manifest), []byte(hash([]byte("other inventory"))), 1)
		bad := append(body, ed25519.Sign(x.admin.key, body)...)
		if reply, err := to.Receive(ctx, p, bad, check); err == nil || reply != nil || calls != 0 || x.complete(ctx) {
			t.Fatal("substituted final instruction activated a prefix")
		}
		first, err := x.accepted(ctx, x.initial)
		must(t, err)
		if from.Record(ctx, p, first.Reply) == nil {
			t.Fatal("initial receipt completed final verification")
		}
	}
	reply, err = to.Receive(ctx, p, raw, check)
	must(t, err)
	restored, _ := x.verifier.controller(p, x.at)
	again, err := restored.Receive(ctx, p, raw, nil)
	must(t, err)
	if !bytes.Equal(again, reply) || calls != 1 {
		t.Fatal("receipt was not durable and single use")
	}
	must(t, from.Record(ctx, p, again))
	_, err = x.accepted(ctx, p)
	must(t, err)
}
