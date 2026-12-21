//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

var failure = errors.New("private provider details")

// A private atomic byte store plus separately retained receipt. Restart
// discards all journal objects. No file durability or hardware is modeled.
type vault struct {
	mu    sync.Mutex
	raw   []byte
	seal  Seal
	fault string
}

type slot struct{ *vault }

func (s slot) Load(context.Context) (Seal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault == "lost-anchor" {
		return Seal{}, failure
	}
	return s.seal, nil
}

func (v *vault) Load(context.Context) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.fault == "lost-store" {
		return nil, failure
	}
	return bytes.Clone(v.raw), nil
}

func (v *vault) CompareAndSwap(ctx context.Context, old, next Seal, raw []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctx.Err() != nil || v.fault == "before" || old != v.seal ||
		old.Generation != 0 && sha256.Sum256(v.raw) != old.Digest ||
		next.Generation != old.Generation+1 || sha256.Sum256(raw) != next.Digest {
		return failure
	}
	v.raw, v.seal = bytes.Clone(raw), next
	switch v.fault {
	case "after":
		return failure
	case "torn":
		v.raw[len(raw)/2] ^= 1
	case "unanchored":
		v.seal = old
	}
	return nil
}

type host struct {
	now               int64
	pin               Pin
	blocked, denyRead bool
	held              Request
}

func (h *host) Now(context.Context) (int64, error) { return h.now, nil }
func (h *host) CheckDecision(_ context.Context, p Pin, r Request) error {
	if h.blocked || h.pin != p || (h.held != (Request{}) || r.Mode == Guarded) && r != h.held {
		return failure
	}
	return nil
}
func (h *host) CheckObservation(_ context.Context, p Pin, _ Intent) error {
	if h.denyRead || p != h.pin {
		return failure
	}
	return nil
}
func (h *host) CheckReplay(_ context.Context, p Pin, _ Replay) error {
	if h.blocked || p != h.pin || h.held != (Request{}) {
		return failure
	}
	return nil
}

type fixture struct {
	*host
	v *vault
	r Request
	p Proposal
}

func hash(s string) string           { return digest([]byte(s)) }
func digest(raw []byte) string       { v := sha256.Sum256(raw); return hex.EncodeToString(v[:]) }
func short(s string) string          { return hash(s)[:32] }
func object(format, s string) string { return hash(s)[:gitraw.ObjectFormat(format).HexWidth()] }

func child(p evidence.Checkpoint, writer, label string) Child {
	h := p
	h.Sequence++
	h.Commit, h.Record, h.Tip = object(p.Outer, label+"commit"), hash(label+"record"), object(p.Inner, label+"tip")
	return Child{Parent: p.Commit, Previous: p.Record, Head: h, Operation: short(label + "operation"), Writer: writer,
		Range: Span{p.Inner, p.Tip, h.Tip, 120, hash(label + "bundle")}}
}

func policy(p evidence.Checkpoint) evidence.Checkpoint {
	p.Sequence += 2
	p.Commit = object(p.Outer, "new policy")
	p.Policy = hash("new policy record")
	p.Record = p.Policy
	p.Revision++
	return p
}

func newFixture(t *testing.T, mode Mode) *fixture {
	t.Helper()
	b := evidence.Binding{Channel: short("channel"), Root: hash("root"), Destination: hash("destination"),
		Ref: "refs/heads/outer", Inner: "sha1", Outer: "sha256"}
	pin := Pin{b, hash("checkout"), "refs/heads/local"}
	p := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("parent"), Record: hash("D1"), Policy: hash("policy"),
		Revision: 1, Epoch: 1, Tip: object(b.Inner, "base")}
	a := Authority{Grant: hash("grant"), Limits: hash("limits"), Member: hash("member"), Writer: hash("writer"),
		Expires: 500, Freshness: Continuity, MaxAttempts: MaxAttempts}
	c := child(p, a.Writer, "ours")
	r := Request{Attempt: short("attempt"), Mode: mode, Authority: a, Tip: c.Head.Tip}
	f := &fixture{host: &host{now: 100, pin: pin}, v: &vault{}, r: r, p: Proposal{
		View: View{p, 400, a.Member, a.Writer, hash("epoch"), hash("verified line")}, Child: c, Audit: hash("audited candidate")}}
	if mode == Guarded {
		f.r.Authority.MaxAttempts = 1
		f.r.Authority.Freshness = Independent
		f.r.Decision = Decision{short("decision"), wire.Profile, p, Independent}
		f.held = f.r
	}
	_, err := f.journal().Create(t.Context())
	must(t, err)
	return f
}

