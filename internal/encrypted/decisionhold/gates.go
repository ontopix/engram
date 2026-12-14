//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

// Protected adds the hold checks to the original host's mandatory local
// checks. Use this copy for ordinary Prepare, either mode's Dispatch,
// CheckReplay and reconciliation. Read-only reconciliation keeps its
// separate permission check, even when publication is blocked.
func (j Journal) Protected() datajournal.Journal {
	d := j.Data
	if d.Host != nil {
		d.Host = &host{Host: d.Host, j: j}
	}
	return d
}

// Prepare is the only guarded entry. Pass the current hold and E6
// generations. E6 validates the complete request and checks for pending
// attempts first. Its first CheckDecision seals the one-shot request
// (or attaches it to previously bound work) before Build can observe.
// Build must compare the exact live base before preparing any artifact.
// On failure reopen both journals. Never retry a spent decision.
func (j Journal) Prepare(ctx context.Context, generation, dataGeneration uint64, r datajournal.Request, build datajournal.Build) (datajournal.State, error) {
	if r.Mode != datajournal.Guarded || generation == 0 || j.Data.Host == nil {
		return datajournal.State{}, ErrInvalid
	}
	d := j.Data
	d.Host = &host{Host: d.Host, j: j, start: generation}
	return d.Prepare(ctx, dataGeneration, r, build)
}

// Only the private copy inside one synchronous Prepare can enter claim
// and pass the post-observation check before an E6 intent exists.
type host struct {
	datajournal.Host
	j              Journal
	start, claimed uint64
}

func (h *host) CheckDecision(ctx context.Context, p datajournal.Pin, r datajournal.Request) error {
	if p != h.j.Data.Pin || h.Host.CheckDecision(ctx, p, r) != nil {
		return ErrBlocked
	}
	if h.start != 0 {
		t, err := h.j.begin(ctx, h.start)
		if err != nil {
			return err
		}
		h.start = 0
		if err := t.claim(ctx, r); err != nil {
			return err
		}
		h.claimed = t.state.Generation
		// Check the selected range and current local evidence again
		// after persistence, still before E6 enters Build.
	}
	return h.j.checkDecision(ctx, p, r, h.claimed)
}

func (h *host) CheckReplay(ctx context.Context, p datajournal.Pin, r datajournal.Replay) error {
	if p != h.j.Data.Pin || h.Host.CheckReplay(ctx, p, r) != nil {
		return ErrBlocked
	}
	return h.j.CheckReplay(ctx, p, r)
}

// claim runs only inside an already validated E6 preflight. Existing
// work covers the entire outgoing range from the verified inner base.
func (t *transaction) claim(ctx context.Context, r datajournal.Request) error {
	h := t.state.Hold
	if t.data.Last().Pending() || t.local.tip() != r.Tip || t.reused(r) {
		return ErrBlocked
	}
	if !t.state.Active() {
		if err := t.available(r.Decision); err != nil {
			return err
		}
		h = Hold{Decision: r.Decision, Base: r.Decision.Base.Tip, Tip: r.Tip}
	}
	if h.Request != (datajournal.Request{}) || h.Decision != r.Decision || h.Tip != r.Tip || !t.local.contains(h) {
		return ErrBlocked
	}
	h.Request = r
	t.state.Hold = h
	if _, err := t.save(ctx); err != nil {
		return err
	}
	// A known precondition failure on otherwise valid existing work
	// must also leave a durable hold, even without any remote read.
	if t.local.Head != r.Decision.Base {
		return ErrChanged
	}
	return nil
}

// E6 cannot remember identifiers consumed before the first observation
// failed. Retain them here even after an explicit release.
func (t *transaction) reused(r datajournal.Request) bool {
	for _, old := range t.state.Closed {
		if old.Attempt == r.Attempt || old.Grant == r.Authority.Grant {
			return true
		}
	}
	return false
}

// CheckDecision is the hold portion of datajournal.Host.CheckDecision.
// It is repeatable at the conditional gate for the exact prepared or
// dispatch-marked intent. It cannot start a second guarded observation.
func (j Journal) CheckDecision(ctx context.Context, p datajournal.Pin, r datajournal.Request) error {
	return j.checkDecision(ctx, p, r, 0)
}

func (j Journal) checkDecision(ctx context.Context, p datajournal.Pin, r datajournal.Request, claimed uint64) error {
	if p != j.Data.Pin {
		return ErrChanged
	}
	t, err := j.inspect(ctx)
	if err != nil {
		return err
	}
	a := t.data.Last()
	if t.local.tip() != r.Tip || t.reused(r) || a.Pending() && a.Request != r {
		return ErrBlocked
	}
	if r.Mode == datajournal.Ordinary && r.Decision == (datajournal.Decision{}) && !t.state.Active() {
		return nil
	}
	h := t.state.Hold
	if r.Mode != datajournal.Guarded || r != h.Request || !t.local.contains(h) || h.Decision.Base != t.local.Head {
		return ErrBlocked
	}
	if claimed != 0 && t.state.Generation == claimed && !a.Pending() {
		return nil
	}
	if claimed == 0 && a.Pending() && a.Request == r && a.View.Head == h.Decision.Base {
		return nil
	}
	return ErrBlocked
}

// CheckReplay is the local hold portion of datajournal.Host.CheckReplay.
// Check the complete original input before planning AND before application.
// A changed line is not evidence that the old commits are safe to forget.
// While held, this single-branch lab also fences transformations of a
// descendant suffix even if the caller omits every held ID from the input.
func (j Journal) CheckReplay(ctx context.Context, p datajournal.Pin, r datajournal.Replay) error {
	if p != j.Data.Pin {
		return ErrChanged
	}
	t, err := j.inspect(ctx)
	if err != nil {
		return err
	}
	if t.state.Active() || t.data.Last().Pending() || r.Tip != t.local.tip() ||
		r.Onto != t.local.Head.Tip || r.Base == r.Tip || t.local.index(r.Base) < 0 {
		return ErrBlocked
	}
	return nil
}
