package evidence

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPrivateExchange(t *testing.T) {
	for _, purpose := range []string{Invitation, Comparison, Instruction, Closure, Order} {
		t.Run(purpose, func(t *testing.T) {
			ctx := t.Context()
			a, b, p := setup(t, purpose)
			req := issue(t, a, b, p)
			f := decode(t, req)
			if f.Version != version || f.Plan != p || f.Issued != instant || !hashes(f.Nonce) {
				t.Fatal("request did not bind the reviewed operation")
			}
			calls := 0
			reply, err := b.controller().Receive(ctx, p, req, func(ctx context.Context, plan Plan) (Result, error) {
				calls++
				if plan != p {
					t.Fatal("wrong restriction")
				}
				switch purpose {
				case Comparison:
					return Result{Outcome: "equal", Actual: p.Subject, Floor: p.Subject, Observed: instant}, nil
				case Order:
					return Result{Outcome: "approved"}, nil
				default:
					return audit(ctx, p)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if purpose == Invitation || purpose == Closure {
				if calls != 0 || reply != nil {
					t.Fatal("unexpected response or effect")
				}
				again, err := b.controller().Receive(ctx, p, req, nil)
				rejected(t, again, err)
				return
			}
			r := decode(t, reply)
			if calls != 1 || r.Issuer != b.local || r.Audience != a.local || r.Nonce != f.Nonce ||
				r.RequestDigest != digest(req) || r.Issued != instant || (purpose == Instruction) != (r.Purpose == Receipt) {
				t.Fatal("unbound response")
			}
			if err := a.controller().Record(ctx, p, reply); err != nil {
				t.Fatal(err)
			}
			for _, s := range []station{a, b} {
				got, saved, err := s.Load(ctx, p.ID)
				if err != nil || !bytes.Equal(got, req) || !bytes.Equal(saved, reply) {
					t.Fatal("transcript mismatch")
				}
			}
		})
	}
}

func TestLostReceiptAcrossBothRestarts(t *testing.T) {
	ctx := t.Context()
	a, b, p := setup(t, Instruction)
	req := issue(t, a, b, p)
	calls := 0
	check := func(ctx context.Context, plan Plan) (Result, error) {
		calls++
		stored, reply, err := b.Load(ctx, plan.ID)
		if err != nil || !bytes.Equal(stored, req) || len(reply) != 0 {
			t.Fatal("audit before durable reservation")
		}
		return audit(ctx, plan)
	}
	// Drop the acknowledgement of the atomic commit itself.
	b.loseAck = true
	reply, err := b.controller().Receive(ctx, p, req, check)
	rejected(t, reply, err)
	_, original, err := b.Load(ctx, p.ID)
	if err != nil || len(original) == 0 {
		t.Fatal("missing committed response")
	}
	a.restart()
	b.restart()
	a.clock, b.clock = p.Verification.PolicyExpires, p.Verification.PolicyExpires
	a.noSign, b.noSign = true, true
	for range 2 {
		saved, _, err := a.Load(ctx, p.ID)
		if err != nil {
			t.Fatal("lost original request")
		}
		again, err := b.controller().Receive(ctx, p, saved, check)
		if err != nil || !bytes.Equal(original, again) || calls != 1 {
			t.Fatal("redelivery repeated work or changed evidence")
		}
		if err := a.controller().Record(ctx, p, again); err != nil {
			t.Fatal(err)
		}
		a.restart()
		b.restart()
	}
	conflict := decode(t, original)
	conflict.Result.Audit = hash("conflicting-audit")
	rejected(t, nil, a.controller().Record(ctx, p, b.signFrame(t, conflict)))
	_, retained, err := a.Load(ctx, p.ID)
	if err != nil || !bytes.Equal(retained, original) {
		t.Fatal("conflict overwrote first receipt")
	}
	a.noSign = false
	p.ID = id("new authority")
	a.plans[p] = true
	raw, err := a.controller().Issue(ctx, p)
	rejected(t, raw, err)
}

func TestInterruptedReservationNeverRetries(t *testing.T) {
	for _, failure := range []string{"audit", "sign", "commit", "expired-during-check", "clock-regression", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			a, b, p := setup(t, Instruction)
			req := issue(t, a, b, p)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			check := func(ctx context.Context, p Plan) (Result, error) {
				calls++
				switch failure {
				case "audit":
					return Result{}, providerFailure
				case "sign":
					b.noSign = true
				case "commit":
					b.failComplete = true
				case "expired-during-check":
					b.clock = p.Expires
				case "clock-regression":
					b.clock--
				case "cancel":
					cancel()
				}
				return audit(ctx, p)
			}
			raw, err := b.controller().Receive(ctx, p, req, check)
			rejected(t, raw, err)
			b.restart()
			b.noSign = false
			b.clock = instant
			raw, err = b.controller().Receive(t.Context(), p, req, check)
			if err != ErrUnresolved || raw != nil || calls != 1 {
				t.Fatal("unresolved instruction ran again")
			}
		})
	}
}

func TestConcurrentReservation(t *testing.T) {
	a, b, p := setup(t, Instruction)
	req := issue(t, a, b, p)
	var calls atomic.Int32
	var wg sync.WaitGroup
	results := make(chan []byte, 16)
	for range cap(results) {
		wg.Go(func() {
			raw, err := b.controller().Receive(t.Context(), p, req, func(ctx context.Context, p Plan) (Result, error) {
				calls.Add(1)
				return audit(ctx, p)
			})
			if err == nil {
				results <- raw
			} else if err != ErrUnresolved {
				t.Error("unexpected race result")
			}
		})
	}
	wg.Wait()
	close(results)
	if calls.Load() != 1 || len(results) == 0 {
		t.Fatal("expected one successful audit")
	}
	_, receipt, err := b.Load(t.Context(), p.ID)
	if err != nil || len(receipt) == 0 {
		t.Fatal("lost receipt")
	}
	for raw := range results {
		if !bytes.Equal(raw, receipt) {
			t.Fatal("nonidentical concurrent delivery")
		}
	}
}

func TestNonceAndIDCollisions(t *testing.T) {
	a, b, p := setup(t, Instruction)
	raw := issue(t, a, b, p)
	if _, err := b.controller().Receive(t.Context(), p, raw, audit); err != nil {
		t.Fatal(err)
	}
	b.restart()
	for _, change := range []func(*frame){
		func(f *frame) { f.ID = id("new-id") },
		func(f *frame) { f.Nonce = hash("different-nonce") },
		func(f *frame) { f.Issued-- },
	} {
		f := decode(t, raw)
		change(&f)
		b.plans[f.Plan] = true
		reply, err := b.controller().Receive(t.Context(), f.Plan, a.signFrame(t, f), audit)
		rejected(t, reply, err)
	}
	again, err := a.controller().Issue(t.Context(), p)
	rejected(t, again, err)
}

func TestFailClosed(t *testing.T) {
	for _, failure := range []string{"trust", "clock", "verify", "reservation", "missing-store", "missing-host", "expired", "future", "wrong-local", "no-check"} {
		t.Run(failure, func(t *testing.T) {
			a, b, p := setup(t, Instruction)
			req := issue(t, a, b, p)
			c := b.controller()
			calls := 0
			check := func(ctx context.Context, p Plan) (Result, error) { calls++; return audit(ctx, p) }
			switch failure {
			case "trust":
				delete(b.pins, p.Issuer)
			case "clock":
				b.clock = 0
			case "verify":
				b.noVerify = true
			case "reservation":
				b.failReserve = true
			case "missing-store":
				c.Store = nil
			case "missing-host":
				c.Host = nil
			case "expired":
				b.clock = p.Expires
			case "future":
				b.clock = instant - 1
			case "wrong-local":
				c.Host = a.testHost
			case "no-check":
				check = nil
			}
			raw, err := c.Receive(t.Context(), p, req, check)
			rejected(t, raw, err)
			if calls != 0 {
				t.Fatal("unexpected verification")
			}
		})
	}
}

func TestCanonicalFraming(t *testing.T) {
	a, b, p := setup(t, Instruction)
	req := issue(t, a, b, p)
	body := req[:len(req)-ed25519.SignatureSize]
	badSignature := bytes.Clone(req)
	badSignature[len(req)-1] ^= 1
	for name, raw := range map[string][]byte{
		"empty": nil, "body only": body, "short signature": req[:len(req)-1],
		"partial": a.signBody(body[:len(body)-1]), "bad signature": badSignature,
		"wrong key": b.signBody(body), "oversized": make([]byte, maxPacket+1),
		"unknown":       a.signBody(bytes.Replace(body, []byte("{"), []byte(`{"Unknown":0,`), 1)),
		"duplicate":     a.signBody(bytes.Replace(body, []byte("{"), []byte(`{"Issued":1000,`), 1)),
		"missing":       a.signBody(bytes.Replace(body, []byte(`,"Issued":1000`), nil, 1)),
		"case":          a.signBody(bytes.Replace(body, []byte("Issued"), []byte("issued"), 1)),
		"trailing":      a.signBody(append(bytes.Clone(body), ' ')),
		"draft one":     a.signBody(bytes.Replace(body, []byte("draft.2"), []byte("draft.1"), 1)),
		"other version": a.signBody(bytes.Replace(body, []byte("e0-1"), []byte("e0-2"), 1)),
	} {
		t.Run(name, func(t *testing.T) {
			reply, err := b.controller().Receive(t.Context(), p, raw, audit)
			rejected(t, reply, err)
		})
	}
	if _, err := b.controller().Receive(t.Context(), p, req, audit); err != nil {
		t.Fatal(err)
	}
}

func TestResignedSubstitutions(t *testing.T) {
	a, b, p := setup(t, Instruction)
	req := issue(t, a, b, p)
	for name, change := range map[string]func(*frame){
		"issuer":                     func(f *frame) { f.Issuer.Fingerprint = hash("other") },
		"issuer role":                func(f *frame) { f.Issuer.Role = "operator" },
		"audience":                   func(f *frame) { f.Audience.Fingerprint = hash("other") },
		"audience role":              func(f *frame) { f.Audience.Role = "member" },
		"purpose":                    func(f *frame) { f.Purpose = Invitation },
		"operation":                  func(f *frame) { f.Operation = id("other") },
		"scope":                      func(f *frame) { f.Scope = hash("other") },
		"deadline":                   func(f *frame) { f.Expires++ },
		"phase":                      func(f *frame) { f.Verification.Phase = "migration-final" },
		"authorization":              func(f *frame) { f.Verification.Authorization.Record = hash("A3") },
		"policy":                     func(f *frame) { f.Subject.Policy = hash("P3") },
		"channel":                    func(f *frame) { f.Subject.Channel = id("other") },
		"destination":                func(f *frame) { f.Subject.Destination = hash("other") },
		"root":                       func(f *frame) { f.Subject.Root = hash("other") },
		"inner":                      func(f *frame) { f.Subject.Tip = hash("other")[:40] },
		"outer":                      func(f *frame) { f.Subject.Commit = hash("other") },
		"missing nonce":              func(f *frame) { f.Nonce = "" },
		"unexpected acknowledgement": func(f *frame) { f.RequestDigest = hash("other") },
	} {
		t.Run(name, func(t *testing.T) {
			f := decode(t, req)
			change(&f)
			raw, err := b.controller().Receive(t.Context(), p, a.signFrame(t, f), audit)
			rejected(t, raw, err)
		})
	}
	reply, err := b.controller().Receive(t.Context(), p, req, audit)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*frame){
		"nonce":            func(f *frame) { f.Nonce = hash("wrong") },
		"unsigned digest":  func(f *frame) { f.RequestDigest = digest(req[:len(req)-ed25519.SignatureSize]) },
		"omitted digest":   func(f *frame) { f.RequestDigest = "" },
		"audit":            func(f *frame) { f.Result.Audit = "" },
		"failed":           func(f *frame) { f.Result.Outcome = "failed" },
		"actual":           func(f *frame) { f.Result.Actual.Record = hash("wrong") },
		"wrong purpose":    func(f *frame) { f.Purpose = Instruction },
		"predates request": func(f *frame) { f.Issued-- },
		"after expiry":     func(f *frame) { f.Issued = p.Expires },
	} {
		t.Run(name, func(t *testing.T) {
			r := decode(t, reply)
			change(&r)
			rejected(t, nil, a.controller().Record(t.Context(), p, b.signFrame(t, r)))
		})
	}
	if err := a.controller().Record(t.Context(), p, reply); err != nil {
		t.Fatal(err)
	}
}

