//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/receipts"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func custodyCopy(entry outergit.Entry) outergit.Entry {
	out := entry
	out.Record = bytes.Clone(entry.Record)
	out.Signature = bytes.Clone(entry.Signature)
	out.Payloads = make(map[string][]byte, len(entry.Payloads))
	for path, body := range entry.Payloads {
		out.Payloads[path] = bytes.Clone(body)
	}
	return out
}

func custodyAnchor(t *testing.T, f *fixture, p publication, at int64) (*custodyHold, custodyOrder, custodyAuthority) {
	t.Helper()
	r := f.publisher
	opener, err := r.age.Recipient(t.Context(), f.custodian)
	must(t, err)
	base := p.release.Result // Private creation receipt, independent of the supplied line.
	if p.receipt == "" || at < p.release.PolicyExpires {
		t.Fatal("missing verified backup or unexpected policy lifetime")
	}
	order := custodyOrder{Base: base, Head: base, Recipient: hash([]byte(opener)), PolicyExpires: p.release.PolicyExpires}
	decision := policychange.Mandate{Attempt: nonce(), Expires: at + 300, Scope: hash([]byte("inspect " + p.receipt + order.Recipient))}
	proof := custodyCompare(t, r, p.entries[:], base, base, decision, at)
	h := &custodyHold{frozen: true, backup: p.entries, comparison: proof}
	for i, entry := range p.entries {
		h.backup[i] = custodyCopy(entry)
	}
	permit := func(ctx context.Context, got custodyOrder) (int64, error) {
		if got != order || !h.frozen || h.comparison != proof || proof.Mandate != decision || proof.Head != base ||
			proof.Digest == "" || proof.Observed > at || at >= proof.ValidUntil || !h.custodyIntact(ctx, base) {
			return 0, ErrTrust
		}
		return at, ctx.Err()
	}
	return h, order, permit
}

func custodyDenied(t *testing.T, r *Reader, line []outergit.Entry, key []byte, at int64) {
	t.Helper()
	to, err := r.age.Recipient(t.Context(), key)
	must(t, err)
	m := Material{Identity: key, Grant: evidence.Grant{Recipient: hash([]byte(to)), Access: "reader"}, Retired: []access.Retirement{}}
	if v, err := r.audit(t.Context(), line, wire.RestrictiveFloor{Creation: true}, m, at); err == nil || v != (verifiedLine{}) {
		t.Fatal("custody was accepted as an ordinary grant")
	}
}

