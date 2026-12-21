//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One genesis policy per side in this fixture. The roster comes from
// private provisioning. The independent directory audit checks it again.
type replacementWire struct {
	r      *Reader
	writer wire.Writer
}

func replacementSide(f *fixture) replacementWire {
	return replacementWire{f.publisher, wire.Writer{Member: f.author.Grant.Recipient, Key: f.writer.Public().(ed25519.PublicKey)}}
}

func (w replacementWire) signed(ctx context.Context, b outergit.Binding, line []outergit.Entry, head evidence.Checkpoint) (*wire.SignedHistory, error) {
	if head.Binding != w.r.binding || b != w.r.dst || int64(len(line)) != head.Sequence {
		return nil, ErrTrust
	}
	admin, err := w.r.profile.VerifyAdmin(ctx, w.r.wirePin(), limits(), line)
	if err != nil {
		return nil, ErrAudit
	}
	roster := map[string][]wire.Writer{}
	if head.Sequence > 1 {
		roster[head.Policy] = []wire.Writer{w.writer}
	}
	signed, err := admin.VerifyWriters(ctx, roster)
	if err != nil {
		return nil, ErrAudit
	}
	h := signed.Head()
	if h.OID != head.Commit || h.ID != head.Record || h.PolicyID != head.Policy || h.Revision != head.Revision || h.Epoch != head.Epoch ||
		h.Target != head.Target || h.Deadline != head.Deadline || h.Frozen != (head.Sequence == 1) || head.Sequence > 1 && h.DataID != head.Record {
		return nil, ErrChanged
	}
	return signed, nil
}

func (w replacementWire) fetch(ctx context.Context, head evidence.Checkpoint) ([]outergit.Entry, error) {
	r := w.r
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return nil, ErrTrust
	}
	var line []outergit.Entry
	client := outergit.Client{Binding: r.dst, Transport: tx, Verify: func(ctx context.Context, b outergit.Binding, entries []outergit.Entry) error {
		if _, err := w.signed(ctx, b, entries, head); err != nil {
			return err
		}
		for _, e := range entries {
			line = append(line, custodyCopy(e))
		}
		return nil
	}}
	if tip, err := client.Observe(ctx, head.Commit); err != nil || tip != head.Commit {
		return nil, ErrChanged
	}
	return line, nil
}

func (w replacementWire) send(t *testing.T, parent, head evidence.Checkpoint, at int64, gate func(context.Context) error, envs ...outergit.Envelope) {
	t.Helper()
	w.attempt(t, parent, head, at, gate, nil, envs...)
}

func (w replacementWire) attempt(t *testing.T, parent, head evidence.Checkpoint, at int64, gate func(context.Context) error, wantErr error, envs ...outergit.Envelope) {
	t.Helper()
	ctx, r := t.Context(), w.r
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	watch := &membershipTransport{Transport: tx, corrupt: wantErr == outergit.ErrUncertain}
	var staged *wire.SignedHistory
	client := outergit.Client{Binding: r.dst, Transport: watch, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if int64(len(line)) == parent.Sequence {
			_, err := w.signed(ctx, b, line, parent)
			return err
		}
		s, err := w.signed(ctx, b, line, head)
		staged = s
		return err
	}}
	want := outergit.Update{Binding: r.dst, Kind: envs[0].Kind, Expected: parent.Commit, Tip: head.Commit}
	if len(envs) == 2 {
		want.Intermediate, err = outergit.CommitID(r.dst.Format, parent.Commit, envs[0])
		must(t, err)
	}
	prepare := func(ctx context.Context, u outergit.Update) error {
		if staged == nil || u != want || parent.Sequence > 0 && r.CheckHead(ctx, parent) != nil {
			return ErrTrust
		}
		if err := staged.CheckDispatch(wire.Dispatch{Create: parent.Sequence == 0, Parent: parent.Commit, Previous: parent.Record,
			Now: func() (time.Time, error) { return time.Unix(at, 0), ctx.Err() }}); err != nil {
			return err
		}
		return gate(ctx)
	}
	var sent outergit.Evidence
	if parent.Sequence == 0 {
		sent, err = client.Create(ctx, envs[0], prepare)
	} else {
		sent, err = client.Advance(ctx, parent.Commit, prepare, envs...)
	}
	if wantErr != nil {
		if !errors.Is(err, wantErr) || sent.ExactReadback || sent.Update != want ||
			wantErr == outergit.ErrBlocked && (watch.calls != 0 || sent.Dispatch != outergit.BeforeHandoff) ||
			wantErr == outergit.ErrUncertain && (watch.calls != 1 || watch.rejected == nil || sent.Dispatch != outergit.TransferPossible) {
			t.Fatal("wrong rejection or migration transfer boundary")
		}
		must(t, r.CheckHead(ctx, parent))
		return
	}
	must(t, err)
	if watch.calls != 1 || !sent.Local.Closed || !sent.Local.CASAttempted || sent.Update != want || !sent.ExactReadback ||
		sent.PairAttempted() != (len(envs) == 2) {
		t.Fatal("missing exact isolated CAS and read-back")
	}
}

