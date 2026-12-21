//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// The independent owner's protected decision precedes the manifest and
// permits only this isolated inspection and sealed transfer. The signed
// bilateral migration order follows the complete source audit.
type replacementMandate struct {
	Purpose, Operation, Nonce, Comparison string
	Owner, Administrator                  evidence.Peer
	Source                                custodyOrder
	Target                                evidence.Checkpoint
	Issued, Expires                       int64
}

type replacementVault struct {
	mandate     replacementMandate
	signature   []byte
	owner       *replacementPeer
	frozen      bool
	backup      []outergit.Entry
	audit       string
	ranges      []evidence.Range
	originals   []*bundle.Verified
	cipherSizes []int64
	manifest    evidence.Migration
}

func (v *replacementVault) allow(ctx context.Context, order custodyOrder, target evidence.Checkpoint, at int64) error {
	m := v.mandate
	raw, err := json.Marshal(m)
	if err != nil || !v.frozen || m.Purpose != "draft.2/restricted-audit-and-sealed-transfer" || m.Source != order || order.Base != order.Head ||
		m.Target != target || target.Sequence != 1 || target.Target == "" || target.Channel == order.Base.Channel ||
		target.Root == order.Base.Root || target.Destination == order.Base.Destination || target.Inner != order.Base.Inner ||
		m.Owner != v.owner.self || m.Owner.Role != "source-owner" || m.Administrator.Role != "administrator" || m.Owner.Fingerprint == order.Base.Root ||
		m.Owner.Fingerprint == target.Root || m.Owner.Fingerprint == m.Administrator.Fingerprint || m.Comparison == "" ||
		at < m.Issued || at >= m.Expires || at < order.PolicyExpires || v.owner.Verify(ctx, m.Owner, raw, v.signature) != nil {
		return ErrTrust
	}
	return nil
}

func replacementRange(n int, id string, span bundle.Range) evidence.Range {
	return evidence.Range{Number: n, Record: id, Base: span.Base.String(), Tip: span.Tip.String(), Length: span.Length, Digest: span.Digest}
}

func replacementRecover(t *testing.T, src *fixture, w replacementWire, head, a evidence.Checkpoint, owner, administrator *replacementPeer, at int64) *replacementVault {
	t.Helper()
	ctx := t.Context()
	if src.admin != nil || src.writer != nil || src.member.Identity != nil || src.author.Identity != nil {
		t.Fatal("ordinary or source administration handles survived")
	}
	v := &replacementVault{owner: owner, frozen: true}
	op := nonce()
	x := custodyChallenge(t, w.r, head, head, policychange.Mandate{Attempt: op, Scope: membershipDigest("independent source floor", head, a, owner.self), Expires: at + 240}, at,
		func(ctx context.Context) ([]outergit.Entry, error) { return w.fetch(ctx, head) })
	recipient, err := w.r.age.Recipient(ctx, src.custodian)
	must(t, err)
	order := custodyOrder{Base: head, Head: head, Recipient: hash([]byte(recipient)), PolicyExpires: src.expires}
	v.mandate = replacementMandate{Purpose: "draft.2/restricted-audit-and-sealed-transfer", Operation: op, Nonce: nonce() + nonce(), Comparison: x.Digest,
		Owner: owner.self, Administrator: administrator.self, Source: order, Target: a, Issued: at, Expires: x.ValidUntil}
	v.backup, err = w.fetch(ctx, head)
	must(t, err)
	permit := func(ctx context.Context, got custodyOrder) (int64, error) {
		if got != order || x.Head != head || v.mandate.Comparison != x.Digest || w.r.CheckHead(ctx, head) != nil {
			return 0, ErrTrust
		}
		return at, v.allow(ctx, got, a, at)
	}
	audit := func() (string, error) {
		return custodyAudit(ctx, w.r, v.backup, src.custodian, []access.Retirement{}, order, permit, nil)
	}
	if digest, err := audit(); err == nil || digest != "" {
		t.Fatal("offline custody alone authorized migration")
	}
	raw, err := json.Marshal(v.mandate)
	must(t, err)
	v.signature = ed25519.Sign(administrator.key, raw)
	if digest, err := audit(); err == nil || digest != "" {
		t.Fatal("target administrator authorized recovery of the source")
	}
	v.signature = ed25519.Sign(owner.key, raw)
	v.audit, err = audit()
	must(t, err)
	wrong := a
	wrong.Destination = hash([]byte("other endpoint"))
	if v.allow(ctx, order, wrong, at) == nil || v.allow(ctx, order, a, v.mandate.Expires) == nil {
		t.Fatal("unbounded source mandate")
	}
	must(t, v.collect(ctx, w.r, src.custodian, at))
	return v
}

