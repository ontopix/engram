//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

type membershipLab struct {
	f                *fixture
	genesis          publication
	author, observer membershipClient
	applicant        Material
	writer           ed25519.PublicKey
	pausedWriter     ed25519.PrivateKey
	j                adminjournal.Journal
	state            adminjournal.State
	line             []outergit.Entry
	transfers        []outergit.Evidence
}

func membershipStart(t *testing.T, f *fixture, p publication) *membershipLab {
	t.Helper()
	ctx := t.Context()
	cp := p.release.Result
	r := f.publisher
	id, recipient, err := r.age.Generate(ctx)
	must(t, err)
	t.Cleanup(func() { clear(id) })
	l := &membershipLab{
		f: f, genesis: p, line: slices.Clone(p.entries[:]), writer: f.writer.Public().(ed25519.PublicKey),
		author:    membershipInvite(t, f.cfg, f.author, cp, p.receipt, f.expires-60),
		observer:  membershipInvite(t, f.cfg, f.member, cp, p.receipt, f.expires-60),
		applicant: Material{Identity: id, Retired: []access.Retirement{}, Grant: evidence.Grant{Recipient: hash([]byte(recipient)), Access: "reader"}},
		j:         adminjournal.Journal{Binding: cp.Binding, Branch: "refs/heads/local", Images: membershipImages(private(t)), Anchor: &witness{}, Now: now},
	}
	_, initial, err := l.author.membershipRead(ctx, cp)
	must(t, err)
	custodian, err := r.age.Recipient(ctx, f.custodian)
	must(t, err)
	active := adminjournal.Policy{Expires: initial.Expires, Recovery: hash([]byte(custodian)), Epochs: []string{hash([]byte(p.epoch))},
		Members: []adminjournal.Member{{Recipient: f.author.Grant.Recipient, Writer: hash(l.writer)}, {Recipient: f.member.Grant.Recipient}}}
	membershipSort(&active)
	if cp.Sequence != 3 || initial.Data.OperationID() != p.creation.Operation || initial.Data.Range() != f.export.Range() ||
		p.receipt == "" || active.Epochs[0] != p.creation.EpochFingerprint || !slices.Equal(membershipRecipients(active), p.creation.Recipients) {
		t.Fatal("invalid genesis handoff")
	}
	// E4 consumed its creation-only challenges. This separate enrollment
	// store starts empty and carries all post-genesis spends across changes.
	base := adminjournal.Baseline{Floor: cp, Active: active, Audit: initial.Digest, Retired: []access.Retirement{}, Discarded: []string{}, Spent: []string{}}
	l.state, err = l.j.Create(ctx, base, membershipVerify(r, adminjournal.State{}, cp, base))
	must(t, err)
	return l
}

func membershipSort(p *adminjournal.Policy) {
	slices.SortFunc(p.Members, func(a, b adminjournal.Member) int { return strings.Compare(a.Recipient, b.Recipient) })
}

func membershipRecipients(p adminjournal.Policy) []string {
	out := []string{p.Recovery}
	for _, m := range p.Members {
		out = append(out, m.Recipient)
	}
	slices.Sort(out)
	return out
}

func (l *membershipLab) membershipPause(t *testing.T, add bool) {
	t.Helper()
	ctx, s, r := t.Context(), l.state, l.f.publisher
	if s.Frozen() || len(l.transfers) != 2*len(s.Changes) {
		t.Fatal("unsettled previous operation")
	}
	stop := adminjournal.Freeze{ID: nonce(), Parent: s.Floor, Scope: membershipDigest("freeze", s.Floor, s.Audit, add, l.applicant.Grant)}
	s, err := l.j.Freeze(ctx, s.Generation, stop, membershipVerify(r, s, s.Floor, stop))
	must(t, err)
	if !s.Frozen() {
		t.Fatal("writer shutdown started without a freeze")
	}
	// This lab has precisely one writer and no background dispatcher. Withhold
	// its signing handle until a verified Resume, including on any failure.
	if l.pausedWriter != nil || len(l.f.writer) != ed25519.PrivateKeySize || !l.writer.Equal(l.f.writer.Public()) {
		t.Fatal("unexpected writer at shutdown")
	}
	l.pausedWriter, l.f.writer = l.f.writer, nil
	_, current, err := l.author.membershipRead(ctx, s.Floor)
	must(t, err)
	if current.Digest != s.Audit || current.Data.OperationID() != l.genesis.creation.Operation {
		t.Fatal("unreviewed data at writer shutdown")
	}
	for i, sent := range l.transfers {
		if !sent.Local.Closed || !sent.ExactReadback || sent.Tip != l.line[i+3].ID {
			t.Fatal("writer shutdown ignored an outstanding transfer")
		}
	}
	pause := adminjournal.Pause{Freeze: stop.ID, Head: s.Floor, Audit: current.Digest,
		Writers:   membershipDigest("signer disabled", l.f.author.Grant, hash(l.writer)),
		Transfers: membershipDigest("settled", l.genesis.release, l.genesis.receipt, l.transfers),
		Fence:     membershipDigest("exclusive binding", stop, l.j.Branch)}
	l.state, err = l.j.Pause(ctx, s.Generation, pause, membershipVerify(r, s, s.Floor, pause))
	must(t, err)
}

