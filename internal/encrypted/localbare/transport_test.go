//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func reservation(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(labRoot, "engram-e4-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func binding(format gitraw.ObjectFormat) outergit.Binding {
	return outergit.Binding{Destination: sha256.Sum256([]byte("generated destination")), Ref: "refs/heads/e4/lab", Format: format}
}

func fixture(t *testing.T, format gitraw.ObjectFormat) store {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	dir, b := reservation(t), binding(format)
	pin, err := Create(t.Context(), dir, b)
	if err != nil {
		t.Fatal("create reservation", err)
	}
	return store{dir: dir, binding: b, pin: pin}
}

func (s store) client(t *testing.T) outergit.Client {
	t.Helper()
	reopen := Open
	if s.mode == persistent {
		reopen = OpenPersistent
	}
	tr, err := reopen(t.Context(), s.dir, s.binding, s.pin)
	if err != nil {
		t.Fatal("open", err)
	}
	return outergit.Client{Binding: s.binding, Transport: tr, Verify: verifyFixture}
}

// Opaque framing fixtures only. There are no keys, real signatures or
// plaintext memory contents in these envelopes.
func envelope(kind outergit.Kind, label string) outergit.Envelope {
	e := outergit.Envelope{Kind: kind, Record: []byte(label), Signature: bytes.Repeat([]byte{label[0]}, 64), Payloads: map[string][]byte{}}
	switch kind {
	case outergit.Policy:
		e.Payloads["access.age"] = []byte("opaque-directory-" + label)
		e.Payloads["keys.age"] = []byte("opaque-ring-" + label)
	case outergit.Data:
		e.Payloads["parts/00000000"] = []byte("opaque-data-" + label)
	}
	return e
}

func verifyFixture(ctx context.Context, _ outergit.Binding, line []outergit.Entry) error {
	for _, e := range line {
		if !reflect.DeepEqual(e.Envelope, envelope(e.Kind, string(e.Record))) {
			return outergit.ErrUnverified
		}
	}
	return ctx.Err()
}

func allow(ctx context.Context, _ outergit.Update) error { return ctx.Err() }

func start(t *testing.T, c outergit.Client) outergit.Evidence {
	t.Helper()
	e, err := c.Create(t.Context(), envelope(outergit.Authorize, "A1"), allow)
	if err != nil || !e.ExactReadback || e.Expected != "" || !e.Local.CASAttempted || !e.Local.Closed {
		t.Fatalf("A1: %v, local %+v", err, e.Local)
	}
	return e
}

func pair(t *testing.T, c outergit.Client, a outergit.Evidence) outergit.Evidence {
	t.Helper()
	p, d := envelope(outergit.Policy, "P1"), envelope(outergit.Data, "D1")
	id, err := outergit.CommitID(c.Format, a.Tip, p)
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Advance(t.Context(), a.Tip, allow, p, d)
	if err != nil || !e.PairAttempted() || !e.ExactReadback || e.Intermediate != id || e.Expected != a.Tip {
		t.Fatal("P1/D1", err)
	}
	return e
}

func (s store) git(t *testing.T, input string, args ...string) string {
	t.Helper()
	cmd := command(t.Context(), s.repo(), args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(args[0], err)
	}
	return string(out)
}

func TestIndependentReadback(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			s := fixture(t, format)
			c := s.client(t)
			ad, err := c.Transport.Advertise(ctx, c.Binding)
			if err != nil || !ad.VerifiedEmpty || ad.Refs != "" || ad.Binding != c.Binding {
				t.Fatal("unverified empty", err)
			}
			if s.git(t, "", "rev-parse", "--is-bare-repository", "--show-object-format") != "true\n"+string(format)+"\n" {
				t.Fatal("wrong repository")
			}
			a := start(t, c)
			if got := s.git(t, "", "ls-tree", "-r", "--name-only", a.Tip); got != "record\nsignature\n" {
				t.Fatal("unexpected authorization files")
			}
			if tip, err := s.client(t).Observe(ctx, a.Tip); err != nil || tip != a.Tip {
				t.Fatal("independent A1", err)
			}
			g := pair(t, c, a)
			// Duplicate signature bytes exercise reuse from the old closure.
			d, err := c.Advance(ctx, g.Tip, allow, envelope(outergit.Data, "D2"))
			if err != nil || !d.ExactReadback || d.Intermediate != "" {
				t.Fatal("D2", err)
			}
			if got := s.git(t, "", "for-each-ref", "--format=%(objectname)%09%(refname)"); got != d.Tip+"\t"+c.Ref+"\n" {
				t.Fatal("unexpected ref")
			}
			s.git(t, "", "fsck", "--strict", "--no-reflogs")
			other := s.client(t)
			var ids []string
			tip, err := other.Receive(ctx, a.Tip, func(_ context.Context, b outergit.Binding, floor string) (outergit.Step, error) {
				if b != c.Binding || floor != a.Tip {
					t.Fatal("incorrect controller input")
				}
				return func(_ context.Context, e outergit.Entry) error {
					ids = append(ids, e.ID)
					return nil
				}, nil
			})
			if err != nil || tip != d.Tip || !reflect.DeepEqual(ids, []string{a.Tip, g.Intermediate, g.Tip, d.Tip}) {
				t.Fatal("independent receive", err)
			}
			if _, err := other.Transport.Objects(ctx, c.Binding, a.Tip); !errors.Is(err, outergit.ErrChanged) {
				t.Fatal("old tip served")
			}
			if _, err := other.Create(ctx, envelope(outergit.Authorize, "other"), allow); !errors.Is(err, outergit.ErrChanged) {
				t.Fatal("occupied destination accepted", err)
			}
		})
	}
}

