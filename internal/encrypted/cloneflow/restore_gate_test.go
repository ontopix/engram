//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
)

// Model the launcher's independent local check inside bindinggate's
// mandatory host callback. One missing receipt quarantines this entire
// binding. Repeating a comparison cannot undo a detected restore. Only
// revocation remains available. Reinstatement is outside this rehearsal.
type restoreAuthority struct {
	bindinggate.Host
	lab         *restoreLab
	outside     *restoreInventory
	quarantined bool
	refusals    int
}

func (a *restoreAuthority) consistent(ctx context.Context) bool {
	if a.outside == nil {
		return false
	}
	got, err := a.lab.inventory(ctx)
	return err == nil && got == *a.outside
}

func (a *restoreAuthority) check(ctx context.Context) error {
	if a.quarantined || !a.consistent(ctx) {
		a.quarantined = true
		a.refusals++
		return ErrTrust
	}
	return nil
}

func (a *restoreAuthority) Authorize(ctx context.Context, check bindinggate.Check) error {
	if check.Step != bindinggate.Revocation && a.check(ctx) != nil {
		return ErrTrust
	}
	return a.Host.Authorize(ctx, check)
}

// E6 manual publication and reconciliation have independent host checks.
// Neither path can rely on a preflight for an automatic permission.
type restoreDataHost struct {
	datajournal.Host
	authority *restoreAuthority
	gate      bindinggate.Gate
}

func (h restoreDataHost) CheckDecision(ctx context.Context, pin datajournal.Pin, r datajournal.Request) error {
	if h.authority.check(ctx) != nil {
		return ErrTrust
	}
	return h.Host.CheckDecision(ctx, pin, r)
}

func (h restoreDataHost) CheckObservation(ctx context.Context, pin datajournal.Pin, i datajournal.Intent) error {
	if h.authority.check(ctx) != nil {
		return ErrTrust
	}
	return h.Host.CheckObservation(ctx, pin, i)
}

// Check the local replay precondition of this synchronization. The
// generic increment fixture always refuses replay, so require a positive
// control for this exact input through the real E6 and E7 checks.
func (h restoreDataHost) CheckReplay(ctx context.Context, pin datajournal.Pin, input datajournal.Replay) error {
	l := h.authority.lab
	if pin != h.gate.Pin.Target || input != l.replay() || h.gate.Preflight(ctx, l.automatic) != nil {
		return ErrTrust
	}
	return h.Host.CheckDecision(ctx, pin, l.ordinary)
}

func (a *restoreAuthority) writer() incrementalWriter {
	w := a.lab.w
	g := *w.permission
	g.Host = a
	w.permission = &g
	w.decisions.Data.Host = restoreDataHost{w.decisions.Data.Host, a, g}
	return w
}

// The probe detects reaching the first observation boundary. It never
// opens the transport. This also supplies the positive control for a
// complete rollback that includes the independent witness.
func (l *restoreLab) observeProbe(ctx context.Context, w incrementalWriter) (bool, error) {
	views := sharedview.New(w.acquisition, func(ctx context.Context, r sharedview.Request) (sharedview.Approval, error) {
		if r.Action != sharedview.Observe || r.Pin != w.acquisition.Pin || r.Observed.Head != l.genesis.release.Result {
			return sharedview.Approval{}, ErrTrust
		}
		return sharedview.Approval{Expires: l.automatic.Expires}, w.permission.Preflight(ctx, l.automatic)
	})
	called := false
	_, err := views.Refresh(ctx, func(context.Context, clonejournal.Journal, uint64) (clonejournal.State, sharedview.Received, error) {
		called = true
		return clonejournal.State{}, sharedview.Received{}, ErrTrust
	})
	return called, err
}

func (l *restoreLab) control(t *testing.T, clean restoreInventory) {
	t.Helper()
	ctx := t.Context()
	a := restoreAuthority{Host: l.permission, lab: l, outside: &clean}
	w := a.writer()
	if !w.permitted(ctx, l.ordinary, &transferClock{Host: l.host}) || w.eligible(ctx, nil) != nil {
		t.Fatal("fresh automatic permission failed before restore")
	}
	if called, err := l.observeProbe(ctx, w); !called || !errors.Is(err, sharedview.ErrRefresh) {
		t.Fatal("fresh permission could not reach observation")
	}
	log := w.decisions.Protected()
	must(t, log.Host.CheckDecision(ctx, l.host.pin, l.ordinary))
	// Both requests are valid for their own scopes in the healthy image.
	l.host.automaticGrant, l.host.request = "", l.manual
	must(t, log.Host.CheckDecision(ctx, l.host.pin, l.manual))
	l.host.automaticGrant, l.host.request = l.automatic.ID, l.ordinary
	_, err := log.CheckReplay(ctx, clean.seals[restoreData].Generation, l.replay())
	must(t, err)
}

func (l *restoreLab) refuse(t *testing.T, outside *restoreInventory, knownRestore bool) {
	t.Helper()
	ctx := t.Context()
	launch := func() (*restoreAuthority, incrementalWriter) {
		a := &restoreAuthority{Host: l.permission, lab: l, outside: outside, quarantined: knownRestore}
		return a, a.writer()
	}
	a, w := launch()
	if a.consistent(ctx) != knownRestore {
		t.Fatal("unexpected visibility of the simulated rollback")
	}
	s, err := w.decisions.Data.Read(ctx)
	must(t, err)
	// Each action independently encounters the missing or divergent
	// evidence, even on a fresh launcher without an earlier denial flag.
	if called, err := l.observeProbe(ctx, w); called || !errors.Is(err, sharedview.ErrDenied) || a.refusals != 1 {
		t.Fatalf("missing observation fence: %v", err)
	}
	for _, request := range []datajournal.Request{l.ordinary, l.manual} {
		a, w = launch()
		want := ErrTrust
		if !request.Authority.Automatic {
			want = datajournal.ErrBlocked
			l.host.automaticGrant, l.host.request = "", l.manual
		}
		_, draft, err := w.prepare(ctx, s.Generation, request, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error) {
			t.Fatal("restored grant reached publication export")
			return nil, ErrTrust
		})
		l.host.automaticGrant, l.host.request = l.automatic.ID, l.ordinary
		if !errors.Is(err, want) || draft != nil || a.refusals != 1 {
			t.Fatalf("missing publication fence: %v", err)
		}
	}
	a, w = launch()
	_, err = w.decisions.Protected().CheckReplay(ctx, s.Generation, l.replay())
	if !errors.Is(err, datajournal.ErrBlocked) || a.refusals != 1 {
		t.Fatalf("missing replay fence: %v", err)
	}
}