func TestCustodyRestrictedAudit(t *testing.T) {
	f := fixtureFor(t, "sha256", "sha1")
	p := f.publish(t)
	ctx, r, at := t.Context(), f.publisher, f.expires
	h, order, permit := custodyAnchor(t, f, p, at)
	line := p.entries[:]
	retired := []access.Retirement{}
	custodyDenied(t, r, line, f.custodian, at-1)
	if v, err := r.audit(ctx, line, wire.RestrictiveFloor{Creation: true}, f.member, at); err == nil || v != (verifiedLine{}) {
		t.Fatal("expired policy returned ordinary data")
	}
	digest, err := custodyAudit(ctx, r, line, f.custodian, retired, order, permit, nil)
	must(t, err)
	if len(digest) != 64 {
		t.Fatal("missing private audit commitment")
	}
	reject := func(label string, entries []outergit.Entry, key []byte, log []access.Retirement, want custodyOrder, allow custodyAuthority, reason error) {
		t.Helper()
		if got, err := custodyAudit(ctx, r, entries, key, log, want, allow, nil); err != reason || got != "" {
			t.Fatalf("%s produced evidence or failed at the wrong boundary: %v", label, err)
		}
	}
	reject("no mandate", line, f.custodian, retired, order, nil, ErrTrust)
	reject("no retirement log", line, f.custodian, nil, order, permit, ErrTrust)
	reject("wrong opener", line, f.author.Identity, retired, order, permit, ErrTrust)
	h.frozen = false
	reject("no freeze", line, f.custodian, retired, order, permit, ErrTrust)
	h.frozen = true
	h.backup[1].Payloads["keys.age"][0] ^= 1
	reject("unusable backup", line, f.custodian, retired, order, permit, ErrTrust)
	h.backup[1].Payloads["keys.age"][0] ^= 1
	changed := order
	changed.Head.Destination = hash([]byte("other"))
	reject("different endpoint", line, f.custodian, retired, changed, permit, ErrTrust)
	reject("missing data", line[:2], f.custodian, retired, order, permit, ErrTrust)
	reject("retired epoch", line, f.custodian, []access.Retirement{{Role: access.EpochKey, Epoch: 1, Fingerprint: hash([]byte(p.epoch))}}, order, permit, ErrAudit)

	// Give each negative vector its own external expectation so a simple
	// comparison with the original commit cannot mask a skipped check.
	expect := func(want custodyOrder) custodyAuthority {
		return func(ctx context.Context, got custodyOrder) (int64, error) {
			if got != want {
				return 0, ErrTrust
			}
			return at, ctx.Err()
		}
	}
	member := order
	member.Recipient = f.member.Grant.Recipient
	reject("member claiming custody", line, f.member.Identity, retired, member, expect(member), ErrAudit)
	wrongTip := order
	wrongTip.Base.Tip = hash([]byte("other inner tip"))
	wrongTip.Head = wrongTip.Base
	reject("wrong inner floor", line, f.custodian, retired, wrongTip, expect(wrongTip), ErrChanged)
	calls := 0
	reject("lost authority", line, f.custodian, retired, order, func(ctx context.Context, got custodyOrder) (int64, error) {
		calls++
		if calls > 1 {
			return 0, ErrTrust
		}
		return permit(ctx, got)
	}, ErrTrust)
	if calls != 2 {
		t.Fatal("missing final authority check")
	}

	for _, name := range []string{"writer", "ciphertext", "intermediate transition"} {
		t.Run(name, func(t *testing.T) {
			entries := p.entries
			data := &entries[2]
			reason := ErrAudit
			switch name {
			case "writer":
				data.Signature = ed25519.Sign(f.admin, data.Record)
			case "ciphertext":
				rec, err := wire.ParseRecord(data.Record)
				must(t, err)
				path := rec.Files[0].Path
				bad := bytes.Clone(data.Payloads[path])
				bad[len(bad)-1] ^= 1
				data.Payloads = map[string][]byte{path: bad}
				rec.Files[0].SHA256 = hash(bad)
				data.Record, err = rec.MarshalText()
				must(t, err)
				data.Signature = ed25519.Sign(f.writer, data.Record)
			case "intermediate transition":
				*data = invalidTransition(t, f, p)
				reason = errInnerHistory
			}
			commit, err := outergit.CommitID(r.dst.Format, data.Parent, data.Envelope)
			must(t, err)
			data.ID = commit
			vector := order
			vector.Base.Commit = data.ID
			vector.Base.Record, err = wire.RecordID(data.Record, data.Signature)
			must(t, err)
			vector.Head = vector.Base
			if _, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), entries[:]); err != nil {
				t.Fatal("negative data vector failed public framing")
			}
			if got, err := custodyAudit(ctx, r, entries[:], f.custodian, retired, vector, expect(vector), nil); err != reason || got != "" {
				t.Fatal("unverified data produced evidence or failed at the wrong boundary")
			}
		})
	}
}

func custodyLoseMembers(f *fixture) {
	clear(f.member.Identity)
	clear(f.author.Identity)
	clear(f.writer)
	f.member.Identity, f.author.Identity, f.writer = nil, nil, nil
}

func custodyReview(t *testing.T, f *fixture, h *custodyHold, old custodyOrder, inspect custodyAuthority, at int64) (*custodyReplacement, *Reader, []byte) {
	t.Helper()
	ctx, r := t.Context(), f.publisher
	// A new verifier receives no prior key or ordinary invitation.
	cfg := f.cfg
	cfg.Scratch = private(t)
	incoming, err := Open(ctx, cfg)
	must(t, err)
	key, recipient, err := incoming.age.Generate(ctx)
	must(t, err)
	t.Cleanup(func() { clear(key) })
	store := challenges{map[[32]byte]bool{}, map[[32]byte][]byte{}, map[[32]byte]int64{}}
	proof := custodyProof(t, incoming, old.Base, at, recipient, key, store)
	c := custodyReplacement{base: old.Base, audit: h.audit, comparison: h.comparison.Digest, recipient: recipient, store: store, proof: proof}
	stage := func() (string, error) {
		return custodyAudit(ctx, r, h.backup[:], f.custodian, []access.Retirement{}, old, inspect, &c)
	}
	if digest, err := stage(); err != ErrTrust || digest != "" || c.pending != nil || len(store.pending) != 1 {
		t.Fatal("offline identity alone authorized replacement")
	}
	c.admin = f.admin
	if digest, err := stage(); err != nil || digest != h.audit || c.pending == nil || len(store.pending) != 0 {
		t.Fatalf("replacement was not approved exactly once: %v", err)
	}
	return &c, incoming, key
}

