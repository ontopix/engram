//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func (v *replacementVault) intact(ctx context.Context) bool {
	if len(v.originals) != v.manifest.Count || len(v.backup) != v.manifest.Count+2 || len(v.ranges) != v.manifest.Count {
		return false
	}
	parent := ""
	for i, e := range v.backup {
		if _, err := labsign.Commit(ctx, e); err != nil || e.Parent != parent {
			return false
		}
		parent = e.ID
		if i < 2 {
			continue
		}
		id, err := wire.RecordID(e.Record, e.Signature)
		original := v.originals[i-2]
		if err != nil || original == nil || v.ranges[i-2] != replacementRange(i-1, id, original.Range()) {
			return false
		}
	}
	return parent == v.manifest.Source.Commit
}

func (x *replacementRun) complete(ctx context.Context) bool {
	m := x.v.manifest
	img, err := x.admin.log.read(ctx)
	if err != nil || len(img.Steps) != m.Count+1 || x.permitted(ctx, m.Count) != nil || x.initial.ID == x.final.ID ||
		x.initial.Verification.Phase != "migration-initial" || x.final.Verification.Phase != "migration-final" ||
		x.initial.Verification.Authorization != x.order.Subject || x.final.Verification.Authorization != x.order.Subject ||
		x.initial.Subject != img.Steps[1].Head || x.final.Subject != img.Steps[m.Count].Head || x.final.Subject.Tip != m.Source.Tip {
		return false
	}
	for _, s := range img.Steps {
		if s.Audit == "" {
			return false
		}
	}
	first, err := x.accepted(ctx, x.initial)
	if err != nil {
		return false
	}
	last, err := x.accepted(ctx, x.final)
	return err == nil && first.Nonce != last.Nonce && !bytes.Equal(first.Reply, last.Reply)
}

// The test stops at evidence for a cutover decision. Neither an invitation
// nor a change to the authoritative source is an effect of this check.
func (x *replacementRun) eligible(t *testing.T) bool {
	t.Helper()
	ctx := t.Context()
	if !x.complete(ctx) {
		return false
	}
	head := x.final.Subject
	final, err := x.accepted(ctx, x.final)
	must(t, err)
	m := policychange.Mandate{Attempt: x.order.Operation, Scope: membershipDigest("cutover comparison", x.final, hash(final.Reply)), Expires: x.order.Expires}
	comparison := custodyChallenge(t, x.observer.r, head, head, m, x.at, func(ctx context.Context) ([]outergit.Entry, error) { return x.observer.fetch(ctx, head) })
	return comparison.Head == head && comparison.Mandate == m && comparison.Digest != "" && comparison.Observed == x.at &&
		comparison.ValidUntil > x.at && x.target.r.CheckHead(ctx, head) == nil && x.complete(ctx)
}

func (x *replacementRun) establish(t *testing.T, a outergit.Envelope) {
	t.Helper()
	ctx, head := t.Context(), x.order.Subject
	step := replacementStep{Head: head}
	x.target.send(t, step.Parent, head, x.at, func(ctx context.Context) error {
		if x.permitted(ctx, 0) != nil {
			return ErrTrust
		}
		return x.admin.log.dispatch(ctx, step, x.at)
	}, a)
	plan := evidence.Plan{Purpose: evidence.Comparison, ID: nonce(), Operation: x.order.Operation, Scope: x.order.Scope, Subject: head, Expires: head.Deadline}
	operator, observer := custodyPeers(t, x.observer.r.profile, &plan, "operator", "observer", x.at)
	msg := message{from: evidence.Controller{Host: operator, Store: operator}, to: evidence.Controller{Host: observer, Store: observer}, plan: plan}
	var err error
	msg.raw, err = msg.from.Issue(ctx, plan)
	must(t, err)
	step.Audit, err = msg.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		if p != plan || p.Subject != x.order.Subject || x.observer.r.CheckAuthorization(ctx, p.Subject, x.at) != nil {
			return evidence.Result{}, ErrTrust
		}
		return evidence.Result{Outcome: "creation", Actual: p.Subject, Observed: x.at}, nil
	})
	must(t, err)
	must(t, x.admin.log.confirm(ctx, step))
}

type replacementCandidate struct {
	step    replacementStep
	records []outergit.Envelope
}

