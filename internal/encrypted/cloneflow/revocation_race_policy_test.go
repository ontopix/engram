//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// membershipReview starts a new D1-only pause. Here the existing pause
// already accounts for the upload and can instead pin D2. Review from
// scratch on that exact floor, without editing the genesis evidence.
func reviewRevocation(t *testing.T, l *membershipLab) *membershipChange {
	t.Helper()
	ctx, r, s := t.Context(), l.f.publisher, l.state
	codec, err := r.profile.Codec(r.age)
	must(t, err)
	var keys [][]byte
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	h, active := l.membershipHistory(t, codec, &keys)
	recipient, err := r.age.Recipient(ctx, l.applicant.Identity)
	must(t, err)
	reader := access.Member{Recipient: recipient, Role: access.Reader}
	idx := slices.Index(active.Members, reader)
	if idx < 0 || len(keys) != 1 {
		t.Fatal("missing reader or unexpected prior epoch")
	}
	d := active
	d.Members = slices.Delete(slices.Clone(active.Members), idx, idx+1)
	d.Revision++
	d.Epoch++
	key, to, err := r.age.Generate(ctx)
	must(t, err)
	keys = append(keys, key)
	d.Recipient = to
	approved, proofs := l.membershipApprove(t, codec, h, d, reader, false)
	epochs := append(slices.Clone(s.Active.Epochs), hash([]byte(to)))
	proposed := membershipPolicy(t, d, epochs)
	directory, err := codec.EncodeDirectory(ctx, d)
	must(t, err)
	dirHash := hash(directory)
	clear(directory)
	ring, err := codec.NewRing(ctx, d.Scope, keys)
	must(t, err)
	defer ring.Destroy()
	stop := s.Stops[len(s.Stops)-1]
	deadline := l.f.expires - 90
	review := policychange.Review{Parent: s.Floor, Directory: dirHash, Epochs: epochs,
		Mandate: policychange.Mandate{Attempt: nonce(), Expires: l.f.expires - 60}}
	review.Scope = membershipDigest("authorize", stop, review.Attempt, s.Floor, s.Audit, proposed, dirHash, proofs, deadline, review.Expires)
	c := &membershipChange{membershipLab: l, review: review, deadline: deadline, proposed: proposed, proofs: proofs}
	budget := limits()
	for _, e := range l.line {
		budget.Records--
		budget.Bytes -= int64(len(e.Record) + len(e.Signature))
		for _, b := range e.Payloads {
			budget.Bytes -= int64(len(b))
		}
	}
	c.a, c.pending, err = policychange.Build(ctx, policychange.Input{Base: s.Floor, Active: active, RetiredTargets: s.Discarded,
		Review: review, Approval: approved, Ring: ring, Profile: r.profile, Age: r.age, Administrator: l.f.cfg.Root,
		Limits: budget, Deadline: deadline, Now: l.j.Now, SignAuthorization: c.membershipSigner(wire.Authorize)})
	must(t, err)
	c.intent = c.pending.Intent()
	i := c.intent
	if !reflect.DeepEqual(i.Review, review) || i.Authorization.Record != c.signedA || i.Authorization.Target != c.target ||
		i.PolicyExpires != proposed.Expires || len(c.a.Payloads) != 0 || !slices.Equal(i.Removed, []string{l.applicant.Grant.Recipient}) ||
		!slices.Equal(i.Recipients, membershipRecipients(proposed)) || !slices.Equal(i.OnAbandon, approved.OnAbandon()) {
		t.Fatal("revocation diverged from the reviewed reader, epoch or floor")
	}
	return c
}

