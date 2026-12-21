//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQueueDoesNotForgetObligations(t *testing.T) {
	for _, test := range []struct {
		state checkpoint
		want  string
		cause error
	}{
		{checkpoint{}, "unbound", ErrConflict},
		{checkpoint{Pending: &flight{}}, "pending", ErrPending},
		{checkpoint{Install: &installation{}}, "install", ErrPending},
		{checkpoint{Replay: &retainedReplay{}}, "replay", ErrPending},
		{checkpoint{Root: "/invalid", Pin: "other", Checked: &checkedPrefix{Outer: "old"}}, "checkpoint", ErrConflict},
	} {
		s := &session{state: test.state}
		q, err := s.inspectQueue(t.Context())
		if !errors.Is(err, test.cause) || q.State != "blocked" || q.Commits != nil || q.Reason != test.want || s.batch != nil {
			t.Fatalf("unsafe queue result %+v %v", q, err)
		}
	}
}

func TestQueueNarrowAuthority(t *testing.T) {
	for _, req := range []Request{
		{Action: "encrypted.status", Drain: true},
		{Action: "encrypted.sync", Queue: true},
		{Action: "encrypted.keys", Watch: time.Minute},
		{Action: "encrypted.sync", Watch: time.Millisecond},
		{Action: "encrypted.sync", Watch: 6 * time.Minute},
		{Action: "encrypted.sync", Watch: time.Second, Drain: true},
		{Action: "encrypted.sync", Drain: true, NewEmpty: true},
		{Action: "encrypted.sync", Drain: true, Continue: true},
		{Action: "encrypted.recover", Drain: true},
	} {
		if _, err := Run(t.Context(), req, nil); !errors.Is(err, ErrConflict) {
			t.Fatal("admitted incompatible request", req.Action, err)
		}
	}
}

func TestQueuePublicResult(t *testing.T) {
	s := &session{state: checkpoint{Root: "private-root", Remote: "private-url", Branch: "private-branch", Marker: "private-marker"}}
	n := 0
	r := result("bound")
	raw, err := json.Marshal(r)
	replayOK(t, err)
	if string(raw) != `{"profile":"engram-scoped/v1","state":"bound","recovery_required":false}` {
		t.Fatal("ordinary status changed", string(raw))
	}
	s.state.Replay = &retainedReplay{}
	r = result("replay")
	r.Recovery = true
	q, _ := s.inspectQueue(t.Context())
	r.Queue = q
	raw, err = json.Marshal(r)
	replayOK(t, err)
	if string(raw) != `{"profile":"engram-scoped/v1","state":"replay","recovery_required":true,"queue":{"state":"blocked","commits":null,"reason":"replay"}}` {
		t.Fatal("blocked queue disclosed private details", string(raw))
	}
	r = result("idle")
	r.Queue = &QueueStatus{State: "empty", Commits: &n}
	r.Batches = &n
	raw, err = json.Marshal(r)
	replayOK(t, err)
	if string(raw) != `{"profile":"engram-scoped/v1","state":"idle","recovery_required":false,"queue":{"state":"empty","commits":0},"batches":0}` {
		t.Fatal("missing zero counts", string(raw))
	}
}

func TestWatchWaitIsCancellableAndBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	w := worker{until: time.Now().Add(time.Minute)}
	s := session{state: checkpoint{Root: t.TempDir(), Branch: "refs/heads/main"}}
	ref := filepath.Join(s.state.Root, ".git", s.state.Branch)
	replayOK(t, os.MkdirAll(filepath.Dir(ref), 0700))
	replayOK(t, os.WriteFile(ref, []byte("synthetic"), 0600))
	w.hintBefore(&s)
	if w.hint == nil {
		t.Fatal("missing hint")
	}
	cancel()
	if !errors.Is(w.wait(ctx), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	w.until = time.Now().Add(-time.Second)
	if !w.expired() || w.wait(t.Context()) != nil {
		t.Fatal("expired watch did not stop")
	}
}
