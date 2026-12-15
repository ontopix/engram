//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pubkeys"
)

func hasRoot(h history, k signer) bool { return len(h) > 0 && slices.Contains(h.last().Roots, k) }

func (s *session) run(ctx context.Context) (Result, error) {
	req := s.req
	if req.Continue || req.Abort {
		if req.Action != "encrypted.pull" || req.Continue == req.Abort || s.state.Pending != nil || s.state.Install != nil || !s.bound(ctx) {
			return Result{}, ErrConflict
		}
		return s.resolveReplay(ctx)
	}
	if s.state.Replay != nil {
		return Result{}, ErrPending
	}
	if s.state.Install != nil || s.state.Pending != nil {
		if req.Action != "encrypted.recover" {
			return Result{}, ErrPending
		}
		return s.recover(ctx)
	}
	switch req.Action {
	case "encrypted.clone", "encrypted.export":
		return s.acquire(ctx)
	case "encrypted.push":
		if req.NewEmpty {
			if s.old != nil || !strings.HasPrefix(req.Ref, "refs/heads/") {
				return Result{}, ErrConflict
			}
			root, err := filepath.Abs(req.Store)
			if err != nil {
				return Result{}, ErrConflict
			}
			s.state = checkpoint{Root: root, Remote: req.Remote, Ref: req.Ref, Anchor: s.member()}
			return s.publish(ctx, nil, nil, nil)
		}
	case "encrypted.sync", "encrypted.pull":
	case "encrypted.recover":
		return s.status("idle"), nil
	default:
		return Result{}, ErrConflict
	}
	if s.state.Pin == "" || s.state.Root == "" {
		return Result{}, ErrConflict
	}
	var expected gitraw.OID
	for retry := 0; ; retry++ {
		before, err := s.accepted(ctx, false)
		if err != nil {
			return Result{}, err
		}
		if expected.Valid() && expected != before {
			return Result{}, ErrConflict
		}
		s.retryTip = before
		result, err := s.exchange(ctx, before, retry > 0)
		if !s.canRetry(err, retry) {
			return result, err
		}
		expected = s.retryTip
		// No lease is held during backoff. A new attempt starts with a
		// fresh authenticated observation and the same clean local head.
		if err = backoff(ctx, retry); err != nil {
			return Result{}, err
		}
	}
}

func (s *session) canRetry(err error, retry int) bool {
	return s.req.Action == "encrypted.sync" && retry < 2 && errors.Is(err, outergit.ErrMoved) &&
		s.state.Pending == nil && s.state.Install == nil && s.state.Replay == nil && s.retryTip.Valid()
}

func sameKeys(a, b *image) bool {
	for path, data := range a.files {
		if pubkeys.IsKeyPath(path) && !bytes.Equal(data, b.files[path]) {
			return false
		}
	}
	for path := range b.files {
		if pubkeys.IsKeyPath(path) && a.files[path] == nil {
			return false
		}
	}
	return true
}

func backoff(ctx context.Context, retry int) error {
	window := time.Second << retry
	timer := time.NewTimer(window/4 + rand.N(window))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *session) exchange(ctx context.Context, before gitraw.OID, retrying bool) (Result, error) {
	req := s.req
	if err := s.connect(ctx, false); err != nil {
		return Result{}, err
	}
	h, err := s.observe(ctx, s.state.Pin)
	if err != nil {
		return Result{}, err
	}
	if retrying && h.last().id == s.state.Pin {
		return Result{}, ErrConflict
	}
	if err = s.pin(h.last()); err != nil {
		return Result{}, err
	}
	rs := make(rings)
	defer rs.clear()
	received, view, err := s.full(ctx, h, rs, len(h)-1)
	if err != nil {
		return Result{}, err
	}
	if retrying && s.baseline != nil && !sameKeys(s.baseline, view) {
		return Result{}, ErrConflict
	}
	s.previous, s.baseline = received, view
	if req.Action != "encrypted.push" {
		if err = s.integrateTip(ctx, h.last(), received, before); err != nil {
			return Result{}, err
		}
		if !s.reusedTip {
			s.state.Checked = verifiedPrefix(h.last(), received, rs)
			if err = s.save(); err != nil {
				return Result{}, err
			}
		}
		if req.Action == "encrypted.pull" {
			return s.status("integrated"), nil
		}
		// The integration gate already checked the exact index, checkout,
		// authority, presentation and installed closure under the lease.
		if s.integrated == received.Range().Tip {
			return s.status("up-to-date"), nil
		}
	}
	return s.publish(ctx, h, received, rs)
}

