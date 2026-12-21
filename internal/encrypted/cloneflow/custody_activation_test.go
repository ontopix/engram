//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// The sole writer has no background sender. Genesis already checked both
// closed transfers and retained its verification receipt. Persist the freeze
// before destroying the ordinary handles, then audit the offline copy.
func custodyPause(t *testing.T, f *fixture, p publication, j adminjournal.Journal, at int64) (adminjournal.State, *custodyHold, *custodyReplacement, *Reader, []byte) {
	t.Helper()
	ctx, r := t.Context(), f.publisher
	s, err := j.Read(ctx)
	must(t, err)
	if s.Floor != p.release.Result || s.Audit != p.audit || len(s.Changes) != 0 || len(s.Retired) != 0 || len(s.Discarded) != 0 ||
		!slices.Equal(s.Spent, f.spent) || len(s.Active.Members) != 2 || at < s.Active.Expires {
		t.Fatal("incomplete or unexpected administrative baseline")
	}
	freeze := adminjournal.Freeze{ID: nonce(), Parent: s.Floor, Scope: membershipDigest("freeze for recovery", s.Floor, s.Audit, p.receipt)}
	s, err = j.Freeze(ctx, s.Generation, freeze, membershipVerify(r, s, s.Floor, freeze))
	must(t, err)
	if !s.Frozen() || len(s.Stops) != 1 || s.Stops[0].Freeze != freeze || s.Stops[0].FrozenAt != at {
		t.Fatal("missing durable writer freeze")
	}
	custodyLoseMembers(f)
	h, old, inspect := custodyAnchor(t, f, p, at)
	h.audit, err = custodyAudit(ctx, r, h.backup[:], f.custodian, s.Retired, old, inspect, nil)
	must(t, err)
	if old.Base != s.Floor || old.Recipient != s.Active.Recovery || old.PolicyExpires != s.Active.Expires ||
		f.writer != nil || f.author.Identity != nil || f.member.Identity != nil {
		t.Fatal("recovery did not isolate the expired roster")
	}
	pause := adminjournal.Pause{Freeze: freeze.ID, Head: s.Floor, Audit: h.audit,
		Writers:   membershipDigest("ordinary identities lost", s.Active.Members),
		Transfers: membershipDigest("closed genesis", p.release, p.receipt),
		Fence:     membershipDigest("exclusive recovery", freeze, j.Branch, h.comparison)}
	s, err = j.Pause(ctx, s.Generation, pause, membershipVerify(r, s, s.Floor, pause))
	must(t, err)
	c, incoming, key := custodyReview(t, f, h, old, inspect, at)
	return s, h, c, incoming, key
}