func (x *replacementRun) preflight(t *testing.T, f *fixture, files map[string][]byte) []replacementCandidate {
	t.Helper()
	ctx, a := t.Context(), x.order.Subject
	must(t, x.permitted(ctx, 0))
	prefix, err := x.observer.fetch(ctx, a)
	must(t, err)
	target, err := wire.PolicyTarget(files["access.age"], files["keys.age"])
	must(t, err)
	if target != a.Target || x.at >= a.Deadline {
		t.Fatal("unapproved migration controls")
	}
	rec := wire.Record{Kind: wire.Policy, Revision: 1, Epoch: 1}
	for _, path := range []string{"access.age", "keys.age"} {
		rec.Files = append(rec.Files, wire.File{Path: path, Size: int64(len(files[path])), SHA256: hash(files[path])})
	}
	p, policy := replacementRecord(t, f, a, rec, files, "")
	prefix = append(prefix, outergit.Entry{ID: policy.Commit, Parent: a.Commit, Envelope: p})
	parent := policy
	var planned []replacementCandidate
	for i, span := range x.v.ranges {
		sealed, err := x.reissue(ctx, policy.Policy, i+1)
		must(t, err)
		env, next := replacementData(t, f, parent, sealed, span.Tip)
		prefix = append(prefix, outergit.Entry{ID: next.Commit, Parent: parent.Commit, Envelope: env})
		c := replacementCandidate{step: replacementStep{Number: i + 1, Parent: parent, Head: next, Operation: sealed.OperationID()}, records: []outergit.Envelope{env}}
		if i == 0 {
			c.step.Parent = a
			c.records = []outergit.Envelope{p, env}
		}
		planned = append(planned, c)
		parent = next
	}
	// Check the complete signed candidate, exact inventory, aggregate
	// byte budget and all inner closures before handing off P1/D1.
	if _, err := x.target.signed(ctx, x.target.r.dst, prefix, parent); err != nil {
		t.Fatal("preflight exceeded the signed history budget")
	}
	checked, err := x.target.r.audit(ctx, prefix, wire.RestrictiveFloor{Creation: true}, x.member, x.at)
	must(t, err)
	if checked.result.Checkpoint != parent || checked.result.Data == nil || checked.trail == nil ||
		len(checked.trail.positions) != len(planned)+2 || checked.trail.epochKey != x.roster.EpochKey ||
		x.roster.Reader != x.member.Grant.Recipient || x.roster.Writer != x.target.writer.Member {
		t.Fatal("incomplete destination preflight")
	}
	// Derive the expected operation IDs from authenticated data, separately
	// from the mutable handoff arguments. Keep only private commitments.
	must(t, x.admin.log.transaction(ctx, false, func(img *replacementImage) (bool, error) {
		if len(img.Steps) != 1 || img.Steps[0].Head != a || img.Steps[0].Audit == "" ||
			len(img.Approved) != 0 || len(planned) != len(img.Ranges) {
			return false, ErrTrust
		}
		prior := a
		for i, pos := range checked.trail.positions[2:] {
			expected := replacementStep{Number: i + 1, Parent: prior, Head: pos.head, Operation: pos.operation}
			span := img.Ranges[i]
			if expected != planned[i].step || pos.writer != hash(x.target.writer.Key) ||
				replacementRange(i+1, span.Record, pos.span) != span {
				return false, ErrAudit
			}
			img.Approved = append(img.Approved, expected)
			prior = pos.head
		}
		img.Roster = x.roster
		return true, nil
	}))
	return planned
}

func (x *replacementRun) gate(s replacementStep) func(context.Context) error {
	return func(ctx context.Context) error {
		if s.Number < 1 || x.permitted(ctx, s.Number) != nil || s.Number == 1 && x.checkInitial(ctx, s) != nil {
			return ErrTrust
		}
		return x.admin.log.dispatch(ctx, s, x.at)
	}
}

func (x *replacementRun) transfer(t *testing.T, c replacementCandidate) {
	t.Helper()
	x.target.send(t, c.step.Parent, c.step.Head, x.at, x.gate(c.step), c.records...)
}

func replacementBoundaries(t *testing.T, v *replacementVault) {
	t.Helper()
	m := v.manifest
	bind := func(ranges []evidence.Range) error {
		_, err := evidence.BindManifest(m.Source, m.Target, m.Mandate, ranges)
		return err
	}
	if bind(slices.Delete(slices.Clone(v.ranges), 1, 2)) == nil {
		t.Fatal("missing incremental range accepted")
	}
	bad := slices.Clone(v.ranges)
	bad[1], bad[2] = bad[2], bad[1]
	if bind(bad) == nil {
		t.Fatal("reordered inventory accepted")
	}
	// Metadata only. No large input is allocated, encrypted or imported.
	large := slices.Clone(v.ranges)
	large[0].Length, large[1].Length = 600<<20, 600<<20
	must(t, bind(large))
	large[0].Length = 1<<30 + 1
	if bind(large) == nil || limits().Bytes != 96<<20 {
		t.Fatal("per-range or lab budget changed")
	}
}

