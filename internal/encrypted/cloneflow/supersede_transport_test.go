//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One synthetic receiver-side witness, separately pinned before handoff.
// Only this path can enter the synchronous localbare receiver. Once entered,
// fence the unique handle permanently. Sign a terminal inventory only after
// consuming the entire pack and returning from the receiver without a CAS.
// This assumes an honest external witness, not a property of Git replies.
type supersedeReceiver struct {
	outergit.Transport
	want        outergit.Update
	handle      adminjournal.Attempt
	peer        evidence.Peer
	pub         ed25519.PublicKey
	key         ed25519.PrivateKey
	loseA, used bool
	pack        string
	at          int64
	signature   []byte
}

func (w *supersedeReceiver) terminal() string {
	return membershipDigest("receiver: rejected before ref operation", w.peer, w.want, w.handle, w.pack, w.at)
}

func (w *supersedeReceiver) CompareAndSwap(ctx context.Context, u outergit.Update, pack io.Reader) (outergit.LocalResult, error) {
	in, ok := pack.(*bytes.Reader)
	if w.used || u != w.want || !ok || in.Len() == 0 || int64(in.Len()) != in.Size() {
		return outergit.LocalResult{}, ErrTrust
	}
	w.used = true
	raw := make([]byte, in.Len())
	if _, err := in.ReadAt(raw, 0); err != nil {
		return outergit.LocalResult{}, err
	}
	w.pack = hash(raw)
	result, err := w.Transport.CompareAndSwap(ctx, u, in)
	if w.loseA && u.Kind == outergit.Authorize && err == nil && result.Closed && result.CASAttempted {
		return result, outergit.ErrUncertain
	}
	if u.Kind == outergit.Policy && in.Len() == 0 && errors.Is(err, outergit.ErrInvalid) && result.Closed && !result.CASAttempted {
		w.at = time.Now().Unix()
		w.signature = ed25519.Sign(w.key, []byte(w.terminal()))
	}
	return result, err
}

func (c *supersedeChange) send(t *testing.T, env outergit.Envelope, loseA, rejectP bool) *supersedeReceiver {
	t.Helper()
	ctx, r := t.Context(), c.f.publisher
	parent, head, attempt := c.intent.Parent, c.intent.Authorization, c.approval.Attempt
	policy := env.Kind == outergit.Policy
	if policy {
		parent, head = c.intent.Authorization, c.delivery.Policy
		attempt = membershipAttempt(c.release, head)
	}
	want := outergit.Update{Binding: r.dst, Expected: parent.Commit, Tip: head.Commit, Kind: env.Kind}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	defer clear(key)
	receiver := &supersedeReceiver{Transport: tx, want: want, handle: attempt, loseA: loseA,
		peer: evidence.Peer{Role: "receiver", Fingerprint: hash(pub)}, pub: pub, key: key}
	watch := &membershipTransport{Transport: receiver, corrupt: rejectP}
	client := outergit.Client{Binding: r.dst, Transport: watch, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		_, e := c.membershipSigned(ctx, b, line, parent, head)
		return e
	}}
	entry := outergit.Entry{ID: head.Commit, Parent: parent.Commit, Envelope: env}
	line := append(c.line[:len(c.line):len(c.line)], entry)
	signed, err := c.membershipSigned(ctx, r.dst, line, parent, head)
	must(t, err)
	dispatch := wire.Dispatch{Parent: parent.Commit, Previous: parent.Record, Now: func() (time.Time, error) {
		at, e := c.j.Now(ctx)
		if e != nil || at < c.state.TimeFloor {
			return time.Time{}, adminjournal.ErrTime
		}
		return time.Unix(at, 0), nil
	}}
	sent, err := client.Advance(ctx, parent.Commit, func(ctx context.Context, got outergit.Update) error {
		if got != want || r.CheckHead(ctx, parent) != nil || signed.CheckDispatch(dispatch) != nil || c.authority(ctx, policy) != nil {
			return ErrTrust
		}
		s := c.state
		last := s.Changes[len(s.Changes)-1]
		if policy {
			if last.Release.Result != head || last.Release.Attempt != attempt || last.Exposure != c.exposure || last.ExposedAt == 0 ||
				last.DeniedAt != 0 || last.ClosedAt != 0 || last.ConfirmedAt != 0 {
				return ErrTrust
			}
		} else {
			if last.DispatchedAt != 0 || last.Approval.Authorization != head || last.Approval.Attempt != attempt {
				return ErrTrust
			}
			d := adminjournal.Dispatch{Attempt: attempt.ID, Evidence: membershipDigest("payload-free A", got, c.intent)}
			var e error
			c.state, e = c.j.DispatchAuthorization(ctx, s.Generation, d, membershipVerify(r, s, parent, d))
			if e != nil {
				return e
			}
		}
		return c.authority(ctx, policy)
	}, env)
	if !receiver.used || watch.calls != 1 || watch.objects != uint32(4+len(env.Payloads)) ||
		sent.Update != want || sent.Dispatch != outergit.TransferPossible || !sent.Local.Closed || sent.PairAttempted() {
		t.Fatal("unexpected transfer or pack inventory")
	}
	if rejectP {
		if !policy || !errors.Is(err, outergit.ErrUncertain) || !errors.Is(watch.rejected, outergit.ErrInvalid) ||
			sent.Local.CASAttempted || sent.ExactReadback || receiver.at == 0 {
			t.Fatal("P did not fail after possible handoff")
		}
		must(t, r.CheckHead(ctx, parent))
		c.withdrawn = true
		return receiver
	}
	if loseA {
		if policy || !errors.Is(err, outergit.ErrUncertain) || sent.ExactReadback || !sent.Local.CASAttempted {
			t.Fatal("missing uncertain A")
		}
	} else {
		must(t, err)
		if !sent.ExactReadback || !sent.Local.CASAttempted {
			t.Fatal("missing exact read-back")
		}
	}
	c.line = line
	c.transfers = append(c.transfers, sent)
	return receiver
}

