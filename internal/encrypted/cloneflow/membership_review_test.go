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
	"github.com/ontopix/engram/internal/encrypted/datajournal"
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
	applicantWriter  ed25519.PrivateKey
	pausedApplicant  ed25519.PrivateKey
	j                adminjournal.Journal
	state            adminjournal.State
	line             []outergit.Entry
	transfers        []outergit.Evidence
	uploads          []datajournal.Attempt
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
		j:         incrementAdministration(t, f, p),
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
	// The separate writer observation must reproduce the administration
	// baseline, including all spent enrollment nonces from initial creation.
	l.state, err = l.j.Read(ctx)
	must(t, err)
	if l.state.Audit != initial.Digest || l.state.Floor != cp || !reflect.DeepEqual(l.state.Active, active) ||
		!slices.Equal(l.state.Spent, f.spent) || len(l.state.Spent) != 3 {
		t.Fatal("incomplete creation handoff")
	}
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
	l.membershipPauseFor(t, membershipAction(add), "")
}

func membershipAction(add bool) string {
	if add {
		return "admit"
	}
	return "remove"
}

// Each enabled signer must match a different entry in the protected
// directory. No dispatcher or private data preparation survives the fence.
func (l *membershipLab) membershipFenced(s adminjournal.State) bool {
	if l.f.writer != nil || l.applicantWriter != nil || len(l.pausedWriter) != ed25519.PrivateKeySize || !l.writer.Equal(l.pausedWriter.Public()) {
		return false
	}
	expected := map[string]string{l.f.author.Grant.Recipient: hash(l.writer)}
	if l.pausedApplicant != nil {
		if len(l.pausedApplicant) != ed25519.PrivateKeySize || l.applicant.Grant.Access != "writer" {
			return false
		}
		expected[l.applicant.Grant.Recipient] = hash(l.pausedApplicant.Public().(ed25519.PublicKey))
	}
	for _, m := range s.Active.Members {
		if expected[m.Recipient] != m.Writer {
			return false
		}
		delete(expected, m.Recipient)
	}
	return len(expected) == 0
}

func (l *membershipLab) membershipPauseFor(t *testing.T, action, nextWriter string) {
	t.Helper()
	ctx, s, r := t.Context(), l.state, l.f.publisher
	head, inventory, err := l.settledTransfers(s)
	if s.Frozen() || err != nil {
		t.Fatal("unsettled previous operation")
	}
	stop := adminjournal.Freeze{ID: nonce(), Parent: s.Floor, Scope: membershipDigest("freeze", s.Floor, s.Audit, action, l.applicant.Grant, nextWriter)}
	s, err = l.j.Freeze(ctx, s.Generation, stop, membershipVerify(r, s, head, stop))
	must(t, err)
	if !s.Frozen() {
		t.Fatal("writer shutdown started without a freeze")
	}
	if l.pausedWriter != nil || l.pausedApplicant != nil {
		t.Fatal("unfinished writer shutdown")
	}
	l.pausedWriter, l.f.writer = l.f.writer, nil
	l.pausedApplicant, l.applicantWriter = l.applicantWriter, nil
	if !l.membershipFenced(s) {
		t.Fatal("incomplete writer shutdown")
	}
	_, current, err := l.author.membershipRead(ctx, head)
	must(t, err)
	if head == s.Floor && current.Digest != s.Audit || !l.sameData(current) {
		t.Fatal("unreviewed data at writer shutdown")
	}
	pause := adminjournal.Pause{Freeze: stop.ID, Head: head, Audit: current.Digest,
		Writers:   membershipDigest("signers disabled", s.Active.Members),
		Transfers: inventory,
		Fence:     membershipDigest("exclusive binding", stop, l.j.Branch)}
	l.state, err = l.j.Pause(ctx, s.Generation, pause, func(ctx context.Context, before adminjournal.State, got adminjournal.Pause) error {
		floor, digest, e := l.settledTransfers(before)
		if e != nil || !l.membershipFenced(before) || floor != head || digest != got.Transfers {
			return ErrTrust
		}
		return membershipVerify(r, s, head, pause)(ctx, before, got)
	})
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
	// A refused or superseded attempt has no published directory. Use
	// only confirmed policy revisions to reconstruct the writer history.
	accepted := []adminjournal.Policy{s.Initial}
	ids := []string{l.genesis.release.Result.Policy}
	for _, change := range s.Changes {
		if change.ConfirmedAt == 0 {
			continue
		}
		head := change.Confirmation.Head
		if head.Revision != int64(len(accepted)+1) || head != change.Release.Result {
			t.Fatal("administrative confirmations are out of sequence")
		}
		accepted = append(accepted, change.Approval.Proposed)
		ids = append(ids, head.Policy)
	}
	if len(accepted) != len(policies) {
		t.Fatal("wrong number of verified directory revisions")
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
			d, err := codec.ParseDirectory(ctx, p.Scope, body)
			if err != nil {
				return body, err
			}
			if p.Revision < 1 || p.Revision > int64(len(accepted)) {
				return body, ErrTrust
			}
			expected, id := accepted[p.Revision-1], ids[p.Revision-1]
			if p.ID != id || !reflect.DeepEqual(membershipPolicy(t, d, expected.Epochs), expected) {
				return body, ErrTrust
			}
			if p.ID == last.ID {
				active = d
			}
			return body, nil
		})
	must(t, err)
	signed, err := admin.VerifyWriters(ctx, membershipWriters(h))
	must(t, err)
	if signed.Head().ID != s.Floor.Record || signed.Head().Frozen || !reflect.DeepEqual(membershipPolicy(t, active, s.Active.Epochs), s.Active) {
		t.Fatal("active directory differs from the protected policy")
	}
	return h, active
}