// The signed grant names a single replacement. Bind the real spent
// enrollment nonce and response, the retained backup and the isolated
// audit separately from the fresh comparison for this exact A attempt.
func (d *custodyDispatch) custodyAuthorize(t *testing.T, r *Reader, s adminjournal.State, c *custodyReplacement) adminjournal.State {
	t.Helper()
	ctx, h, j := t.Context(), d.hold, d.j
	i := c.pending.Intent()
	if !i.Recovery || i.Parent != s.Floor || i.Verifier != hash([]byte(c.recipient)) || !slices.Equal(i.Recipients, []string{i.Verifier}) ||
		!slices.Equal(i.Removed, membershipRecipients(s.Active)) || len(c.store.seen) != 1 || len(c.store.expiry) != 1 || len(c.store.pending) != 0 {
		t.Fatal("unreviewed replacement or missing proof")
	}
	proof := adminjournal.Proof{Recipient: i.Verifier, Receipt: hash(c.proof.Response)}
	for id := range c.store.seen {
		proof.Nonce = hex.EncodeToString(id[:])
	}
	for _, expiry := range c.store.expiry {
		proof.Expires = expiry
	}
	independent := d.custodyComparison(t, r, i.Parent, i.Mandate, s.TimeFloor)
	recovery := adminjournal.Recovery{Audit: h.audit,
		Mandate: membershipDigest("one custody replacement", s.Stops[0], h.comparison, i.Review, proof),
		Backup:  membershipDigest("verified offline custody", s.Floor, s.Active.Recovery, h.audit)}
	a := adminjournal.Approval{Operation: nonce(), Attempt: membershipAttempt(i.Mandate, i.Authorization), Parent: i.Parent, Authorization: i.Authorization,
		Proposed: adminjournal.Policy{Recovery: i.Verifier, Epochs: i.Epochs, Expires: i.PolicyExpires},
		Proofs:   []adminjournal.Proof{proof}, Fresh: i.OnAbandon, Independent: independent, Recovery: recovery, Verifier: i.Verifier}
	ordinary := a
	ordinary.Recovery = adminjournal.Recovery{}
	if _, err := j.PrepareAuthorization(ctx, s.Generation, ordinary, membershipVerify(r, s, s.Floor, ordinary)); err != adminjournal.ErrTime {
		t.Fatal("expired ordinary authority admitted A2")
	}
	retained, err := j.Read(ctx)
	must(t, err)
	if !reflect.DeepEqual(retained, s) {
		t.Fatal("failed authorization consumed the recovery mandate")
	}
	s, err = j.PrepareAuthorization(ctx, s.Generation, a, membershipVerify(r, s, s.Floor, a))
	must(t, err)
	d.approval = a
	s = d.custodySend(t, r, s, c.authorization.Envelope)
	inc := adminjournal.Inclusion{Attempt: i.Attempt, Parent: i.Parent, Head: i.Authorization,
		Audit: membershipDigest("verified A extension", h.audit, i.Parent, i.Authorization)}
	s, err = j.ConfirmAuthorization(ctx, s.Generation, inc, membershipVerify(r, s, inc.Head, inc))
	must(t, err)
	if !s.Frozen() || s.Pending != inc.Head || s.Floor != i.Parent || s.Changes[0].ExposedAt != 0 {
		t.Fatal("authorization advanced the policy or bypassed the hold")
	}
	return s
}

func (d *custodyDispatch) custodyPublish(t *testing.T, r *Reader, s adminjournal.State, c *custodyReplacement) (adminjournal.State, custodyHandover, []byte) {
	t.Helper()
	ctx, j, at := t.Context(), d.j, s.TimeFloor
	prefix, err := d.custodyFetch(ctx, r, s.Pending)
	must(t, err)
	prepared := custodyPrepare(t, r, c, prefix, at)
	clear(c.admin)
	meta := prepared.Metadata()
	d.hold.exposure = prepared.Metadata()
	w := custodyJournals(t, r.profile, d.hold, meta, at)
	req := w.custodyIssue(t)
	m := meta.Comparison.Mandate
	instruction := adminjournal.Instruction{ID: w.plan.ID, Digest: hash(req), Verifier: meta.Intent.Verifier, Expires: w.plan.Expires}
	release := adminjournal.Release{Attempt: membershipAttempt(m, meta.Policy), Parent: s.Pending, Result: meta.Policy, Instruction: instruction}
	s, err = j.PrepareRelease(ctx, s.Generation, release, membershipVerify(r, s, s.Pending, release))
	must(t, err)
	d.release = release
	// A second independent challenge checks the accepted A again at exposure.
	exposure := d.custodyComparison(t, r, s.Pending, m, at)
	env := w.custodyDeliver(t, prepared, prefix, req, func(ctx context.Context, got policychange.Delivery) error {
		if !reflect.DeepEqual(got, meta) || w.issuer.Authenticate(ctx, w.issuer.Pin) != nil || exposure.Digest == meta.Comparison.Digest || s.Changes[0].Release != release ||
			!s.Frozen() || s.Stops[0].PausedAt == 0 || !slices.Contains(s.Spent, d.approval.Proofs[0].Nonce) {
			return ErrTrust
		}
		next, err := j.Expose(ctx, s.Generation, exposure, membershipVerify(r, s, s.Pending, exposure))
		if err != nil {
			return err
		}
		s = next
		return nil
	})
	retained, err := j.Read(ctx)
	must(t, err)
	target, err := wire.PolicyTarget(env.Payloads["access.age"], env.Payloads["keys.age"])
	must(t, err)
	if target != s.Pending.Target || hash(env.Record) != meta.Intent.PolicyDigest || !reflect.DeepEqual(s, retained) ||
		s.Changes[0].Exposure != exposure || s.Changes[0].ConfirmedAt != 0 || !s.Frozen() {
		t.Fatal("P2 escaped the authorized commitment or exposure was lost")
	}
	s = d.custodySend(t, r, s, env)
	inc := adminjournal.Inclusion{Attempt: m.Attempt, Parent: s.Pending, Head: meta.Policy,
		Audit: membershipDigest("signed P inclusion", s.Pending, meta.Policy, meta.Intent.PolicyDigest)}
	s, err = j.KeepPolicy(ctx, s.Generation, inc, membershipVerify(r, s, meta.Policy, inc))
	must(t, err)
	if !s.Frozen() || s.Pending != inc.Parent || s.Floor != d.base || s.Changes[0].Denial != inc || s.Changes[0].ConfirmedAt != 0 {
		t.Fatal("signed P alone confirmed recovery")
	}
	return s, w, req
}

