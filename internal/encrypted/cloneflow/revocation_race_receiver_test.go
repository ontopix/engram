//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"os/exec"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// One synchronous upload and one receiver-side queue slot. The lost reply
// closes the local sender only. The receiver owns the sole pack from then on.
// There is no second writer dispatch, even when the update loses.
type revocationReceiver struct {
	outergit.Transport
	log       datajournal.Journal
	want      outergit.Update
	handle    string
	peer      evidence.Peer
	pub       ed25519.PublicKey
	key       ed25519.PrivateKey
	upload    datajournal.Attempt
	pack      []byte
	calls     int
	fencedAt  int64
	signature []byte
	consumed  bool
}

func (q *revocationReceiver) CompareAndSwap(ctx context.Context, u outergit.Update, src io.Reader) (outergit.LocalResult, error) {
	q.calls++
	s, err := q.log.Read(ctx)
	a := s.Last()
	if err != nil || q.calls != 1 || u != q.want || len(s.Attempts) != 1 || a.Phase != datajournal.Unknown ||
		a.Dispatch.At == 0 || a.Dispatch.Handle != q.handle || a.View.Head.Commit != u.Expected || a.Child.Head.Commit != u.Tip {
		return outergit.LocalResult{}, ErrTrust
	}
	raw, err := io.ReadAll(io.LimitReader(src, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 || !bytes.HasPrefix(raw, []byte("PACK")) {
		return outergit.LocalResult{}, ErrTrust
	}
	q.upload, q.pack = a, raw
	return outergit.LocalResult{Closed: true}, outergit.ErrUncertain
}

// This stronger service guarantee is supplied by the synthetic receiver,
// never inferred from Git, a timeout or an unchanged ref. Once fenced, the
// queued update can only be evaluated on an already advanced, append-only
// line. If A never lands the old D can never commit. No other dispatcher,
// ref reset or concurrent receiver exists in this single-slot experiment.
func (q *revocationReceiver) fenceBody() string {
	return membershipDigest("receiver excludes old parent", q.peer, q.want, q.handle,
		q.upload.Attempt, q.upload.Child.Operation, hash(q.pack), q.fencedAt)
}

func (q *revocationReceiver) verifyFence(ctx context.Context, r *Reader, sig []byte) error {
	if q.fencedAt == 0 || q.fencedAt < q.upload.Dispatch.At || q.calls != 1 || q.upload.Dispatch.Handle != q.handle {
		return ErrTrust
	}
	return r.profile.VerifyEvidence(ctx, map[evidence.Peer]ed25519.PublicKey{q.peer: q.pub}, q.peer, []byte(q.fenceBody()), sig)
}

func (q *revocationReceiver) resolve(ctx context.Context) (outergit.LocalResult, error) {
	if q.consumed || q.calls != 1 || len(q.pack) == 0 {
		return outergit.LocalResult{}, ErrTrust
	}
	if q.fencedAt != 0 {
		a, err := q.Transport.Advertise(ctx, q.want.Binding)
		if err != nil || a.Binding != q.want.Binding || a.VerifiedEmpty || a.Refs == q.want.Expected+"\t"+q.want.Ref+"\n" {
			return outergit.LocalResult{}, ErrTrust
		}
	}
	q.consumed = true
	return q.Transport.CompareAndSwap(ctx, q.want, bytes.NewReader(q.pack))
}

func (q *revocationReceiver) fence(t *testing.T, r *Reader) {
	t.Helper()
	ctx := t.Context()
	q.fencedAt = time.Now().Unix()
	q.signature = ed25519.Sign(q.key, []byte(q.fenceBody()))
	if _, err := q.resolve(ctx); !errors.Is(err, ErrTrust) || q.consumed {
		t.Fatal("fenced upload could still take effect before A")
	}
	if q.verifyFence(ctx, r, nil) == nil {
		t.Fatal("unsigned receiver barrier accepted")
	}
	must(t, q.verifyFence(ctx, r, q.signature))
}

// Recover the ciphertext from the actual uploaded pack, including in the
// losing case where localbare rejects the old parent before reading a byte.
// This disposable bare database has no objects from the inner repository.
func (q *revocationReceiver) ciphertext(t *testing.T) []byte {
	t.Helper()
	dir := private(t)
	git(t, dir, "init", "-q", "--bare", "--template=", "--object-format="+string(q.want.Format))
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", "--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "unpack-objects", "-q")
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(q.pack)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	must(t, cmd.Run())
	blob := func(path string) []byte { return git(t, dir, "cat-file", "blob", q.want.Tip+":"+path) }
	cipher := blob("parts/00000000")
	env := outergit.Envelope{Kind: outergit.Data, Record: blob("record"), Signature: blob("signature"), Payloads: map[string][]byte{"parts/00000000": cipher}}
	id, err := outergit.CommitID(q.want.Format, q.want.Expected, env)
	must(t, err)
	if id != q.upload.Child.Head.Commit {
		t.Fatal("pack did not contain the exact signed D")
	}
	return cipher
}

func queueRevocationData(t *testing.T, l *membershipLab, w *incrementalWriter, state datajournal.State, draft *preparedIncrement) *revocationReceiver {
	t.Helper()
	ctx, r := t.Context(), l.f.publisher
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	t.Cleanup(func() { clear(key) })
	q := &revocationReceiver{Transport: tx, log: w.decisions.Protected(), handle: hash([]byte(nonce())),
		pub: pub, key: key, peer: evidence.Peer{Role: "receiver", Fingerprint: hash(pub)},
		want: outergit.Update{Binding: r.dst, Kind: outergit.Data, Expected: l.state.Floor.Commit, Tip: state.Last().Child.Head.Commit}}
	sent, err := w.handoff(ctx, state, draft, q, q.handle)
	if !errors.Is(err, outergit.ErrUncertain) || sent.Dispatch != outergit.TransferPossible || !sent.Local.Closed ||
		sent.Local.CASAttempted || sent.ExactReadback || sent.Update != q.want || q.calls != 1 ||
		q.upload.Intent != state.Last().Intent || q.upload.View.Head != l.state.Floor || q.upload.View.EpochKey != l.state.Active.Epochs[0] {
		t.Fatal("missing private exposure or unexpected transfer outcome")
	}
	must(t, r.CheckHead(ctx, l.state.Floor))
	return q
}
