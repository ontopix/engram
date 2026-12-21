package evidence

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const instant int64 = 1000

var providerFailure = errors.New("private simulated provider diagnostic")

// Each host has only its own ephemeral private key. The harness provisions
// public keys and reviewed plans out of band. There is no shared trust map.
type testHost struct {
	local            Peer
	key              ed25519.PrivateKey
	pins             map[Peer]ed25519.PublicKey
	plans            map[Plan]bool
	clock            int64
	noSign, noVerify bool
}

func identity(t *testing.T, role string) *testHost {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("ephemeral key generation failed")
	}
	local := Peer{role, digest(pub)}
	return &testHost{local: local, key: priv, pins: map[Peer]ed25519.PublicKey{local: pub}, plans: make(map[Plan]bool), clock: instant}
}

func (h *testHost) Trust(_ context.Context, local Peer, p Plan) error {
	if local != h.local || !h.plans[p] || h.pins[p.Issuer] == nil || h.pins[p.Audience] == nil {
		return providerFailure
	}
	return nil
}

func (h *testHost) Now(context.Context) (int64, error) { return h.clock, nil }

func (h *testHost) Sign(_ context.Context, local Peer, body []byte) ([]byte, error) {
	if h.noSign || local != h.local {
		return nil, providerFailure
	}
	return ed25519.Sign(h.key, body), nil
}

func (h *testHost) Verify(_ context.Context, signer Peer, body, signature []byte) error {
	key := h.pins[signer]
	if h.noVerify || len(key) != ed25519.PublicKeySize || digest(key) != signer.Fingerprint ||
		!ed25519.Verify(key, body, signature) {
		return providerFailure
	}
	return nil
}

// Test-only crash model. One process owns each journal. Atomic replacement
// retains either an unresolved reservation or the entire signed result.
// Reopening never initializes a missing journal. No key is serialized.
type journal struct {
	mu                                 sync.Mutex
	path                               string
	failReserve, failComplete, loseAck bool
}

type entry struct {
	Nonce, Digest  string
	Request, Reply []byte
}

func newJournal(t *testing.T) *journal {
	j := &journal{path: filepath.Join(t.TempDir(), "evidence")}
	if err := os.WriteFile(j.path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return j
}

func (j *journal) read(ctx context.Context) (map[string]entry, error) {
	b, err := os.ReadFile(j.path)
	var state map[string]entry
	if ctx.Err() != nil || err != nil || json.Unmarshal(b, &state) != nil || state == nil {
		return nil, providerFailure
	}
	for _, e := range state {
		if digest(e.Request) != e.Digest {
			return nil, providerFailure
		}
	}
	return state, nil
}

func (j *journal) write(ctx context.Context, state map[string]entry) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(j.path), "next-")
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || ctx.Err() != nil {
		return providerFailure
	}
	return os.Rename(f.Name(), j.path)
}

func (j *journal) Reserve(ctx context.Context, id, nonce string, request []byte) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	state, err := j.read(ctx)
	if j.failReserve || err != nil {
		return false, providerFailure
	}
	for key, e := range state {
		if id == key || nonce == e.Nonce {
			if id == key && nonce == e.Nonce && bytes.Equal(request, e.Request) {
				return false, nil
			}
			return false, providerFailure
		}
	}
	state[id] = entry{Nonce: nonce, Digest: digest(request), Request: request}
	return true, j.write(ctx, state)
}

func (j *journal) Load(ctx context.Context, id string) ([]byte, []byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	state, err := j.read(ctx)
	e, ok := state[id]
	if err != nil || !ok {
		return nil, nil, providerFailure
	}
	return e.Request, e.Reply, nil
}

func (j *journal) Complete(ctx context.Context, id string, request, reply []byte) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	state, err := j.read(ctx)
	e, ok := state[id]
	if j.failComplete || err != nil || !ok || !bytes.Equal(e.Request, request) || len(reply) == 0 {
		return providerFailure
	}
	if len(e.Reply) != 0 {
		if !bytes.Equal(e.Reply, reply) {
			return providerFailure
		}
		return nil
	}
	e.Reply = reply
	state[id] = e
	if err := j.write(ctx, state); err != nil {
		return err
	}
	if j.loseAck {
		return providerFailure
	}
	return nil
}

type station struct {
	*testHost
	*journal
}

func (s station) controller() Controller { return Controller{s.testHost, s.journal} }

// Keep only the test key provider and protected files across simulated restarts.
func (s *station) restart() {
	s.journal = &journal{path: s.path}
}

func hash(label string) string { return digest([]byte(label)) }
func id(label string) string   { return hash(label)[:32] }

func binding(label string) Binding {
	return Binding{Channel: id(label), Root: hash(label + "-root"), Destination: hash(label + "-endpoint"),
		Ref: "refs/heads/e0", Outer: "sha256", Inner: "sha1"}
}