// Unlike membershipSigned, the last data ID need not be D1. The host
// already audited the prefix, its unique writer and the reviewed change.
// Check every predecessor, signer and the exact last D during staging and
// read-back. Admission, removal and rotation all keep the same sole writer.
func sendRevocation(t *testing.T, c *membershipChange, base Result, parent, head evidence.Checkpoint, env outergit.Envelope) {
	t.Helper()
	ctx, r := t.Context(), c.f.publisher
	lastD := c.genesis.release.Result.Record
	if base.Checkpoint.Record != base.Checkpoint.Policy {
		lastD = base.Checkpoint.Record
	}
	next := outergit.Entry{ID: head.Commit, Parent: parent.Commit, Envelope: env}
	line := append(slices.Clip(c.line), next)
	verify := func(ctx context.Context, b outergit.Binding, entries []outergit.Entry) (*wire.SignedHistory, error) {
		if b != r.dst || len(entries) < len(c.line) || len(entries) > len(line) {
			return nil, ErrTrust
		}
		admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), entries)
		if err != nil {
			return nil, err
		}
		writers := map[string][]wire.Writer{}
		for n, e := range entries {
			if e.ID != line[n].ID {
				return nil, ErrChanged
			}
			if e.Kind == outergit.Policy {
				id, err := wire.RecordID(e.Record, e.Signature)
				if err != nil {
					return nil, err
				}
				writers[id] = []wire.Writer{{Member: c.f.author.Grant.Recipient, Key: c.writer}}
			}
		}
		signed, err := admin.VerifyWriters(ctx, writers)
		if err != nil {
			return nil, err
		}
		want := parent
		if len(entries) == len(line) {
			want = head
		}
		got := signed.Head()
		if got.OID != want.Commit || got.ID != want.Record || got.PolicyID != want.Policy || got.Sequence != want.Sequence ||
			got.Revision != want.Revision || got.Epoch != want.Epoch || got.Target != want.Target || got.Deadline != want.Deadline ||
			got.Frozen != (want.Target != "") || got.DataID != lastD || want.Tip != base.Checkpoint.Tip {
			return nil, ErrAudit
		}
		return signed, nil
	}
	local, err := verify(ctx, r.dst, line)
	must(t, err)
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	watch := &membershipTransport{Transport: tx}
	client := outergit.Client{Binding: r.dst, Transport: watch, Verify: func(ctx context.Context, b outergit.Binding, entries []outergit.Entry) error {
		_, err := verify(ctx, b, entries)
		return err
	}}
	want := outergit.Update{Binding: r.dst, Kind: env.Kind, Expected: parent.Commit, Tip: head.Commit}
	sent, err := client.Advance(ctx, parent.Commit, func(ctx context.Context, u outergit.Update) error {
		err := local.CheckDispatch(wire.Dispatch{Parent: parent.Commit, Previous: parent.Record, Now: func() (time.Time, error) {
			at, err := c.j.Now(ctx)
			if err != nil || at < c.state.TimeFloor {
				return time.Time{}, ErrTrust
			}
			return time.Unix(at, 0), nil
		}})
		if err != nil {
			return err
		}
		return c.membershipDispatch(ctx, want, u, parent, "")
	}, env)
	must(t, err)
	if sent.Update != want || sent.Dispatch != outergit.TransferPossible || !sent.ExactReadback || !sent.Local.Closed ||
		!sent.Local.CASAttempted || watch.calls != 1 || watch.objects != uint32(4+len(env.Payloads)) {
		t.Fatal("unexpected revocation update or inventory")
	}
	c.line = line
	c.transfers = append(c.transfers, sent)
}

func authorizeRevocation(t *testing.T, c *membershipChange, base Result) {
	t.Helper()
	ctx, r, s, i := t.Context(), c.f.publisher, c.state, c.intent
	if base.Checkpoint != s.Floor || base.Digest != s.Audit || i.Parent != s.Floor {
		t.Fatal("stale authorization review")
	}
	x, err := c.observer.membershipCompare(ctx, t, i.Mandate, s.Floor, s.Audit)
	must(t, err)
	c.approval = adminjournal.Approval{Operation: nonce(), Attempt: membershipAttempt(i.Mandate, i.Authorization), Parent: s.Floor,
		Authorization: i.Authorization, Proposed: c.proposed, Proofs: c.proofs, Fresh: i.OnAbandon, Independent: x}
	c.state, err = c.j.PrepareAuthorization(ctx, s.Generation, c.approval, membershipVerify(r, s, s.Floor, c.approval))
	must(t, err)
	sendRevocation(t, c, base, s.Floor, i.Authorization, c.a)
	checked, _, err := c.author.membershipRead(ctx, i.Authorization)
	must(t, err)
	inc := adminjournal.Inclusion{Attempt: i.Attempt, Parent: s.Floor, Head: i.Authorization, Audit: checked.Pending.Digest}
	c.state, err = c.j.ConfirmAuthorization(ctx, c.state.Generation, inc, membershipVerify(r, c.state, inc.Head, inc))
	must(t, err)
}