func (s *session) acquire(ctx context.Context) (Result, error) {
	req := s.req
	if req.Action == "encrypted.clone" && s.state.Root != "" {
		return Result{}, ErrConflict
	}
	if _, err := checkout.DestinationID(req.To); err != nil {
		return Result{}, ErrConflict
	}
	if _, err := os.Lstat(req.To); !os.IsNotExist(err) {
		return Result{}, ErrConflict
	}
	if !strings.HasPrefix(req.Ref, "refs/heads/") {
		return Result{}, ErrTrust
	}
	anchor, err := s.anchor()
	if err != nil {
		return Result{}, err
	}
	if s.old == nil {
		s.state = checkpoint{Remote: req.Remote, Ref: req.Ref, Anchor: anchor,
			OuterSHA256: filepath.IsAbs(req.Remote) && len(req.Pin) == gitraw.SHA256.HexWidth()}
	} else if s.state.Anchor != anchor || s.state.Remote != req.Remote || s.state.Ref != req.Ref {
		return Result{}, ErrTrust
	}
	if !identifier(req.Pin, s.binding().Format.HexWidth()) || req.Revision != "" && !identifier(req.Revision, s.binding().Format.HexWidth()) {
		return Result{}, ErrTrust
	}
	if err = s.connect(ctx, false); err != nil {
		return Result{}, err
	}
	h, err := s.observe(ctx, req.Pin)
	if err != nil {
		return Result{}, err
	}
	// A previously bound client must not forget a signed revocation just
	// because the newly observed tip cannot be decrypted.
	if s.old != nil {
		if err = s.pin(h.last()); err != nil {
			return Result{}, err
		}
	}
	if req.Action == "encrypted.export" {
		return s.export(ctx, h)
	}
	rs := make(rings)
	defer rs.clear()
	v, _, err := s.full(ctx, h, rs, len(h)-1)
	if err != nil {
		return Result{}, err
	}
	if err = s.pin(h.last()); err != nil {
		return Result{}, err
	}
	s.state.Checked = verifiedPrefix(h.last(), v, rs)
	return s.install(ctx, v)
}

