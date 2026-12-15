//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Audit the actual reachable localbare frames. The existing membership
// handoff also checks the PACK count and the receiver rejects extra, duplicate
// and previously installed objects, including unreachable ones.
type budgetInventory struct {
	objects    map[string]string
	frameBytes int
}

func budgetSnapshot(t *testing.T, r *Reader, cp evidence.Checkpoint) budgetInventory {
	t.Helper()
	ctx := t.Context()
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	budgetOK(t, err)
	src, err := tx.Objects(ctx, r.dst, cp.Commit)
	budgetOK(t, err)
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(src, limit+1))
	budgetOK(t, src.Close())
	budgetOK(t, err)
	defer clear(raw)
	if len(raw) > limit {
		t.Fatal("outer inventory budget exceeded")
	}
	inv := budgetInventory{make(map[string]string), len(raw)}
	for len(raw) > 0 {
		header, tail, ok := bytes.Cut(raw, []byte{'\n'})
		if !ok || len(header) > 100 || len(inv.objects) >= 128 {
			t.Fatal("invalid inventory frame")
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || len(fields[0]) != 64 || inv.objects[fields[0]] != "" {
			t.Fatal("invalid outer object")
		}
		n, err := strconv.Atoi(fields[2])
		if err != nil || n < 0 || n >= len(tail) || tail[n] != '\n' {
			t.Fatal("invalid outer size")
		}
		inv.objects[fields[0]] = fields[1] + " " + hash(tail[:n])
		raw = tail[n+1:]
	}
	return inv
}

func (inv budgetInventory) checkControl(t *testing.T, prev budgetInventory, entry outergit.Entry) {
	t.Helper()
	want := map[string]bool{hash(entry.Record): true, hash(entry.Signature): true}
	switch entry.Kind {
	case outergit.Authorize:
		if len(entry.Payloads) != 0 {
			t.Fatal("authorization carried data")
		}
	case outergit.Policy:
		if len(entry.Payloads) != 2 {
			t.Fatal("unexpected policy payload count")
		}
		for _, name := range []string{"access.age", "keys.age"} {
			b := entry.Payloads[name]
			if len(b) == 0 {
				t.Fatal("missing policy file")
			}
			want[hash(b)] = true
		}
	default:
		t.Fatal("administrative transfer introduced data")
	}
	if len(inv.objects) != len(prev.objects)+len(want)+2 {
		t.Fatal("unexpected administrative object count")
	}
	for id, prior := range prev.objects {
		if inv.objects[id] != prior {
			t.Fatal("prior object lost or replaced")
		}
	}
	commits, trees := 0, 0
	for id, v := range inv.objects {
		if prev.objects[id] != "" {
			continue
		}
		kind, digest, _ := strings.Cut(v, " ")
		switch kind {
		case "commit":
			if id != entry.ID {
				t.Fatal("unexpected new commit")
			}
			commits++
		case "tree":
			trees++
		case "blob":
			if !want[digest] {
				t.Fatal("unreviewed or historical payload transferred")
			}
			delete(want, digest)
		default:
			t.Fatal("unknown object type")
		}
	}
	if len(want) != 0 || commits != 1 || trees != 1 {
		t.Fatal("incomplete signed inventory")
	}
}

