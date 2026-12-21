//go:build darwin && arm64 && !ios

package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func lostResponse(t *testing.T, a, b Journal, loseCommitAck bool) {
	t.Helper()
	ctx, p := t.Context(), a.Pin.Plan
	request := issue(t, a, b)
	checks := 0
	check := func(ctx context.Context, plan evidence.Plan) (evidence.Result, error) {
		checks++
		stored, reply := load(t, b)
		if plan != p || !bytes.Equal(stored, request) || reply != nil {
			t.Fatal("audit without the exact durable reservation")
		}
		if loseCommitAck {
			b.Anchor.(*slot).failAfter = seal(t, b).Generation + 1
		}
		return audit(ctx, p)
	}
	out, err := open(t, b).Receive(ctx, p, request, check)
	if loseCommitAck {
		if err != evidence.ErrUnresolved || out != nil {
			t.Fatal("uncertain consumption returned bytes")
		}
		if sha256.Sum256(read(t, b, stageName)) != seal(t, b).Digest {
			t.Fatal("missing sealed result")
		}
	} else {
		must(t, err)
	}
	_, original := load(t, b)
	if len(original) == 0 || (!loseCommitAck && !bytes.Equal(original, out)) {
		t.Fatal("lost signed receipt")
	}
	// Drop both controllers and both signing capabilities. The new policy
	// expires before the administrator learns of the successful audit.
	for _, j := range []Journal{a, b} {
		h := j.Host.(*host)
		clear(h.key)
		h.key = nil
		h.now = p.Verification.PolicyExpires
	}
	for i := range 2 {
		saved, prior := load(t, a)
		if !bytes.Equal(saved, request) || (i == 0 && prior != nil) || (i == 1 && !bytes.Equal(prior, original)) {
			t.Fatal("wrong issuer transcript")
		}
		again, err := open(t, b).Receive(ctx, p, saved, check)
		must(t, err)
		if checks != 1 || !bytes.Equal(original, again) {
			t.Fatal("redelivery repeated the audit or changed bytes")
		}
		before := seal(t, a)
		must(t, open(t, a).Record(ctx, p, again))
		if seal(t, a).Generation != before.Generation+uint64(1-i) {
			t.Fatal("issuer did not accept exactly once")
		}
		clear(saved)
		clear(again)
	}
	for _, j := range []Journal{a, b} {
		req, reply := load(t, j)
		if !bytes.Equal(req, request) || !bytes.Equal(reply, original) {
			t.Fatal("private copies not isolated")
		}
		if err := j.Create(ctx); err == nil {
			t.Fatal("reinitialized a consumed slot")
		}
	}
	if raw, err := open(t, a).Issue(ctx, p); err != evidence.ErrTime || raw != nil {
		t.Fatal("historical record renewed authority")
	}
}

func TestLostResponseAfterConsumption(t *testing.T) {
	for _, fault := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost-commit-ack-%t", fault), func(t *testing.T) {
			a, b, _ := setup(t)
			lostResponse(t, a, b, fault)
		})
	}
}