func (s *session) publish(ctx context.Context, h history, received *bundle.Verified, prior rings) (Result, error) {
	initial := len(h) == 0
	lock, err := s.lease(ctx)
	if err != nil {
		return Result{}, err
	}
	defer lock.Release()
	tip, err := s.accepted(ctx, initial)
	if err != nil {
		return Result{}, err
	}
	if s.req.Action == "encrypted.sync" && tip != s.integrated {
		return Result{}, ErrConflict
	}
	if initial {
		s.state.OuterSHA256 = filepath.IsAbs(s.state.Remote) && tip.Format() == gitraw.SHA256
	}
	var base gitraw.OID
	if !initial {
		if !hasRoot(h, s.member()) {
			return Result{}, ErrAccess
		}
		base = received.Range().Tip
		if tip == base {
			// A cold read may have recovered remote bytes absent locally.
			// Do not claim equality based on the commit name alone.
			if s.req.Action == "encrypted.push" && !s.reusedTip {
				if err = received.CheckLocal(ctx, s.state.Root); err != nil {
					return Result{}, err
				}
				s.state.Checked = verifiedPrefix(h.last(), received, prior)
				if err = s.save(); err != nil {
					return Result{}, err
				}
			}
			return s.status("up-to-date"), nil
		}
	}
	if !initial {
		if s.base == nil || s.base.Tip() != h.last().id {
			return Result{}, ErrTrust
		}
		s.retryTip = tip
		if err = s.client.CheckScoped(ctx, s.base); err != nil {
			return Result{}, err
		}
	}
	var v *bundle.Verified
	if initial {
		v, err = s.codec.Export(ctx, s.state.Root, base, tip)
	} else {
		v, err = s.codec.ExportAfter(ctx, s.state.Root, received, tip)
	}
	if err != nil {
		return Result{}, err
	}
	view, err := materialize(ctx, v)
	if err != nil {
		return Result{}, err
	}
	r, err := h.next(s.binding(), s.member(), view.keys)
	if err != nil {
		return Result{}, err
	}
	e, err := s.seal(ctx, r, view, v, prior)
	if err != nil {
		return Result{}, err
	}
	id, err := outergit.CommitID(s.binding().Format, r.Parent, e)
	if err != nil {
		return Result{}, err
	}
	digest := hash(append(bytes.Clone(e.Record), e.Signature...))
	if initial {
		if err = s.connect(ctx, true); err != nil {
			return Result{}, err
		}
	}
	// The controller records a unique candidate before the transport is
	// allowed to receive a single pack byte. A timeout is not a negative ack.
	prepare := func(ctx context.Context, u outergit.Update) error {
		if u.Binding != s.binding() || u.Tip != id || u.Expected != r.Parent || u.Intermediate != "" || u.Kind != outergit.Data || s.state.Pending != nil {
			return ErrTrust
		}
		current, err := s.accepted(ctx, initial)
		if err != nil || current != tip {
			return ErrConflict
		}
		if initial {
			if err = s.mark(ctx); err != nil {
				return err
			}
		}
		s.state.Pending = &flight{r.Parent, id, digest, tip.String()}
		return s.save()
	}
	var observed history
	client := s.client
	client.Verify = func(call context.Context, b outergit.Binding, entries []outergit.Entry) error {
		var e error
		observed, e = s.verifyIncoming(call, b, entries)
		return e
	}
	proof, next, err := client.PublishScoped(ctx, s.base, e, prepare)
	if s.state.Pending != nil && (err != nil || !proof.ExactReadback) {
		return Result{}, ErrPending
	}
	if err != nil {
		return Result{}, err
	}
	if s.state.Pending == nil || proof.Tip != id || next.Tip() != id || observed.last().digest != digest {
		return Result{}, ErrPending
	}
	s.base, s.line = next, observed
	s.state.Pin = id
	s.state.Digest = digest
	s.candidate.Outer, s.candidate.Digest = id, digest
	s.state.Checked = s.candidate
	s.state.Pending = nil
	if err = s.save(); err != nil {
		return Result{}, ErrPending
	}
	return s.status("published"), nil
}

// Reconcile only the original signed update; never synthesize an
// acknowledgement from the current inner tree, retry or force a ref.
func (s *session) recover(ctx context.Context) (Result, error) {
	f := s.state.Pending
	floor := s.state.Pin
	if f != nil {
		if !s.bound(ctx) || floor != f.Parent {
			return Result{}, ErrTrust
		}
		if floor == "" {
			floor = f.Candidate
		}
	}
	if err := s.connect(ctx, false); err != nil {
		return Result{}, err
	}
	h, err := s.observe(ctx, floor)
	if err != nil {
		return Result{}, ErrPending
	}
	if f != nil {
		index := h.index(f.Candidate)
		if index < 0 {
			// The dedicated transport accepts one direct child only. A
			// different signed child proves exclusion on this single CAS view.
			i := h.index(f.Parent)
			if i < 0 || i+1 >= len(h) || h[i+1].Parent != f.Parent {
				return Result{}, ErrPending
			}
		} else if h[index].digest != f.Digest || h[index].Parent != f.Parent || h[index].Author != s.member() {
			return Result{}, ErrTrust
		}
		s.state.Pending = nil
		if err = s.pin(h.last()); err != nil {
			return Result{}, err
		}
		if index < 0 {
			return s.status("superseded"), nil
		}
		return s.status("confirmed"), nil
	}
	if s.state.Install == nil || h.last().id != floor {
		return Result{}, ErrPending
	}
	rs := make(rings)
	defer rs.clear()
	v, _, err := s.full(ctx, h, rs, len(h)-1)
	if err != nil {
		return Result{}, err
	}
	return s.finishInstall(ctx, v)
}