func replacementRecord(t *testing.T, f *fixture, parent evidence.Checkpoint, rec wire.Record, files map[string][]byte, tip string) (outergit.Envelope, evidence.Checkpoint) {
	t.Helper()
	r := f.publisher
	rec.Binding, rec.Parent, rec.Previous, rec.Sequence = r.wirePin(), parent.Commit, parent.Record, parent.Sequence+1
	key := f.admin
	if rec.Kind == wire.Data {
		key = f.writer
	}
	exact, err := rec.MarshalText()
	must(t, err)
	raw, sig, err := r.profile.Sign(t.Context(), rec, key.Public().(ed25519.PublicKey), func(ctx context.Context, kind string, body []byte) ([]byte, error) {
		if ctx.Err() != nil || kind != rec.Kind || !bytes.Equal(body, exact) {
			return nil, ErrTrust
		}
		return ed25519.Sign(key, body), nil
	})
	must(t, err)
	env := outergit.Envelope{Kind: outergit.Kind(rec.Kind), Record: raw, Signature: sig, Payloads: files}
	cp := evidence.Checkpoint{Binding: r.binding, Sequence: rec.Sequence, Policy: rec.Policy, Revision: rec.Revision, Epoch: rec.Epoch, Tip: tip, Target: rec.Target, Deadline: rec.Deadline}
	cp.Record, err = wire.RecordID(raw, sig)
	must(t, err)
	cp.Commit, err = outergit.CommitID(r.dst.Format, parent.Commit, env)
	must(t, err)
	if rec.Kind == wire.Policy {
		cp.Policy = cp.Record
	}
	return env, cp
}

func (w replacementWire) binding(policy string) bundle.Binding {
	return bundle.Binding{Channel: w.r.binding.Channel, Policy: policy, Writer: hash(w.writer.Key)}
}

func (w replacementWire) encrypt(epoch string) bundle.Encrypt {
	return func(ctx context.Context, in io.Reader, out io.Writer) error {
		b, err := w.r.age.Encrypt(ctx, ageprovider.Data, []string{epoch}, io.NopCloser(in))
		if err != nil {
			return ErrAudit
		}
		_, err = out.Write(b)
		return err
	}
}

func replacementData(t *testing.T, f *fixture, parent evidence.Checkpoint, sealed *bundle.Sealed, tip string) (outergit.Envelope, evidence.Checkpoint) {
	t.Helper()
	rec := wire.Record{Kind: wire.Data, Policy: parent.Policy, Epoch: 1, Revision: 1}
	files := map[string][]byte{}
	for _, part := range sealed.Parts {
		rec.Files = append(rec.Files, wire.File{Path: part.Path, Size: part.Length, SHA256: part.Digest})
		files[part.Path] = part.Data
	}
	return replacementRecord(t, f, parent, rec, files, tip)
}