func TestUncertainReservation(t *testing.T) {
	for _, phase := range []string{"lost-reserve-ack", "audit", "sign", "cancel", "expired", "clock-regression", "missing-authority"} {
		t.Run(phase, func(t *testing.T) {
			a, b, p := setup(t)
			req := issue(t, a, b)
			h := b.Host.(*host)
			if phase == "lost-reserve-ack" {
				b.Anchor.(*slot).failAfter = seal(t, b).Generation + 1
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			check := func(ctx context.Context, plan evidence.Plan) (evidence.Result, error) {
				calls++
				switch phase {
				case "audit":
					return evidence.Result{}, failure
				case "sign":
					h.key = nil
				case "cancel":
					cancel()
				case "expired":
					h.now = p.Expires
				case "clock-regression":
					h.now--
				case "missing-authority":
					h.missing = true
				}
				return audit(ctx, plan)
			}
			if raw, err := open(t, b).Receive(ctx, p, req, check); raw != nil || err == nil {
				t.Fatal("uncertain result returned")
			}
			if phase == "expired" {
				h.now = p.Expires - 1
				if _, err := b.Open(t.Context()); err != ErrTime {
					t.Fatal("failed audit lost its time floor")
				}
				h.now = p.Expires
			} else {
				h.now = instant
			}
			h.missing = false
			stored, reply := load(t, b)
			if !bytes.Equal(stored, req) || reply != nil {
				t.Fatal("reservation lost or completed")
			}
			before := seal(t, b)
			raw, err := open(t, b).Receive(t.Context(), p, req, check)
			if raw != nil || err != evidence.ErrUnresolved || seal(t, b) != before ||
				(phase == "lost-reserve-ack" && calls != 0) || (phase != "lost-reserve-ack" && calls != 1) {
				t.Fatal("uncertain reservation was retried")
			}
		})
	}
}

// Re-sign substitutions with the genuine test signer so failures cannot
// depend only on an invalid signature.
func replace(t *testing.T, j Journal, raw []byte, old, next string) []byte {
	t.Helper()
	body := raw[:len(raw)-ed25519.SignatureSize]
	if !bytes.Contains(body, []byte(old)) {
		t.Fatal("missing test field")
	}
	body = bytes.ReplaceAll(body, []byte(old), []byte(next))
	return append(body, ed25519.Sign(j.Host.(*host).key, body)...)
}

func nonce(t *testing.T, req []byte) string {
	t.Helper()
	var f struct{ Nonce string }
	must(t, json.Unmarshal(req[:len(req)-ed25519.SignatureSize], &f))
	return f.Nonce
}

func TestConflictAndDirectAdapter(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	c := open(t, b)
	n := nonce(t, req)
	first := seal(t, b)
	for _, bad := range []struct {
		id, nonce string
		raw       []byte
	}{
		{p.ID, label("other nonce"), req},
		{id("other"), n, req},
		{p.ID, n, replace(t, a, req, p.Scope, label("another scope"))},
		{p.ID, n, replace(t, a, req, p.Subject.Record, label("other policy"))},
		{p.ID, n, replace(t, a, req, "draft.2", "draft.1")},
		{p.ID, n, []byte("synthetic secret")},
		{p.ID, n, make([]byte, maxPacket+1)},
	} {
		if fresh, err := c.Store.Reserve(ctx, bad.id, bad.nonce, bad.raw); fresh || err == nil || seal(t, b) != first {
			t.Fatal("stored unauthenticated or mismatched bytes")
		}
	}
	reply, err := c.Receive(ctx, p, req, audit)
	must(t, err)
	issuer := open(t, a)
	bad := replace(t, b, reply, hash(req), label("wrong transcript"))
	if issuer.Store.Complete(ctx, p.ID, req, bad) == nil {
		t.Fatal("accepted conflicting request digest")
	}
	if err := issuer.Record(ctx, p, reply); err != nil {
		t.Fatal(err)
	}
	for _, j := range []Journal{a, b} {
		before := seal(t, j)
		c := open(t, j)
		if fresh, err := c.Store.Reserve(ctx, p.ID, n, req); err != nil || fresh {
			t.Fatal("identical reservation")
		}
		must(t, c.Store.Complete(ctx, p.ID, req, reply))
		if fresh, err := c.Store.Reserve(ctx, p.ID, label("new"), replace(t, a, req, n, label("new"))); err == nil || fresh {
			t.Fatal("new nonce reused ID")
		}
		other := replace(t, b, reply, label("complete synthetic audit"), label("conflicting audit"))
		if c.Store.Complete(ctx, p.ID, req, other) == nil || c.Store.Complete(ctx, p.ID, reply, reply) == nil ||
			(j.Pin.Local == p.Issuer && c.Record(ctx, p, other) == nil) {
			t.Fatal("overwrote a consumed result")
		}
		if seal(t, j) != before {
			t.Fatal("conflict or duplicate changed the seal")
		}
	}
	clear(req)
	clear(reply)
	for _, j := range []Journal{a, b} {
		request, receipt := load(t, j)
		if bytes.Equal(request, req) || bytes.Equal(receipt, reply) {
			t.Fatal("borrowed caller buffers")
		}
	}
}

func TestConcurrentReceiveAndRecord(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	var calls atomic.Int32
	var wg sync.WaitGroup
	const users = 8
	results := make(chan []byte, users)
	for range users {
		c := open(t, b)
		wg.Go(func() {
			raw, err := c.Receive(ctx, p, req, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
				calls.Add(1)
				return audit(ctx, p)
			})
			if err == nil {
				results <- raw
			} else if err != evidence.ErrUnresolved || raw != nil {
				t.Error("unexpected concurrent receive")
			}
		})
	}
	wg.Wait()
	close(results)
	if calls.Load() != 1 || len(results) == 0 {
		t.Fatal("expected exactly one audit")
	}
	_, receipt := load(t, b)
	for raw := range results {
		if !bytes.Equal(raw, receipt) {
			t.Fatal("different concurrent receipts")
		}
	}
	before := seal(t, a)
	for range users {
		c := open(t, a)
		wg.Go(func() {
			if c.Record(ctx, p, receipt) != nil {
				t.Error("concurrent record failed")
			}
		})
	}
	wg.Wait()
	if seal(t, a).Generation != before.Generation+1 {
		t.Fatal("multiple acceptances")
	}
}