func (m *budgetMeter) change(l *membershipLab, action string) string {
	t, r := m.t, l.f.publisher
	base, _, err := l.settledTransfers(l.state)
	budgetOK(t, err)
	prior := budgetSnapshot(t, r, base)
	n := len(l.line)
	before := l.state.Active
	m.phase(action+"_pause_verify", func() { l.membershipPauseFor(t, action, "") })
	var c *membershipChange
	m.phase(action+"_review_stage", func() { c = l.reviewAfterPause(t, action, nil) })
	m.phase(action+"_authorize", func() { c.membershipAuthorize(t, "") })
	if len(l.line) != n+1 || l.line[n].Kind != outergit.Authorize || l.state.Pending.Tip != base.Tip || !l.state.Frozen() {
		t.Fatal("missing separate authorization")
	}
	pending := budgetSnapshot(t, r, l.state.Pending)
	pending.checkControl(t, prior, l.line[n])
	var receipt string
	m.phase(action+"_release_confirm", func() { receipt = c.membershipActivate(t, "") })
	head, _, err := l.settledTransfers(l.state)
	budgetOK(t, err)
	if receipt == "" || head != l.state.Floor || head.Tip != base.Tip || head.Sequence != base.Sequence+2 || l.state.Frozen() ||
		len(l.line) != n+2 || l.line[n+1].Kind != outergit.Policy {
		t.Fatal("policy changed the inner history")
	}
	if action == "admit" && (!slices.Equal(before.Epochs, l.state.Active.Epochs) || len(l.state.Active.Members) != len(before.Members)+1) ||
		action == "rotate" && (head.Epoch != base.Epoch+1 || !reflect.DeepEqual(before.Members, l.state.Active.Members)) {
		t.Fatal("wrong policy transition")
	}
	after := budgetSnapshot(t, r, head)
	after.checkControl(t, pending, l.line[n+1])
	t.Logf("budget change=%s new_data_records=0 history_bundles_uploaded=0 auth_objects=%d policy_objects=%d raw_closure_growth_bytes=%d closure_bytes=%d",
		action, len(pending.objects)-len(prior.objects), len(after.objects)-len(pending.objects), after.frameBytes-prior.frameBytes, after.frameBytes)
	m.controls(l, action, n+1)
	return receipt
}

// Separate a private native wrapping probe from the full handoff (which
// includes proof, review, signing and verification). Reuse only the approved
// roster and the already authenticated latest ring. Never send this probe.
func (m *budgetMeter) controls(l *membershipLab, name string, index int) {
	t, r := m.t, l.f.publisher
	ctx := t.Context()
	codec, err := r.profile.Codec(r.age)
	budgetOK(t, err)
	var keys [][]byte
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	var d access.Directory
	m.phase(name+"_verify_history", func() { _, d = l.membershipHistory(t, codec, &keys) })
	files := l.line[index].Payloads
	recipients := []string{d.Recovery}
	for _, member := range d.Members {
		recipients = append(recipients, member.Recipient)
	}
	ring, err := r.age.Decrypt(ctx, ageprovider.Keyring, len(recipients), l.f.author.Identity, source(files["keys.age"]))
	budgetOK(t, err)
	defer clear(ring)
	var sealed []byte
	m.phase(name+"_ring_construct_wrap_probe", func() {
		derived, e := codec.NewRing(ctx, d.Scope, keys)
		budgetOK(t, e)
		defer derived.Destroy()
		sealed, e = r.age.Encrypt(ctx, ageprovider.Keyring, recipients, source(ring))
		budgetOK(t, e)
	})
	defer clear(sealed)
	plain, err := r.age.Decrypt(ctx, ageprovider.Keyring, len(recipients), l.f.author.Identity, source(sealed))
	budgetOK(t, err)
	defer clear(plain)
	if !bytes.Equal(plain, ring) || len(sealed) != len(files["keys.age"]) || bytes.Equal(sealed, files["keys.age"]) {
		t.Fatal("private wrapping probe mismatch")
	}
	t.Logf("budget policy=%s epochs=%d members=%d access_bytes=%d ring_bytes=%d ring_stanzas=%d",
		name, len(keys), len(d.Members), len(files["access.age"]), len(files["keys.age"]), len(recipients))
}

