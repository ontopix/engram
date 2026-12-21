//go:build darwin && arm64 && !ios

package journalstore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Generated, independently held guard and gate. No transfer or Git access.
type fixture struct {
	pin      datajournal.Pin
	intent   datajournal.Intent
	update   outergit.Update
	dispatch datajournal.Dispatch
}

func guarded() fixture {
	p := checkpoint()
	pin := datajournal.Pin{Binding: p.Binding, Checkout: hash("checkout"), Branch: "refs/heads/local"}
	h := p
	h.Sequence++
	h.Commit, h.Record, h.Tip = hash("D2 commit"), hash("D2"), hash("tip")[:40]
	a := datajournal.Authority{Grant: hash("grant"), Limits: hash("limits"), Member: hash("member"),
		Writer: hash("writer"), Expires: 500, Freshness: datajournal.Independent, MaxAttempts: 1}
	r := datajournal.Request{Attempt: hash("attempt")[:32], Mode: datajournal.Guarded, Authority: a, Tip: h.Tip,
		Decision: datajournal.Decision{ID: hash("decision")[:32], Profile: wire.Profile, Base: p, Freshness: datajournal.Independent}}
	c := datajournal.Child{Parent: p.Commit, Previous: p.Record, Head: h, Operation: hash("operation")[:32], Writer: a.Writer,
		Range: datajournal.Span{Format: p.Inner, Base: p.Tip, Tip: h.Tip, Length: 100, Digest: hash("bundle")}}
	proposal := datajournal.Proposal{Child: c, Audit: hash("candidate"), View: datajournal.View{
		Head: p, PolicyExpires: 400, Member: a.Member, Writer: a.Writer, EpochKey: hash("epoch"), Audit: hash("line")}}
	update := outergit.Update{Binding: outergit.Binding{Destination: sha256.Sum256([]byte("endpoint")), Ref: p.Ref, Format: "sha256"},
		Kind: outergit.Data, Expected: p.Commit, Tip: h.Commit}
	dispatch := datajournal.Dispatch{Handle: hash("transfer"), At: 100, Comparison: datajournal.Comparison{
		Attempt: r.Attempt, Operation: c.Operation, Digest: hash("proof"), Head: p, Observed: 100, Expires: 150}}
	return fixture{pin, datajournal.Intent{Request: r, Proposal: proposal}, update, dispatch}
}

func (f fixture) Now(context.Context) (int64, error) { return 100, nil }
func (f fixture) CheckDecision(_ context.Context, p datajournal.Pin, r datajournal.Request) error {
	if p != f.pin || r != f.intent.Request {
		return privateFailure
	}
	return nil
}
func (fixture) CheckReplay(context.Context, datajournal.Pin, datajournal.Replay) error {
	return privateFailure
}
func (fixture) CheckObservation(context.Context, datajournal.Pin, datajournal.Intent) error {
	return privateFailure
}

func (f fixture) open(t *testing.T, dir string, a *owner) datajournal.Journal {
	t.Helper()
	store, reader, err := Data(dir, a)
	must(t, err)
	return datajournal.Journal{Store: store, Anchor: reader, Pin: f.pin, Host: f}
}

const crashExit = 43

type request struct{ Old, Next seal }

// The parent alone accepts CAS. The child exits without running defers
// before persistence, after flushing the image or after external acceptance.
func childDispatch(t *testing.T, phase string) {
	dir, err := os.Getwd()
	must(t, err)
	in := json.NewDecoder(os.Stdin)
	a := new(owner)
	must(t, in.Decode(&a.current))
	f := guarded()
	j := f.open(t, dir, a)
	a.before = func() error {
		if phase == "flushed" {
			os.Exit(crashExit)
		}
		return nil
	}
	old := a.current
	a.after = func() error {
		must(t, json.NewEncoder(os.Stdout).Encode(request{old, a.current}))
		var reply seal
		must(t, in.Decode(&reply))
		if reply != a.current {
			t.Fatal("wrong external receipt")
		}
		os.Exit(crashExit)
		return privateFailure
	}
	_, err = j.Dispatch(t.Context(), old.Generation, f.intent.Attempt, f.update,
		func(_ context.Context, _ datajournal.Pin, intent datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
			if intent != f.intent {
				t.Fatal("wrong attempt")
			}
			if phase == "before" {
				os.Exit(crashExit)
			}
			return f.intent.Proposal, f.dispatch.Handle, f.dispatch.Comparison, nil
		})
	t.Fatalf("missed crash boundary: %v", err)
}

func interrupt(t *testing.T, dir, phase string, a *owner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestInterruptedDispatch$")
	cmd.Dir = dir
	cmd.Env = []string{"JOURNALSTORE_CHILD=" + phase}
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	send := json.NewEncoder(in)
	must(t, send.Encode(a.current))
	if phase == "accepted" {
		var r request
		must(t, json.NewDecoder(out).Decode(&r))
		fd, err := os.Open(dir)
		must(t, err)
		if err := syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("directory was not locked across the external CAS")
		}
		must(t, fd.Close())
		must(t, a.CompareAndSwap(ctx, r.Old, r.Next))
		must(t, send.Encode(a.current))
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != crashExit {
		t.Fatalf("unexpected child exit: %v", err)
	}
}

func TestInterruptedDispatch(t *testing.T) {
	if phase := os.Getenv("JOURNALSTORE_CHILD"); phase != "" {
		childDispatch(t, phase)
		return
	}
	for _, phase := range []string{"before", "flushed", "accepted"} {
		t.Run(phase, func(t *testing.T) {
			dir, ctx, a := privateDir(t), t.Context(), new(owner)
			f := guarded()
			j := f.open(t, dir, a)
			initial, err := j.Create(ctx)
			must(t, err)
			prepared, err := j.Prepare(ctx, initial.Generation, f.intent.Request,
				func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
					return f.intent.Proposal, nil
				})
			must(t, err)
			interrupt(t, dir, phase, a)
			if phase == "flushed" {
				blocked(t, dir, a)
				if _, err := j.Read(ctx); err != datajournal.ErrStorage {
					t.Fatal("old handle ignored uncertain image")
				}
				return
			}
			j = guarded().open(t, dir, a)
			got, err := j.Read(ctx)
			must(t, err)
			want := prepared.Last()
			if phase == "accepted" {
				want.Phase, want.Dispatch = datajournal.Unknown, f.dispatch
				_, err = j.ClosePrepared(ctx, got.Generation, want.Attempt)
				if err != datajournal.ErrChanged {
					t.Fatal("uncertain attempt cleared")
				}
				_, err = j.Dispatch(ctx, got.Generation, want.Attempt, f.update,
					func(context.Context, datajournal.Pin, datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
						t.Fatal("repeated handoff")
						return datajournal.Proposal{}, "", datajournal.Comparison{}, privateFailure
					})
				if err != datajournal.ErrChanged {
					t.Fatal("uncertain attempt dispatched again")
				}
			}
			if got.Last() != want || got.Generation != a.current.Generation || !got.Last().Pending() {
				t.Fatal("lost guarded intent, authority or exposure")
			}
		})
	}
}