func checkpoint(label string) Checkpoint {
	return Checkpoint{Binding: binding(label), Sequence: 3, Commit: hash(label + "-outer"),
		Record: hash(label + "-D1"), Policy: hash(label + "-P1"), Revision: 1, Epoch: 1, Tip: hash("tip-1")[:40]}
}

func genesis() Checkpoint {
	return Checkpoint{Binding: binding("target"), Sequence: 1, Commit: hash("outer-A1"), Record: hash("A1"),
		Target: hash("files"), Deadline: instant + 15}
}

func pending() Checkpoint {
	a := checkpoint("target")
	a.Sequence, a.Commit, a.Record = 4, hash("outer-A2"), hash("A2")
	a.Target, a.Deadline = hash("files-2"), instant+15
	return a
}

func ranges() []Range {
	return []Range{
		{Number: 1, Record: hash("source-D1"), Tip: hash("tip-1")[:40], Length: 123, Digest: hash("full")},
		{Number: 2, Record: hash("source-D2"), Base: hash("tip-1")[:40], Tip: hash("tip-2")[:40], Length: 456, Digest: hash("increment")},
	}
}

func inventory(t *testing.T, count int) Migration {
	t.Helper()
	source := checkpoint("source")
	if count == 2 {
		source.Sequence, source.Tip, source.Commit, source.Record = 4, hash("tip-2")[:40], hash("source-outer2"), hash("source-D2")
	}
	m, err := BindManifest(source, binding("target"), hash("mandate"), ranges()[:count])
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func setup(t *testing.T, purpose string) (station, station, Plan) {
	t.Helper()
	p := Plan{Purpose: purpose, ID: id("exchange"), Operation: id("operation"), Scope: hash("restricted"),
		Expires: instant + 30, Subject: checkpoint("target")}
	var from, to string
	switch purpose {
	case Invitation:
		from, to = "administrator", "member"
		p.Grant = Grant{hash("recipient"), "reader"}
	case Comparison:
		from, to = "operator", "observer"
	case Closure:
		from, to = "operator", "administrator"
		p.Subject = pending()
		p.Closure = Reconciliation{Attempt: id("dispatch"), IntendedPolicy: hash("P2"), Transfers: hash("all-handles"),
			Writers: hash("writer-dispositions"), Fence: hash("dispatch-fence"), Method: "all-terminal",
			Proof: hash("authenticated-results"), Comparison: hash("independent-check"), ResolvedAt: instant - 2, ComparedAt: instant - 1}
	case Instruction:
		from, to = "administrator", "verifier"
		p.Verification = Verification{"handover", pending(), instant + 60}
		p.Subject.Sequence, p.Subject.Record, p.Subject.Policy = 5, hash("P2"), hash("P2")
		p.Subject.Commit, p.Subject.Revision, p.Subject.Epoch = hash("outer-P2"), 2, 2
	case Order:
		from, to = "source-owner", "administrator"
		p.Subject, p.Migration = genesis(), inventory(t, 2)
	default:
		t.Fatal("unknown fixture purpose")
	}
	a, b := station{identity(t, from), newJournal(t)}, station{identity(t, to), newJournal(t)}
	a.pins[b.local] = bytes.Clone(b.pins[b.local])
	b.pins[a.local] = bytes.Clone(a.pins[a.local])
	p.Issuer, p.Audience = a.local, b.local
	a.plans[p], b.plans[p] = true, true
	return a, b, p
}

func issue(t *testing.T, a, b station, p Plan) []byte {
	t.Helper()
	a.plans[p], b.plans[p] = true, true
	raw, err := a.controller().Issue(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func audit(_ context.Context, p Plan) (Result, error) {
	return Result{Outcome: "verified", Actual: p.Subject, Audit: hash("complete-private-audit")}, nil
}

func decode(t *testing.T, raw []byte) frame {
	t.Helper()
	var f frame
	if len(raw) <= ed25519.SignatureSize || json.Unmarshal(raw[:len(raw)-ed25519.SignatureSize], &f) != nil {
		t.Fatal("invalid fixture")
	}
	return f
}

// Fault injection deliberately bypasses the controller to simulate a trusted
// signer emitting malformed or conflicting evidence.
func (s station) signBody(body []byte) []byte {
	return append(bytes.Clone(body), ed25519.Sign(s.key, body)...)
}

func (s station) signFrame(t *testing.T, f frame) []byte {
	t.Helper()
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal("test frame encoding failed")
	}
	return s.signBody(body)
}

func rejected(t *testing.T, raw []byte, err error) {
	t.Helper()
	if _, ok := err.(Error); !ok || raw != nil || err.Error() == providerFailure.Error() {
		t.Fatal("expected a redacted category and no partial result")
	}
}