func (m *budgetMeter) writer(l *membershipLab) (*incrementalWriter, *incrementHost) {
	t, f := m.t, l.f
	ctx, r := t.Context(), f.publisher
	cp := l.state.Floor
	j, _, _ := inviteIncrement(t, f, r, cp, l.genesis.receipt, f.origin, l.j.Branch, f.author)
	s, err := j.Read(ctx)
	budgetOK(t, err)
	state, got, err := r.Receive(ctx, j, s.Generation, f.author, nil)
	budgetOK(t, err)
	if !exactObservation(state, got) || got.Checkpoint != cp || got.Digest != l.state.Audit {
		t.Fatal("writer on wrong base")
	}
	root, err := os.Stat(f.origin)
	budgetOK(t, err)
	host := &incrementHost{f: f, root: root, readAllowed: true, administration: l.j,
		pin: datajournal.Pin{Binding: cp.Binding, Checkout: j.Pin.Checkout, Branch: j.Pin.Branch}}
	store, slot, err := journalstore.Data(private(t), &witness{})
	budgetOK(t, err)
	log := datajournal.Journal{Host: host, Pin: host.pin, Store: store, Anchor: slot}
	_, err = log.Create(ctx)
	budgetOK(t, err)
	pub, err := datapublish.Open(ctx, datapublish.Config{Binding: f.cfg.Binding, Root: f.cfg.Root, PointHelper: f.cfg.PointHelper,
		PointPin: f.cfg.PointPin, AgeDir: f.cfg.AgeDir, Bundle: r.data, Limits: limits(), Now: host.Now})
	budgetOK(t, err)
	return &incrementalWriter{reader: r, acquisition: j, decisions: newDecisionJournal(t, host, log, j), member: f.author, writer: l.writer, publisher: pub}, host
}

func (m *budgetMeter) update(l *membershipLab, w *incrementalWriter, h *incrementHost, name string) {
	t, r := m.t, l.f.publisher
	ctx, base := t.Context(), l.state.Floor
	codec, err := r.profile.Codec(r.age)
	budgetOK(t, err)
	var keys [][]byte
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	_, d := l.membershipHistory(t, codec, &keys)
	key := keys[len(keys)-1]
	to, err := r.age.Recipient(ctx, key)
	budgetOK(t, err)
	if d.Recipient != to || int64(len(keys)) != base.Epoch {
		t.Fatal("wrong active epoch")
	}
	tip := incrementSource(t, l.f, "Synthetic single-note update")
	req, export := h.authorize(t, w, base, tip)
	log := w.decisions.Data
	s, err := log.Read(ctx)
	budgetOK(t, err)
	var draft *preparedIncrement
	m.phase(name+"_prepare", func() {
		s, draft, err = w.prepare(ctx, s.Generation, req, export)
		budgetOK(t, err)
	})
	if draft == nil || s.Last().Phase != datajournal.Prepared || s.Last().View.EpochKey != hash([]byte(to)) {
		t.Fatal("invalid epoch intent")
	}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	budgetOK(t, err)
	counter := &budgetTransport{Transport: tx}
	m.phase(name+"_handoff", func() {
		sent, err := w.handoff(ctx, s, draft, counter, hash([]byte(nonce())))
		budgetOK(t, err)
		if !sent.ExactReadback || sent.Expected != base.Commit || counter.packBytes == 0 || counter.reads != 2 {
			t.Fatal("invalid data transfer")
		}
	})
	m.phase(name+"_reconcile", func() {
		s, err = log.Read(ctx)
		budgetOK(t, err)
		s, err = w.reconcile(ctx, s.Generation, req.Attempt)
		budgetOK(t, err)
	})
	a := s.Last()
	if a.Phase != datajournal.Confirmed || a.Receipt.Parent != base || a.Child.Head.Tip != tip.String() ||
		a.Child.Head.Epoch != base.Epoch || a.Child.Head.Policy != base.Policy || a.Child.Range.Base != base.Tip ||
		a.Child.Range.Length >= budgetAttachment {
		t.Fatal("update did not publish the exact increment")
	}
	prior, err := l.author.log.Read(ctx)
	budgetOK(t, err)
	var trail *auditTrail
	var got Result
	m.phase(name+"_independent_receive", func() {
		state, result, e := l.author.reader.receive(ctx, l.author.log, prior.Generation, l.author.key, nil, &trail)
		budgetOK(t, e)
		if !exactObservation(state, result) || trail == nil || len(trail.entries) != len(l.line)+1 {
			t.Fatal("missing independent audit")
		}
		got = result
	})
	receipt, err := trail.receipt(a.Intent, got)
	budgetOK(t, err)
	entry := trail.entries[len(l.line)]
	cipher := entry.Payloads["parts/00000000"]
	n, err := ageprovider.StanzaCount(cipher)
	budgetOK(t, err)
	if receipt != a.Receipt || entry.Kind != outergit.Data || len(entry.Payloads) != 1 || n != 1 || trail.epochKey != hash([]byte(to)) {
		t.Fatal("data did not use one current epoch recipient")
	}
	// Use the already verified file list and writer. Keep the existing
	// epoch check inside Open so the limit comparison never needs a key
	// or an exported plaintext fixture.
	rec, err := wire.ParseRecord(entry.Record)
	budgetOK(t, err)
	if len(rec.Files) != 1 || rec.Files[0].Path != "parts/00000000" {
		t.Fatal("unexpected signed part list")
	}
	file := rec.Files[0]
	parts := []bundle.Part{{Path: file.Path, Length: file.Size, Digest: file.SHA256, Data: cipher}}
	binding := bundle.Binding{Channel: base.Channel, Policy: base.Policy, Writer: a.Child.Writer}
	opened, err := r.data.Open(ctx, binding, parts, func(ctx context.Context, in io.Reader, out io.Writer) error {
		plain, err := r.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
		if err != nil {
			return err
		}
		defer clear(plain)
		_, body, ok := bytes.Cut(plain, []byte("\n\n"))
		if !ok || hash(body) != a.Child.Range.Digest || int64(len(body)) != a.Child.Range.Length {
			return ErrAudit
		}
		_, err = out.Write(plain)
		return err
	})
	budgetOK(t, err)
	for _, old := range keys[:len(keys)-1] {
		membershipCannotOpen(t, r, ageprovider.Data, 1, old, cipher)
	}
	l.line = trail.entries
	l.uploads = append(l.uploads, a)
	if len(l.uploads) == 2 {
		m.phase("record_limit_codec", func() { m.recordLimit(l, opened) })
	}
	t.Logf("budget update=%s members=%d epoch=%d stanzas=%d bundle_bytes=%d data_bytes=%d pack_upload_bytes=%d handoff_download_bytes=%d",
		name, len(d.Members), base.Epoch, n, a.Child.Range.Length, len(cipher), counter.packBytes, counter.received)
}

