//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/gitraw"
)

// Both real single-use handoffs must reach this receiver before either
// may enter localbare. Its pinned transport and files lock choose the winner.
// Each synthetic witness owns exactly one dispatcher, with no background
// work, queue or retry. Only that witness can attest terminal exclusion.
type pilotUpload struct {
	outergit.Transport
	w                       *replayWriter
	state                   datajournal.State
	draft                   *preparedIncrement
	want                    outergit.Update
	handle                  string
	arrived, other          chan struct{}
	key                     ed25519.PrivateKey
	peer                    evidence.Peer
	pub                     ed25519.PublicKey
	used                    bool
	upload                  datajournal.Attempt
	pack, record, signature []byte
	terminalAt              int64
	proof                   []byte
	sent                    outergit.Evidence
	err                     error
}

func (u *pilotUpload) terminal() string {
	return membershipDigest("pilot terminal rejection before ref update", u.peer, u.want, u.handle,
		u.upload.Attempt, u.upload.Child.Operation, u.upload.Audit, hash(u.pack), u.terminalAt)
}

func (u *pilotUpload) CompareAndSwap(ctx context.Context, update outergit.Update, src io.Reader) (outergit.LocalResult, error) {
	in, ok := src.(*bytes.Reader)
	if !ok || in.Len() == 0 || in.Len() > 1<<20 || int64(in.Len()) != in.Size() || u.used || update != u.want {
		return outergit.LocalResult{}, ErrTrust
	}
	u.used = true
	s, err := u.w.decisions.Data.Read(ctx)
	a := s.Last()
	if err != nil || len(s.Attempts) != 1 || a.Intent != u.state.Last().Intent || a.Phase != datajournal.Unknown ||
		a.Dispatch.Handle != u.handle || a.Dispatch.At == 0 {
		return outergit.LocalResult{}, ErrTrust
	}
	u.upload = a
	u.pack = make([]byte, in.Len())
	if _, err := in.ReadAt(u.pack, 0); err != nil {
		return outergit.LocalResult{}, err
	}
	close(u.arrived)
	select {
	case <-ctx.Done():
		return outergit.LocalResult{}, ctx.Err()
	case <-u.other:
	}
	result, err := u.Transport.CompareAndSwap(ctx, update, in)
	if errors.Is(err, outergit.ErrChanged) && result.Closed && !result.CASAttempted && in.Len() == len(u.pack) {
		u.terminalAt = time.Now().Unix()
		u.proof = ed25519.Sign(u.key, []byte(u.terminal()))
	}
	return result, err
}

func pilotPrepare(t *testing.T, w *replayWriter, parent evidence.Checkpoint, tip gitraw.OID) *pilotUpload {
	t.Helper()
	ctx := t.Context()
	key := membershipSigningKey(t)
	pub := key.Public().(ed25519.PublicKey)
	u := &pilotUpload{w: w, Transport: w.transfers, key: key, pub: pub, peer: evidence.Peer{Role: "receiver", Fingerprint: hash(pub)},
		arrived: make(chan struct{}), handle: hash([]byte(nonce()))}
	before, err := w.decisions.Data.Read(ctx)
	must(t, err)
	req, export := w.host.authorize(t, &w.incrementalWriter, parent, tip)
	sign := w.sign
	// Keep the exact approved public bytes for the separate fork model.
	w.sign = func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		sig, e := sign(ctx, kind, raw)
		if e == nil {
			u.record, u.signature = bytes.Clone(raw), bytes.Clone(sig)
		}
		return sig, e
	}
	u.state, u.draft, err = w.prepare(ctx, before.Generation, req, export)
	must(t, err)
	a := u.state.Last()
	if u.draft == nil || len(u.state.Attempts) != 1 || a.Phase != datajournal.Prepared || a.View.Head != parent ||
		a.Mode != datajournal.Ordinary || a.Authority.Automatic || a.Authority.MaxAttempts != 1 || a.Child.Head.Tip != tip.String() {
		t.Fatal("missing bounded ordinary proposal against the common parent")
	}
	u.want = outergit.Update{Binding: w.reader.dst, Expected: parent.Commit, Tip: a.Child.Head.Commit, Kind: outergit.Data}
	return u
}

func pilotRace(t *testing.T, a, b *pilotUpload) (won, lost *pilotUpload) {
	t.Helper()
	if a.want.Binding != b.want.Binding || a.want.Expected != b.want.Expected || a.want.Tip == b.want.Tip ||
		a.w.host.pin.Checkout == b.w.host.pin.Checkout || a.w.acquisition.Dir == b.w.acquisition.Dir ||
		a.w.reader.data.Scratch == b.w.reader.data.Scratch || a.w.writer.Equal(b.w.writer) || a.w.member.Grant == b.w.member.Grant {
		t.Fatal("writers are not independent contenders")
	}
	a.other, b.other = b.arrived, a.arrived
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var workers sync.WaitGroup
	for _, u := range []*pilotUpload{a, b} {
		workers.Go(func() {
			u.sent, u.err = u.w.handoff(ctx, u.state, u.draft, u, u.handle)
			if !u.used || !errors.Is(u.err, outergit.ErrUncertain) && u.err != nil {
				cancel()
			}
		})
	}
	workers.Wait()
	for _, u := range []*pilotUpload{a, b} {
		u.w.sign = nil
		if !u.used || u.w.transfers.calls != 1 || u.sent.Dispatch != outergit.TransferPossible || u.sent.Update != u.want ||
			!u.sent.Local.Closed || u.upload.Intent != u.state.Last().Intent {
			t.Fatalf("both journaled transfers must reach the pinned receiver: %v", u.err)
		}
		switch {
		case u.err == nil && u.sent.ExactReadback && u.sent.Local.CASAttempted && u.terminalAt == 0:
			won = u
		case errors.Is(u.err, outergit.ErrUncertain) && !u.sent.ExactReadback && !u.sent.Local.CASAttempted && u.terminalAt >= u.upload.Dispatch.At:
			lost = u
		default:
			t.Fatalf("unexpected receiver outcome: %v", u.err)
		}
	}
	if won == nil || lost == nil {
		t.Fatal("the service did not select exactly one child")
	}
	must(t, won.w.reader.CheckHead(ctx, won.upload.Child.Head))
	return won, lost
}