// Load reauthenticates both signed packets, including their nonce and exact
// request digest. Project the result only from the issuer's accepted copy.
// A plausible digest or an authenticated tip alone cannot confirm a policy.
func (w custodyHandover) custodyAccepted(ctx context.Context, s adminjournal.State) (adminjournal.Confirmation, error) {
	issuer, err := w.issuer.Open(ctx)
	if err != nil {
		return adminjournal.Confirmation{}, ErrTrust
	}
	request, reply, err := issuer.Store.Load(ctx, w.plan.ID)
	if err != nil || len(reply) <= ed25519.SignatureSize {
		return adminjournal.Confirmation{}, ErrTrust
	}
	var frame struct{ Result evidence.Result }
	if json.Unmarshal(reply[:len(reply)-ed25519.SignatureSize], &frame) != nil || frame.Result.Outcome != "verified" ||
		frame.Result.Actual != w.plan.Subject {
		return adminjournal.Confirmation{}, ErrTrust
	}
	change := s.Changes[0]
	instruction := adminjournal.Instruction{ID: w.plan.ID, Digest: hash(request), Verifier: w.order.Recipient, Expires: w.plan.Expires}
	if change.LatestInstruction() != instruction || change.Denial.Head != frame.Result.Actual ||
		change.Denial.Parent != w.plan.Verification.Authorization || change.Denial.Attempt != w.plan.Operation ||
		change.Release.Attempt.Scope != w.plan.Scope || change.Approval.Proposed.Expires != w.plan.Verification.PolicyExpires {
		return adminjournal.Confirmation{}, ErrTrust
	}
	want := adminjournal.Confirmation{Inclusion: change.Denial, Instruction: instruction.Digest, Receipt: hash(reply)}
	want.Audit = frame.Result.Audit
	return want, nil
}

func (w custodyHandover) custodyConfirmation(r *Reader, s adminjournal.State) adminjournal.Verify[adminjournal.Confirmation] {
	return func(ctx context.Context, prior adminjournal.State, got adminjournal.Confirmation) error {
		want, err := w.custodyAccepted(ctx, s)
		if err != nil {
			return err
		}
		return membershipVerify(r, s, w.plan.Subject, want)(ctx, prior, got)
	}
}