// Only fixture construction exports from a checkout. After this point
// migration has ciphertext, the trusted floor and offline custody alone.
func replacementSource(t *testing.T, n int) (*fixture, replacementWire, evidence.Checkpoint, publication) {
	t.Helper()
	f := fixtureFor(t, "sha1", "sha256")
	f.expires = time.Now().Unix() + 295
	p := f.publish(t)
	w := replacementSide(f)
	head, base := p.release.Result, f.export.Range().Tip
	ctx := t.Context()
	for i := 1; i < n; i++ {
		tip := incrementSource(t, f, "Private synthetic migration increment")
		v, err := w.r.data.Export(ctx, f.origin, base, tip)
		must(t, err)
		sealed, err := w.r.data.Seal(ctx, v, w.binding(head.Policy), w.encrypt(p.epoch))
		must(t, err)
		env, next := replacementData(t, f, head, sealed, tip.String())
		w.send(t, head, next, time.Now().Unix(), func(ctx context.Context) error {
			if time.Now().Unix() >= f.expires || head.Tip != base.String() {
				return ErrTrust
			}
			return ctx.Err()
		}, env)
		head, base = next, tip
	}
	line, err := w.fetch(ctx, head)
	must(t, err)
	checked, err := w.r.audit(ctx, line, wire.RestrictiveFloor{Creation: true}, f.member, time.Now().Unix())
	must(t, err)
	if checked.result.Checkpoint != head || checked.result.Data == nil {
		t.Fatal("unverified source before loss")
	}
	clear(f.admin)
	f.admin = nil
	custodyLoseMembers(f)
	f.export = nil
	return f, w, head, p
}

// ReserveGenesis accepts fresh exports only. Build the restricted controls
// with access instead, so even D1 must come through bundle.Reissue.
func replacementControls(t *testing.T, f *fixture, p publication, old replacementWire, at int64) (outergit.Envelope, evidence.Checkpoint, map[string][]byte, string, replacementRoster) {
	t.Helper()
	r := f.publisher
	approval, ring, epoch, proofs := f.approve(t)
	defer ring.Destroy()
	if proofs.expires <= at || proofs.epoch == p.creation.EpochFingerprint || proofs.proofs == "" || len(approval.Recipients()) != 3 {
		t.Fatal("stale or reused migration keys")
	}
	for _, fp := range []string{proofs.epoch, proofs.writer, proofs.verifier, proofs.custodian, hash(f.writer.Public().(ed25519.PublicKey)), r.binding.Root} {
		if fp == old.r.binding.Root || fp == hash(old.writer.Key) || fp == p.creation.EpochFingerprint || slices.Contains(p.creation.Recipients, fp) {
			t.Fatal("cross-channel key reuse")
		}
	}
	files := map[string][]byte{}
	roster := replacementRoster{Writer: proofs.writer, Reader: proofs.verifier, Custodian: proofs.custodian,
		EpochKey: proofs.epoch, Epoch: 1, Proofs: proofs.proofs, Expires: proofs.expires}
	err := approval.Stage(t.Context(), ring, func(ctx context.Context, to string, dir []byte, recipients []string, keys []byte) error {
		fingerprints := make([]string, len(recipients))
		for i, recipient := range recipients {
			fingerprints[i] = hash([]byte(recipient))
		}
		if to != epoch || hash([]byte(to)) != roster.EpochKey || !slices.Equal(approval.Recipients(), recipients) ||
			!slices.Contains(fingerprints, roster.Writer) || !slices.Contains(fingerprints, roster.Reader) ||
			!slices.Contains(fingerprints, roster.Custodian) {
			return ErrTrust
		}
		var err error
		files["access.age"], err = r.age.Encrypt(ctx, ageprovider.SingleControl, []string{epoch}, source(dir))
		if err != nil {
			return err
		}
		files["keys.age"], err = r.age.Encrypt(ctx, ageprovider.Keyring, recipients, source(keys))
		return err
	})
	must(t, err)
	target, err := wire.PolicyTarget(files["access.age"], files["keys.age"])
	must(t, err)
	a, cp := replacementRecord(t, f, evidence.Checkpoint{}, wire.Record{Kind: wire.Authorize, Deadline: min(at+180, proofs.expires), Target: target}, nil, "")
	return a, cp, files, epoch, roster
}