func TestCustodyHandover(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	p := f.publish(t)
	ctx, at, r := t.Context(), f.expires+1, f.publisher
	custodyLoseMembers(f)
	h, old, inspect := custodyAnchor(t, f, p, at)
	var err error
	h.audit, err = custodyAudit(ctx, r, h.backup[:], f.custodian, []access.Retirement{}, old, inspect, nil)
	must(t, err)

	c, incoming, key := custodyReview(t, f, h, old, inspect, at)
	prefix := append(slices.Clone(p.entries[:]), c.authorization)
	prepared := custodyPrepare(t, r, c, prefix, at)
	clear(f.admin)
	h.exposure = prepared.Metadata()
	d := prepared.Metadata()
	removed := []string{old.Recipient, f.member.Grant.Recipient, f.author.Grant.Recipient}
	slices.Sort(removed)
	if !slices.Equal(d.Intent.Removed, removed) || !slices.Equal(d.Intent.Recipients, []string{hash([]byte(c.recipient))}) || len(d.Intent.Epochs) != 2 ||
		d.Policy.Epoch != 2 || d.Policy.Revision != 2 || d.Policy.Tip != old.Base.Tip || d.Intent.Epochs[0] != hash([]byte(p.epoch)) ||
		d.Intent.Epochs[1] == d.Intent.Epochs[0] {
		t.Fatal("incomplete replacement or broken historical continuity")
	}
	w := custodyJournals(t, incoming.profile, h, d, at)
	req := w.custodyIssue(t)
	env := w.custodyDeliver(t, prepared, prefix, req, func(ctx context.Context, got policychange.Delivery) error {
		return w.issuer.Authenticate(ctx, w.issuer.Pin)
	})
	line := append(prefix, outergit.Entry{ID: d.Policy.Commit, Parent: d.Intent.Authorization.Commit, Envelope: env})
	must(t, r.CheckHead(ctx, old.Base))
	custodyRejectSuccessor(t, incoming, line, key, w.order, at)
	custodyDenied(t, incoming, line, key, at)
	if plain, err := r.age.Decrypt(ctx, ageprovider.Keyring, 1, f.custodian, source(line[4].Payloads["keys.age"])); err != ageprovider.ErrAuthentication || plain != nil {
		clear(plain)
		t.Fatal("old custodian retained access or provider failed")
	}
	verifier := custodyOpen(t, w.verifier)
	if got, err := w.custodyVerify(ctx, w.plan, req, incoming, line, key); err == nil || got != (evidence.Result{}) {
		t.Fatal("instruction used without a durable reservation")
	}
	calls := 0
	check := func(ctx context.Context, plan evidence.Plan) (evidence.Result, error) {
		calls++
		return w.custodyVerify(ctx, plan, req, incoming, line, key)
	}
	forged := bytes.Clone(req)
	forged[len(forged)-1] ^= 1
	if reply, err := verifier.Receive(ctx, w.plan, forged, check); err == nil || reply != nil || calls != 0 {
		t.Fatal("unauthenticated instruction invoked the verifier")
	}
	reply, err := verifier.Receive(ctx, w.plan, req, check)
	must(t, err)
	if calls != 1 || len(reply) == 0 {
		t.Fatal("expected a single authenticated result")
	}
	verified := w.verifier.Host.(*custodyHost).result.Audit
	duplicate, err := verifier.Receive(ctx, w.plan, req, check)
	must(t, err)
	if calls != 1 || !bytes.Equal(duplicate, reply) {
		t.Fatal("live retry repeated verification or changed the reply")
	}
	clear(duplicate)
	custodyRecover(t, w, req, reply, check)
	if calls != 1 || !h.frozen || h.exposure.Policy != d.Policy {
		t.Fatal("redelivery repeated the audit or released a hold")
	}
	must(t, r.CheckHead(ctx, old.Base))
	// Historical completion cannot revive the policy. Only another
	// restricted inspection can begin renewal, with independent authority.
	expired := w.plan.Verification.PolicyExpires
	custodyDenied(t, incoming, line, key, expired)
	renew := custodyOrder{Base: d.Policy, Head: d.Policy, Recipient: d.Intent.Verifier, PolicyExpires: expired}
	if _, err := custodyAudit(ctx, incoming, line, key, []access.Retirement{}, renew, inspect, nil); err == nil {
		t.Fatal("old mandate followed a changed line")
	}
	mandate := policychange.Mandate{Attempt: nonce(), Expires: expired + 60, Scope: hash([]byte("inspect " + verified + renew.Recipient))}
	comparison := custodyCompare(t, incoming, line, d.Policy, d.Policy, mandate, expired)
	fresh := func(ctx context.Context, got custodyOrder) (int64, error) {
		if !h.frozen || got != renew || comparison.Head != got.Base || comparison.Digest == "" || comparison.Mandate != mandate {
			return 0, ErrTrust
		}
		return expired, ctx.Err()
	}
	digest, err := custodyAudit(ctx, incoming, line, key, []access.Retirement{}, renew, fresh, nil)
	must(t, err)
	if digest != verified || !h.frozen || !h.custodyIntact(ctx, old.Base) {
		t.Fatal("restricted renewal inspection changed the history or lost the backup")
	}
}