// W with two real local CAS operations. Lose the response, reopen both
// journals after expiry and confirm only the historical policy transition.
func TestCustodyRecoveryActivation(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	p := f.publish(t)
	ctx, r, at := t.Context(), f.publisher, f.expires+1
	j := incrementAdministration(t, f, p) // Separate journalstore.Admin images and anchor.
	j.Now = func(ctx context.Context) (int64, error) { return at, ctx.Err() }
	channel := custodyChannel{base: p.release.Result, writer: wire.Writer{Member: f.author.Grant.Recipient, Key: f.writer.Public().(ed25519.PublicKey)}}
	s, hold, c, incoming, key := custodyPause(t, f, p, j, at)
	dispatch := custodyDispatch{custodyChannel: channel, j: j, hold: hold}
	s = dispatch.custodyAuthorize(t, r, s, c)
	s, w, req := dispatch.custodyPublish(t, r, s, c)
	calls := 0
	check := func(ctx context.Context, plan evidence.Plan) (evidence.Result, error) {
		calls++
		accepted, err := channel.custodyFetch(ctx, incoming, plan.Subject)
		if err != nil {
			return evidence.Result{}, err
		}
		result, err := w.custodyVerify(ctx, plan, req, incoming, accepted, key)
		if err != nil || incoming.CheckHead(ctx, plan.Subject) != nil {
			return evidence.Result{}, ErrAudit
		}
		return result, nil
	}
	reply, err := custodyOpen(t, w.verifier).Receive(ctx, w.plan, req, check)
	must(t, err)
	unrecorded := adminjournal.Confirmation{Inclusion: s.Changes[0].Denial, Instruction: hash(req), Receipt: hash(reply)}
	unrecorded.Audit = w.verifier.Host.(*custodyHost).result.Audit
	// Even the correct hashes cannot stand in for acceptance by the issuer.
	if _, err := j.ConfirmPolicy(ctx, s.Generation, unrecorded, w.custodyConfirmation(r, s)); err != adminjournal.ErrInvalid {
		t.Fatal("unrecorded verifier response activated P2")
	}
	if _, err := j.Resume(ctx, s.Generation, s.Changes[0].Exposure, membershipVerify(r, s, w.plan.Subject, s.Changes[0].Exposure)); err != adminjournal.ErrBlocked {
		t.Fatal("writer pause ended before receipt acceptance")
	}
	at = w.plan.Verification.PolicyExpires
	custodyRecover(t, w, req, reply, check)
	retained, err := j.Read(ctx)
	must(t, err)
	if !reflect.DeepEqual(retained, s) || calls != 1 || !s.Frozen() {
		t.Fatal("receipt replay changed administrative state")
	}
	confirmed, err := w.custodyAccepted(ctx, retained)
	must(t, err)
	if confirmed != unrecorded {
		t.Fatal("recovered acceptance changed the authenticated result")
	}
	forged := confirmed
	forged.Audit = s.Changes[0].Denial.Audit
	if _, err := j.ConfirmPolicy(ctx, s.Generation, forged, w.custodyConfirmation(r, s)); err != adminjournal.ErrInvalid {
		t.Fatal("public inclusion substituted for the incoming audit")
	}
	s, err = j.Read(ctx)
	must(t, err)
	s, err = j.ConfirmPolicy(ctx, s.Generation, confirmed, w.custodyConfirmation(r, s))
	must(t, err)
	if !s.Frozen() || s.Floor != w.plan.Subject || s.Pending.Sequence != 0 || s.Audit != confirmed.Audit ||
		!reflect.DeepEqual(s.Active, dispatch.approval.Proposed) || s.Changes[0].Confirmation != confirmed || s.Changes[0].ConfirmedAt != at {
		t.Fatal("historical confirmation lost the exact successor or lifted the pause")
	}
	// Even a new authenticated comparison at the same head cannot renew P2.
	m := policychange.Mandate{Attempt: w.plan.Operation, Scope: membershipDigest("resume", confirmed), Expires: at + 60}
	x := channel.custodyComparison(t, incoming, s.Floor, m, at)
	if _, err := j.Resume(ctx, s.Generation, x, membershipVerify(r, s, s.Floor, x)); err != adminjournal.ErrTime {
		t.Fatal("expired recovery resumed writers")
	}
	final, err := j.Read(ctx)
	must(t, err)
	if !reflect.DeepEqual(final, s) || !final.Frozen() || final.Stops[0].ResumedAt != 0 || final.Changes[0].Exposure != retained.Changes[0].Exposure ||
		!hold.custodyIntact(ctx, channel.base) || !hold.frozen || f.writer != nil {
		t.Fatal("expiry lost the fence, exposure or last backup")
	}
}
