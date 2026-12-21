//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// During handoff E6 checks the exact request before and after preparation,
// then once more after its own durable Unknown marker. Commit the operator's
// exposure at that last check, before E6's final clock and transport gates.
type cutoverTransfer struct {
	outergit.Transport
	host     *cutoverHost
	prepared datajournal.Attempt
	handle   string
	armed    bool
	calls    int
	accepted bool
}

func (x *cutoverTransfer) authorize(ctx context.Context) error {
	h := x.host
	g := h.view
	current, err := h.writer.decisions.Data.Read(ctx)
	a := current.Last()
	if err != nil || len(current.Attempts) != 1 || a.Intent != x.prepared.Intent ||
		a.Number != x.prepared.Number || a.PreparedAt != x.prepared.PreparedAt || x.armed || x.calls != 0 {
		return ErrTrust
	}
	if a == x.prepared {
		return nil // still before E6 dispatch, no transfer permission
	}
	if a.Phase != datajournal.Unknown || a.Dispatch.Handle != x.handle || a.Dispatch.At == 0 {
		return ErrTrust
	}
	state, err := g.operator.read(ctx)
	if err != nil || !g.pilot || state.Phase != cutoverBound || state.Permit != g.permit || state.Decision != a.Request {
		return ErrTrust
	}
	next := state
	next.Phase, next.Flight = cutoverExposed, a
	if err := g.operator.advance(ctx, state, next); err != nil {
		return err
	}
	// The CAS wins exactly once. No process can recover this capability
	// if the remaining physical grant or clock checks fail.
	g.capability = ""
	x.armed = true
	return nil
}

func (x *cutoverTransfer) CompareAndSwap(ctx context.Context, u outergit.Update, pack io.Reader) (outergit.LocalResult, error) {
	g := x.host.view
	if !x.armed || x.calls != 0 || u.Binding != g.reader.dst || u.Expected != g.permit.Parent.Commit ||
		u.Kind != outergit.Data || u.Tip != x.prepared.Child.Head.Commit || u.Intermediate != "" {
		return outergit.LocalResult{}, ErrTrust
	}
	x.armed = false
	// A receiving-side probe independently checks that the operator
	// recorded the exact exposure before even entering this adapter.
	s, err := g.operator.read(ctx)
	if err != nil || s.Phase != cutoverExposed || s.Flight.Intent != x.prepared.Intent || s.Flight.Dispatch.Handle != x.handle {
		return outergit.LocalResult{}, ErrTrust
	}
	x.calls++
	result, err := x.Transport.CompareAndSwap(ctx, u, pack)
	x.accepted = err == nil
	if x.accepted {
		return result, ErrChanged // the receiver applied D2, the writer lost the reply
	}
	return result, err
}

func (h *cutoverHost) send(ctx context.Context, state datajournal.State, draft *preparedIncrement, x *cutoverTransfer) (outergit.Evidence, error) {
	if x == nil || x.host != h || h.transfer != nil || x.prepared != state.Last() || x.armed || x.calls != 0 {
		return outergit.Evidence{Dispatch: outergit.BeforeHandoff}, ErrTrust
	}
	h.transfer = x
	defer func() { h.transfer = nil; x.armed = false }()
	if h.CheckDecision(ctx, h.pin, state.Last().Request) != nil {
		return outergit.Evidence{Dispatch: outergit.BeforeHandoff}, ErrTrust
	}
	return h.writer.handoff(ctx, state, draft, x, x.handle)
}