// Reopen only the latest signed ring. Access supplies temporary K[e] copies
// during the directory audit. The controller owns and clears any copies made
// to construct the next ring.
func (l *membershipLab) membershipHistory(t *testing.T, codec access.Codec, keys *[][]byte) (*access.History, access.Directory) {
	t.Helper()
	ctx, r, s := t.Context(), l.f.publisher, l.state
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), l.line)
	must(t, err)
	var policies []access.Policy
	files := make(map[string]map[string][]byte)
	for _, entry := range l.line {
		if entry.Kind != outergit.Policy {
			continue
		}
		rec, err := wire.ParseRecord(entry.Record)
		must(t, err)
		id, err := wire.RecordID(entry.Record, entry.Signature)
		must(t, err)
		k, err := ageprovider.StanzaCount(entry.Payloads["keys.age"])
		must(t, err)
		a, err := ageprovider.StanzaCount(entry.Payloads["access.age"])
		must(t, err)
		policies = append(policies, access.Policy{ID: id, Scope: access.Scope{Channel: rec.Channel, Revision: rec.Revision, Epoch: rec.Epoch}, KeyStanzas: k, AccessStanzas: a})
		files[id] = entry.Payloads
	}
	last := policies[len(policies)-1]
	if last.ID != s.Floor.Policy || l.line[len(l.line)-1].ID != s.Floor.Commit {
		t.Fatal("private audit on another base")
	}
	raw, err := r.age.Decrypt(ctx, ageprovider.Keyring, last.KeyStanzas, l.f.author.Identity, source(files[last.ID]["keys.age"]))
	must(t, err)
	ring, err := codec.ParseRing(ctx, last.Scope, raw)
	clear(raw)
	must(t, err)
	defer ring.Destroy()
	opener, err := r.age.Recipient(ctx, l.f.author.Identity)
	must(t, err)
	var active access.Directory
	trust := access.Trust{Channel: r.binding.Channel, Administrator: r.admin, Retired: s.Retired}
	h, err := codec.Audit(ctx, trust, ring, policies, access.View{Recipient: opener, Now: time.Now().Unix()},
		func(ctx context.Context, p access.Policy, key []byte) ([]byte, error) {
			body, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, key, source(files[p.ID]["access.age"]))
			if err != nil {
				return nil, err
			}
			if p.Epoch > int64(len(*keys)) {
				*keys = append(*keys, bytes.Clone(key))
			}
			if p.ID == last.ID {
				active, err = codec.ParseDirectory(ctx, p.Scope, body)
			}
			return body, err
		})
	must(t, err)
	roster := map[string][]wire.Writer{}
	for id, writers := range h.WritersByPolicy() {
		if len(writers) != 1 || writers[0].Member != l.f.author.Grant.Recipient || !bytes.Equal(writers[0].Key, l.writer) {
			t.Fatal("unexpected writer history")
		}
		roster[id] = []wire.Writer{{Member: writers[0].Member, Key: writers[0].Key}}
	}
	signed, err := admin.VerifyWriters(ctx, roster)
	must(t, err)
	if signed.Head().ID != s.Floor.Record || signed.Head().Frozen || !reflect.DeepEqual(membershipPolicy(t, active, s.Active.Epochs), s.Active) {
		t.Fatal("active directory differs from the protected policy")
	}
	return h, active
}

func membershipPolicy(t *testing.T, d access.Directory, epochs []string) adminjournal.Policy {
	t.Helper()
	if int64(len(epochs)) != d.Epoch || epochs[d.Epoch-1] != hash([]byte(d.Recipient)) {
		t.Fatal("wrong epoch inventory")
	}
	p := adminjournal.Policy{Epochs: epochs, Expires: d.Expires, Recovery: hash([]byte(d.Recovery))}
	for _, m := range d.Members {
		member := adminjournal.Member{Recipient: hash([]byte(m.Recipient))}
		if m.Role == access.Writer {
			key, err := hex.DecodeString(m.WriterKey)
			must(t, err)
			member.Writer = hash(key)
		}
		p.Members = append(p.Members, member)
	}
	membershipSort(&p)
	return p
}