func membershipWriters(h *access.History) map[string][]wire.Writer {
	all := make(map[string][]wire.Writer)
	for id, keys := range h.WritersByPolicy() {
		all[id] = make([]wire.Writer, len(keys))
		for i, k := range keys {
			all[id][i] = wire.Writer{Member: k.Member, Key: k.Key}
		}
	}
	return all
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
	return l.membershipApproveKey(t, codec, h, d, applicant, add, nil)
}

func (l *membershipLab) membershipApproveKey(t *testing.T, codec access.Codec, h *access.History, d access.Directory, applicant access.Member, proofRequired bool, signing ed25519.PrivateKey) (*access.Approval, []adminjournal.Proof) {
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
	if proofRequired {
		e := access.Enrollment{Request: access.Request{Channel: base.Channel, Member: applicant}, PolicyID: base.Policy}
		at := time.Now().Unix()
		until := min(l.f.expires-120, at+600)
		sealed, err := codec.Issue(ctx, e, at, until, store, func(ctx context.Context, to string, b []byte) ([]byte, error) {
			if to != applicant.Recipient || hash([]byte(to)) != l.applicant.Grant.Recipient {
				return nil, ErrTrust
			}
			return r.age.Encrypt(ctx, ageprovider.SingleControl, []string{to}, source(b))
		})
		must(t, err)
		raw, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, l.applicant.Identity, source(sealed))
		must(t, err)
		var sign access.SignProof
		var fingerprint string
		if signing != nil {
			pub := signing.Public().(ed25519.PublicKey)
			fingerprint = hash(pub)
			want := []byte("engram-proof/v1-draft.2 " + hash(raw) + "\n")
			signed := false
			sign = func(ctx context.Context, key string, body []byte) ([]byte, error) {
				if ctx.Err() != nil || signed || key != hex.EncodeToString(pub) || !bytes.Equal(body, want) || time.Now().Unix() >= until {
					return nil, ErrTrust
				}
				signed = true
				return ed25519.Sign(signing, body), nil
			}
		}
		response, err := codec.Respond(ctx, e, raw, time.Now().Unix(), sign)
		clear(raw)
		must(t, err)
		defer clear(response)
		review.Evidence = []access.Evidence{{Request: e.Request, OperatorVerified: true, Response: response}}
		for id := range store.seen {
			proofs = append(proofs, adminjournal.Proof{Recipient: l.applicant.Grant.Recipient, Writer: fingerprint, Nonce: hex.EncodeToString(id[:]), Receipt: hash(response), Expires: until})
		}
		if len(proofs) != 1 || slices.Contains(l.state.Spent, proofs[0].Nonce) {
			t.Fatal("missing or reused enrollment nonce")
		}
	}
	must(t, r.CheckHead(ctx, base))
	approved, err := h.Approve(ctx, parent, review, time.Now().Unix(), store)
	must(t, err)
	if proofRequired {
		if again, err := h.Approve(ctx, parent, review, time.Now().Unix(), store); !errors.Is(err, access.ErrProof) || again != nil || len(store.pending) != 0 {
			t.Fatal("enrollment proof was not consumed exactly once")
		}
	}
	return approved, proofs
}