func (h *cutoverHost) publish(t *testing.T, initial datajournal.State, other additionalWriter) datajournal.Attempt {
	t.Helper()
	ctx, g, w := t.Context(), h.view, h.writer
	local, err := w.acquisition.Read(ctx)
	must(t, err)
	if local.Installation.Head != g.permit.Parent || local.Installation.CompletedAt == 0 {
		t.Fatal("missing installed writer")
	}
	req, export := h.authorize(t, w, g.permit.Parent, h.tip)
	if req.Authority != g.permit.Authority {
		t.Fatal("wrong publication mandate")
	}
	h.approved = req
	if g.pilot {
		s, err := g.operator.read(ctx)
		must(t, err)
		if s.Phase != cutoverPilot || s.Permit != g.permit || g.check(ctx, additionalWriter{h.f.writer, w.member}, g.permit, datajournal.Request{}) != nil {
			t.Fatal("lost pilot reservation")
		}
		bound := s
		bound.Phase, bound.Decision = cutoverBound, req
		must(t, g.operator.advance(ctx, s, bound))
	}
	sign := w.sign
	w.sign = func(ctx context.Context, kind string, body []byte) ([]byte, error) {
		if h.CheckDecision(ctx, h.pin, req) != nil {
			return nil, ErrTrust
		}
		h.signed++
		return sign(ctx, kind, body)
	}
	// Keep the E7 post-commit provider denial check. Neither the missing
	// capability nor a credential swap may get as far as a fresh scan.
	denied, missing := *w, *w.permission
	missing.Provider = nil
	denied.permission = &missing
	if _, d, e := denied.prepare(ctx, initial.Generation, req, export); !errors.Is(e, ErrTrust) || d != nil {
		t.Fatal("missing provider allowed preparation")
	}
	if g.pilot {
		original := w.member.Identity
		w.member.Identity, h.f.author.Identity = other.material.Identity, other.material.Identity
		_, d, e := w.prepare(ctx, initial.Generation, req, export)
		w.member.Identity, h.f.author.Identity = original, original
		if !errors.Is(e, datajournal.ErrBlocked) || d != nil {
			t.Fatal("substituted age identity reached preparation")
		}
		changed := req
		changed.Attempt = nonce()
		initial, err = w.decisions.Data.Read(ctx)
		must(t, err)
		h.request = changed
		_, d, e = w.prepare(ctx, initial.Generation, changed, export)
		h.request = req
		if !errors.Is(e, datajournal.ErrBlocked) || d != nil {
			t.Fatal("replaced pilot request reached preparation")
		}
	}
	after, err := w.acquisition.Read(ctx)
	must(t, err)
	still, err := w.decisions.Data.Read(ctx)
	must(t, err)
	if after.Generation != local.Generation || h.signed != 0 || len(still.Attempts) != 0 {
		t.Fatal("denied preparation observed, signed or recorded a transfer")
	}
	state, draft, err := w.prepare(ctx, still.Generation, req, export)
	must(t, err)
	if draft == nil || state.Last().Phase != datajournal.Prepared || h.signed != 1 {
		t.Fatal("missing unique prepared child")
	}
	tx, err := localbare.Open(ctx, g.reader.bare, g.reader.dst, g.reader.identity)
	must(t, err)
	if g.pilot {
		x := &cutoverTransfer{Transport: tx, host: h, prepared: state.Last(), handle: hash([]byte(nonce()))}
		// A direct E6 call with a real, correctly signed candidate must
		// fail before spending the envelope or entering the receiver.
		direct := &transferCount{Transport: tx}
		if h.CheckDecision(ctx, h.pin, req) != ErrTrust {
			t.Fatal("pilot journal accepted a missing dispatcher")
		}
		refused, err := w.handoff(ctx, state, draft, direct, x.handle)
		if err != ErrTrust || refused.Dispatch != outergit.BeforeHandoff || direct.calls != 0 {
			t.Fatal("ordinary handoff bypassed the pilot exposure journal")
		}
		state, err = w.decisions.Data.Read(ctx)
		must(t, err)
		bound, err := g.operator.read(ctx)
		must(t, err)
		if state.Last() != x.prepared || bound.Phase != cutoverBound || bound.Decision != req {
			t.Fatal("refusal changed the pilot attempt or its authority")
		}
		original := h.f.writer
		h.f.writer = other.signing
		blocked, e := h.send(ctx, state, draft, x)
		h.f.writer = original
		if e != ErrTrust || blocked.Dispatch != outergit.BeforeHandoff || x.calls != 0 {
			t.Fatal("signing identity changed before dispatch")
		}
		sent, err := h.send(ctx, state, draft, x)
		if x.calls != 1 || !x.accepted || h.signed != 1 || sent.Expected != g.permit.Parent.Commit ||
			!errors.Is(err, outergit.ErrUncertain) || sent.Dispatch != outergit.TransferPossible || sent.ExactReadback {
			t.Fatalf("expected one D2 handoff with lost response: %v", err)
		}
		return datajournal.Attempt{} // no caller-held result survives
	}
	// D3 has no pilot transition. Keep E6 as the only owner of the
	// publication clock and generation throughout the exact read-back.
	counted := &transferCount{Transport: tx}
	sent, err := w.handoff(ctx, state, draft, counted, hash([]byte(nonce())))
	if err != nil || !sent.ExactReadback || sent.Expected != g.permit.Parent.Commit || counted.calls != 1 || h.signed != 1 {
		t.Fatalf("expected one confirmed D3 handoff: %v", err)
	}
	current, err := w.decisions.Data.Read(ctx)
	must(t, err)
	confirmed, err := w.reconcile(ctx, current.Generation, req.Attempt)
	must(t, err)
	final := confirmed.Last()
	if final.Phase != datajournal.Confirmed || final.Receipt.Parent != g.permit.Parent ||
		final.Receipt.Child.Writer != req.Authority.Writer || final.Receipt.Head.Tip != req.Tip {
		t.Fatal("wrong confirmed child")
	}
	return final
}