func (u *pilotUpload) verifyTerminal(ctx context.Context, sig []byte) error {
	if !u.used || u.w.transfers.calls != 1 || u.terminalAt < u.upload.Dispatch.At || u.upload.Dispatch.Handle != u.handle ||
		u.sent.Local.CASAttempted || !u.sent.Local.Closed || u.w.sign != nil {
		return ErrTrust
	}
	return u.w.reader.profile.VerifyEvidence(ctx, map[evidence.Peer]ed25519.PublicKey{u.peer: u.pub}, u.peer, []byte(u.terminal()), sig)
}

// A stale conditional update alone must leave the attempt unknown. Retain
// its original disclosure and require independent comparison strictly after
// the signed terminal receipt. No new acquisition or data slot is substituted.
func pilotSettle(t *testing.T, won, lost *pilotUpload) (datajournal.Attempt, datajournal.Attempt, Result) {
	t.Helper()
	ctx := t.Context()
	winner, loser := won.w, lost.w
	current, err := winner.decisions.Data.Read(ctx)
	must(t, err)
	confirmed, err := winner.reconcile(ctx, current.Generation, won.upload.Attempt)
	must(t, err)
	accepted := confirmed.Last()
	head := accepted.Child.Head
	if accepted.Intent != won.upload.Intent || accepted.Phase != datajournal.Confirmed || accepted.Receipt.Occurrences != 1 ||
		accepted.Receipt.Head != head || accepted.Dispatch != won.upload.Dispatch {
		t.Fatal("winner missing unique inclusion")
	}
	log := loser.decisions.Protected()
	state, err := log.Read(ctx)
	must(t, err)
	attempt := lost.upload
	if _, err = loser.reconcile(ctx, state.Generation, attempt.Attempt); !errors.Is(err, datajournal.ErrUnknown) {
		t.Fatal("the competing child alone settled an exposure")
	}
	state, err = log.Read(ctx)
	must(t, err)
	if state.Last().Phase != datajournal.Unknown || state.Last().Dispatch != attempt.Dispatch || state.Last().Witness != accepted.Child {
		t.Fatal("lost the pending dispatch or its exact competitor")
	}
	if lost.verifyTerminal(ctx, nil) == nil {
		t.Fatal("unsigned receiver evidence accepted")
	}
	must(t, lost.verifyTerminal(ctx, lost.proof))
	closure := datajournal.Closure{Attempt: attempt.Attempt, Operation: attempt.Child.Operation, Handle: lost.handle, Method: "all-terminal",
		Fence: membershipDigest("one spent sender and receiver", lost.want, lost.peer, attempt.Authority, lost.handle),
		Proof: membershipDigest("signed pilot rejection", lost.terminal(), lost.proof), ResolvedAt: lost.terminalAt}
	observer := membershipClient{reader: winner.reader, log: winner.acquisition, key: winner.member}
	mandate := policychange.Mandate{Attempt: attempt.Attempt, Scope: membershipDigest("pilot after closure", attempt.Intent, closure, head), Expires: attempt.Authority.Expires}
	known, err := winner.acquisition.Read(ctx)
	must(t, err)
	if known.Observed.Head != head || known.Observed.Digest == "" {
		t.Fatal("observer lacks its own authenticated head")
	}
	x, err := observer.membershipCompare(ctx, t, mandate, head, known.Observed.Digest)
	must(t, err)
	var got Result
	settled, err := log.Reconcile(ctx, state.Generation, attempt.Attempt, func(ctx context.Context, p datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
		if p != log.Pin || i != attempt.Intent || d != attempt.Dispatch || lost.verifyTerminal(ctx, lost.proof) != nil ||
			x.Head != head || x.Attempt != i.Attempt || x.Observed <= closure.ResolvedAt {
			return datajournal.Receipt{}, ErrTrust
		}
		read, trail, e := loser.observe(ctx)
		if e != nil || read.Checkpoint != head {
			return datajournal.Receipt{}, ErrAudit
		}
		receipt, e := trail.receipt(i, read)
		if e != nil || receipt.Child != accepted.Child || receipt.Occurrences != 0 {
			return datajournal.Receipt{}, ErrAudit
		}
		receipt.Closure = closure
		receipt.Comparison = datajournal.Comparison{Attempt: i.Attempt, Operation: i.Child.Operation, Head: head, Digest: x.Digest, Observed: x.Observed, Expires: x.Expires}
		got = read
		return receipt, nil
	})
	must(t, err)
	rejected := settled.Last()
	if rejected.Phase != datajournal.Lost || rejected.Intent != attempt.Intent || rejected.Dispatch != attempt.Dispatch ||
		rejected.Receipt.Closure != closure || rejected.Receipt.Head != head || lost.w.transfers.calls != 1 {
		t.Fatal("loss was not closed with original exposure intact")
	}
	return accepted, rejected, got
}
