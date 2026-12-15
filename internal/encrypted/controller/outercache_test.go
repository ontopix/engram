//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/gitraw"
)

// The full signature and ring fixture is built by TestNativeScopedChain.
func testOuterCache(t *testing.T, s session, first, second outergit.Entry, pin [32]byte) {
	t.Helper()
	ctx := t.Context()
	home, err := securestate.Open(ctx, replayDir(t))
	replayOK(t, err)
	defer home.Close()
	s.store = home
	s.master = make([]byte, 32)
	rand.Read(s.master)
	s.helper = pin
	replayOK(t, s.connect(ctx, true))
	prepare := func(context.Context, outergit.Update) error { return nil }
	_, _, err = s.client.PublishScoped(ctx, nil, first.Envelope, prepare)
	replayOK(t, err)
	h, err := s.observe(ctx, first.ID)
	replayOK(t, err)
	replayOK(t, s.pin(h.last()))
	s.cacheOuter(ctx)
	sealed, err := s.store.Read(outerName(0))
	replayOK(t, err)
	if len(sealed) == 0 || bytes.Contains(sealed, first.Record) {
		t.Fatal("unencrypted cache")
	}
	reopen := func() session {
		next := s
		next.line = nil
		next.base = nil
		next.cached = ""
		next.restoreOuter(ctx)
		return next
	}
	warm := reopen()
	if warm.base.Tip() != first.ID || len(warm.line) != 1 {
		t.Fatal("lost cache")
	}
	before := warm.base
	if _, err = warm.observe(ctx, first.ID); err != nil || before != warm.base {
		t.Fatal("warm observation", err)
	}
	_, _, err = s.client.PublishScoped(ctx, s.base, second.Envelope, prepare)
	replayOK(t, err)
	h, err = warm.observe(ctx, first.ID)
	if err != nil || len(h) != 2 || h.last().id != second.ID {
		t.Fatal("failed incremental observation", err)
	}
	if _, err = warm.observe(ctx, strings.Repeat("d", 40)); err == nil {
		t.Fatal("missing floor accepted")
	}
	for _, change := range []func(*session){
		func(x *session) { x.state.Ref = "refs/heads/another" }, func(x *session) { x.state.Remote += "/moved" },
		func(x *session) { x.state.Anchor.Key[0] ^= 1 }, func(x *session) { x.helper[0] ^= 1 },
		func(x *session) { x.state.Pin = second.ID }, func(x *session) { x.state.Digest = strings.Repeat("a", 64) },
	} {
		x := s
		x.base = nil
		x.line = nil
		change(&x)
		x.restoreOuter(ctx)
		if x.base != nil || x.line != nil {
			t.Fatal("cache crossed a binding")
		}
	}
	broken := bytes.Clone(sealed)
	broken[len(broken)-1] ^= 1
	replayOK(t, s.store.Replace(outerName(0), sealed, broken))
	cold := reopen()
	if cold.base != nil || cold.state.Pin != first.ID {
		t.Fatal("malformed cache accepted or erased pin")
	}
	if _, err = cold.observe(ctx, first.ID); err != nil || cold.base.Tip() != second.ID {
		t.Fatal("cold recovery", err)
	}
}

func TestRetryBoundary(t *testing.T) {
	tip, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("a", 40))
	replayOK(t, err)
	s := session{req: Request{Action: "encrypted.sync"}, retryTip: tip}
	moved := errors.Join(outergit.ErrChanged, outergit.ErrMoved)
	if !s.canRetry(moved, 0, "") || !s.canRetry(moved, maxSyncRetries-1, "") || s.canRetry(moved, maxSyncRetries, "") {
		t.Fatal("retry budget")
	}
	for _, err := range []error{ErrPending, ErrTrust, ErrConflict, outergit.ErrChanged, outergit.ErrUncertain, nil} {
		if s.canRetry(err, 0, "") {
			t.Fatal("unsafe retry", err)
		}
	}
	for _, action := range []string{"encrypted.pull", "encrypted.push", "encrypted.recover"} {
		s.req.Action = action
		if s.canRetry(moved, 0, "") {
			t.Fatal("action retried", action)
		}
	}
	s.req.Action = "encrypted.sync"
	for _, cp := range []checkpoint{{Pending: &flight{}}, {Replay: &retainedReplay{}}, {Install: &installation{}}} {
		s.state = cp
		if s.canRetry(moved, 0, "") {
			t.Fatal("retried with unresolved obligation")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(backoff(ctx, 0), context.Canceled) {
		t.Fatal("uncancellable backoff")
	}
}

func TestQueueRetryRequiresVerifiedProgress(t *testing.T) {
	tip, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("a", 40))
	replayOK(t, err)
	parent := strings.Repeat("1", 40)
	next := strings.Repeat("2", 40)
	digest := strings.Repeat("b", 64)
	moved := errors.Join(outergit.ErrChanged, outergit.ErrMoved)
	valid := func() session {
		cp := &checkedPrefix{Outer: next, Digest: digest}
		cp.Proof.Operations = []string{"first", "second"}
		return session{req: Request{Action: "encrypted.sync", Drain: true},
			batch: &dataBatch{tip: tip, after: 1}, integrated: tip, retryTip: tip,
			state: checkpoint{Pin: next, Digest: digest, Checked: cp}}
	}
	s := valid()
	if !s.canRetry(moved, maxSyncRetries, parent) || !s.canRetry(moved, maxQueueRetries-1, parent) ||
		s.canRetry(moved, maxQueueRetries, parent) || s.canRetry(moved, maxSyncRetries, next) ||
		s.canRetry(moved, maxSyncRetries, "") {
		t.Fatal("queue progress or retry bound")
	}
	s.req.Drain, s.req.Watch = false, time.Minute
	if !s.canRetry(moved, maxSyncRetries, parent) {
		t.Fatal("an admitted watch batch can also make progress")
	}
	for _, failure := range []error{nil, outergit.ErrChanged, outergit.ErrUncertain, ErrTrust, ErrConflict, ErrPending} {
		if s.canRetry(failure, maxSyncRetries, parent) {
			t.Fatal("unconfirmed reason for retry", failure)
		}
	}
	for name, modify := range map[string]func(*session){
		"no batch":       func(s *session) { s.batch = nil },
		"manual":         func(s *session) { s.req.Drain = false },
		"push":           func(s *session) { s.req.Action = "encrypted.push" },
		"only observed":  func(s *session) { s.state.Checked = nil },
		"old proof":      func(s *session) { s.state.Checked.Outer = parent },
		"changed digest": func(s *session) { s.state.Digest = "other" },
		"same operation": func(s *session) { s.batch.after = 2 },
		"not integrated": func(s *session) { s.integrated = gitraw.OID{} },
		"key change":     func(s *session) { s.retryTip = gitraw.OID{} },
		"install":        func(s *session) { s.state.Install = &installation{} },
		"replay":         func(s *session) { s.state.Replay = &retainedReplay{} },
		"exposed": func(s *session) {
			s.state.Pending = &flight{Parent: next, Inner: tip.String()}
			s.retryFlight = s.state.Pending
		},
	} {
		s := valid()
		modify(&s)
		if s.canRetry(moved, maxSyncRetries, parent) || s.canRetry(ErrPending, maxSyncRetries, parent) {
			t.Errorf("unsafe extra retry with %s", name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(backoff(ctx, maxQueueRetries-1), context.Canceled) {
		t.Fatal("uncancellable queue backoff")
	}
}