func (f *fixture) journal() Journal { return Journal{f.pin, slot{f.v}, f.v, f.host} }

func (f *fixture) restart(t *testing.T) State {
	t.Helper()
	f.v = &vault{raw: bytes.Clone(f.v.raw), seal: f.v.seal}
	controller := *f.host
	f.host = &controller
	s, err := f.journal().Read(t.Context())
	must(t, err)
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func reject(t *testing.T, err error, want Error) {
	t.Helper()
	if err != want {
		t.Fatalf("unexpected result, expected %v, got %v", want, err)
	}
}

func (f *fixture) build(context.Context, Pin, Request) (Proposal, error) { return f.p, nil }
func (f *fixture) prepare(t *testing.T) State {
	t.Helper()
	s, err := f.journal().Prepare(t.Context(), f.v.seal.Generation, f.r, f.build)
	must(t, err)
	if s.Last().Phase != Prepared || s.Last().Intent != (Intent{f.r, f.p}) {
		t.Fatal("wrong preparation")
	}
	return s
}

func (f *fixture) update() outergit.Update {
	destination, _ := hex.DecodeString(f.pin.Destination)
	return outergit.Update{Binding: outergit.Binding{Destination: [32]byte(destination), Ref: f.pin.Ref, Format: gitraw.ObjectFormat(f.pin.Outer)},
		Kind: outergit.Data, Expected: f.p.View.Head.Commit, Tip: f.p.Child.Head.Commit}
}

func comparison(i Intent, h evidence.Checkpoint, now int64) Comparison {
	return Comparison{i.Attempt, i.Child.Operation, hash("proof" + i.Attempt + h.Commit), h, now, now + 50}
}

func (f *fixture) gate(_ context.Context, _ Pin, i Intent) (Proposal, string, Comparison, error) {
	var proof Comparison
	if i.Authority.Freshness == Independent {
		proof = comparison(i, i.View.Head, f.now)
	}
	return f.p, hash(i.Attempt + "transfer"), proof, nil
}

func (f *fixture) dispatch(t *testing.T) State {
	t.Helper()
	s, err := f.journal().Dispatch(t.Context(), f.v.seal.Generation, f.r.Attempt, f.update(), f.gate)
	must(t, err)
	if s.Last().Phase != Unknown || s.Last().Dispatch.At == 0 {
		t.Fatal("no durable marker")
	}
	return s
}

func (f *fixture) receipt(c Child) Receipt {
	a := Intent{f.r, f.p}
	r := Receipt{Attempt: a.Attempt, Operation: a.Child.Operation, Parent: a.View.Head, Child: c, Head: c.Head,
		Occurrences: 1, PolicyExpires: a.View.PolicyExpires, Audit: hash("readback")}
	if c != a.Child {
		r.Occurrences = 0
		r.Closure = Closure{a.Attempt, a.Child.Operation, hash(a.Attempt + "transfer"), hash("fence"), "all-terminal", hash("proof"), f.now - 1}
	}
	if c != a.Child || a.Authority.Freshness == Independent {
		r.Comparison = comparison(a, r.Head, f.now)
	}
	return r
}

func inspected(r Receipt) Inspect {
	return func(context.Context, Pin, Intent, Dispatch) (Receipt, error) { return r, nil }
}

func (f *fixture) reconcile(t *testing.T, r Receipt) (State, error) {
	t.Helper()
	return f.journal().Reconcile(t.Context(), f.v.seal.Generation, f.r.Attempt, inspected(r))
}
