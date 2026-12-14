//go:build darwin && arm64 && !ios

package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

const instant = 1000

var failure = errors.New("sensitive provider diagnostic")

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func label(s string) string { return hash([]byte(s)) }
func id(s string) string    { return label(s)[:32] }

func privateDir(t *testing.T) string {
	t.Helper()
	parent, err := os.MkdirTemp("/private/tmp", "engram-e5-receipts-")
	must(t, err)
	t.Cleanup(func() {
		if os.RemoveAll(parent) != nil {
			t.Error("private test cleanup failed")
		}
	})
	dir := filepath.Join(parent, "journal")
	must(t, os.Mkdir(dir, 0700))
	return dir
}

// A separate owner retains the external seal across restores of the files.
// A fault may lose a CAS request, its acknowledgement or the entire slot.
type slot struct {
	mu                    sync.Mutex
	seal                  clonejournal.Seal
	unavailable           bool
	failBefore, failAfter uint64
}

func (a *slot) Load(ctx context.Context) (clonejournal.Seal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unavailable {
		return clonejournal.Seal{}, failure
	}
	return a.seal, ctx.Err()
}
func (a *slot) CompareAndSwap(ctx context.Context, old, next clonejournal.Seal) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.unavailable || a.seal != old || next.Generation != old.Generation+1 ||
		next.Generation == a.failBefore || next.Digest == [32]byte{} {
		return failure
	}
	a.seal = next
	if a.failAfter == next.Generation {
		return failure
	}
	return nil
}

type verifier func(context.Context, map[evidence.Peer]ed25519.PublicKey, evidence.Peer, []byte, []byte) error

// Ordinary unit tests exercise the E0 adapter. Native tests install the
// pinned lab verifier at both peers with no fallback.
func unitVerify(_ context.Context, keys map[evidence.Peer]ed25519.PublicKey, who evidence.Peer, body, sig []byte) error {
	key := keys[who]
	if len(key) != ed25519.PublicKeySize || hash(key) != who.Fingerprint || !ed25519.Verify(key, body, sig) {
		return failure
	}
	return nil
}

type host struct {
	pin     Pin
	keys    map[evidence.Peer]ed25519.PublicKey
	key     ed25519.PrivateKey
	verify  verifier
	now     int64
	missing bool
}

func (h *host) authenticate(_ context.Context, p Pin) error {
	if h.missing || h.pin != p {
		return failure
	}
	return nil
}
func (h *host) Trust(_ context.Context, local evidence.Peer, p evidence.Plan) error {
	if h.pin.Local != local || h.pin.Plan != p || h.keys[p.Issuer] == nil || h.keys[p.Audience] == nil {
		return failure
	}
	return nil
}
func (h *host) Now(context.Context) (int64, error) { return h.now, nil }
func (h *host) Sign(_ context.Context, who evidence.Peer, body []byte) ([]byte, error) {
	if h.key == nil || who != h.pin.Local {
		return nil, failure
	}
	return ed25519.Sign(h.key, body), nil
}
func (h *host) Verify(ctx context.Context, who evidence.Peer, body, sig []byte) error {
	return h.verify(ctx, h.keys, who, body, sig)
}

func station(dir string, pin Pin, keys map[evidence.Peer]ed25519.PublicKey, key ed25519.PrivateKey, v verifier, a *slot) Journal {
	h := &host{pin: pin, keys: keys, key: key, verify: v, now: instant}
	return Journal{Dir: dir, Pin: pin, Host: h, Authenticate: h.authenticate, Anchor: a}
}

func keypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	t.Cleanup(func() { clear(key) })
	return pub, key
}

func setup(t *testing.T) (Journal, Journal, evidence.Plan) {
	t.Helper()
	root, _ := keypair(t)
	return setupWithRoot(t, root, unitVerify)
}

func setupWithRoot(t *testing.T, root ed25519.PublicKey, verify verifier) (Journal, Journal, evidence.Plan) {
	t.Helper()
	a, ak := keypair(t)
	b, bk := keypair(t)
	admin := evidence.Peer{Role: "administrator", Fingerprint: hash(a)}
	custodian := evidence.Peer{Role: "verifier", Fingerprint: hash(b)}
	pending := evidence.Checkpoint{
		Binding: evidence.Binding{Channel: id("channel"), Root: hash(root), Destination: label("endpoint"),
			Ref: "refs/heads/e5", Outer: "sha256", Inner: "sha1"},
		Sequence: 4, Commit: label("A2 commit"), Record: label("A2"), Policy: label("P1"), Revision: 1, Epoch: 1,
		Tip: label("last audited inner tip")[:40], Target: label("target"), Deadline: instant + 15,
	}
	head := pending
	head.Sequence, head.Revision, head.Epoch = 5, 2, 2
	head.Commit, head.Record, head.Policy = label("P2 commit"), label("P2"), label("P2")
	head.Target, head.Deadline = "", 0
	p := evidence.Plan{Purpose: evidence.Instruction, Issuer: admin, Audience: custodian, ID: id("verification"),
		Operation: id("handover"), Scope: label("restricted verification only"), Subject: head, Expires: instant + 30,
		Verification: evidence.Verification{Phase: "handover", Authorization: pending, PolicyExpires: instant + 60}}
	peer := func(local evidence.Peer, priv ed25519.PrivateKey) Journal {
		pin := Pin{Controller: label(local.Role + " controller"), Local: local, Plan: p,
			Authority:   label(local.Role + " separate mandate and comparison"),
			Obligations: label(local.Role + " freeze, backup and possible exposure")}
		keys := map[evidence.Peer]ed25519.PublicKey{admin: bytes.Clone(a), custodian: bytes.Clone(b)}
		return station(privateDir(t), pin, keys, priv, verify, new(slot))
	}
	return peer(admin, ak), peer(custodian, bk), p
}

func open(t *testing.T, j Journal) evidence.Controller {
	t.Helper()
	c, err := j.Open(t.Context())
	must(t, err)
	return c
}

func issue(t *testing.T, a, b Journal) []byte {
	t.Helper()
	ctx := t.Context()
	must(t, a.Create(ctx))
	must(t, b.Create(ctx))
	raw, err := open(t, a).Issue(ctx, a.Pin.Plan)
	must(t, err)
	return raw
}

func audit(_ context.Context, p evidence.Plan) (evidence.Result, error) {
	return evidence.Result{Outcome: "verified", Actual: p.Subject, Audit: label("complete synthetic audit")}, nil
}

func load(t *testing.T, j Journal) ([]byte, []byte) {
	t.Helper()
	request, reply, err := open(t, j).Store.Load(t.Context(), j.Pin.Plan.ID)
	must(t, err)
	return request, reply
}

func seal(t *testing.T, j Journal) clonejournal.Seal {
	t.Helper()
	s, err := j.Anchor.Load(t.Context())
	must(t, err)
	return s
}

func read(t *testing.T, j Journal, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(j.Dir, name))
	must(t, err)
	return raw
}
