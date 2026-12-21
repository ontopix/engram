//go:build darwin && arm64 && !ios

package bindinggate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
)

func TestClockAndRevocation(t *testing.T) {
	for _, mode := range []Mode{Manual, Automatic, Guarded} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t, "sha1")
			r := f.enroll(t, mode)
			for _, now := range []int64{0, 99} {
				f.h.now = now
				if f.g.Preflight(ctx, r) != ErrTime {
					t.Fatal("missing or regressed clock accepted")
				}
			}
			f.h.now = r.Expires - 1
			must(t, f.g.Preflight(ctx, r))
			f.h.during = func(Check) { f.h.now = r.Expires }
			if f.g.Preflight(ctx, r) != ErrTime {
				t.Fatal("expired during check")
			}
			f.h.during = nil
			f.h.now = r.Expires - 1
			if f.g.Preflight(ctx, r) != ErrTime {
				t.Fatal("expired grant resurrected")
			}
			f.h.now = r.Expires
			if f.g.Preflight(ctx, r) != ErrTime {
				t.Fatal("expiry inclusive")
			}
			f.g.Provider = nil
			f.h.routes = nil
			f.h.now = 0
			must(t, os.Rename(f.g.Pin.Path, f.g.Pin.Path+"-retired"))
			must(t, f.g.Revoke(ctx, r.ID))
		})
	}
}

func TestStateLossAndUnknownState(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, "sha1")
	r := f.enroll(t, Automatic)
	v := f.v
	raw, seal := bytes.Clone(v.raw), v.seal
	for _, fault := range []string{"load", "anchor", "write"} {
		v.fault = fault
		f.h.now++
		denied(t, f.g.Preflight(ctx, r))
		denied(t, f.g.Bind(ctx, r.Tip))
	}
	v.fault = ""
	v.raw = nil
	denied(t, f.g.Preflight(ctx, r))
	denied(t, f.g.Bind(ctx, r.Tip))
	v.raw = raw
	v.seal = datajournal.Seal{}
	denied(t, f.g.Preflight(ctx, r))
	denied(t, f.g.Bind(ctx, r.Tip))
	v.seal = seal
	for _, change := range []func(*image){
		func(im *image) { im.Version = "unknown" },
		func(im *image) { im.Generation++ },
		func(im *image) { im.Physical = [32]byte{} },
		func(im *image) { im.TimeFloor = 0 },
		func(im *image) { im.Permissions = nil },
		func(im *image) { im.Permissions[0].Status = "" },
		func(im *image) { im.Permissions[0].Status = "unknown" },
		func(im *image) { im.Permissions[0].Request.Mode = "other" },
		func(im *image) { im.Permissions = append(im.Permissions, im.Permissions[0]) },
	} {
		var im image
		must(t, json.Unmarshal(raw, &im))
		change(&im)
		changed, err := json.Marshal(im)
		must(t, err)
		v.raw = changed
		v.seal.Digest = sha256.Sum256(v.raw)
		denied(t, f.g.Preflight(ctx, r))
	}
	for _, bad := range [][]byte{
		append([]byte(`{"ordinary":true,`), raw[1:]...),
		append([]byte(`{"Version":"another",`), raw[1:]...),
		append(bytes.Clone(raw), ' '), raw[:len(raw)-1], make([]byte, maxBytes+1),
	} {
		v.raw = bad
		v.seal.Digest = sha256.Sum256(bad)
		denied(t, f.g.Preflight(ctx, r))
	}
	v.raw, v.seal = raw, seal
	must(t, f.g.Preflight(ctx, r))
	v.fault = "lost-reply"
	denied(t, f.g.Revoke(ctx, r.ID))
	v.fault = ""
	denied(t, f.g.Preflight(ctx, r))
	v.raw = raw
	denied(t, f.g.Preflight(ctx, r))
	denied(t, f.g.Bind(ctx, r.Tip))
}

type slowStore struct {
	datajournal.Store
	after func()
}

