//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func private(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/private/tmp", "engram-e4-cross-")
	must(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error("private test cleanup failed")
		}
	})
	return dir
}
func nonce() string                          { var id [16]byte; rand.Read(id[:]); return hex.EncodeToString(id[:]) }
func now(ctx context.Context) (int64, error) { return time.Now().Unix(), ctx.Err() }

// Separate test slot outside the journal's restore domain. Reopening the
// on-disk journal preserves this slot, terminating the test destroys it.
type witness struct {
	mu    sync.Mutex
	value clonejournal.Seal
}

func (w *witness) Load(ctx context.Context) (clonejournal.Seal, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.value, ctx.Err()
}
func (w *witness) CompareAndSwap(ctx context.Context, old, next clonejournal.Seal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil || w.value != old || next.Generation != old.Generation+1 {
		return ErrTrust
	}
	w.value = next
	return nil
}
func journal(t *testing.T, pin clonejournal.Pin) clonejournal.Journal {
	return clonejournal.Journal{Pin: pin, Anchor: &witness{}, Now: now, Dir: private(t)}
}

// Each private exchange is independent, has exactly one expected plan, and
// uses distinct role keys. Private packets never cross the Git interface.
// These peers model a trusted single-process channel for synthetic tests.
type peer struct {
	plan       evidence.Plan
	self       evidence.Peer
	pins       map[evidence.Peer]ed25519.PublicKey
	key        ed25519.PrivateKey
	profile    labsign.Profile
	id, nonce  string
	req, reply []byte
}

func (p *peer) Trust(_ context.Context, local evidence.Peer, plan evidence.Plan) error {
	if local != p.self || plan != p.plan || p.pins[local] == nil {
		return ErrTrust
	}
	return nil
}
func (p *peer) Now(ctx context.Context) (int64, error) { return now(ctx) }
func (p *peer) Sign(ctx context.Context, who evidence.Peer, body []byte) ([]byte, error) {
	if ctx.Err() != nil || who != p.self {
		return nil, ErrTrust
	}
	return ed25519.Sign(p.key, body), nil
}
func (p *peer) Verify(ctx context.Context, who evidence.Peer, body, sig []byte) error {
	return p.profile.VerifyEvidence(ctx, p.pins, who, body, sig)
}
func (p *peer) Reserve(_ context.Context, id, nonce string, request []byte) (bool, error) {
	if id != p.plan.ID || len(request) == 0 {
		return false, ErrTrust
	}
	if p.req != nil {
		if p.nonce == nonce && p.id == id && bytes.Equal(p.req, request) {
			return false, nil
		}
		return false, ErrTrust
	}
	p.id, p.nonce, p.req = id, nonce, bytes.Clone(request)
	return true, nil
}
func (p *peer) Complete(_ context.Context, id string, req, reply []byte) error {
	if id != p.id || !bytes.Equal(p.req, req) || len(reply) == 0 || p.reply != nil && !bytes.Equal(p.reply, reply) {
		return ErrTrust
	}
	p.reply = bytes.Clone(reply)
	return nil
}
func (p *peer) Load(_ context.Context, id string) ([]byte, []byte, error) {
	if p.id != id || p.req == nil {
		return nil, nil, ErrTrust
	}
	return bytes.Clone(p.req), bytes.Clone(p.reply), nil
}

type message struct {
	from, to evidence.Controller
	plan     evidence.Plan
	raw      []byte
}

func issue(t *testing.T, p labsign.Profile, plan evidence.Plan, issuer, audience string) message {
	t.Helper()
	pins := map[evidence.Peer]ed25519.PublicKey{}
	makePeer := func(role string) *peer {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		must(t, err)
		t.Cleanup(func() { clear(priv) })
		id := evidence.Peer{Role: role, Fingerprint: hash(pub)}
		pins[id] = pub
		return &peer{self: id, pins: pins, profile: p, key: priv}
	}
	a, b := makePeer(issuer), makePeer(audience)
	plan.Issuer, plan.Audience = a.self, b.self
	plan.ID = nonce()
	a.plan, b.plan = plan, plan
	m := message{from: evidence.Controller{Host: a, Store: a}, to: evidence.Controller{Host: b, Store: b}, plan: plan}
	var err error
	m.raw, err = m.from.Issue(t.Context(), plan)
	must(t, err)
	return m
}
func (m message) exchange(ctx context.Context, check func(context.Context, evidence.Plan) (evidence.Result, error)) (string, error) {
	reply, err := m.to.Receive(ctx, m.plan, m.raw, check)
	if err != nil {
		return "", err
	}
	if err = m.from.Record(ctx, m.plan, reply); err != nil {
		return "", err
	}
	return hash(reply), nil
}

// Consumable challenges are scoped to one frozen synthetic approval.
type challenges struct {
	seen    map[[32]byte]bool
	pending map[[32]byte][]byte
	expiry  map[[32]byte]int64
}