func (c *supersedeChange) checkTerminal(ctx context.Context, w *supersedeReceiver, signature []byte) error {
	s := c.state
	last := s.Changes[len(s.Changes)-1]
	if !c.withdrawn || !w.used || w.pack == "" || w.at < last.ExposedAt || w.handle != last.Release.Attempt ||
		w.want != (outergit.Update{Binding: c.f.publisher.dst, Expected: s.Pending.Commit, Tip: last.Release.Result.Commit, Kind: outergit.Policy}) ||
		c.f.writer != nil || !c.writer.Equal(c.pausedWriter.Public()) || !s.Frozen() {
		return ErrTrust
	}
	pins := map[evidence.Peer]ed25519.PublicKey{w.peer: w.pub}
	return c.f.publisher.profile.VerifyEvidence(ctx, pins, w.peer, []byte(w.terminal()), signature)
}

func (c *supersedeChange) closeRejected(t *testing.T, w *supersedeReceiver) {
	t.Helper()
	ctx, r := t.Context(), c.f.publisher
	c.reload(t)
	s := c.state
	last := s.Changes[len(s.Changes)-1]
	if last.ClosedAt != 0 || last.ExposedAt == 0 || last.ConfirmedAt != 0 || last.DeniedAt != 0 ||
		last.Release.Result != c.delivery.Policy || last.Exposure != c.exposure || s.Pending != c.intent.Authorization {
		t.Fatal("local rejection changed publication or lost exposure")
	}
	if _, err := supersedeRun(s); err == nil {
		t.Fatal("local rejection sufficed for supersession")
	}
	if _, err := w.CompareAndSwap(ctx, w.want, bytes.NewReader([]byte("retry"))); !errors.Is(err, ErrTrust) {
		t.Fatal("receiver handle was reusable")
	}
	if err := c.checkTerminal(ctx, w, nil); err == nil {
		t.Fatal("missing receiver authentication")
	}
	bad := bytes.Clone(w.signature)
	bad[0] ^= 1
	if err := c.checkTerminal(ctx, w, bad); err == nil {
		t.Fatal("modified receiver attestation")
	}
	must(t, c.checkTerminal(ctx, w, w.signature))

	// Unix-second comparisons must be strictly later than the terminal
	// result. Waiting here supplies no evidence of closure.
	if delay := time.Until(time.Unix(w.at+1, 0)); delay > 0 {
		select {
		case <-ctx.Done():
			t.Fatal("comparison canceled")
		case <-time.After(delay):
		}
	}
	stop := s.Stops[0]
	proof := membershipDigest("signed terminal", w.terminal(), w.signature)
	fence := membershipDigest("sole dispatcher withdrawn", stop.Pause.Fence, w.handle, w.want, w.peer)
	compare := c.release
	compare.Scope = membershipDigest("post-terminal comparison", c.release, w.handle, stop.Pause.Writers, fence, proof)
	checked, err := c.compare(ctx, t, compare, s.Pending)
	must(t, err)
	if checked.Observed <= w.at || checked.Digest == c.exposure.Digest || checked.Digest == c.comparison.Digest {
		t.Fatal("stale comparison")
	}
	recon := evidence.Reconciliation{Attempt: w.handle.ID, IntendedPolicy: last.Release.Result.Record, Transfers: w.handle.Transfers,
		Writers: stop.Pause.Writers, Fence: fence, Method: "all-terminal", Proof: proof, Comparison: checked.Digest,
		ResolvedAt: w.at, ComparedAt: checked.Observed}
	msg := issue(t, r.profile, evidence.Plan{Purpose: evidence.Closure, Operation: w.handle.ID, Subject: s.Pending,
		Scope: w.handle.Scope, Closure: recon, Expires: checked.Expires}, "operator", "administrator")
	x := adminjournal.Closure{Reconciliation: recon, Scope: w.handle.Scope, Operator: msg.plan.Issuer.Fingerprint,
		Receipt: hash(msg.raw), Authorization: s.Pending, Head: s.Pending, Expires: msg.plan.Expires}
	// Even structurally complete fields plus agreement on A are insufficient
	// without a separately authenticated operator receipt.
	verify := func(ctx context.Context, before adminjournal.State, got adminjournal.Closure) error {
		raw, _, err := msg.to.Store.Load(ctx, msg.plan.ID)
		if err != nil || !bytes.Equal(raw, msg.raw) || hash(raw) != got.Receipt || got.Reconciliation != msg.plan.Closure ||
			got.Head != msg.plan.Subject || got.Scope != msg.plan.Scope || got.Operator != msg.plan.Issuer.Fingerprint ||
			c.checkTerminal(ctx, w, w.signature) != nil || !c.withdrawn {
			return ErrTrust
		}
		return membershipVerify(r, c.state, s.Pending, x)(ctx, before, got)
	}
	bad = bytes.Clone(msg.raw)
	bad[len(bad)-1] ^= 1
	if _, e := msg.to.Receive(ctx, msg.plan, bad, nil); e == nil {
		t.Fatal("corrupt closure accepted")
	}
	if _, e := c.j.Close(ctx, c.state.Generation, x, verify); !errors.Is(e, adminjournal.ErrInvalid) {
		t.Fatal("closed without authenticated receipt")
	}
	c.state, err = c.j.Read(ctx)
	must(t, err)
	if !c.state.Frozen() || !reflect.DeepEqual(c.state.Changes, s.Changes) || c.state.Pending != s.Pending {
		t.Fatal("unverified closure changed obligations")
	}
	if _, e := c.j.PrepareAuthorization(ctx, c.state.Generation, adminjournal.Approval{}, membershipVerify(r, c.state, s.Pending, adminjournal.Approval{})); !errors.Is(e, adminjournal.ErrBlocked) {
		t.Fatal("review opened before closure")
	}
	c.state, err = c.j.Read(ctx)
	must(t, err)
	_, err = msg.to.Receive(ctx, msg.plan, msg.raw, nil)
	must(t, err)
	c.state, err = c.j.Close(ctx, c.state.Generation, x, verify)
	must(t, err)
	c.reload(t)
	if c.state.Pending != s.Pending || c.state.Changes[len(c.run)].Closure != x {
		t.Fatal("closure did not preserve the pending authorization")
	}
	if _, err := supersedeRun(c.state); err != nil {
		t.Fatal("incomplete retirement inventory")
	}
	c.author.key.Retired = c.state.Retired
	c.observer.key.Retired = c.state.Retired
	c.f.author.Retired = c.state.Retired
}