func (s slowStore) CompareAndSwap(ctx context.Context, old, next datajournal.Seal, raw []byte) error {
	err := s.Store.CompareAndSwap(ctx, old, next, raw)
	s.after()
	return err
}

func TestPreflightSharesTrustedTime(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, "sha1")
	r := f.enroll(t, Automatic)
	if f.g.PreflightObserved(ctx, r, nil) != ErrCapability {
		t.Fatal("missing publication clock accepted")
	}
	var high int64
	observe := func(at int64) error {
		if at < high {
			return ErrTime
		}
		high = at
		return nil
	}
	f.h.during = func(Check) { f.h.now = 120 }
	must(t, f.g.PreflightObserved(ctx, r, observe))
	if high != 120 {
		t.Fatal("failed to report the final permission time")
	}
	high = 130 // a separate protected journal has already advanced
	if f.g.PreflightObserved(ctx, r, observe) != ErrTime {
		t.Fatal("ignored a later publication floor")
	}
	f.h.now, f.h.during = r.Expires, nil
	if f.g.PreflightObserved(ctx, r, observe) != ErrTime || high != r.Expires {
		t.Fatal("lost the trusted expiry sample")
	}
}

func TestExpiryDuringPersistence(t *testing.T) {
	f := newFixture(t, "sha1")
	r := f.enroll(t, Manual)
	f.h.during = func(Check) { f.h.now = r.Expires - 1 }
	f.g.Store = slowStore{f.v, func() { f.h.now = r.Expires }}
	if f.g.Preflight(t.Context(), r) != ErrTime {
		t.Fatal("deadline crossed during persistence")
	}
}

func TestRevocationDuringPreflight(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, "sha1")
	r := f.enroll(t, Guarded)
	// Deliberately violate caller serialization. Another handle retires
	// this grant before the original approval can complete.
	ready, release := make(chan struct{}), make(chan struct{})
	f.h.during = func(c Check) {
		if c.Step == Use {
			close(ready)
			<-release
		}
	}
	result := make(chan error, 1)
	go func() { result <- f.g.Preflight(ctx, r) }()
	select {
	case <-ready:
	case <-result:
		t.Fatal("preflight failed before the host check")
	}
	other := f.g
	hostCopy := *f.h
	other.Host = &hostCopy
	err := other.Revoke(ctx, r.ID)
	close(release)
	must(t, err)
	denied(t, <-result)
	denied(t, f.g.Preflight(ctx, r))
}

func TestFailedReadBack(t *testing.T) {
	f := newFixture(t, "sha1")
	r := f.enroll(t, Manual)
	f.v.fault = "torn"
	f.h.now++
	denied(t, f.g.Preflight(t.Context(), r))
	denied(t, f.g.Bind(t.Context(), r.Tip))
}

type witness struct {
	mu   sync.Mutex
	seal clonejournal.Seal
}

func (w *witness) Load(ctx context.Context) (clonejournal.Seal, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seal, ctx.Err()
}
func (w *witness) CompareAndSwap(ctx context.Context, old, next clonejournal.Seal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if old != w.seal || next.Generation != old.Generation+1 || ctx.Err() != nil {
		return privateErr
	}
	w.seal = next
	return nil
}

func TestSeparateJournalAcrossOpens(t *testing.T) {
	f := newFixture(t, "sha256")
	dir, slot := privateDir(t), &witness{}
	open := func() Gate {
		store, anchor, err := journalstore.Data(dir, slot)
		must(t, err)
		return Gate{Pin: f.g.Pin, Store: store, Anchor: anchor, Host: f.h, Provider: f.h.provider}
	}
	ctx := t.Context()
	r := f.request(Automatic, Synchronize)
	must(t, open().Bind(ctx, r.Tip))
	must(t, open().Grant(ctx, r))
	must(t, open().Preflight(ctx, r))
	must(t, open().Revoke(ctx, r.ID))
	denied(t, open().Preflight(ctx, r))
	denied(t, open().Grant(ctx, r))
}