func activateRevocation(t *testing.T, c *membershipChange, base Result, w *incrementalWriter, q *revocationReceiver) (evidence.Checkpoint, string) {
	t.Helper()
	ctx, r, j := t.Context(), c.f.publisher, c.j
	env := c.membershipPrepare(t)
	s, head := c.state, c.delivery.Policy
	sendRevocation(t, c, base, s.Pending, head, env)
	inc := adminjournal.Inclusion{Attempt: c.release.Attempt, Parent: s.Pending, Head: head,
		Audit: membershipDigest("signed readback", s.Pending, head, c.intent.PolicyDigest)}
	s, err := j.KeepPolicy(ctx, s.Generation, inc, membershipVerify(r, s, head, inc))
	must(t, err)
	if !s.Frozen() || s.Floor != base.Checkpoint || c.f.writer != nil {
		t.Fatal("P read-back lifted the pause")
	}
	_, got, err := c.author.membershipRead(ctx, head)
	must(t, err)
	if got.Data.OperationID() != base.Data.OperationID() || got.Data.Range() != base.Data.Range() || got.Expires != c.proposed.Expires {
		t.Fatal("rotation changed the preceding data")
	}
	inc.Audit = got.Digest
	confirmed := adminjournal.Confirmation{Inclusion: inc}
	s, err = j.ConfirmPolicy(ctx, s.Generation, confirmed, membershipVerify(r, s, head, confirmed))
	must(t, err)
	if !s.Frozen() || s.Floor != head || s.Pending.Sequence != 0 || s.Audit != got.Digest || c.f.writer != nil {
		t.Fatal("rotation skipped the writer pause")
	}
	if q.fencedAt != 0 {
		reconcileRevocationLoss(t, c, w, q, got)
	}
	resume, err := c.observer.membershipCompare(ctx, t, c.release, head, got.Digest)
	must(t, err)
	s, err = j.Resume(ctx, s.Generation, resume, membershipVerify(r, s, head, resume))
	must(t, err)
	c.state, err = j.Read(ctx)
	must(t, err)
	stop, last := s.Stops[len(s.Stops)-1], s.Changes[len(s.Changes)-1]
	if !reflect.DeepEqual(s, c.state) || s.Frozen() || !reflect.DeepEqual(s.Active, c.proposed) || last.Confirmation != confirmed ||
		last.ExposedAt == 0 || last.Exposure != c.exposure || last.ConfirmedAt == 0 || stop.Resume != resume || stop.ResumedAt < resume.Observed ||
		stop.ResumedAt >= resume.Expires || !slices.Equal(stop.ResumeAttempts, []adminjournal.Comparison{resume}) {
		t.Fatal("lost exposure or early resumption")
	}
	c.f.writer, c.pausedWriter = c.pausedWriter, nil
	return head, resume.Digest
}

// The signed barrier settles the old transfer's ability to update the ref.
// Loss still requires the audited A/P suffix and independent comparison
// after that barrier. The default continuity-only adapter cannot assert it.
func reconcileRevocationLoss(t *testing.T, c *membershipChange, w *incrementalWriter, q *revocationReceiver, got Result) {
	t.Helper()
	ctx, a := t.Context(), q.upload
	s, err := q.log.Read(ctx)
	must(t, err)
	if _, e := w.reconcile(ctx, s.Generation, a.Attempt); !errors.Is(e, datajournal.ErrUnknown) {
		t.Fatal("loss without independent closure")
	}
	s, err = q.log.Read(ctx)
	must(t, err)
	if s.Last().Witness.Head != c.intent.Authorization || s.Last().Dispatch != a.Dispatch || !s.Last().Pending() {
		t.Fatal("missing competing A or lost exposure")
	}
	proof := membershipDigest("signed receiver barrier", q.fenceBody(), q.signature)
	closure := datajournal.Closure{Attempt: a.Attempt, Operation: a.Child.Operation, Handle: a.Dispatch.Handle,
		Fence: c.state.Stops[len(c.state.Stops)-1].Pause.Fence, Method: "barrier", Proof: proof, ResolvedAt: q.fencedAt}
	m := policychange.Mandate{Attempt: a.Attempt, Scope: membershipDigest("excluded D", a.Intent, closure, got.Checkpoint), Expires: c.deadline}
	x, err := c.observer.membershipCompare(ctx, t, m, got.Checkpoint, got.Digest)
	must(t, err)
	resolved, err := q.log.Reconcile(ctx, s.Generation, a.Attempt, func(ctx context.Context, p datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
		if p != q.log.Pin || i != a.Intent || d != a.Dispatch || !q.consumed || q.verifyFence(ctx, c.f.publisher, q.signature) != nil ||
			x.Observed <= q.fencedAt || x.Head != got.Checkpoint || x.Attempt != a.Attempt {
			return datajournal.Receipt{}, ErrTrust
		}
		current, trail, e := w.observe(ctx)
		if e != nil || current.Checkpoint != x.Head || current.Digest != got.Digest {
			return datajournal.Receipt{}, ErrAudit
		}
		rec, e := trail.receipt(i, current)
		if e != nil || rec.Child.Head != c.intent.Authorization || rec.Occurrences != 0 {
			return datajournal.Receipt{}, ErrAudit
		}
		rec.Closure = closure
		rec.Comparison = datajournal.Comparison{Attempt: a.Attempt, Operation: a.Child.Operation, Digest: x.Digest, Head: x.Head, Observed: x.Observed, Expires: x.Expires}
		return rec, nil
	})
	must(t, err)
	if resolved.Last().Phase != datajournal.Lost || resolved.Last().Dispatch != a.Dispatch || resolved.Last().Receipt.Closure != closure {
		t.Fatal("lost D was retried or lost its disclosure record")
	}
}
