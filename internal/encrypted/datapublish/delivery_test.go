//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datapublish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Framing-only fixture for the gate. The native tests exercise the real
// builder, point checks, authenticated encryption and inner reconstruction.
func handoff(t *testing.T, now *int64) Prepared {
	t.Helper()
	h := evidence.Checkpoint{Binding: evidence.Binding{Channel: strings.Repeat("a", 32), Ref: "refs/heads/e6", Outer: "sha1"},
		Commit: strings.Repeat("b", 40), Record: strings.Repeat("c", 64), Policy: strings.Repeat("d", 64), Revision: 1, Epoch: 1, Sequence: 3}
	body := []byte{1}
	path := "parts/00000000"
	r := wire.Record{Binding: wire.Binding{Channel: h.Channel, Ref: h.Ref, Outer: h.Outer}, Kind: wire.Data, Sequence: 4,
		Parent: h.Commit, Previous: h.Record, Policy: h.Policy, Revision: 1, Epoch: 1,
		Files: []wire.File{{Path: path, Size: 1, SHA256: digest(body)}}}
	raw, err := r.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	env := outergit.Envelope{Kind: outergit.Data, Record: raw, Signature: make([]byte, 64), Payloads: map[string][]byte{path: body}}
	i := Intent{Parent: h, Result: h, Operation: "private operation", PolicyExpires: 200, Expires: 300}
	i.Result.Sequence++
	i.Result.Record, err = wire.RecordID(raw, env.Signature)
	if err != nil {
		t.Fatal(err)
	}
	i.Result.Commit, err = outergit.CommitID(gitraw.SHA1, h.Commit, env)
	if err != nil {
		t.Fatal(err)
	}
	return Prepared{state: &delivery{intent: i, envelope: env, clock: window{floor: 100, until: 200,
		now: func(context.Context) (int64, error) { return *now, nil }}}}
}

func empty(e outergit.Envelope) bool {
	return e.Record == nil && e.Signature == nil && e.Kind == "" && e.Payloads == nil
}

func TestHandoffRequiresExactJournalAndLiveAuthority(t *testing.T) {
	for _, name := range []string{"nil", "journal failed", "different policy", "different destination", "different operation", "different range",
		"stale exposure", "future exposure", "expired before", "expired during", "rollback", "canceled", "tampered"} {
		t.Run(name, func(t *testing.T) {
			now := int64(101)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := handoff(t, &now)
			copy := h
			calls := 0
			gate := Authorize(func(_ context.Context, i Intent) (Exposure, error) {
				calls++
				e := Exposure{Intent: i, At: now}
				switch name {
				case "journal failed":
					return e, errors.New("private journal failure")
				case "different policy":
					e.Intent.Parent.Policy = "changed"
				case "different destination":
					e.Intent.Parent.Destination = "changed"
				case "different operation":
					e.Intent.Operation = "changed"
				case "different range":
					e.Intent.Range.Length++
				case "stale exposure":
					e.At--
				case "future exposure":
					e.At++
				case "expired during":
					now = i.PolicyExpires
				case "rollback":
					now--
				case "canceled":
					cancel()
				}
				return e, nil
			})
			want, count := ErrDenied, 1
			switch name {
			case "nil":
				gate, want, count = nil, ErrCapability, 0
			case "expired before":
				now, want, count = 200, ErrTime, 0
			case "expired during", "rollback":
				want = ErrTime
			case "canceled":
				want = ErrCanceled
			case "tampered":
				h.state.envelope.Payloads["parts/00000000"][0]++
				want, count = ErrInvalid, 0
			}
			env, err := h.Deliver(ctx, gate)
			if err != want || calls != count || !empty(env) || !empty(h.state.envelope) {
				t.Fatalf("unexpected handoff result %v, %d calls", err, calls)
			}
			if env, err := copy.Deliver(t.Context(), gate); err != ErrSpent || !empty(env) || calls != count {
				t.Fatal("failed handoff was reusable")
			}
		})
	}
}