// custodyAudit intentionally returns only a commitment. For this single
// policy fixture, reopen the same immutable backup under the exception and
// reuse custodyReplay to hold the exact original bytes inside this vault.
func (v *replacementVault) collect(ctx context.Context, r *Reader, key []byte, at int64) error {
	m, line := v.mandate, v.backup
	if v.audit == "" || len(line) < 3 || m.Source.Base.Revision != 1 || line[len(line)-1].ID != m.Source.Base.Commit ||
		v.allow(ctx, m.Source, m.Target, at) != nil {
		return ErrTrust
	}
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
	if err != nil {
		return ErrAudit
	}
	p := access.Policy{Scope: access.Scope{Channel: r.binding.Channel, Revision: 1, Epoch: 1}, ID: m.Source.Base.Policy, KeyStanzas: 3, AccessStanzas: 1}
	codec, err := r.profile.Codec(r.age)
	if err != nil {
		return ErrTrust
	}
	files := line[1].Payloads
	raw, err := r.age.Decrypt(ctx, ageprovider.Keyring, p.KeyStanzas, key, source(files["keys.age"]))
	if err != nil {
		return ErrAudit
	}
	ring, err := codec.ParseRing(ctx, p.Scope, raw)
	clear(raw)
	if err != nil {
		return ErrAudit
	}
	defer ring.Destroy()
	opener, err := r.age.Recipient(ctx, key)
	if err != nil || hash([]byte(opener)) != m.Source.Recipient {
		return ErrTrust
	}
	h, err := codec.Audit(ctx, access.Trust{Channel: r.binding.Channel, Administrator: r.admin, Retired: []access.Retirement{}}, ring, []access.Policy{p},
		access.View{Recipient: opener, RecoveryAudit: true, Now: at}, func(ctx context.Context, _ access.Policy, id []byte) ([]byte, error) {
			return r.age.Decrypt(ctx, ageprovider.SingleControl, 1, id, source(files["access.age"]))
		})
	if err != nil {
		return ErrAudit
	}
	roster := map[string][]wire.Writer{}
	for _, writer := range h.WritersByPolicy()[p.ID] {
		roster[p.ID] = append(roster[p.ID], wire.Writer{Member: writer.Member, Key: writer.Key})
	}
	signed, err := admin.VerifyWriters(ctx, roster)
	if err != nil || signed.Head().Frozen || signed.Head().PolicyID != p.ID {
		return ErrAudit
	}
	replay := custodyReplay{history: h, ring: ring, signed: signed}
	for i, e := range line[2:] {
		rec, err := wire.ParseRecord(e.Record)
		if err != nil || rec.Kind != wire.Data || rec.Policy != p.ID {
			return ErrAudit
		}
		id, err := wire.RecordID(e.Record, e.Signature)
		if err != nil || replay.custodyData(ctx, r, rec, id, e) != nil {
			return ErrAudit
		}
		var size int64
		for _, file := range rec.Files {
			size += file.Size
		}
		v.cipherSizes = append(v.cipherSizes, size)
		v.originals = append(v.originals, replay.previous)
		v.ranges = append(v.ranges, replacementRange(i+1, id, replay.previous.Range()))
	}
	v.manifest, err = evidence.BindManifest(m.Source.Base, m.Target.Binding, hash(v.signature), v.ranges)
	return err
}

func (x *replacementRun) reissue(ctx context.Context, policy string, n int) (*bundle.Sealed, error) {
	v, w := x.v, x.target
	m := v.mandate
	if x.permitted(ctx, 0) != nil || n < 1 || n > len(v.ranges) ||
		len(v.originals) != len(v.ranges) || v.originals[n-1] == nil {
		return nil, ErrTrust
	}
	manifest, err := evidence.BindManifest(m.Source.Base, w.r.binding, hash(v.signature), v.ranges)
	if err != nil || manifest != v.manifest {
		return nil, ErrTrust
	}
	original, expected := v.originals[n-1], v.ranges[n-1]
	if replacementRange(n, expected.Record, original.Range()) != expected {
		return nil, ErrChanged
	}
	sealed, err := w.r.data.Reissue(ctx, original, original.Range(), w.binding(policy), w.encrypt(x.epoch))
	if err != nil {
		return nil, err
	}
	var size int64
	for _, part := range sealed.Parts {
		size += part.Length
	}
	if size != v.cipherSizes[n-1] || size > w.r.data.Limits.PackageBytes {
		return nil, ErrAudit
	}
	for _, prior := range v.originals {
		if prior == nil || sealed.OperationID() == prior.OperationID() {
			return nil, ErrAudit
		}
	}
	return sealed, nil
}

// The target is reconstructed independently. During the final walk every
// reachable commit, tree and blob must also be present and equal on source.
type replacementObjects struct{ src, dst *bundle.Verified }

func (p replacementObjects) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	a, err := p.src.ReadObject(ctx, id)
	if err != nil {
		return gitraw.Object{}, ErrAudit
	}
	b, err := p.dst.ReadObject(ctx, id)
	if err != nil || a.OID != id || b.OID != id || a.Type != b.Type || !bytes.Equal(a.Data, b.Data) {
		return gitraw.Object{}, ErrAudit
	}
	return b, nil
}
