//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

var privateFailure = errors.New("private fixture provider detail")

// A separate synthetic owner survives local restores. No real service.
type slot struct {
	mu                                 sync.Mutex
	seal                               Seal
	unavailable, failBefore, failAfter bool
}

func (a *slot) Load(context.Context) (Seal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unavailable {
		return Seal{}, privateFailure
	}
	return a.seal, nil
}
func (a *slot) CompareAndSwap(_ context.Context, old, next Seal) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unavailable || a.failBefore || a.seal != old || next.Generation != old.Generation+1 {
		return privateFailure
	}
	a.seal = next
	if a.failAfter {
		return privateFailure
	}
	return nil
}

func hash(label string) string  { return fmt.Sprintf("%x", sha256.Sum256([]byte(label))) }
func short(label string) string { return hash(label)[:32] }
func outer(label string) string { return hash(label)[:40] }

func fixture(t *testing.T, creator bool) Journal {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir := filepath.Join(root, "private")
	must(t, os.Mkdir(dir, 0700))
	b := evidence.Binding{Channel: short("channel"), Root: hash("root"), Destination: hash("approved endpoint"),
		Ref: "refs/heads/outer", Inner: "sha256", Outer: "sha1"}
	p := Pin{Binding: b, Checkout: hash("approved checkout"), Branch: "refs/heads/main", Approval: hash("approval"), Creation: creator}
	if !creator {
		p.Grant = evidence.Grant{Recipient: hash("reader"), Access: "reader"}
		p.Minimum = d1(b)
	}
	return Journal{Dir: dir, Pin: p, Anchor: &slot{}, Now: func(context.Context) (int64, error) { return 100, nil }}
}

func d1(b evidence.Binding) evidence.Checkpoint {
	return evidence.Checkpoint{Binding: b, Sequence: 3, Commit: outer("D1"), Record: hash("D1 record"), Policy: hash("P1 record"), Revision: 1, Epoch: 1, Tip: hash("inner")}
}

func intents(p Pin) (Creation, Release) {
	recipients := []string{hash("writer"), hash("custodian")}
	slices.Sort(recipients)
	c := Creation{Attempt: short("creation"), Operation: short("operation"), Scope: hash("creation scope"), Tip: hash("inner"), Expires: 300,
		EpochFingerprint: hash("epoch 1"), Recipients: recipients,
		Authorization: evidence.Checkpoint{Binding: p.Binding, Sequence: 1, Commit: outer("A1"), Record: hash("A1 record"), Target: hash("target"), Deadline: 200}}
	r := Release{Attempt: short("release"), Scope: hash("release scope"), Instruction: hash("instruction"), PolicyCommit: outer("P1"),
		Result: d1(p.Binding), Expires: 180, PolicyExpires: 500}
	return c, r
}

func allow(_ context.Context, p Pin) error {
	if p.Approval != hash("approval") {
		return privateFailure
	}
	return nil
}
func compare(_ context.Context, _ Pin, c Creation, r Release) (Comparison, error) {
	return Comparison{Attempt: r.Attempt, Head: c.Authorization, Observed: 100, Expires: 150, Digest: hash("comparison")}, nil
}

func grantA1(c Creation, k Keep) error {
	a := c.Authorization
	return k(wire.Restriction{Kind: wire.Authorize, Sequence: 1, OID: a.Commit, ID: a.Record, Target: a.Target, Deadline: a.Deadline},
		[]Link{{Kind: wire.Authorize, Commit: a.Commit, Record: a.Record}})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}
func read(t *testing.T, j Journal) State {
	t.Helper()
	s, err := j.Read(t.Context())
	must(t, err)
	return s
}

func bootstrap(t *testing.T, j Journal) State {
	t.Helper()
	s, err := j.Create(t.Context(), allow)
	must(t, err)
	return s
}

func prepared(t *testing.T, j Journal) State {
	t.Helper()
	ctx := t.Context()
	c, r := intents(j.Pin)
	s, err := j.PrepareCreation(ctx, bootstrap(t, j).Generation, c)
	must(t, err)
	s, err = j.Receive(ctx, s.Generation, func(_ context.Context, f wire.RestrictiveFloor, k Keep) (Audit, error) {
		if f != (wire.RestrictiveFloor{Creation: true}) {
			t.Fatal("repository supplied trust")
		}
		return Audit{Head: c.Authorization}, grantA1(c, k)
	})
	must(t, err)
	if s.AuthorizedAt == 0 || s.ExposedAt != 0 || s.Observed.At != 0 || len(s.Holds) != 1 {
		t.Fatal("A1 state")
	}
	s, err = j.PrepareRelease(ctx, s.Generation, r)
	must(t, err)
	return s
}

func audited(h evidence.Checkpoint) Audit {
	return Audit{Floor: h, Head: h, Digest: hash("complete audit"), PolicyExpires: 500}
}
func observed(t *testing.T, j Journal) State {
	t.Helper()
	s := bootstrap(t, j)
	h := j.Pin.Minimum
	s, err := j.Receive(t.Context(), s.Generation, func(_ context.Context, f wire.RestrictiveFloor, k Keep) (Audit, error) {
		if f.Creation || f.OID != h.Commit || f.ID != h.Record || f.PolicyID != h.Policy || f.Sequence != h.Sequence || f.Epoch != h.Epoch || f.Revision != h.Revision {
			t.Fatal("wrong floor")
		}
		return audited(h), nil
	})
	must(t, err)
	return s
}
