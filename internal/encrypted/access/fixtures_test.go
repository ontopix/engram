package access

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

const channel = "0123456789abcdef0123456789abcdef"
const now = 1000

var (
	privateFailure = errors.New("SYNTHETIC-PRIVATE-MARKER")
	codec          = Codec{Age: fixtures{}, Signing: fixtures{}}
	root           = public(1)
	north          = Member{"env1", Writer, public(2)}
	south          = Member{"env2", Reader, ""}
	custodian      = Member{"safe1", Recovery, ""}
	creation       = Parent{"-", "-", "-", false}
)

// These names have no age semantics. The double accepts only the synthetic
// namespace. Proof signatures use actual Ed25519 over deterministic test keys.
type fixtures struct{}

func (fixtures) ValidateRecipient(_ context.Context, s string) error {
	for _, prefix := range []string{"env", "safe", "epoch"} {
		if tail, ok := strings.CutPrefix(s, prefix); ok && len(tail) > 0 && len(tail) < 6 {
			if strings.Trim(tail, "0123456789") == "" {
				return nil
			}
		}
	}
	return privateFailure
}

func (fixtures) Recipient(_ context.Context, b []byte) (string, error) {
	s, ok := strings.CutPrefix(string(b), "TEST-")
	if !ok {
		return "", privateFailure
	}
	return strings.ToLower(s), nil
}

func secret(r string) []byte { return []byte("TEST-" + strings.ToUpper(r)) }

func syntheticKey(n byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, ed25519.SeedSize))
}

func public(n byte) string { return hex.EncodeToString(syntheticKey(n).Public().(ed25519.PublicKey)) }

func (fixtures) ValidateSigningKey(_ context.Context, k [32]byte) error {
	for i := byte(1); i <= 6; i++ {
		if hex.EncodeToString(k[:]) == public(i) {
			return nil
		}
	}
	return privateFailure
}

func sign(_ context.Context, key string, b []byte) ([]byte, error) {
	for i := byte(2); i <= 6; i++ {
		if key == public(i) {
			return ed25519.Sign(syntheticKey(i), b), nil
		}
	}
	return nil, privateFailure
}

func trust() Trust { return Trust{channel, root, []Retirement{}} }

func id(n int64) string { return fmt.Sprintf("%064x", n) }

func base(n int64) Parent {
	return Parent{id(n), id(100 + n), strings.Repeat("a", 40), false}
}

func directory(rev, epoch int64, members ...Member) Directory {
	return Directory{Scope{channel, rev, epoch}, fmt.Sprintf("epoch%d", epoch), now + 900, custodian.Recipient, members}
}

func reviewed(d Directory) Review {
	parent := base(d.Revision - 1)
	if d.Revision == 1 {
		parent = creation
	}
	return Review{Parent: parent, Proposed: d, FullHistoryApproved: true, Verifier: d.Recovery}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func rejected(t *testing.T, err error) {
	t.Helper()
	var category Error
	if !errors.As(err, &category) || strings.Contains(err.Error(), privateFailure.Error()) {
		t.Fatal("wanted a redacted access error")
	}
}

func makeRing(t *testing.T, s Scope, epochs ...string) *Ring {
	t.Helper()
	secrets := make([][]byte, len(epochs))
	for i, r := range epochs {
		secrets[i] = secret(r)
	}
	ring, err := codec.NewRing(t.Context(), s, secrets)
	must(t, err)
	t.Cleanup(ring.Destroy)
	return ring
}

func records(dirs []Directory) []Policy {
	ps := make([]Policy, len(dirs))
	for i, d := range dirs {
		ps[i] = Policy{d.Scope, id(d.Revision), false, len(d.Members) + 1, 1}
	}
	return ps
}

func opener(dirs []Directory) OpenDirectory {
	return func(ctx context.Context, p Policy, _ []byte) ([]byte, error) {
		return codec.EncodeDirectory(ctx, dirs[p.Revision-1])
	}
}

func audit(t *testing.T, tr Trust, v View, dirs ...Directory) *History {
	t.Helper()
	var epochs []string
	for _, d := range dirs {
		if int64(len(epochs)) < d.Epoch {
			epochs = append(epochs, d.Recipient)
		}
	}
	ring := makeRing(t, dirs[len(dirs)-1].Scope, epochs...)
	h, err := codec.Audit(t.Context(), tr, ring, records(dirs), v, opener(dirs))
	must(t, err)
	return h
}

// Only the test process uses an in-memory ledger. A nil value is a spent
// digest. Nonces and tombstones survive all simulated controller restarts.
type ledger struct {
	mu      sync.Mutex
	entries map[[32]byte][]byte
	nonces  map[[32]byte]bool
	expires map[[32]byte]int64
	clock   int64
	fail    bool
}

func newLedger() *ledger {
	return &ledger{entries: make(map[[32]byte][]byte), nonces: make(map[[32]byte]bool), expires: make(map[[32]byte]int64), clock: now}
}

func (s *ledger) Reserve(_ context.Context, nonceID [32]byte, expires int64, text []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nonces[nonceID] {
		return privateFailure
	}
	s.nonces[nonceID] = true
	s.expires[sha256.Sum256(text)] = expires
	s.entries[sha256.Sum256(text)] = bytes.Clone(text)
	return nil
}

func (s *ledger) Pending(_ context.Context, digest [32]byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[digest] == nil {
		return nil, privateFailure
	}
	return bytes.Clone(s.entries[digest]), nil
}

func (s *ledger) Consume(_ context.Context, digests [][32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[[32]byte]bool{}
	for _, d := range digests {
		if s.fail || seen[d] || s.entries[d] == nil || s.expires[d] <= s.clock {
			return privateFailure
		}
		seen[d] = true
	}
	for _, d := range digests {
		clear(s.entries[d])
		s.entries[d] = nil
	}
	return nil
}

func issue(t *testing.T, s *ledger, e Enrollment) []byte {
	t.Helper()
	var opened []byte
	sealed, err := codec.Issue(t.Context(), e, now, now+600, s, func(_ context.Context, r string, b []byte) ([]byte, error) {
		if r != e.Recipient {
			t.Fatal("unexpected recipient")
		}
		opened = bytes.Clone(b)
		return []byte("sealed-fixture"), nil
	})
	must(t, err)
	if string(sealed) != "sealed-fixture" {
		t.Fatal("unexpected challenge output")
	}
	return opened
}

func proof(t *testing.T, s *ledger, policy string, m Member) Evidence {
	t.Helper()
	e := Enrollment{Request{channel, m}, policy}
	b, err := codec.Respond(t.Context(), e, issue(t, s, e), now, sign)
	must(t, err)
	return Evidence{e.Request, true, b}
}