func (l *membershipLab) membershipReview(t *testing.T, add bool) *membershipChange {
	t.Helper()
	return l.membershipReviewFor(t, membershipAction(add), nil)
}

func (l *membershipLab) membershipReviewFor(t *testing.T, action string, signing ed25519.PrivateKey) *membershipChange {
	t.Helper()
	var public string
	if signing != nil {
		public = hex.EncodeToString(signing.Public().(ed25519.PublicKey))
	}
	if (action == "promote" || action == "replace") != (signing != nil) {
		t.Fatal("wrong signing material for membership decision")
	}
	l.membershipPauseFor(t, action, public)
	return l.reviewAfterPause(t, action, signing)
}

// A competing data upload can settle while writers are being paused.
// Review the audited winner under the same pause used for all signers.
func (l *membershipLab) reviewAfterPause(t *testing.T, action string, signing ed25519.PrivateKey) *membershipChange {
	t.Helper()
	var public string
	if signing != nil {
		public = hex.EncodeToString(signing.Public().(ed25519.PublicKey))
	}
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
	idx := slices.IndexFunc(d.Members, func(m access.Member) bool { return m.Recipient == rec })
	epochs := slices.Clone(s.Active.Epochs)
	var removed []string
	switch action {
	case "admit":
		if idx >= 0 {
			t.Fatal("reader already present")
		}
		d.Members = append(d.Members, applicant)
	case "promote", "replace", "demote":
		if idx < 0 || (action == "promote") != (d.Members[idx].Role == access.Reader) || public != "" && d.Members[idx].WriterKey == public {
			t.Fatal("wrong previous writer grant")
		}
		if signing != nil {
			applicant.Role, applicant.WriterKey = access.Writer, public
		}
		d.Members[idx] = applicant
	case "remove":
		if idx < 0 || d.Members[idx] != applicant {
			t.Fatal("reader absent before removal")
		}
		d.Members = slices.Delete(d.Members, idx, idx+1)
		removed = []string{l.applicant.Grant.Recipient}
	case "rotate":
		if idx >= 0 {
			t.Fatal("expected an absent applicant during rotation")
		}
	default:
		t.Fatal("unknown membership action")
	}
	if action == "remove" || action == "rotate" {
		fresh, to, err := r.age.Generate(ctx)
		must(t, err)
		keys = append(keys, fresh)
		d.Epoch++
		d.Recipient = to
		epochs = append(epochs, hash([]byte(to)))
	}
	approved, proofs := l.membershipApproveKey(t, codec, h, d, applicant, action == "admit" || signing != nil, signing)
	proposed := membershipPolicy(t, d, epochs)
	directory, err := codec.EncodeDirectory(ctx, d)
	must(t, err)
	dirHash := hash(directory)
	clear(directory)
	ring, err := codec.NewRing(ctx, d.Scope, keys)
	must(t, err)
	defer ring.Destroy()
	stop := s.Stops[len(s.Stops)-1]
	deadline := min(l.f.expires-90, s.TimeFloor+540)
	review := policychange.Review{Parent: s.Floor, Directory: dirHash, Epochs: epochs,
		Mandate: policychange.Mandate{Attempt: nonce(), Expires: l.f.expires - 60}}
	review.Scope = membershipDigest("authorize", stop, review.Attempt, s.Floor, s.Audit, proposed, dirHash, proofs, deadline, review.Expires)
	c := &membershipChange{membershipLab: l, review: review, deadline: deadline, proposed: proposed, proofs: proofs,
		writers: membershipWriters(h), nextSigner: signing}
	c.nextWriters = reviewedWriters(t, d)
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

func reviewedWriters(t *testing.T, d access.Directory) []wire.Writer {
	t.Helper()
	writers := make([]wire.Writer, 0)
	for _, member := range d.Members {
		if member.Role == access.Writer {
			key, err := hex.DecodeString(member.WriterKey)
			must(t, err)
			writers = append(writers, wire.Writer{Member: hash([]byte(member.Recipient)), Key: key})
		}
	}
	return writers
}