func (l *membershipLab) membershipApprove(t *testing.T, codec access.Codec, h *access.History, d access.Directory, applicant access.Member, add bool) (*access.Approval, []adminjournal.Proof) {
	t.Helper()
	ctx, r, base := t.Context(), l.f.publisher, l.state.Floor
	parent := access.Parent{PolicyID: base.Policy, RecordID: base.Record, CommitID: base.Commit}
	review := access.Review{Parent: parent, Proposed: d, FullHistoryApproved: true}
	store := challenges{map[[32]byte]bool{}, map[[32]byte][]byte{}, map[[32]byte]int64{}}
	defer func() {
		for _, raw := range store.pending {
			clear(raw)
		}
	}()
	var proofs []adminjournal.Proof
	if add {
		e := access.Enrollment{Request: access.Request{Channel: base.Channel, Member: applicant}, PolicyID: base.Policy}
		until := l.f.expires - 120
		sealed, err := codec.Issue(ctx, e, time.Now().Unix(), until, store, func(ctx context.Context, to string, b []byte) ([]byte, error) {
			if to != applicant.Recipient || hash([]byte(to)) != l.applicant.Grant.Recipient {
				return nil, ErrTrust
			}
			return r.age.Encrypt(ctx, ageprovider.SingleControl, []string{to}, source(b))
		})
		must(t, err)
		raw, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, l.applicant.Identity, source(sealed))
		must(t, err)
		response, err := codec.Respond(ctx, e, raw, time.Now().Unix(), nil)
		clear(raw)
		must(t, err)
		defer clear(response)
		review.Evidence = []access.Evidence{{Request: e.Request, OperatorVerified: true, Response: response}}
		for id := range store.seen {
			proofs = append(proofs, adminjournal.Proof{Recipient: l.applicant.Grant.Recipient, Nonce: hex.EncodeToString(id[:]), Receipt: hash(response), Expires: until})
		}
		if len(proofs) != 1 || slices.Contains(l.state.Spent, proofs[0].Nonce) {
			t.Fatal("missing or reused enrollment nonce")
		}
	}
	must(t, r.CheckHead(ctx, base))
	approved, err := h.Approve(ctx, parent, review, time.Now().Unix(), store)
	must(t, err)
	if add {
		if again, err := h.Approve(ctx, parent, review, time.Now().Unix(), store); !errors.Is(err, access.ErrProof) || again != nil || len(store.pending) != 0 {
			t.Fatal("enrollment proof was not consumed exactly once")
		}
	}
	return approved, proofs
}

func (l *membershipLab) membershipReview(t *testing.T, add bool) *membershipChange {
	t.Helper()
	l.membershipPause(t, add)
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
	d := active
	d.Revision++
	d.Members = slices.Clone(active.Members)
	rec, err := r.age.Recipient(ctx, l.applicant.Identity)
	must(t, err)
	applicant := access.Member{Recipient: rec, Role: access.Reader}
	epochs := slices.Clone(s.Active.Epochs)
	var removed []string
	if add {
		d.Members = append(d.Members, applicant)
	} else {
		idx := slices.Index(d.Members, applicant)
		if idx < 0 {
			t.Fatal("reader absent before removal")
		}
		d.Members = slices.Delete(d.Members, idx, idx+1)
		removed = []string{l.applicant.Grant.Recipient}
		fresh, to, err := r.age.Generate(ctx)
		must(t, err)
		keys = append(keys, fresh)
		d.Epoch++
		d.Recipient = to
		epochs = append(epochs, hash([]byte(to)))
	}
	approved, proofs := l.membershipApprove(t, codec, h, d, applicant, add)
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
	c.a, c.pending, err = policychange.Build(ctx, policychange.Input{
		Base: s.Floor, Active: active, RetiredTargets: s.Discarded, Review: review, Approval: approved, Ring: ring,
		Profile: r.profile, Age: r.age, Administrator: l.f.cfg.Root, Limits: budget, Deadline: deadline,
		Now: l.j.Now, SignAuthorization: c.membershipSigner(wire.Authorize),
	})
	must(t, err)
	i := c.pending.Intent()
	if !reflect.DeepEqual(i.Review, review) || i.Authorization.Record != c.signedA || i.Authorization.Target != c.target ||
		i.PolicyExpires != proposed.Expires || len(c.a.Payloads) != 0 || !slices.Equal(i.Removed, removed) ||
		!slices.Equal(i.Recipients, membershipRecipients(proposed)) || !slices.Equal(i.OnAbandon, approved.OnAbandon()) {
		t.Fatal("staged change does not match the reviewed membership")
	}
	c.intent = i
	return c
}
