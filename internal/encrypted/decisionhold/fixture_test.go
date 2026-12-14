//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

var private = errors.New("private provider details")

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func denied(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, private) {
		t.Fatalf("expected closed failure, got %v", err)
	}
}

type seal = clonejournal.Seal

// The synthetic external service outlives all local journal handles.
type slot struct {
	mu    sync.Mutex
	key   seal
	fault string
}

func (s *slot) Load(ctx context.Context) (seal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.fault == "lost" {
		return seal{}, private
	}
	return s.key, nil
}

func (s *slot) CompareAndSwap(ctx context.Context, old, next seal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.key != old || next.Generation != old.Generation+1 || s.fault == "before" {
		return private
	}
	if s.fault == "ignored" {
		return nil
	}
	s.key = next
	if s.fault == "after" {
		return private
	}
	return nil
}

func hash(s string) string  { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func short(s string) string { return hash(s)[:32] }
func commit(label string) gitraw.OID {
	c, err := gitraw.ParseOID(gitraw.SHA1, hash(label)[:40])
	if err != nil {
		panic(err)
	}
	return c
}

type fixture struct {
	root, dataDir, holdDir string
	data, holds            slot
	pin                    datajournal.Pin
	local                  Local
	r                      datajournal.Request
	now                    int64
	locked, authorized     bool
}

func (f *fixture) Now(context.Context) (int64, error) { return f.now, nil }
func (f *fixture) CheckDecision(_ context.Context, p datajournal.Pin, _ datajournal.Request) error {
	if !f.authorized || p != f.pin {
		return private
	}
	return nil
}

func (f *fixture) CheckReplay(context.Context, datajournal.Pin, datajournal.Replay) error {
	if !f.authorized {
		return private
	}
	return nil
}

func (f *fixture) CheckObservation(context.Context, datajournal.Pin, datajournal.Intent) error {
	if !f.authorized {
		return private
	}
	return nil
}

func (f *fixture) inspect(_ context.Context, p datajournal.Pin) (Local, error) {
	if !f.locked || p != f.pin {
		return Local{}, private
	}
	return f.local, nil
}

func (f *fixture) open(t *testing.T) Journal {
	t.Helper()
	store, reader, err := journalstore.Data(f.dataDir, &f.data)
	must(t, err)
	images, err := journalstore.Admin(f.holdDir)
	must(t, err)
	return Journal{
		Data:   datajournal.Journal{Pin: f.pin, Store: store, Anchor: reader, Host: f},
		Images: images, Anchor: &f.holds, Inspect: f.inspect,
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	f := fixtureAt(t, dir)
	for _, path := range []string{f.root, f.dataDir, f.holdDir} {
		must(t, os.Mkdir(path, 0700))
	}
	j := f.open(t)
	_, err = j.Data.Create(t.Context())
	must(t, err)
	_, err = j.Create(t.Context())
	must(t, err)
	return f
}

func fixtureAt(t *testing.T, dir string) *fixture {
	t.Helper()
	f := &fixture{root: filepath.Join(dir, "clone"), dataDir: filepath.Join(dir, "data"), holdDir: filepath.Join(dir, "hold"),
		now: 100, locked: true, authorized: true}
	checkoutID, err := checkout.DestinationID(f.root)
	must(t, err)
	b := evidence.Binding{Channel: short("channel"), Root: hash("root"), Destination: hash("destination"),
		Ref: "refs/heads/outer", Inner: "sha1", Outer: "sha256"}
	f.pin = datajournal.Pin{Binding: b, Checkout: checkoutID, Branch: "refs/heads/local"}
	head := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("D1"), Record: hash("record"),
		Policy: hash("policy"), Revision: 1, Epoch: 1, Tip: commit("base").String()}
	f.local = Local{Head: head, Accepted: []gitraw.OID{commit("base"), commit("local"), commit("tip")}}
	f.r = datajournal.Request{Mode: datajournal.Guarded, Attempt: short("attempt"), Tip: f.local.tip(),
		Authority: datajournal.Authority{Grant: hash("grant"), Limits: hash("scope"), Member: hash("member"),
			Writer: hash("writer"), Expires: 300, MaxAttempts: 1, Freshness: datajournal.Continuity},
		Decision: datajournal.Decision{ID: short("decision"), Profile: wire.Profile, Base: head, Freshness: datajournal.Continuity}}
	return f
}

func (f *fixture) state(t *testing.T) State {
	t.Helper()
	s, err := f.open(t).Read(t.Context())
	must(t, err)
	return s
}

func (f *fixture) ordinary(auto bool) datajournal.Request {
	r := f.r
	r.Mode, r.Decision, r.Tip = datajournal.Ordinary, datajournal.Decision{}, f.local.tip()
	r.Attempt, r.Authority.Grant = short("ordinary"), hash("ordinary grant")
	r.Authority.Automatic = auto
	return r
}

func (f *fixture) proposal(req datajournal.Request) datajournal.Proposal {
	parent := f.r.Decision.Base
	head := parent
	head.Sequence++
	head.Tip, head.Commit, head.Record = req.Tip, hash("child"), hash("record2")
	return datajournal.Proposal{View: datajournal.View{Head: parent, PolicyExpires: 400, Member: req.Authority.Member,
		Writer: req.Authority.Writer, EpochKey: hash("epoch"), Audit: hash("view")},
		Child: datajournal.Child{Parent: parent.Commit, Previous: parent.Record, Head: head,
			Operation: short("operation"), Writer: req.Authority.Writer,
			Range: datajournal.Span{Format: parent.Inner, Base: parent.Tip, Tip: req.Tip, Length: 100, Digest: hash("bundle")}},
		Audit: hash("local audit")}
}

func (f *fixture) build(_ context.Context, _ datajournal.Pin, req datajournal.Request) (datajournal.Proposal, error) {
	return f.proposal(req), nil
}

func (f *fixture) prepare(t *testing.T) datajournal.State {
	t.Helper()
	j := f.open(t)
	state, err := j.Prepare(t.Context(), f.holds.key.Generation, f.data.key.Generation, f.r, f.build)
	must(t, err)
	if state.Last().Phase != datajournal.Prepared {
		t.Fatal("missing intent")
	}
	return state
}

func (f *fixture) update(a datajournal.Attempt) outergit.Update {
	dst, _ := hex.DecodeString(f.pin.Destination)
	return outergit.Update{Binding: outergit.Binding{Format: gitraw.ObjectFormat(f.pin.Outer), Ref: f.pin.Ref, Destination: [32]byte(dst)},
		Kind: outergit.Data, Expected: a.View.Head.Commit, Tip: a.Child.Head.Commit}
}

func (f *fixture) gate(_ context.Context, _ datajournal.Pin, i datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
	return i.Proposal, hash("handle"), datajournal.Comparison{}, nil
}

func (f *fixture) dispatch(t *testing.T, s datajournal.State) datajournal.State {
	t.Helper()
	a := s.Last()
	got, err := f.open(t).Protected().Dispatch(t.Context(), s.Generation, a.Attempt, f.update(a), f.gate)
	must(t, err)
	if got.Last().Phase != datajournal.Unknown {
		t.Fatal("missing exposure marker")
	}
	return got
}

func receipt(a datajournal.Attempt) datajournal.Receipt {
	return datajournal.Receipt{Attempt: a.Attempt, Operation: a.Child.Operation, Parent: a.View.Head, Child: a.Child,
		Head: a.Child.Head, Occurrences: 1, PolicyExpires: a.View.PolicyExpires, Audit: hash("read back")}
}

func (f *fixture) reconcile(t *testing.T, r datajournal.Receipt) error {
	t.Helper()
	_, err := f.open(t).Protected().Reconcile(t.Context(), f.data.key.Generation, r.Attempt,
		func(context.Context, datajournal.Pin, datajournal.Intent, datajournal.Dispatch) (datajournal.Receipt, error) {
			return r, nil
		})
	return err
}

func (f *fixture) next() datajournal.Decision {
	d := f.r.Decision
	d.ID, d.Base = short("explicit release"), f.local.Head
	return d
}

func approved(context.Context, Review) (string, error) { return hash("review receipt"), nil }

func forbidden(t *testing.T) datajournal.Build {
	t.Helper()
	return func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
		t.Fatal("observation reached")
		return datajournal.Proposal{}, private
	}
}

// Exercise E6 entry points, including post-commit automation, with fresh
// handles. No observer, planner or applier may run after a local refusal.
func (f *fixture) blocked(t *testing.T) {
	t.Helper()
	d := f.open(t).Protected()
	for _, auto := range []bool{false, true} {
		_, err := d.Prepare(t.Context(), f.data.key.Generation, f.ordinary(auto), forbidden(t))
		denied(t, err)
	}
	r := datajournal.Replay{Base: f.local.Accepted[0].String(), Tip: f.local.tip(), Onto: f.local.Head.Tip}
	_, err := d.CheckReplay(t.Context(), f.data.key.Generation, r)
	denied(t, err)
}