func custodyRejectSuccessor(t *testing.T, r *Reader, line []outergit.Entry, key []byte, order custodyOrder, at int64) {
	t.Helper()
	reject := func(entries []outergit.Entry, want custodyOrder, reason error) {
		t.Helper()
		permit := func(ctx context.Context, got custodyOrder) (int64, error) {
			if got != want {
				return 0, ErrTrust
			}
			return at, ctx.Err()
		}
		if digest, err := custodyAudit(t.Context(), r, entries, key, []access.Retirement{}, want, permit, nil); err != reason || digest != "" {
			t.Fatal("substituted successor produced evidence or failed at the wrong boundary")
		}
	}
	bad := order
	bad.Authorization.Target = hash([]byte("another authorization"))
	reject(line, bad, ErrChanged)
	bad = order
	bad.Directory = hash([]byte("another directory"))
	reject(line, bad, ErrAudit)
	bad = order
	bad.PreviousAudit = hash([]byte("another history"))
	reject(line, bad, ErrChanged)
	// Recompute both outer IDs after a well-formed signature by a stranger.
	// The pinned administrator must still reject P2.
	altered := slices.Clone(line)
	p := &altered[len(altered)-1]
	_, other, err := ed25519.GenerateKey(nil)
	must(t, err)
	p.Signature = ed25519.Sign(other, p.Record)
	clear(other)
	p.ID, err = outergit.CommitID(r.dst.Format, p.Parent, p.Envelope)
	must(t, err)
	order.Head.Commit = p.ID
	order.Head.Record, err = wire.RecordID(p.Record, p.Signature)
	must(t, err)
	order.Head.Policy = order.Head.Record
	reject(altered, order, ErrAudit)
}

// Both peers lose their sessions and signing keys. The first acknowledgment
// never reaches the issuer. Only a digest of it survives in the test oracle.
func custodyRecover(t *testing.T, w custodyHandover, req, reply []byte, check func(context.Context, evidence.Plan) (evidence.Result, error)) {
	t.Helper()
	ctx, p := t.Context(), w.plan
	want := hash(reply)
	clear(reply)
	for _, j := range []receipts.Journal{w.issuer, w.verifier} {
		h := j.Host.(*custodyHost)
		clear(h.key)
		h.key, h.request, h.result, h.at = nil, "", evidence.Result{}, p.Verification.PolicyExpires
	}
	issuer, verifier := custodyOpen(t, w.issuer), custodyOpen(t, w.verifier)
	stored, missing, err := issuer.Store.Load(ctx, p.ID)
	must(t, err)
	if missing != nil || !bytes.Equal(stored, req) {
		t.Fatal("issuer did not retain only the original instruction")
	}
	before, err := w.verifier.Anchor.Load(ctx)
	must(t, err)
	got, err := verifier.Receive(ctx, p, stored, check)
	must(t, err)
	if hash(got) != want {
		t.Fatal("redelivery substituted a result")
	}
	altered := bytes.Clone(got)
	altered[len(altered)-1] ^= 1
	if issuer.Record(ctx, p, altered) == nil {
		t.Fatal("modified receipt accepted")
	}
	start, err := w.issuer.Anchor.Load(ctx)
	must(t, err)
	must(t, issuer.Record(ctx, p, got))
	accepted, err := w.issuer.Anchor.Load(ctx)
	must(t, err)
	again, err := custodyOpen(t, w.verifier).Receive(ctx, p, stored, nil)
	must(t, err)
	must(t, custodyOpen(t, w.issuer).Record(ctx, p, again))
	_, recorded, err := issuer.Store.Load(ctx, p.ID)
	must(t, err)
	final, err := w.issuer.Anchor.Load(ctx)
	must(t, err)
	after, err := w.verifier.Anchor.Load(ctx)
	must(t, err)
	if !bytes.Equal(again, got) || !bytes.Equal(recorded, got) || before != after || accepted.Generation != start.Generation+1 || final != accepted {
		t.Fatal("receipt did not survive exactly one acceptance")
	}
	if raw, err := issuer.Issue(ctx, p); err != evidence.ErrTime || raw != nil {
		t.Fatal("expired instruction reissued")
	}
}