func (s challenges) Reserve(_ context.Context, id [32]byte, expires int64, b []byte) error {
	if s.seen[id] {
		return ErrTrust
	}
	digest := sha256.Sum256(b)
	s.seen[id] = true
	s.pending[digest] = bytes.Clone(b)
	s.expiry[digest] = expires
	return nil
}
func (s challenges) Pending(_ context.Context, id [32]byte) ([]byte, error) {
	if s.pending[id] == nil {
		return nil, ErrTrust
	}
	return bytes.Clone(s.pending[id]), nil
}
func (s challenges) Consume(ctx context.Context, ds [][32]byte) error {
	clock, err := now(ctx)
	if err != nil {
		return err
	}
	for i, d := range ds {
		if s.pending[d] == nil || clock >= s.expiry[d] || slices.Contains(ds[:i], d) {
			return ErrTrust
		}
	}
	for _, d := range ds {
		clear(s.pending[d])
		delete(s.pending, d)
	}
	return nil
}

// clearance binds the result of consuming the distinct proofs to
// this exact synthetic authorization, including the verifier and expiry.
type clearance struct {
	writer, verifier, custodian, epoch, proofs string
	expires                                    int64
}

func (f *fixture) approve(t *testing.T) (*access.Approval, *access.Ring, string, clearance) {
	t.Helper()
	ctx := t.Context()
	r, expires := f.publisher, f.expires
	codec, err := r.profile.Codec(r.age)
	must(t, err)
	members := make([]access.Member, 0, 3)
	clock, err := now(ctx)
	must(t, err)
	store := challenges{map[[32]byte]bool{}, map[[32]byte][]byte{}, map[[32]byte]int64{}}
	defer func() {
		for _, b := range store.pending {
			clear(b)
		}
	}()
	parent := access.Parent{PolicyID: "-", RecordID: "-", CommitID: "-"}
	review := access.Review{Parent: parent, FullHistoryApproved: true}
	type participant struct {
		role     access.Role
		identity []byte
		signing  ed25519.PrivateKey
	}
	peers := []participant{{access.Writer, f.author.Identity, f.writer}, {access.Reader, f.member.Identity, nil}}
	if f.additional != nil {
		peers = append(peers, participant{access.Writer, f.additional.material.Identity, f.additional.signing})
	}
	peers = append(peers, participant{access.Recovery, f.custodian, nil})
	for _, participant := range peers {
		role, secret, writer := participant.role, participant.identity, participant.signing
		pub, err := r.age.Recipient(ctx, secret)
		must(t, err)
		m := access.Member{Recipient: pub, Role: role}
		if role == access.Writer {
			m.WriterKey = hex.EncodeToString(writer.Public().(ed25519.PublicKey))
		}
		if role == access.Reader {
			review.Verifier = pub
		}
		members = append(members, m)
		e := access.Enrollment{Request: access.Request{Channel: r.binding.Channel, Member: m}, PolicyID: "-"}
		challenge, err := codec.Issue(ctx, e, clock, clock+300, store, func(ctx context.Context, recipient string, raw []byte) ([]byte, error) {
			if recipient != pub {
				return nil, ErrTrust
			}
			return r.age.Encrypt(ctx, ageprovider.SingleControl, []string{recipient}, source(raw))
		})
		must(t, err)
		clearChallenge, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, secret, source(challenge))
		must(t, err)
		var sign access.SignProof
		if role == access.Writer {
			sign = func(_ context.Context, key string, body []byte) ([]byte, error) {
				if key != m.WriterKey {
					return nil, ErrTrust
				}
				return ed25519.Sign(writer, body), nil
			}
		}
		proof, err := codec.Respond(ctx, e, clearChallenge, clock, sign)
		clear(clearChallenge)
		must(t, err)
		review.Evidence = append(review.Evidence, access.Evidence{Request: e.Request, OperatorVerified: true, Response: proof})
	}
	id, recipient, err := r.age.Generate(ctx)
	must(t, err)
	defer clear(id)
	scope := access.Scope{Channel: r.binding.Channel, Revision: 1, Epoch: 1}
	ring, err := codec.NewRing(ctx, scope, [][]byte{id})
	must(t, err)
	t.Cleanup(ring.Destroy)
	review.Proposed = access.Directory{Scope: scope, Recipient: recipient, Expires: expires, Recovery: members[len(members)-1].Recipient, Members: members[:len(members)-1]}
	trust := access.Trust{Channel: r.binding.Channel, Administrator: r.admin, Retired: []access.Retirement{}}
	empty, err := codec.Genesis(ctx, trust)
	must(t, err)
	approved, err := empty.Approve(ctx, parent, review, clock, store)
	must(t, err)
	if len(store.pending) != 0 {
		t.Fatal("unconsumed proof")
	}
	if len(review.Evidence) != len(peers) {
		t.Fatal("wrong number of proofs")
	}
	// Keep only nonce commitments for the protected administration handoff.
	for id := range store.seen {
		f.spent = append(f.spent, hex.EncodeToString(id[:]))
	}
	slices.Sort(f.spent)
	proofHash := sha256.New()
	for _, proof := range review.Evidence {
		proofHash.Write([]byte(hash(proof.Response)))
		clear(proof.Response)
	}
	return approved, ring, recipient, clearance{
		writer: hash([]byte(members[0].Recipient)), verifier: hash([]byte(members[1].Recipient)),
		custodian: hash([]byte(members[len(members)-1].Recipient)), epoch: hash([]byte(recipient)),
		proofs: hex.EncodeToString(proofHash.Sum(nil)), expires: clock + 300,
	}
}

func source(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }
