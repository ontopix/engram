//go:build darwin && arm64 && !ios

package adminjournal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

var privateError = errors.New("private diagnostics must never escape")

// These two independent synthetic owners survive rebuilding the controller.
// Only serialized bytes and a separately retained seal cross that boundary.
type images struct {
	mu    sync.Mutex
	data  map[clonejournal.Seal][]byte
	fault string
}

func (m *images) Put(_ context.Context, s clonejournal.Seal, b []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.data[s]; ok && !bytes.Equal(b, old) {
		return privateError
	}
	if m.fault == "put" {
		return privateError
	}
	m.data[s] = bytes.Clone(b)
	if m.fault == "short" {
		m.data[s] = m.data[s][:len(b)-1]
	}
	return nil
}

func (m *images) Get(_ context.Context, s clonejournal.Seal) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.data[s]
	if !ok {
		return nil, privateError
	}
	return bytes.Clone(b), nil
}

type anchor struct {
	mu     sync.Mutex
	seal   clonejournal.Seal
	fault  string
	onSwap func()
}

func (a *anchor) Load(context.Context) (clonejournal.Seal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fault == "lost" {
		return clonejournal.Seal{}, privateError
	}
	return a.seal, nil
}

func (a *anchor) CompareAndSwap(_ context.Context, old, next clonejournal.Seal) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seal != old || next.Generation != old.Generation+1 || a.fault == "before" {
		return privateError
	}
	a.seal = next
	if a.onSwap != nil {
		a.onSwap()
	}
	if a.fault == "after" {
		return privateError
	}
	return nil
}

func digest(label string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(label))) }
func short(label string) string  { return digest(label)[:32] }

func base() Baseline {
	b := evidence.Binding{Channel: short("channel"), Root: digest("admin"), Destination: digest("endpoint"),
		Ref: "refs/heads/outer", Inner: "sha1", Outer: "sha256"}
	return Baseline{
		Floor: evidence.Checkpoint{Binding: b, Sequence: 3, Commit: digest("D1 commit"), Record: digest("D1"),
			Policy: digest("P1"), Revision: 1, Epoch: 1, Tip: digest("inner")[:40]},
		Active: Policy{Epochs: []string{digest("K1")}, Recovery: digest("custodian"), Expires: 1000,
			Members: []Member{{Recipient: digest("alice"), Writer: digest("alice writer")}}},
		Audit: digest("audit"), Retired: []access.Retirement{}, Spent: []string{}, Discarded: []string{},
	}
}

func accept[T any](context.Context, State, T) error { return nil }
func reject[T any](context.Context, State, T) error { return privateError }

type lab struct {
	t    *testing.T
	ctx  context.Context
	img  *images
	slot *anchor
	now  int64
	j    Journal
	s    State
}

func start(t *testing.T) *lab {
	t.Helper()
	f := &lab{t: t, ctx: t.Context(), img: &images{data: make(map[clonejournal.Seal][]byte)}, slot: new(anchor), now: 100}
	f.j = f.open()
	f.ok(f.j.Create(f.ctx, base(), accept[Baseline]))
	return f
}

func (f *lab) open() Journal {
	return Journal{Binding: base().Floor.Binding, Branch: "refs/heads/main", Images: f.img, Anchor: f.slot,
		Now: func(context.Context) (int64, error) { return f.now, nil }}
}

func (f *lab) ok(s State, err error) {
	f.t.Helper()
	if err != nil || s.Generation == 0 {
		f.t.Fatalf("transition failed: %v", err)
	}
	f.s = s
}

func (f *lab) denied(s State, err error) {
	f.t.Helper()
	if _, ok := err.(Error); !ok || !reflect.DeepEqual(s, State{}) {
		f.t.Fatal("expected closed failure without state")
	}
}

func (f *lab) restart() {
	f.t.Helper()
	f.s = State{}
	f.j = f.open()
	f.ok(f.j.Read(f.ctx))
}

func (f *lab) freeze(label string) {
	f.t.Helper()
	x := Freeze{ID: short(label), Scope: digest("freeze " + label), Parent: f.s.Floor}
	f.ok(f.j.Freeze(f.ctx, f.s.Generation, x, accept[Freeze]))
}

func (f *lab) pause() Pause {
	return Pause{Freeze: f.s.stop().Freeze.ID, Head: f.s.Floor, Writers: digest("all writers"),
		Transfers: digest("old uploads, possible disclosure"), Fence: digest("all fenced"), Audit: digest("paused audit")}
}

func paused(t *testing.T) *lab {
	t.Helper()
	f := start(t)
	f.freeze("first")
	f.ok(f.j.Pause(f.ctx, f.s.Generation, f.pause(), accept[Pause]))
	return f
}

func (f *lab) attempt(label string) Attempt {
	return Attempt{ID: short(label), Scope: digest("scope " + label), Transfers: digest("handles " + label), Expires: f.now + 200}
}

func (f *lab) compare(a Attempt, h evidence.Checkpoint, label string) Comparison {
	return Comparison{Attempt: a.ID, Head: h, Digest: digest(label + a.ID), Observed: f.now, Expires: f.now + 100}
}

func (f *lab) proposal(label string, rotate bool) Approval {
	parent := f.s.head()
	a := parent
	a.Sequence++
	a.Record, a.Commit, a.Target, a.Deadline = digest("A "+label), digest("A commit "+label), digest("target "+label), f.now+150
	p := f.s.Active
	p.Expires = f.now + 500
	p.Epochs = slices.Clone(p.Epochs)
	p.Members = slices.Clone(p.Members)
	x := Approval{Operation: short("operation " + label), Attempt: f.attempt("A " + label), Parent: parent, Authorization: a, Proposed: p}
	if rotate {
		key := digest("epoch " + label)
		x.Proposed.Epochs = append(p.Epochs, key)
		x.Fresh = []access.Retirement{{Role: access.EpochKey, Fingerprint: key, Epoch: parent.Epoch + 1}}
	}
	x.Independent = f.compare(x.Attempt, parent, "review")
	return x
}

func proof(m Member, label string, now int64) Proof {
	return Proof{Recipient: m.Recipient, Writer: m.Writer, Nonce: digest("nonce " + label), Receipt: digest("proof " + label), Expires: now + 60}
}

func (f *lab) addWriter(a *Approval, label string) {
	m := Member{Recipient: digest("member " + label), Writer: digest("writer " + label)}
	a.Proposed.Members = append(a.Proposed.Members, m)
	slices.SortFunc(a.Proposed.Members, func(x, y Member) int { return bytes.Compare([]byte(x.Recipient), []byte(y.Recipient)) })
	epoch := int64(len(a.Proposed.Epochs))
	a.Fresh = append(a.Fresh, access.Retirement{Role: access.MemberKey, Fingerprint: m.Recipient, Epoch: epoch},
		access.Retirement{Role: access.WriterKey, Fingerprint: m.Writer, Epoch: epoch})
	a.Proofs = append(a.Proofs, proof(m, label, f.now))
}

func (f *lab) prepare(a Approval) {
	f.t.Helper()
	f.ok(f.j.PrepareAuthorization(f.ctx, f.s.Generation, a, accept[Approval]))
}

func dispatch(a Approval) Dispatch {
	return Dispatch{Attempt: a.Attempt.ID, Evidence: digest("clean context " + a.Operation)}
}

func authReadback(a Approval) Inclusion {
	return Inclusion{Attempt: a.Attempt.ID, Parent: a.Parent, Head: a.Authorization, Audit: digest("A audit " + a.Operation)}
}

func (f *lab) authorize(a Approval) {
	f.t.Helper()
	f.prepare(a)
	f.ok(f.j.DispatchAuthorization(f.ctx, f.s.Generation, dispatch(a), accept[Dispatch]))
	f.ok(f.j.ConfirmAuthorization(f.ctx, f.s.Generation, authReadback(a), accept[Inclusion]))
}

func (f *lab) release() Release {
	a := f.s.current().Approval
	h := a.Authorization
	h.Sequence++
	h.Revision++
	h.Epoch = int64(len(a.Proposed.Epochs))
	h.Record, h.Commit = digest("P "+a.Operation), digest("P commit "+a.Operation)
	h.Policy, h.Target, h.Deadline = h.Record, "", 0
	r := Release{Attempt: f.attempt("P " + a.Operation), Parent: a.Authorization, Result: h}
	if a.Verifier != "" {
		r.Instruction = Instruction{ID: short("instruction " + a.Operation), Digest: digest("request " + a.Operation),
			Verifier: a.Verifier, Expires: f.now + 90}
	}
	return r
}

func (f *lab) prepareP() Release {
	f.t.Helper()
	r := f.release()
	f.ok(f.j.PrepareRelease(f.ctx, f.s.Generation, r, accept[Release]))
	return r
}

func (f *lab) expose() Release {
	f.t.Helper()
	r := f.prepareP()
	f.ok(f.j.Expose(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Parent, "expose"), accept[Comparison]))
	return r
}

func (f *lab) keep(r Release) Confirmation {
	f.t.Helper()
	i := Inclusion{Attempt: r.Attempt.ID, Parent: r.Parent, Head: r.Result, Audit: digest("admin signature")}
	f.ok(f.j.KeepPolicy(f.ctx, f.s.Generation, i, accept[Inclusion]))
	i.Audit = digest("complete history")
	x := Confirmation{Inclusion: i}
	if r.Instruction.ID != "" {
		x.Instruction = r.Instruction.Digest
		x.Receipt = digest("reply " + x.Instruction)
	}
	return x
}

func (f *lab) resume(r Release) {
	f.t.Helper()
	f.ok(f.j.Resume(f.ctx, f.s.Generation, f.compare(r.Attempt, r.Result, "resume"), accept[Comparison]))
	if f.s.Frozen() {
		f.t.Fatal("verified cycle did not resume")
	}
}

func (f *lab) closure(method string) Closure {
	c := f.s.current()
	a := c.Approval
	attempt, intended := a.Attempt, a.Authorization.Target
	if c.PreparedAt != 0 {
		attempt, intended = c.Release.Attempt, c.Release.Result.Record
	}
	f.now += 2
	return Closure{Reconciliation: evidence.Reconciliation{
		Attempt: attempt.ID, IntendedPolicy: intended, Transfers: attempt.Transfers, Writers: f.s.stop().Pause.Writers,
		Fence: digest("dispatcher fence"), Method: method, Proof: digest("terminal inventory " + a.Operation),
		Comparison: digest("observer " + a.Operation), ResolvedAt: f.now - 1, ComparedAt: f.now},
		Scope: attempt.Scope, Operator: digest("operator"), Receipt: digest("closure " + a.Operation),
		Authorization: a.Authorization, Head: f.s.head(), Expires: f.now + 30}
}