// Freeze the exact encoding independently of randomized identities and
// signatures. Fingerprints and request digests here are inert test labels.
func TestPrivateEncodingVector(t *testing.T) {
	var trace []byte
	for _, purpose := range []string{Invitation, Comparison, Instruction, Closure, Order} {
		_, _, p := setup(t, purpose)
		p.Issuer.Fingerprint, p.Audience.Fingerprint = hash("issuer"), hash("audience")
		f := frame{Version: version, Plan: p, Nonce: hash("nonce"), Issued: instant}
		add := func() {
			body, err := json.Marshal(f)
			if err != nil {
				t.Fatal("fixture encoding failed")
			}
			trace = append(trace, digest(body)...)
		}
		add()
		switch purpose {
		case Comparison:
			f.Result = Result{Outcome: "equal", Actual: p.Subject, Floor: p.Subject, Observed: instant}
		case Instruction:
			f.Result, _ = audit(t.Context(), p)
		case Order:
			f.Result = Result{Outcome: "approved"}
		default:
			continue
		}
		f.Plan, f.RequestDigest = responsePlan(p), hash("signed-request")
		add()
	}
	const want = "2169a897ffa6e6f123c34c8777185af5a0a233f61f4d539096571cefca42f4bc"
	if digest(trace) != want {
		t.Fatal("private encoding changed")
	}
}

func TestStoredReceiptCheckedBeforeRedelivery(t *testing.T) {
	ctx := t.Context()
	a, b, p := setup(t, Instruction)
	p.Verification = Verification{"creation", genesis(), instant + 60}
	p.Subject = checkpoint("target")
	req := issue(t, a, b, p)
	reply, err := b.controller().Receive(ctx, p, req, audit)
	if err != nil {
		t.Fatal(err)
	}
	again, err := b.controller().Receive(ctx, p, req, nil)
	if err != nil || !bytes.Equal(again, reply) {
		t.Fatal("read-only recovery failed")
	}
	state, err := b.read(ctx)
	if err != nil {
		t.Fatal("journal unavailable")
	}
	state[p.ID].Reply[len(reply)-1] ^= 1
	if err := b.write(ctx, state); err != nil {
		t.Fatal("fault injection failed")
	}
	b.restart()
	b.clock = p.Expires
	raw, err := b.controller().Receive(ctx, p, req, nil)
	rejected(t, raw, err)
}