func TestReplacementExpiredRoot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
	}{{"single", 1}, {"segmented", 3}, {"unconfirmed", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			src, old, floor, p := replacementSource(t, tc.count)
			at := src.expires + 1
			dst := fixtureFor(t, "sha1", "sha256")
			dst.expires = at + 900
			dst.export = nil
			a, creation, files, epoch, roster := replacementControls(t, dst, p, old, at)
			pins := map[evidence.Peer]ed25519.PublicKey{}
			owner := replacementIdentity(t, old.r.profile, pins, "source-owner")
			admin := replacementIdentity(t, dst.publisher.profile, pins, "administrator")
			verifier := replacementIdentity(t, dst.publisher.profile, pins, "verifier")
			v := replacementRecover(t, src, old, floor, creation, owner, admin, at)
			if v.manifest.Count != tc.count || dst.publisher.data.Limits.PackageBytes != 64<<20 {
				t.Fatal("unexpected manifest or local budget")
			}
			side := replacementSide(dst)
			observer := side
			cfg := dst.cfg
			cfg.Scratch = private(t)
			var err error
			observer.r, err = Open(ctx, cfg)
			must(t, err)
			x := replacementRun{v: v, admin: admin, verifier: verifier, target: side, observer: observer, member: dst.member, epoch: epoch, roster: roster, expiry: dst.expires, at: at}
			x.authorize(t)
			clear(owner.key)
			owner.key = nil
			substitute := x
			substitute.epoch = p.epoch
			if substitute.permitted(ctx, 0) == nil {
				t.Fatal("signed order allowed the source epoch on the destination")
			}
			x.establish(t, a)
			planned := x.preflight(t, dst, files)
			clear(dst.admin)
			clear(dst.writer)
			x.initial = x.instruct(t, "migration-initial", planned[0].step.Head)
			if tc.name == "unconfirmed" {
				x.rejectRelease(t, planned[0], roster)
				must(t, old.r.CheckHead(ctx, floor))
				return
			}
			x.transfer(t, planned[0])
			must(t, x.reconcile(ctx, 1))
			x.verify(t, false)
			if x.eligible(t) {
				t.Fatal("initial receipt alone qualified for cutover")
			}
			if tc.count > 1 {
				replacementBoundaries(t, v)
				x.transfer(t, planned[1])
				// Interrupt after local read-back but before durable confirmation.
				// Reopen with the protected intent and never resend D2.
				img, err := admin.log.read(ctx)
				must(t, err)
				if len(img.Steps) != 3 || img.Steps[2].Audit != "" || x.eligible(t) || admin.log.dispatch(ctx, planned[2].step, at) == nil {
					t.Fatal("interrupted prefix advanced without reconciliation")
				}
				last := v.originals[2]
				v.originals[2] = nil
				if x.permitted(ctx, 3) == nil || x.eligible(t) {
					t.Fatal("missing original permitted continuation")
				}
				must(t, old.r.CheckHead(ctx, floor))
				must(t, side.r.CheckHead(ctx, planned[1].step.Head))
				v.originals[2] = last
				must(t, x.reconcile(ctx, 2))
				x.transfer(t, planned[2])
				must(t, x.reconcile(ctx, 3))
			}
			x.verify(t, true)
			// Even both receipts cannot replace a missing encrypted range.
			incomplete := *v
			incomplete.backup = slices.Clone(v.backup)
			incomplete.backup[2].Payloads = nil
			substitute = x
			substitute.v = &incomplete
			if substitute.eligible(t) || !v.frozen {
				t.Fatal("missing source ciphertext qualified for cutover")
			}
			if !x.eligible(t) || !v.frozen || !v.intact(ctx) || tc.count == 1 && x.initial.Subject != x.final.Subject {
				t.Fatal("incorrect cutover evidence")
			}
			must(t, old.r.CheckHead(ctx, floor))
			if digest, err := custodyAudit(ctx, old.r, v.backup, src.custodian, src.author.Retired, v.mandate.Source, func(ctx context.Context, o custodyOrder) (int64, error) {
				return at, v.allow(ctx, o, creation, at)
			}, nil); err != nil || digest != v.audit {
				t.Fatal("last source backup no longer opens")
			}
		})
	}
}