// Prove the exact failure before the public receive path normalizes errors.
// Audit through P3 privately from D1. No journal can accept this prefix.
func (m *budgetMeter) recordLimit(l *membershipLab, third *bundle.Opened) {
	t, ctx := m.t, m.t.Context()
	d1 := l.genesis.release.Result
	d2, d3 := l.uploads[0].Child, l.uploads[1].Child
	r := *l.f.publisher
	r.data.Limits.Records = 2
	floor := wire.RestrictiveFloor{OID: d1.Commit, ID: d1.Record, PolicyID: d1.Policy,
		Sequence: d1.Sequence, Revision: d1.Revision, Epoch: d1.Epoch}
	prefix, err := r.audit(ctx, l.line[:len(l.line)-1], floor, l.f.member, time.Now().Unix())
	budgetOK(t, err)
	if prefix.floor != d1 || prefix.result.Checkpoint != l.state.Floor || prefix.result.Digest != l.state.Audit ||
		prefix.result.Data == nil || prefix.result.Data.OperationID() != d2.Operation {
		t.Fatal("two-record audit did not verify D2 through the intervening policies")
	}
	previous := prefix.result.Data
	span, err := datajournal.RangeOf(previous.Range())
	budgetOK(t, err)
	if span != d2.Range || span.Base != d1.Tip || d3.Range.Base != span.Tip {
		t.Fatal("wrong record budget lineage")
	}
	if v, err := r.data.Verify(ctx, third, previous, nil); !errors.Is(err, bundle.ErrLimit) || v != nil {
		t.Fatal("D3 did not exhaust the two-record budget")
	}
	// Change only Records. Both calls borrow the same authenticated D3
	// and the same verified prefix, including the operation inventory.
	r.data.Limits.Records = 3
	v, err := r.data.Verify(ctx, third, previous, nil)
	budgetOK(t, err)
	if v == nil || v.OperationID() != d3.Operation {
		t.Fatal("three-record control did not verify D3")
	}
	span, err = datajournal.RangeOf(v.Range())
	budgetOK(t, err)
	if span != d3.Range {
		t.Fatal("control verified a different increment")
	}
}
