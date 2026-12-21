//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCASAndIndependentAnchor(t *testing.T) {
	ctx := t.Context()
	for _, fault := range []string{"torn", "unanchored", "lost-store", "lost-anchor", "old-image", "old-anchor", "deleted", "changed-pin"} {
		t.Run(fault, func(t *testing.T) {
			f := newFixture(t, Ordinary)
			f.prepare(t)
			raw, seal := bytes.Clone(f.v.raw), f.v.seal
			f.v.fault = fault
			j := f.journal()
			if fault == "old-image" || fault == "old-anchor" {
				f.dispatch(t)
				if fault == "old-image" {
					f.v.raw = raw
				} else {
					f.v.seal = seal
				}
			} else if fault == "deleted" {
				f.v.raw = nil
			} else if fault == "changed-pin" {
				j.Pin.Branch = "refs/heads/changed"
			} else {
				_, err := j.Dispatch(ctx, seal.Generation, f.r.Attempt, f.update(), f.gate)
				reject(t, err, ErrStorage)
			}
			_, err := j.Read(ctx)
			reject(t, err, ErrStorage)
			_, err = j.Create(ctx)
			reject(t, err, ErrStorage)
			_, err = j.Prepare(ctx, seal.Generation, f.r, forbidden(t))
			reject(t, err, ErrStorage)
		})
	}
}

func TestConcurrentGateAndClose(t *testing.T) {
	for _, withClose := range []bool{false, true} {
		f := newFixture(t, Ordinary)
		s := f.prepare(t)
		var dispatched, closed atomic.Int32
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Go(func() {
				j := f.journal()
				if withClose && i%2 == 1 {
					if _, err := j.ClosePrepared(t.Context(), s.Generation, f.r.Attempt); err == nil {
						closed.Add(1)
					}
				} else if _, err := j.Dispatch(t.Context(), s.Generation, f.r.Attempt, f.update(), f.gate); err == nil {
					dispatched.Add(1)
				}
			})
		}
		wg.Wait()
		a := f.restart(t).Last()
		if dispatched.Load()+closed.Load() != 1 || (a.Phase == Unknown) != (dispatched.Load() == 1) || (a.Phase == Undispatched) != (closed.Load() == 1) {
			t.Fatal("multiple or inconsistent CAS results")
		}
	}
}

func TestClockAndStaleGeneration(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, Ordinary)
	s := f.prepare(t)
	f.now += 10
	f.blocked = true
	_, err := f.journal().Dispatch(ctx, s.Generation, f.r.Attempt, f.update(), f.gate)
	reject(t, err, ErrBlocked)
	next := f.restart(t)
	if next.TimeFloor != f.now || next.Generation <= s.Generation {
		t.Fatal("forgot time on failed operation")
	}
	f.now--
	f.blocked = false
	_, err = f.journal().Dispatch(ctx, next.Generation, f.r.Attempt, f.update(), f.gate)
	reject(t, err, ErrTime)
	f.now++
	_, err = f.journal().ClosePrepared(ctx, s.Generation, f.r.Attempt)
	reject(t, err, ErrChanged)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = f.journal().Dispatch(cancelled, next.Generation, f.r.Attempt, f.update(), f.gate); err != context.Canceled {
		t.Fatal("ignored cancellation")
	}
	closed, err := f.journal().ClosePrepared(ctx, next.Generation, f.r.Attempt)
	must(t, err)
	if closed.Last().Phase != Undispatched || closed.Last().Dispatch != (Dispatch{}) {
		t.Fatal("claimed exposure")
	}
	_, err = f.journal().Prepare(ctx, closed.Generation, f.r, forbidden(t))
	reject(t, err, ErrBlocked)
}

func TestPrivateEvidence(t *testing.T) {
	f := newFixture(t, Guarded)
	s := f.prepare(t)
	a := s.Last()
	s.Attempts[0].Mode = Ordinary
	s.Attempts[0].Authority.MaxAttempts = 3
	if f.restart(t).Last() != a {
		t.Fatal("aliased private state")
	}
	for _, v := range []any{f.journal(), s, a, a.Intent, a.Request, f.receipt(f.p.Child)} {
		result := fmt.Sprintf("%v %+v %#v", v, v, v)
		for _, marker := range []string{a.Attempt, a.Child.Operation, a.Authority.Grant, a.Tip, f.pin.Checkout, f.pin.Destination} {
			if strings.Contains(result, marker) {
				t.Fatal("leaked private evidence")
			}
		}
	}
	for _, v := range []any{s, f.journal()} {
		if _, err := json.Marshal(v); err == nil {
			t.Fatal("public serialization")
		}
	}
}

type delayedStore struct {
	Store
	after func()
}

func (s delayedStore) CompareAndSwap(ctx context.Context, old, next Seal, image []byte) error {
	if err := s.Store.CompareAndSwap(ctx, old, next, image); err != nil {
		return err
	}
	s.after()
	return nil
}

func TestExpiryDuringDispatchWrite(t *testing.T) {
	f := newFixture(t, Guarded)
	s := f.prepare(t)
	j := f.journal()
	j.Store = delayedStore{j.Store, func() { f.now = s.Last().View.PolicyExpires }}
	_, err := j.Dispatch(t.Context(), s.Generation, f.r.Attempt, f.update(), f.gate)
	reject(t, err, ErrTime)
	a := f.restart(t).Last()
	if a.Phase != Unknown || a.Dispatch.At == 0 || a.Intent != s.Last().Intent {
		t.Fatal("late write granted a transfer or erased possible exposure")
	}
}

func TestMissingCapabilitiesAndBadReferences(t *testing.T) {
	f := newFixture(t, Ordinary)
	for _, change := range []func(*Journal){
		func(j *Journal) { j.Host = nil },
		func(j *Journal) { j.Store = nil },
		func(j *Journal) { j.Anchor = nil },
	} {
		j := f.journal()
		change(&j)
		_, err := j.Prepare(t.Context(), f.v.seal.Generation, f.r, forbidden(t))
		reject(t, err, ErrCapability)
	}
	for _, ref := range []string{"", "refs/tags/x", "refs/heads/../local", "refs/heads/a.lock", "refs/heads/x@{y"} {
		j := f.journal()
		j.Pin.Ref = ref
		_, err := j.Read(t.Context())
		reject(t, err, ErrInvalid)
	}
}
