//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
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
			return s.publish(ctx, nil, nil, nil, nil)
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
		if s.state.Pending != nil && (err != nil || before != expected || !s.liveFlight()) {
			return Result{}, ErrPending
		}
		if err != nil {
			return Result{}, err
		}
		if s.batch != nil && retry == 0 && s.batch.tip != before {
			return Result{}, ErrConflict
		}
		if expected.Valid() && expected != before {
			return Result{}, ErrConflict
		}
		s.retryTip = before
		parent := s.state.Pin
		previous := s.retryFlight
		result, err := s.exchange(ctx, before, retry)
		if s.batch != nil && s.state.Pending != nil {
			// A new, closed sender earns one immediate read, including on
			// the last pass. A failed read cannot earn another one.
			if retry <= maxQueueRetries && errors.Is(err, ErrPending) && ctx.Err() == nil &&
				s.canCheckBatch(previous) {
				expected = s.retryTip
				continue
			}
			return result, err
		}
		if !s.canRetry(err, retry, parent) {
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

const (
	maxSyncRetries  = 5
	maxQueueRetries = maxSyncRetries + 10
)

// The in-memory receipt is set only after the durable prepare succeeded,
// a CAS was actually attempted and the sender closed. Never infer any of
// these from a checkpoint left behind by a previous invocation.
func (s *session) liveFlight() bool {
	f := s.state.Pending
	if f == nil || s.retryFlight == nil || *f != *s.retryFlight || f.Parent == "" ||
		s.state.Pin != f.Parent || !s.retryTip.Valid() {
		return false
	}
	if !s.partialTip.Valid() {
		return f.Inner == s.retryTip.String()
	}
	return s.batch != nil && s.partialTip != s.retryTip && s.integrated == s.retryTip &&
		f.Inner == s.partialTip.String() && s.candidate != nil && s.candidate.Proof.Tip == f.Inner
}

func (s *session) canRetry(err error, retry int, parent string) bool {
	if s.req.Action != "encrypted.sync" || retry >= maxQueueRetries || !s.retryTip.Valid() ||
		s.state.Install != nil || s.state.Replay != nil {
		return false
	}
	if s.state.Pending != nil {
		// The next pass may only observe until it proves the outcome.
		return s.batch == nil && retry < maxSyncRetries && errors.Is(err, ErrPending) && s.liveFlight()
	}
	if !errors.Is(err, outergit.ErrMoved) {
		return false
	}
	if retry < maxSyncRetries {
		return true
	}
	// Busy data queues can lose the race repeatedly while making real
	// progress. Each extra pass needs a newly audited and integrated base
	// and a stale parent before handoff. An advertisement alone is insufficient.
	cp := s.state.Checked
	return s.batch != nil && (s.req.Drain || s.req.Watch > 0) &&
		parent != "" && parent != s.state.Pin && cp != nil && cp.Outer != "" &&
		cp.Outer == s.state.Pin && cp.Digest != "" && cp.Digest == s.state.Digest &&
		len(cp.Proof.Operations) > s.batch.after && s.integrated == s.retryTip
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

// A root reader already receives every Git commit. A subtree reader
// receives only published projections. Splitting a data queue must not
// disclose a transient subtree version between two ordinary publications.
func sameProjections(a, b *image) bool {
	return a != nil && b != nil && sameKeys(a, b) &&
		maps.EqualFunc(a.byScope, b.byScope, func(x, y map[string][]byte) bool {
			return maps.EqualFunc(x, y, bytes.Equal)
		})
}

func backoff(ctx context.Context, retry int) error {
	window := 500 * time.Millisecond << min(retry, 3)
	if retry >= maxSyncRetries {
		// Spread late queue contenders over several publication intervals.
		window = 8 * time.Second << min(retry-maxSyncRetries, 1)
	}
	timer := time.NewTimer(window/4 + rand.N(window))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *session) exchange(ctx context.Context, before gitraw.OID, retry int) (Result, error) {
	req := s.req
	retrying := retry > 0
	if retry > maxQueueRetries && (s.batch == nil || !s.liveFlight()) {
		return Result{}, ErrConflict
	}
	if err := s.connect(ctx, false); err != nil {
		if s.state.Pending != nil {
			return Result{}, ErrPending
		}
		return Result{}, err
	}
	h, err := s.observe(ctx, s.state.Pin)
	confirmed := false
	if s.state.Pending != nil {
		if err != nil || !retrying || !s.liveFlight() || ctx.Err() != nil {
			return Result{}, ErrPending
		}
		candidate := s.state.Pending.Candidate
		confirmed, err = s.settle(h)
		if err != nil {
			return Result{}, err
		}
		if confirmed && (s.batch == nil || h.last().id == candidate) {
			return s.status("published"), nil
		}
		// Either the competing child won, or we were included under a
		// successor. Verify and integrate the entire observed suffix before
		// considering another publication or declaring a queue empty.
	} else if err != nil {
		return Result{}, err
	} else if retrying && h.last().id == s.state.Pin {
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
		if confirmed {
			// A successor can include our prefix while replay leaves the
			// unsent tail ahead. Reopen and inspect it in a fresh cycle.
			if s.integrated != received.Range().Tip && !s.partialTip.Valid() {
				return Result{}, ErrConflict
			}
			return s.status("published"), nil
		}
		// The integration gate already checked the exact index, checkout,
		// authority, presentation and installed closure under the lease.
		if s.integrated == received.Range().Tip {
			return s.status("up-to-date"), nil
		}
	}
	if retry > maxQueueRetries {
		// Read-only settlement after the final dispatch. A losing writer
		// retains its integrated, unacknowledged suffix for the next drain.
		return Result{}, ErrConflict
	}
	return s.publish(ctx, h, received, rs, nil)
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

func (s *session) publish(ctx context.Context, h history, received *bundle.Verified, prior rings, stage *rootStage) (Result, error) {
	initial := len(h) == 0
	if stage != nil && (!initial || s.old != nil || received != nil || prior != nil) {
		return Result{}, ErrConflict
	}
	lock, err := s.lease(ctx)
	if err != nil {
		return Result{}, err
	}
	defer lock.Release()
	// Before creating a remote or marking this store, check that the
	// original checkout can also receive changes from another writer.
	if initial && localrepo.InspectScoped(ctx, s.state.Root) == nil {
		return Result{}, ErrConflict
	}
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
	}
	s.partialTip = gitraw.OID{}
	var v *bundle.Verified
	if initial {
		v, err = s.codec.Export(ctx, s.state.Root, base, tip)
	} else if s.batch != nil {
		q, e := s.codec.PlanData(ctx, s.state.Root, received, tip, s.batch.keys)
		if e != nil {
			return Result{}, e
		}
		v, _, err = q.Next(ctx, 0)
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
	if stage != nil {
		if err := stage.validate(ctx, s, v, view); err != nil {
			return Result{}, err
		}
	}
	inner := v.Range().Tip
	if inner != tip {
		if s.batch == nil || !sameProjections(s.baseline, view) {
			return Result{}, ErrLimit
		}
		s.partialTip = inner
	}
	// A key change requires its own reviewed base. Never carry it over
	// to a competing parent's tree or reconcile it automatically.
	if !initial && !sameKeys(s.baseline, view) {
		s.retryTip = gitraw.OID{}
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
	if stage != nil {
		if err = stage.open(ctx, s); err != nil {
			return Result{}, err
		}
	} else if initial {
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
		s.state.Pending = &flight{r.Parent, id, digest, inner.String()}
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
		if s.req.Action == "encrypted.sync" && s.retryTip.Valid() && ctx.Err() == nil &&
			proof.Dispatch == outergit.TransferPossible && proof.Local.Closed && proof.Local.CASAttempted &&
			proof.Tip == id && proof.Expected == r.Parent && proof.Binding == s.binding() {
			s.retryFlight = &flight{r.Parent, id, digest, inner.String()}
		}
		return Result{}, ErrPending
	}
	if err != nil {
		return Result{}, err
	}
	if s.state.Pending == nil || proof.Tip != id || next.Tip() != id || observed.last().digest != digest {
		return Result{}, ErrPending
	}
	if stage != nil {
		// Local read-back cannot confirm inclusion on GitHub. Keep the
		// original sealed flight for encrypted recover on the live service.
		return stage.review(ctx, s, observed.last(), v)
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

// settle consumes a fresh verified line anchored at the persisted flight.
// An unchanged parent, missing link or conflicting identity proves nothing.
// A different signed direct child proves exclusion on a single CAS view.
func (s *session) settle(h history) (bool, error) {
	f := s.state.Pending
	if f == nil || f.Parent != s.state.Pin || len(h) == 0 {
		return false, ErrPending
	}
	child := 0
	if f.Parent != "" {
		i := h.index(f.Parent)
		if i < 0 || h[i].digest != s.state.Digest {
			return false, ErrTrust
		}
		child = i + 1
	}
	if child >= len(h) || h[child].Parent != f.Parent {
		return false, ErrPending
	}
	index := h.index(f.Candidate)
	if index < 0 {
		if f.Parent == "" {
			return false, ErrPending
		}
	} else if index != child || h[index].digest != f.Digest || h[index].Author != s.member() {
		return false, ErrTrust
	}
	prev := s.state
	s.state.Pending = nil
	s.state.Pin, s.state.Digest = h.last().id, h.last().digest
	// Only this invocation can still hold the audited outgoing receipt.
	// An observed successor is not evidence that we installed its contents.
	if index == len(h)-1 && s.retryFlight != nil && *s.retryFlight == *f && s.candidate != nil {
		cp := *s.candidate
		cp.Outer, cp.Digest = f.Candidate, f.Digest
		s.state.Checked = &cp
	}
	if err := s.save(); err != nil {
		s.state = prev
		return false, ErrPending
	}
	s.retryFlight = nil
	return index >= 0, nil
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
		confirmed, err := s.settle(h)
		if err != nil {
			return Result{}, err
		}
		if !confirmed {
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