type lostAck struct{ outergit.Transport }

func (w lostAck) CompareAndSwap(ctx context.Context, u outergit.Update, p io.Reader) (outergit.LocalResult, error) {
	r, err := w.Transport.CompareAndSwap(ctx, u, p)
	if err == nil {
		return r, errors.New("private synthetic diagnostic")
	}
	return r, err
}

func TestLostAcknowledgment(t *testing.T) {
	s := fixture(t, gitraw.SHA256)
	c := s.client(t)
	a := start(t, c)
	c.Transport = lostAck{c.Transport}
	e, err := c.Advance(t.Context(), a.Tip, allow, envelope(outergit.Policy, "P1"), envelope(outergit.Data, "D1"))
	if !errors.Is(err, outergit.ErrUncertain) || !e.PairAttempted() || e.ExactReadback || !e.Local.Closed || strings.Contains(err.Error(), "private") {
		t.Fatal("lost evidence", err)
	}
	if tip, err := s.client(t).Observe(t.Context(), a.Tip); err != nil || tip != e.Tip {
		t.Fatal("lost accepted pair", err)
	}
}

func TestCompetingClients(t *testing.T) {
	t.Run("lab", func(t *testing.T) { compete(t, fixture(t, gitraw.SHA1)) })
	t.Run("persistent", func(t *testing.T) { compete(t, persistentFixture(t, gitraw.SHA256)) })
}

func compete(t *testing.T, s store) {
	c := s.client(t)
	base := pair(t, c, start(t, c))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	type outcome struct {
		outergit.Evidence
		err error
	}
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan outcome, 2)
	for _, label := range []string{"left", "right"} {
		client := s.client(t)
		go func() {
			e, err := client.Advance(ctx, base.Tip, func(ctx context.Context, _ outergit.Update) error {
				ready <- struct{}{}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, envelope(outergit.Data, label))
			done <- outcome{e, err}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("preparation timed out")
		case early := <-done:
			t.Fatal("failed before dispatch", early.err)
		}
	}
	close(release)
	win, lose := <-done, <-done
	if win.err != nil {
		win, lose = lose, win
	}
	if win.err != nil || !win.ExactReadback || !errors.Is(lose.err, outergit.ErrUncertain) || lose.Dispatch != outergit.TransferPossible ||
		lose.ExactReadback || !lose.Local.Closed || lose.Local.CASAttempted || lose.Tip == win.Tip {
		t.Fatalf("race: %v %v", win.err, lose.err)
	}
	if tip, err := s.client(t).Observe(ctx, base.Tip); err != nil || tip != win.Tip {
		t.Fatal("winner missing", err)
	}
	if _, err := c.Observe(ctx, lose.Tip); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("sibling included")
	}
	// Exercise the real plumbing independently of the preflight lock.
	// Even a valid existing commit cannot be installed against stale
	// absence or an obsolete exact parent.
	for _, expected := range []string{"", base.Tip} {
		u := win.Update
		u.Expected, u.Tip = expected, base.Tip
		var result outergit.LocalResult
		if err := updateRef(ctx, s.repo(), u, &result); err == nil || !result.CASAttempted {
			t.Fatal("Git accepted stale CAS")
		}
	}
	if got := s.git(t, "", "rev-parse", c.Ref); got != win.Tip+"\n" {
		t.Fatal("stale CAS moved ref")
	}
}

func TestCancelledReads(t *testing.T) {
	s := fixture(t, gitraw.SHA1)
	c := s.client(t)
	a := start(t, c)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := s.Objects(ctx, c.Binding, a.Tip)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("closed stream readable")
	}
	if _, err := s.Advertise(ctx, c.Binding); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled advertisement")
	}
	lock, err := s.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	short, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if _, err := s.Advertise(short, c.Binding); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lock wait not cancelled", err)
	}
	if _, err := os.Stat(filepath.Join(s.repo(), c.Ref)); err != nil {
		t.Fatal("cancelled reader modified repository")
	}
}

func TestLateCreation(t *testing.T) {
	s := fixture(t, gitraw.SHA1)
	first, second := s.client(t), s.client(t)
	var winner outergit.Evidence
	loser, err := first.Create(t.Context(), envelope(outergit.Authorize, "loser"), func(context.Context, outergit.Update) error {
		winner = start(t, second)
		return nil
	})
	if !errors.Is(err, outergit.ErrUncertain) || loser.Dispatch != outergit.TransferPossible || !loser.Local.Closed || loser.Local.CASAttempted {
		t.Fatal("late creation was not rejected", err)
	}
	if tip, err := s.client(t).Observe(t.Context(), winner.Tip); err != nil || tip != winner.Tip {
		t.Fatal("first creation lost", err)
	}
}

func TestConcurrentStreamClose(t *testing.T) {
	r := &stream{ctx: t.Context(), r: bytes.NewReader(make([]byte, 128<<10))}
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		buf := make([]byte, 1)
		close(started)
		for {
			if _, err := r.Read(buf); err != nil {
				done <- err
				return
			}
		}
	}()
	<-started
	must(t, r.Close())
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked reader")
	}
}