func TestConcurrentCopiesDeliverOnce(t *testing.T) {
	now := int64(100)
	h := handoff(t, &now)
	i := h.Metadata()
	var calls, delivered atomic.Int32
	var group sync.WaitGroup
	for range 24 {
		copy := h
		group.Go(func() {
			env, err := copy.Deliver(t.Context(), func(_ context.Context, got Intent) (Exposure, error) {
				calls.Add(1)
				return Exposure{Intent: got, At: now}, nil
			})
			if copy.Metadata() != i {
				t.Error("metadata changed")
			}
			if err == nil && env.Kind == outergit.Data {
				delivered.Add(1)
			} else if err != ErrSpent || !empty(env) {
				t.Error("unexpected concurrent handoff")
			}
		})
	}
	group.Wait()
	if calls.Load() != 1 || delivered.Load() != 1 {
		t.Fatal("incorrect number of handoffs")
	}
}

func TestPrivateEvidenceAndEmptyCapabilities(t *testing.T) {
	now := int64(100)
	h := handoff(t, &now)
	for _, v := range []any{Config{PointHelper: "private path"}, Input{Identity: []byte("private identity")}, Publisher{}, h, h.Metadata(), Exposure{Intent: h.Metadata()}} {
		if fmt.Sprintf("%#v", v) != "[private data publication]" {
			t.Fatal("unredacted private value")
		}
		if _, err := json.Marshal(v); err == nil {
			t.Fatal("implicit JSON export")
		}
	}
	if got, err := Open(t.Context(), Config{}); err != ErrInvalid || got != nil {
		t.Fatal("empty configuration accepted")
	}
	if got, err := new(Publisher).Prepare(t.Context(), Input{}); err != ErrCapability || got != nil {
		t.Fatal("zero publisher usable")
	}
	if e, err := new(Prepared).Deliver(t.Context(), nil); err != ErrCapability || !empty(e) {
		t.Fatal("zero handoff usable")
	}
}

func TestDeliveryClockCrossesHostBoundary(t *testing.T) {
	now := int64(100)
	h := handoff(t, &now)
	var samples []int64
	env, err := h.DeliverChecked(t.Context(), func(ctx context.Context, i Intent) (Exposure, error) {
		now = 120
		return Exposure{Intent: i, At: 100}, nil
	}, func(at int64) error { samples = append(samples, at); return nil })
	if err != nil || empty(env) || len(samples) != 2 || samples[0] != 100 || samples[1] != 120 {
		t.Fatal("delivery did not propagate both clock samples")
	}
	h = handoff(t, &now)
	called := false
	env, err = h.DeliverChecked(t.Context(), func(context.Context, Intent) (Exposure, error) { called = true; return Exposure{}, nil }, func(int64) error { return ErrTime })
	if called || err != ErrTime || !empty(env) {
		t.Fatal("rejected clock reached authorization")
	}
}

func TestDeliveryReportsTrustedExpiry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int64
		want          []int64
	}{
		{"before authorization", 200, 190, []int64{200}},
		{"at deadline", 100, 200, []int64{100, 200}},
		{"after deadline", 100, 201, []int64{100, 201}},
		{"regression", 110, 100, []int64{110}},
		{"provider failure", 100, 300, []int64{100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := tc.before
			h := handoff(t, &now)
			var samples []int64
			calls := 0
			env, err := h.DeliverChecked(t.Context(), func(ctx context.Context, i Intent) (Exposure, error) {
				calls++
				now = tc.after
				if tc.name == "provider failure" {
					h.state.clock.now = func(context.Context) (int64, error) { return now, errors.New("unavailable") }
				}
				return Exposure{Intent: i, At: tc.before}, nil
			}, func(at int64) error {
				samples = append(samples, at)
				return nil
			})
			if err != ErrTime || !empty(env) || !slices.Equal(samples, tc.want) ||
				tc.before < 200 && calls != 1 || tc.before >= 200 && calls != 0 {
				t.Fatalf("unexpected expiry result %v, samples %v, calls %d", err, samples, calls)
			}
		})
	}
}
