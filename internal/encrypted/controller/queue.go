//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pubkeys"
)

var errDraft = fmt.Errorf("%w: working changes", ErrConflict)

// The durable queue is the accepted Git suffix after the authenticated
// checkpoint. No shadow file of note contents or disposable cursor can
// disagree with the actual branch. The intent below lives for one batch.
type dataBatch struct {
	tip   gitraw.OID
	after int
	keys  map[string][]byte
}

// Only the live command can pair an attempted, closed conditional update
// with its outgoing proof. A persisted intent by itself cannot do this.
func (s *session) canCheckBatch(previous *flight) bool {
	if s.batch == nil || s.req.Action != "encrypted.sync" || (!s.req.Drain && s.req.Watch <= 0) ||
		s.state.Install != nil || s.state.Replay != nil || !s.liveFlight() ||
		s.retryFlight == previous || s.integrated != s.retryTip {
		return false
	}
	base, next := s.state.Checked, s.candidate
	return base != nil && next != nil && base.Outer == s.state.Pin &&
		base.Digest != "" && base.Digest == s.state.Digest &&
		len(base.Proof.Operations) >= s.batch.after && s.batch.after > 0 &&
		next.Proof.Base == base.Proof.Tip && next.Proof.Tip == s.state.Pending.Inner &&
		len(next.Proof.Operations) == len(base.Proof.Operations)+1
}

func (s *session) queueKeys(ctx context.Context, previous *bundle.Verified) (map[string][]byte, error) {
	m, err := materialize(ctx, previous)
	if err != nil || !slices.Contains(writers(m.keys), s.member()) {
		return nil, ErrAccess
	}
	keys := make(map[string][]byte)
	for p, b := range m.files {
		if pubkeys.IsKeyPath(p) {
			keys[p] = b
		}
	}
	return keys, nil
}

func (s *session) queueBlock() (string, error) {
	switch {
	case s.state.Pending != nil:
		return "pending", ErrPending
	case s.state.Install != nil:
		return "install", ErrPending
	case s.state.Replay != nil:
		return "replay", ErrPending
	case s.state.Root == "":
		return "unbound", ErrConflict
	}
	cp := s.state.Checked
	if cp == nil || cp.Outer == "" || cp.Outer != s.state.Pin || cp.Digest != s.state.Digest || len(cp.Proof.Operations) == 0 {
		return "checkpoint", ErrConflict
	}
	return "", nil
}

func (s *session) inspectQueue(ctx context.Context) (*QueueStatus, error) {
	blocked := func(reason string, err error) (*QueueStatus, error) {
		return &QueueStatus{State: "blocked", Reason: reason}, err
	}
	if reason, err := s.queueBlock(); err != nil {
		return blocked(reason, err)
	}
	cp := s.state.Checked
	base, err := gitraw.ParseOID(cp.Proof.ObjectFormat, cp.Proof.Tip)
	if err != nil {
		return blocked("checkpoint", ErrTrust)
	}
	lock, err := s.lease(ctx)
	if err != nil {
		return blocked("checkout", err)
	}
	defer lock.Release()
	tip, err := s.accepted(ctx, false)
	if err == errDraft {
		return blocked("draft", ErrConflict)
	}
	if err != nil {
		return blocked("checkout", err)
	}
	n := 0
	q := &QueueStatus{State: "empty", Commits: &n}
	if tip == base {
		return q, nil
	}
	previous, err := s.codec.Resume(ctx, s.state.Root, cp.Proof, cp.Proof.Source)
	if err != nil {
		return blocked("history", ErrConflict)
	}
	keys, err := s.queueKeys(ctx, previous)
	if err != nil {
		return blocked("membership", err)
	}
	n, changed, err := previous.PendingRange(ctx, s.state.Root, tip, keys)
	if err != nil || n < 1 {
		return blocked("history", ErrConflict)
	}
	if changed {
		q.State, q.Reason = "blocked", "keys"
		return q, ErrConflict
	}
	s.batch = &dataBatch{tip: tip, after: len(cp.Proof.Operations), keys: keys}
	q.State = "ready"
	return q, nil
}

// A worker can consume only this invocation's authenticated binding.
// Reopening across a wait with a different home image requires a new
// operator decision, even if the other home has the same unlock input.
type worker struct {
	checkpoint string
	until      time.Time
	ref        string
	hint       os.FileInfo
}

func (w *worker) expired() bool { return !w.until.IsZero() && !time.Now().Before(w.until) }

// Ref metadata is only a wake-up hint. Never use it to authorize,
// acknowledge or skip a final queue check. A draft can change without
// touching the ref, so poll that case without the hint.
func (w *worker) wait(ctx context.Context) error {
	until := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Second, time.Until(w.until))):
		}
		if w.hint == nil || w.expired() || !time.Now().Before(until) {
			return nil
		}
		now, err := os.Lstat(w.ref)
		if err != nil || !os.SameFile(w.hint, now) || !now.ModTime().Equal(w.hint.ModTime()) || now.Size() != w.hint.Size() {
			return nil
		}
	}
}

// Capture before inspecting the queue. A concurrent acceptance will either
// be in this pass or cause the next pass to wake up.
func (w *worker) hintBefore(s *session) {
	w.hint = nil
	if w.until.IsZero() || s.state.Root == "" || s.state.Branch == "" {
		return
	}
	w.ref = filepath.Join(s.state.Root, ".git", s.state.Branch)
	if info, err := os.Lstat(w.ref); err == nil && info.Mode().IsRegular() {
		w.hint = info
	}
}

func workQueue(ctx context.Context, req Request, master []byte) (Result, error) {
	var w worker
	if req.Watch > 0 {
		w.until = time.Now().Add(req.Watch)
	}
	batches := 0
	for {
		r, err := cycle(ctx, req, master, &w)
		if err != nil {
			return Result{}, err
		}
		if r.Queue == nil {
			// A successful batch can have been satisfied by another writer.
			// Reopen before declaring the queue empty. Commits accepted while
			// syncing form a single new batch.
			if r.State != "published" && r.State != "up-to-date" {
				return Result{}, ErrConflict
			}
			batches++
			continue
		}
		if req.Drain || w.expired() {
			r.Batches = &batches
			switch {
			case r.Queue.State != "empty":
				r.State = "waiting"
			case batches > 0:
				r.State = "drained"
			}
			return r, nil
		}
		if r.Queue.State != "empty" {
			w.hint = nil
		}
		if err := w.wait(ctx); err != nil {
			return Result{}, err
		}
	}
}
